package discordsignup

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Polls an organizer makes from the event page: a Discord poll, sent the way
// a message is — in the event's forum thread with each person mentioned, or
// by DM to each — to the same lists, and by DM under the same limit, since a
// poll is a message. Discord counts the votes; this service keeps the poll's
// question and answers and every copy it sent, and adds up the copies' counts
// when the page asks. One poll in the forum thread is one copy everyone
// votes in; by DM, each person votes in their own.

// Discord's limits on a poll.
const (
	pollQuestionMaximumCharacters = 300
	pollAnswerMaximumCharacters   = 55
	pollAnswersMaximum            = 10
	pollDurationMaximumHours      = 768 // 32 days
	pollDurationDefaultHours      = 24
)

// EventPoll is a poll sent from the page.
type EventPoll struct {
	ID               int64    `json:"id"`
	EventMessageID   int64    `json:"event_message_id"`
	Question         string   `json:"question"`
	Answers          []string `json:"answers"`
	DurationHours    int      `json:"duration_hours"`
	AllowMultiselect bool     `json:"allow_multiselect"`
}

// PollCopy is one copy of a poll in Discord: the forum post, or one DM.
type PollCopy struct {
	ChannelID     string `json:"channel_id"`
	MessageID     string `json:"message_id"`
	DiscordUserID string `json:"discord_user_id,omitempty"`
}

// insertPoll writes a poll and its answers inside the message's transaction.
func insertPoll(tx *sql.Tx, eventMessageID int64, p *EventPoll) error {
	multiselect := 0
	if p.AllowMultiselect {
		multiselect = 1
	}
	res, err := tx.Exec(`INSERT INTO event_polls (event_message_id, question, duration_hours, allow_multiselect)
		VALUES (?,?,?,?)`, eventMessageID, p.Question, p.DurationHours, multiselect)
	if err != nil {
		return fmt.Errorf("record poll: %w", err)
	}
	pollID, err := res.LastInsertId()
	if err != nil {
		return fmt.Errorf("read poll id: %w", err)
	}
	for position, answer := range p.Answers {
		if _, err := tx.Exec(`INSERT INTO event_poll_answers (poll_id, position, text) VALUES (?,?,?)`,
			pollID, position, answer); err != nil {
			return fmt.Errorf("record poll answer: %w", err)
		}
	}
	return nil
}

// pollsByMessage reads the polls among an event's messages.
func (s *Store) pollsByMessage(eventID int64) (map[int64]*EventPoll, error) {
	rows, err := s.db.Query(`SELECT p.id, p.event_message_id, p.question, p.duration_hours, p.allow_multiselect
		FROM event_polls p JOIN event_messages m ON m.id = p.event_message_id WHERE m.event_id = ?`, eventID)
	if err != nil {
		return nil, fmt.Errorf("list polls: %w", err)
	}
	byMessage := map[int64]*EventPoll{}
	byID := map[int64]*EventPoll{}
	for rows.Next() {
		p := &EventPoll{Answers: []string{}}
		var multiselect int
		if err := rows.Scan(&p.ID, &p.EventMessageID, &p.Question, &p.DurationHours, &multiselect); err != nil {
			rows.Close()
			return nil, fmt.Errorf("scan poll: %w", err)
		}
		p.AllowMultiselect = multiselect == 1
		byMessage[p.EventMessageID] = p
		byID[p.ID] = p
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	answers, err := s.db.Query(`SELECT a.poll_id, a.text FROM event_poll_answers a
		JOIN event_polls p ON p.id = a.poll_id JOIN event_messages m ON m.id = p.event_message_id
		WHERE m.event_id = ? ORDER BY a.poll_id, a.position`, eventID)
	if err != nil {
		return nil, fmt.Errorf("list poll answers: %w", err)
	}
	defer answers.Close()
	for answers.Next() {
		var pollID int64
		var text string
		if err := answers.Scan(&pollID, &text); err != nil {
			return nil, fmt.Errorf("scan poll answer: %w", err)
		}
		if p := byID[pollID]; p != nil {
			p.Answers = append(p.Answers, text)
		}
	}
	return byMessage, answers.Err()
}

// RecordPollCopy notes one copy of a poll sent to Discord.
func (s *Store) RecordPollCopy(pollID int64, c PollCopy) error {
	_, err := s.db.Exec(`INSERT INTO event_poll_copies (poll_id, channel_id, message_id, discord_user_id, sent_at)
		VALUES (?,?,?,?,?)`, pollID, c.ChannelID, c.MessageID, c.DiscordUserID, now())
	if err != nil {
		return fmt.Errorf("record poll copy: %w", err)
	}
	return nil
}

// pollOfEvent reads one poll, only if it belongs to the event, with its
// copies.
func (s *Store) pollOfEvent(eventID, pollID int64) (*EventPoll, []PollCopy, error) {
	polls, err := s.pollsByMessage(eventID)
	if err != nil {
		return nil, nil, err
	}
	var poll *EventPoll
	for _, p := range polls {
		if p.ID == pollID {
			poll = p
		}
	}
	if poll == nil {
		return nil, nil, ErrNotFound
	}
	rows, err := s.db.Query(`SELECT channel_id, message_id, discord_user_id FROM event_poll_copies
		WHERE poll_id = ? ORDER BY id`, pollID)
	if err != nil {
		return nil, nil, fmt.Errorf("list poll copies: %w", err)
	}
	defer rows.Close()
	var copies []PollCopy
	for rows.Next() {
		var c PollCopy
		if err := rows.Scan(&c.ChannelID, &c.MessageID, &c.DiscordUserID); err != nil {
			return nil, nil, fmt.Errorf("scan poll copy: %w", err)
		}
		copies = append(copies, c)
	}
	return poll, copies, rows.Err()
}

// discordPollPayload is the poll as Discord's create-message body takes it.
func discordPollPayload(p *EventPoll) map[string]any {
	answers := make([]map[string]any, len(p.Answers))
	for i, a := range p.Answers {
		answers[i] = map[string]any{"poll_media": map[string]any{"text": a}}
	}
	return map[string]any{
		"question":          map[string]any{"text": p.Question},
		"answers":           answers,
		"duration":          p.DurationHours,
		"allow_multiselect": p.AllowMultiselect,
		"layout_type":       1,
	}
}

// readPollForm reads a poll from the page's form, or says what is wrong.
func readPollForm(r *http.Request) (*EventPoll, string) {
	question := strings.TrimSpace(r.FormValue("question"))
	if question == "" {
		return nil, "Nothing was sent: the poll has no question."
	}
	if n := len([]rune(question)); n > pollQuestionMaximumCharacters {
		return nil, fmt.Sprintf("Nothing was sent: the question is %d characters; Discord takes %d.", n, pollQuestionMaximumCharacters)
	}
	var answers []string
	for _, a := range r.Form["answer"] {
		a = strings.TrimSpace(a)
		if a == "" {
			continue
		}
		if n := len([]rune(a)); n > pollAnswerMaximumCharacters {
			return nil, fmt.Sprintf("Nothing was sent: “%s” is %d characters; Discord takes %d an answer.", a, n, pollAnswerMaximumCharacters)
		}
		answers = append(answers, a)
	}
	if len(answers) < 2 || len(answers) > pollAnswersMaximum {
		return nil, fmt.Sprintf("Nothing was sent: a poll needs 2 to %d answers, and this has %d.", pollAnswersMaximum, len(answers))
	}
	hours := pollDurationDefaultHours
	if v := strings.TrimSpace(r.FormValue("duration_hours")); v != "" {
		parsed, err := strconv.Atoi(v)
		if err != nil || parsed < 1 || parsed > pollDurationMaximumHours {
			return nil, fmt.Sprintf("Nothing was sent: a poll stays open 1 to %d hours.", pollDurationMaximumHours)
		}
		hours = parsed
	}
	return &EventPoll{Question: question, Answers: answers, DurationHours: hours,
		AllowMultiselect: r.FormValue("allow_multiselect") == "on"}, ""
}

// handleWebPoll sends an organizer's poll to the people on the lists they
// picked, in the forum thread or by DM to each.
func (s *Server) handleWebPoll(w http.ResponseWriter, r *http.Request) {
	session := s.requireSession(w, r)
	if session == nil {
		return
	}
	ev, canManage := s.webEvent(w, r, session)
	if ev == nil {
		return
	}
	if !canManage {
		http.Error(w, "you cannot edit this event", http.StatusForbidden)
		return
	}
	if s.discord == nil {
		s.redirectWithNotice(w, r, ev.ID, "Nothing was sent: there is no Discord client configured.")
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "could not read the form", http.StatusBadRequest)
		return
	}
	poll, problem := readPollForm(r)
	if problem != "" {
		s.redirectWithNotice(w, r, ev.ID, problem)
		return
	}
	via := r.FormValue("via")
	if via != MessageViaForum && via != MessageViaDM {
		http.Error(w, "via is forum or dm", http.StatusBadRequest)
		return
	}
	if via == MessageViaForum && ev.ForumPostID == "" {
		s.redirectWithNotice(w, r, ev.ID, "Nothing was sent: this event has no forum post to put a poll in. Send it by DM instead.")
		return
	}
	lists, people, err := s.messageAudience(r, ev)
	if err != nil {
		log.Printf("[discord-signup] poll: roster %d: %v", ev.ID, err)
		http.Error(w, "could not read the roster", http.StatusInternalServerError)
		return
	}
	if len(people) == 0 {
		s.redirectWithNotice(w, r, ev.ID, "Nothing was sent: nobody is on "+audienceWords(lists)+".")
		return
	}
	messageID, err := s.store.ClaimMessage(EventMessage{EventID: ev.ID, SentBy: "web:" + session.DiscordUserID,
		Via: via, Audience: lists, Body: poll.Question, Recipients: len(people), Poll: poll})
	if errors.Is(err, ErrMessageLimit) {
		_, next := messageAllowance(mustMessages(s.store, ev.ID), now())
		s.redirectWithNotice(w, r, ev.ID, fmt.Sprintf("Nothing was sent: an event can send %d messages by DM in any %d minutes, and a poll is one. The next can go at %s.",
			messageLimit, int(messageWindow/time.Minute), time.Unix(next, 0).UTC().Format("15:04 UTC")))
		return
	}
	if err != nil {
		log.Printf("[discord-signup] claim poll on %d: %v", ev.ID, err)
		http.Error(w, "could not record the poll: "+err.Error(), http.StatusInternalServerError)
		return
	}
	recorded, err := s.store.pollsByMessage(ev.ID)
	if err != nil || recorded[messageID] == nil {
		log.Printf("[discord-signup] read back poll of message %d: %v", messageID, err)
		http.Error(w, "could not read back the poll", http.StatusInternalServerError)
		return
	}
	poll.ID = recorded[messageID].ID

	var delivered, failed int
	var detail, notice string
	switch via {
	case MessageViaForum:
		delivered, failed, detail, notice = s.postPollInForum(ev, session, poll, people, lists)
	case MessageViaDM:
		delivered, failed, detail, notice = s.sendPollByDM(ev, session, poll, people, lists)
	}
	if err := s.store.FinishMessage(messageID, delivered, failed, detail); err != nil {
		log.Printf("[discord-signup] finish poll message %d: %v", messageID, err)
	}
	s.redirectWithNotice(w, r, ev.ID, notice)
}

func (s *Server) postPollInForum(ev *Event, session *WebSession, poll *EventPoll, people []Signup, lists []string) (delivered, failed int, detail, notice string) {
	ids := make([]string, 0, len(people))
	mentions := make([]string, 0, len(people))
	for _, sg := range people {
		ids = append(ids, sg.DiscordUserID)
		mentions = append(mentions, "<@"+sg.DiscordUserID+">")
	}
	content := fmt.Sprintf("📊 **A poll from %s, to everyone %s:**\n%s", session.DisplayName, audienceWords(lists), strings.Join(mentions, " "))
	if n := len([]rune(content)); n > 2000 || len(ids) > 100 {
		return 0, 0, "too long", fmt.Sprintf("Nothing was posted: with %d people mentioned the post would be %d characters, over Discord's 2000. Send it by DM.", len(ids), n)
	}
	if err := s.discord.ModifyThread(ev.ForumPostID, map[string]any{"archived": false}); err != nil {
		log.Printf("[discord-signup] unarchive forum post of %d for a poll: %v", ev.ID, err)
	}
	payload := map[string]any{"content": content, "poll": discordPollPayload(poll),
		"allowed_mentions": map[string]any{"users": ids}}
	postID, err := s.discord.CreateMessage(ev.ForumPostID, payload)
	if err != nil {
		log.Printf("[discord-signup] poll in forum post of %d: %v", ev.ID, err)
		return 0, 1, err.Error(), "Discord refused the poll: " + err.Error() + ". It does not count against the limit."
	}
	if err := s.store.RecordPollCopy(poll.ID, PollCopy{ChannelID: ev.ForumPostID, MessageID: postID}); err != nil {
		log.Printf("[discord-signup] ERROR record forum copy of poll %d: %v", poll.ID, err)
	}
	return 1, 0, "", fmt.Sprintf("Poll posted in the forum thread, pinging %d %s.", len(ids), plural(len(ids), "person", "people"))
}

func (s *Server) sendPollByDM(ev *Event, session *WebSession, poll *EventPoll, people []Signup, lists []string) (delivered, failed int, detail, notice string) {
	content := fmt.Sprintf("📊 **%s** sent a poll to everyone %s at **%s**:", session.DisplayName, audienceWords(lists), ev.Name)
	var closed, broken []string
	for _, sg := range people {
		payload := map[string]any{"content": content, "poll": discordPollPayload(poll)}
		channelID, dmID, err := s.sendEventDMWithFiles(ev, sg.DiscordUserID, payload, nil, DMKindPoll, poll.Question)
		switch {
		case err == nil:
			delivered++
			if err := s.store.RecordPollCopy(poll.ID, PollCopy{ChannelID: channelID, MessageID: dmID, DiscordUserID: sg.DiscordUserID}); err != nil {
				log.Printf("[discord-signup] ERROR record dm copy of poll %d: %v", poll.ID, err)
			}
		case errors.Is(err, ErrCannotMessageUser):
			closed = append(closed, sg.NameOnDiscord())
		default:
			log.Printf("[discord-signup] poll DM to %s for %d: %v", sg.DiscordUserID, ev.ID, err)
			broken = append(broken, sg.NameOnDiscord()+" ("+err.Error()+")")
		}
	}
	failed = len(closed) + len(broken)
	notice = fmt.Sprintf("Poll sent by DM to %d of %d.", delivered, len(people))
	if len(closed) > 0 {
		notice += " DMs closed: " + strings.Join(closed, ", ") + "."
		detail += "DMs closed: " + strings.Join(closed, ", ") + ". "
	}
	if len(broken) > 0 {
		notice += " Discord refused: " + strings.Join(broken, ", ") + "."
		detail += "Refused: " + strings.Join(broken, ", ") + "."
	}
	if delivered == 0 {
		notice += " It does not count against the limit."
	}
	return delivered, failed, strings.TrimSpace(detail), notice
}

// discordPoll is a poll as Discord shows it on a message.
type discordPoll struct {
	Question struct {
		Text string `json:"text"`
	} `json:"question"`
	Answers []struct {
		AnswerID  int `json:"answer_id"`
		PollMedia struct {
			Text  string `json:"text"`
			Emoji *struct {
				Name string `json:"name"`
			} `json:"emoji"`
		} `json:"poll_media"`
	} `json:"answers"`
	Expiry           string `json:"expiry"`
	AllowMultiselect bool   `json:"allow_multiselect"`
	Results          *struct {
		IsFinalized  bool `json:"is_finalized"`
		AnswerCounts []struct {
			ID    int `json:"id"`
			Count int `json:"count"`
		} `json:"answer_counts"`
	} `json:"results"`
}

// PollTally is a poll's answers and votes, ready for the page.
type PollTally struct {
	Question    string
	Answers     []PollTallyAnswer
	Total       int
	Multiselect bool
	Finalized   bool
	ExpiresAt   int64
	Copies      int // copies read
	Unread      int // copies Discord would not show
}

// PollTallyAnswer is one answer and its votes.
type PollTallyAnswer struct {
	Text  string
	Votes int
}

// Percent is the answer's share of the votes cast, for the bar.
func (a PollTallyAnswer) Percent(total int) int {
	if total == 0 {
		return 0
	}
	return a.Votes * 100 / total
}

// tallyDiscordPolls adds up copies of one poll. Discord numbers answers from
// 1 in the order they were given, the same in every copy.
func tallyDiscordPolls(polls []discordPoll) PollTally {
	var t PollTally
	t.Finalized = len(polls) > 0
	for i, p := range polls {
		if i == 0 {
			t.Question, t.Multiselect = p.Question.Text, p.AllowMultiselect
			for _, a := range p.Answers {
				text := a.PollMedia.Text
				if a.PollMedia.Emoji != nil && a.PollMedia.Emoji.Name != "" {
					text = a.PollMedia.Emoji.Name + " " + text
				}
				t.Answers = append(t.Answers, PollTallyAnswer{Text: text})
			}
		}
		if expiry, err := time.Parse(time.RFC3339, p.Expiry); err == nil && expiry.Unix() > t.ExpiresAt {
			t.ExpiresAt = expiry.Unix()
		}
		if p.Results == nil || !p.Results.IsFinalized {
			t.Finalized = false
		}
		if p.Results == nil {
			continue
		}
		for _, c := range p.Results.AnswerCounts {
			if c.ID >= 1 && c.ID <= len(t.Answers) {
				t.Answers[c.ID-1].Votes += c.Count
				t.Total += c.Count
			}
		}
	}
	t.Copies = len(polls)
	return t
}

// MessagePoll reads the poll on one message.
func (c *DiscordClient) MessagePoll(channelID, messageID string) (*discordPoll, error) {
	raw, err := c.do(http.MethodGet, "/channels/"+escapePathSegment(channelID)+"/messages/"+escapePathSegment(messageID), nil)
	if err != nil {
		return nil, err
	}
	var message struct {
		Poll *discordPoll `json:"poll"`
	}
	if err := json.Unmarshal(raw, &message); err != nil {
		return nil, fmt.Errorf("decode message: %w", err)
	}
	if message.Poll == nil {
		return nil, errors.New("the message has no poll")
	}
	return message.Poll, nil
}

// pollCopyReaders bounds how many copies of a DM poll are read from Discord
// at once.
const pollCopyReaders = 4

// handleWebPollResults answers a poll's votes, every copy added up, as a
// piece of the event page.
func (s *Server) handleWebPollResults(w http.ResponseWriter, r *http.Request) {
	session := s.requireSession(w, r)
	if session == nil {
		return
	}
	ev, canManage := s.webEvent(w, r, session)
	if ev == nil {
		return
	}
	if !canManage {
		http.Error(w, "you cannot edit this event", http.StatusForbidden)
		return
	}
	pollID, err := strconv.ParseInt(r.PathValue("pollID"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	_, copies, err := s.store.pollOfEvent(ev.ID, pollID)
	if errors.Is(err, ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if s.discord == nil {
		http.Error(w, "no Discord client configured", http.StatusServiceUnavailable)
		return
	}
	var mu sync.Mutex
	var read []discordPoll
	unread := 0
	work := make(chan PollCopy)
	var wg sync.WaitGroup
	for range pollCopyReaders {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for c := range work {
				poll, err := s.discord.MessagePoll(c.ChannelID, c.MessageID)
				mu.Lock()
				if err != nil {
					log.Printf("[discord-signup] read poll copy %s/%s of poll %d: %v", c.ChannelID, c.MessageID, pollID, err)
					unread++
				} else {
					read = append(read, *poll)
				}
				mu.Unlock()
			}
		}()
	}
	for _, c := range copies {
		work <- c
	}
	close(work)
	wg.Wait()
	tally := tallyDiscordPolls(read)
	tally.Unread = unread
	renderFragment(w, "polltally", tally)
}

// renderFragment writes a piece of a page, from a copy of the templates:
// executing the shared set itself would stop every page from cloning it.
func renderFragment(w http.ResponseWriter, name string, data any) {
	tmpl, err := templates.Clone()
	if err != nil {
		log.Printf("[discord-signup] clone templates for %s: %v", name, err)
		http.Error(w, "template error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := tmpl.ExecuteTemplate(w, name, data); err != nil {
		log.Printf("[discord-signup] render %s: %v", name, err)
	}
}
