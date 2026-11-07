package discordsignup

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
)

func pollForm(via string, answers ...string) url.Values {
	return url.Values{"question": {"Which night?"}, "answer": answers, "via": {via}, "duration_hours": {"48"}}
}

// TestAPollInTheForumPingsThePeopleAndIsRecorded: Discord gets the poll as
// asked, the post mentions the people, and the poll and its copy are kept.
func TestAPollInTheForumPingsThePeopleAndIsRecorded(t *testing.T) {
	_, store, fake, mux, token := webTestServer(t)
	ev := forumEvent(t, store, "alice", "bob")
	rec := postForm(t, mux, token, eventPath(ev)+"/poll", pollForm("forum", "Friday", "Saturday", " "))
	if notice, _ := url.QueryUnescape(rec.Header().Get("Location")); !strings.Contains(notice, "Poll posted in the forum thread, pinging 2 people") {
		t.Errorf("notice = %q", notice)
	}
	var post *recordedCall
	for _, c := range fake.recorded() {
		if c.Method == http.MethodPost && c.Path == "/channels/thread-1/messages" {
			post = &c
		}
	}
	if post == nil {
		t.Fatal("no poll was posted")
	}
	poll := post.Body["poll"].(map[string]any)
	answers := poll["answers"].([]any)
	if poll["question"].(map[string]any)["text"] != "Which night?" || len(answers) != 2 || poll["duration"].(float64) != 48 {
		t.Errorf("poll = %v", poll)
	}
	if !strings.Contains(post.Body["content"].(string), "<@alice>") {
		t.Errorf("content = %v", post.Body["content"])
	}
	messages, _ := store.Messages(ev.ID)
	if len(messages) != 1 || messages[0].Poll == nil || len(messages[0].Poll.Answers) != 2 || messages[0].Poll.Answers[1] != "Saturday" {
		t.Fatalf("messages = %+v", messages)
	}
	_, copies, err := store.pollOfEvent(ev.ID, messages[0].Poll.ID)
	if err != nil || len(copies) != 1 || copies[0].ChannelID != "thread-1" || copies[0].MessageID != "msg-1" {
		t.Errorf("copies = %+v, %v", copies, err)
	}
	if page := getPage(t, mux, token, eventPath(ev)).Body.String(); !strings.Contains(page, "sent a poll to everyone") ||
		!strings.Contains(page, "/polls/"+strconv.FormatInt(messages[0].Poll.ID, 10)+"/results") {
		t.Errorf("the page does not list the poll")
	}
}

// fakeDMs answers every DM with a new message id, as Discord does.
func fakeDMs(fake *fakeDiscord) {
	var mu sync.Mutex
	n := 0
	fake.on(http.MethodPost, "/users/@me/channels", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"id":"dm"}`))
	})
	fake.on(http.MethodPost, "/channels/dm/messages", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		n++
		id := n
		mu.Unlock()
		fmt.Fprintf(w, `{"id":"dm-msg-%d"}`, id)
	})
}

// TestAPollByDMGoesToEachAndCountsAgainstTheLimit, and its votes are added
// up across the copies.
func TestAPollByDMGoesToEachAndCountsAgainstTheLimit(t *testing.T) {
	_, store, fake, mux, token := webTestServer(t)
	ev := publishedEvent(t, store, 8, "alice", "bob")
	fakeDMs(fake)
	rec := postForm(t, mux, token, eventPath(ev)+"/poll", pollForm("dm", "Friday", "Saturday"))
	if notice, _ := url.QueryUnescape(rec.Header().Get("Location")); !strings.Contains(notice, "Poll sent by DM to 2 of 2") {
		t.Errorf("notice = %q", notice)
	}
	polls := 0
	for _, c := range fake.recorded() {
		if c.Method == http.MethodPost && c.Path == "/channels/dm/messages" && c.Body["poll"] != nil {
			polls++
		}
	}
	if polls != 2 {
		t.Errorf("%d DMs carried the poll, want 2", polls)
	}
	postForm(t, mux, token, eventPath(ev)+"/message", url.Values{"body": {"two"}, "via": {"dm"}})
	rec = postForm(t, mux, token, eventPath(ev)+"/poll", pollForm("dm", "a", "b"))
	if !strings.Contains(rec.Header().Get("Location"), "Nothing+was+sent") {
		t.Errorf("a third DM send went out: %s", rec.Header().Get("Location"))
	}

	messages, _ := store.Messages(ev.ID)
	pollID := messages[0].Poll.ID
	for i, counts := range [][2]int{{1, 0}, {1, 1}} {
		counts := counts
		fake.on(http.MethodGet, fmt.Sprintf("/channels/dm/messages/dm-msg-%d", i+1), func(w http.ResponseWriter, r *http.Request) {
			json.NewEncoder(w).Encode(map[string]any{"poll": map[string]any{
				"question": map[string]any{"text": "Which night?"},
				"answers": []map[string]any{
					{"answer_id": 1, "poll_media": map[string]any{"text": "Friday"}},
					{"answer_id": 2, "poll_media": map[string]any{"text": "Saturday"}}},
				"expiry": "2100-01-01T00:00:00Z",
				"results": map[string]any{"is_finalized": false, "answer_counts": []map[string]any{
					{"id": 1, "count": counts[0]}, {"id": 2, "count": counts[1]}}}}})
		})
	}
	page := getPage(t, mux, token, eventPath(ev)+"/polls/"+strconv.FormatInt(pollID, 10)+"/results").Body.String()
	if !strings.Contains(page, `Friday</span><span class="poll-votes">2`) || !strings.Contains(page, `Saturday</span><span class="poll-votes">1`) ||
		!strings.Contains(page, "3 votes") || !strings.Contains(page, "added up from 2 DMs") {
		t.Errorf("results = %s", page)
	}
}

// TestAPollNeedsTwoAnswers, and nothing is sent or recorded without them.
func TestAPollNeedsTwoAnswers(t *testing.T) {
	_, store, fake, mux, token := webTestServer(t)
	ev := forumEvent(t, store, "alice")
	rec := postForm(t, mux, token, eventPath(ev)+"/poll", pollForm("forum", "Friday"))
	if notice, _ := url.QueryUnescape(rec.Header().Get("Location")); !strings.Contains(notice, "needs 2 to 10 answers") {
		t.Errorf("notice = %q", notice)
	}
	for _, c := range fake.recorded() {
		if c.Method == http.MethodPost && c.Path == "/channels/thread-1/messages" {
			t.Errorf("a refused poll was posted")
		}
	}
	if messages, _ := store.Messages(ev.ID); len(messages) != 0 {
		t.Errorf("a refused poll was recorded")
	}
}

// TestTheForumChatShowsTheThread: oldest first, without the event card or
// Discord's join notices, mentions as names, images, and polls with votes.
func TestTheForumChatShowsTheThread(t *testing.T) {
	_, store, fake, mux, token := webTestServer(t)
	ev := forumEvent(t, store, "alice")
	fake.on(http.MethodGet, "/channels/thread-1/messages", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("limit") != "50" {
			t.Errorf("limit = %s", r.URL.Query().Get("limit"))
		}
		w.Write([]byte(`[
		 {"id":"m5","type":46,"timestamp":"2026-11-07T12:05:00Z","author":{"username":"alice"},
		  "embeds":[{"type":"poll_result","fields":[{"name":"poll_question_text","value":"Pizza?"},{"name":"victor_answer_text","value":"Yes"}]}]},
		 {"id":"m4","type":0,"timestamp":"2026-11-07T12:04:00Z","author":{"username":"bob"},"content":"",
		  "poll":{"question":{"text":"Pizza?"},"answers":[{"answer_id":1,"poll_media":{"text":"Yes"}},{"answer_id":2,"poll_media":{"text":"No"}}],
		   "results":{"is_finalized":true,"answer_counts":[{"id":1,"count":3}]}}},
		 {"id":"m3","type":0,"timestamp":"2026-11-07T12:03:00Z","author":{"username":"carol","global_name":"Carol"},"content":"map attached",
		  "attachments":[{"id":"a1","filename":"map.png","content_type":"image/png","url":"https://cdn.discordapp.com/attachments/1/2/map.png?ex=1"},
		                 {"id":"a2","filename":"evil.png","content_type":"image/png","url":"https://evil.example/x.png"}]},
		 {"id":"m2","type":7,"timestamp":"2026-11-07T12:02:00Z","author":{"username":"dan"},"content":""},
		 {"id":"m1","type":19,"timestamp":"2026-11-07T12:01:00Z","author":{"username":"alice","global_name":"Alice"},
		  "content":"see you <@99> **soon**","mentions":[{"id":"99","username":"bob","global_name":"Bob"}]},
		 {"id":"thread-1","type":0,"timestamp":"2026-11-07T12:00:00Z","author":{"username":"bot","bot":true},"content":"the event card"}]`))
	})
	page := getPage(t, mux, token, eventPath(ev)+"/forum-chat").Body.String()
	for _, want := range []string{"@Bob", "<strong>soon</strong>", `src="https://cdn.discordapp.com/attachments/1/2/map.png?ex=1"`,
		`Yes</span><span class="poll-votes">3`, "The poll “Pizza?” ended: Yes won."} {
		if !strings.Contains(page, want) {
			t.Errorf("chat lacks %q:\n%s", want, page)
		}
	}
	for _, unwanted := range []string{"the event card", "evil.example", ">dan<"} {
		if strings.Contains(page, unwanted) {
			t.Errorf("chat shows %q", unwanted)
		}
	}
	if strings.Index(page, "@Bob") > strings.Index(page, "map attached") {
		t.Errorf("the chat is not oldest first")
	}
	if detail := getPage(t, mux, token, eventPath(ev)).Body.String(); !strings.Contains(detail, `data-load="`+eventPath(ev)+`/forum-chat"`) {
		t.Errorf("the event page has no forum chat")
	}
}
