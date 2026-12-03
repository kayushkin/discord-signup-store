package discordsignup

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func calendarFeedEvent(t *testing.T, store *Store, name string, startsIn time.Duration, capacity int) *Event {
	t.Helper()
	ev, err := store.CreateEvent(Event{GuildID: "g1", ChannelID: "board", Name: name, Capacity: capacity,
		Status: StatusOpen, Timezone: "UTC", StartsAt: time.Now().Add(startsIn).Unix(), Location: "Ada's place, upstairs; bring snacks"})
	if err != nil {
		t.Fatalf("create event %s: %v", name, err)
	}
	return ev
}

// TestACalendarFeedListsEveryEventItsMembersAreOn: attending, waitlisted and
// maybe all show, labeled by member; events nobody in the feed joined, deleted
// events and long-finished ones do not.
func TestACalendarFeedListsEveryEventItsMembersAreOn(t *testing.T) {
	store := testStore(t)
	both := calendarFeedEvent(t, store, "Games", 48*time.Hour, 0)
	store.Join(both.ID, "111", "Ada", JoinedViaButton)
	store.Join(both.ID, "222", "Bo", JoinedViaButton)
	full := calendarFeedEvent(t, store, "Tiny dinner", 72*time.Hour, 1)
	store.Join(full.ID, "999", "Someone", JoinedViaButton)
	store.Join(full.ID, "222", "Bo", JoinedViaButton) // waitlisted
	maybe := calendarFeedEvent(t, store, "Hike", 96*time.Hour, 0)
	if _, err := store.MarkMaybe(maybe.ID, "111", "Ada", JoinedViaButton); err != nil {
		t.Fatalf("mark maybe: %v", err)
	}
	stranger := calendarFeedEvent(t, store, "Not ours", 24*time.Hour, 0)
	store.Join(stranger.ID, "999", "Someone", JoinedViaButton)
	gone := calendarFeedEvent(t, store, "Deleted", 24*time.Hour, 0)
	store.Join(gone.ID, "111", "Ada", JoinedViaButton)
	if err := store.DeleteEvent(gone.ID); err != nil {
		t.Fatalf("delete event: %v", err)
	}
	old := calendarFeedEvent(t, store, "Long ago", -90*24*time.Hour, 0)
	store.Join(old.ID, "111", "Ada", JoinedViaButton)

	feed, token, err := store.CreateCalendarFeed("Ada & Bo", []CalendarFeedMember{{DiscordUserID: "111", Label: "Ada"}, {DiscordUserID: "222", Label: "Bo"}})
	if err != nil {
		t.Fatalf("create feed: %v", err)
	}
	if len(token) < 43 {
		t.Fatalf("token %q is too short", token)
	}
	found, err := store.CalendarFeedByToken(token)
	if err != nil || found.ID != feed.ID {
		t.Fatalf("feed by token = %+v, %v", found, err)
	}
	if _, err := store.CalendarFeedByToken(token + "x"); err != ErrNotFound {
		t.Fatalf("a wrong token found a feed: %v", err)
	}
	var stored string
	store.db.QueryRow(`SELECT token_sha256 FROM calendar_feeds WHERE id = ?`, feed.ID).Scan(&stored)
	if stored == token || stored != calendarFeedTokenDigest(token) {
		t.Fatal("the store keeps something other than the token's SHA-256")
	}

	entries, err := store.CalendarFeedSignedUpEvents(feed, time.Now().Add(-calendarFeedPastWindow).Unix())
	if err != nil {
		t.Fatal(err)
	}
	var titles []string
	for _, entry := range entries {
		titles = append(titles, entry.Event.Name+" ("+calendarFeedWho(entry.Members)+")")
	}
	want := "Games (Ada & Bo)|Tiny dinner (Bo waitlisted)|Hike (Ada maybe)"
	if got := strings.Join(titles, "|"); got != want {
		t.Fatalf("feed lists %q, want %q", got, want)
	}

	rotated, newToken, err := store.RotateCalendarFeedToken(feed.ID)
	if err != nil || rotated.ID != feed.ID || newToken == token {
		t.Fatalf("rotate = %+v, %v", rotated, err)
	}
	if _, err := store.CalendarFeedByToken(token); err != ErrNotFound {
		t.Fatal("the old token still opens the feed after rotation")
	}
	if err := store.DeleteCalendarFeed(feed.ID); err != nil {
		t.Fatal(err)
	}
	var members int
	store.db.QueryRow(`SELECT COUNT(*) FROM calendar_feed_members WHERE feed_id = ?`, feed.ID).Scan(&members)
	if members != 0 {
		t.Fatal("deleting a feed left its members")
	}
}

func TestACalendarFeedNeedsANameAndProperMembers(t *testing.T) {
	store := testStore(t)
	cases := map[string]struct {
		name    string
		members []CalendarFeedMember
	}{
		"no name":      {"  ", []CalendarFeedMember{{"111", "Ada"}}},
		"no members":   {"Feed", nil},
		"not an id":    {"Feed", []CalendarFeedMember{{"ada", "Ada"}}},
		"no label":     {"Feed", []CalendarFeedMember{{"111", " "}}},
		"member twice": {"Feed", []CalendarFeedMember{{"111", "Ada"}, {"111", "Ada again"}}},
	}
	for name, input := range cases {
		if _, _, err := store.CreateCalendarFeed(input.name, input.members); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// TestACalendarFeedIsValidICalendar: CRLF endings, no physical line over 75
// octets, UTF-8 never split, text escaped, UTC times, the fields calendars need.
func TestACalendarFeedIsValidICalendar(t *testing.T) {
	start := time.Date(2026, 12, 13, 2, 30, 0, 0, time.UTC)
	event := Event{ID: 42, Name: "Paint Night: Xmas Theme, with snacks; bring a brush \\ and a really long name that runs past the fold — ✨🎨✨ yes",
		StartsAt: start.Unix(), Location: "North Carson, Unit 5; ring twice", UpdatedAt: start.Add(-time.Hour).Unix()}
	feed := CalendarFeed{Name: "Ada & Bo — events"}
	out := renderCalendarFeed(feed, []calendarFeedSignedUpEvent{{Event: event, Members: []calendarFeedSignedUpMember{{"Ada", StateAttending}, {"Bo", StateWaitlisted}}}},
		nil, "events.example.com", "https://events.example.com", start)
	if strings.Contains(strings.ReplaceAll(out, "\r\n", ""), "\n") {
		t.Fatal("a bare LF outside CRLF")
	}
	for _, physical := range strings.Split(strings.TrimSuffix(out, "\r\n"), "\r\n") {
		if len(physical) > 75 {
			t.Errorf("line of %d octets: %q", len(physical), physical)
		}
		if !utf8.ValidString(physical) {
			t.Errorf("a fold split a character: %q", physical)
		}
	}
	unfolded := strings.ReplaceAll(out, "\r\n ", "")
	for _, want := range []string{
		"BEGIN:VCALENDAR\r\nVERSION:2.0\r\n",
		"X-WR-CALNAME:Ada & Bo — events\r\n",
		"REFRESH-INTERVAL;VALUE=DURATION:PT1H\r\n",
		"UID:discord-event-42@events.example.com\r\n",
		"DTSTART:20261213T023000Z\r\n",
		"DTEND:20261213T043000Z\r\n", // no end known: two hours
		`SUMMARY:Paint Night: Xmas Theme\, with snacks\; bring a brush \\ and a really long name that runs past the fold — ✨🎨✨ yes (Ada\, Bo waitlisted)` + "\r\n",
		`LOCATION:North Carson\, Unit 5\; ring twice` + "\r\n",
		`DESCRIPTION:From Ada & Bo — events: Ada\, Bo waitlisted\nEvent page: https://events.example.com/events/42` + "\r\n",
		"URL:https://events.example.com/events/42\r\n",
		"END:VCALENDAR\r\n",
	} {
		if !strings.Contains(unfolded, want) {
			t.Errorf("feed lacks %q", want)
		}
	}
	event.EndsAt = start.Add(3 * time.Hour).Unix()
	out = renderCalendarFeed(feed, []calendarFeedSignedUpEvent{{Event: event}}, nil, "h", "", start)
	if !strings.Contains(out, "DTEND:20261213T053000Z\r\n") {
		t.Error("a known end was not used")
	}
}

// TestTheCalendarFeedRouteServesTheFeedAndHidesUnknownTokens.
func TestTheCalendarFeedRouteServesTheFeedAndHidesUnknownTokens(t *testing.T) {
	_, store, _, mux, _ := webTestServer(t)
	ev := calendarFeedEvent(t, store, "Games", 48*time.Hour, 0)
	store.Join(ev.ID, "111", "Ada", JoinedViaButton)

	create := httptest.NewRecorder()
	mux.ServeHTTP(create, httptest.NewRequest(http.MethodPost, "/api/calendar-feeds",
		strings.NewReader(`{"name":"Ada & Bo","members":[{"discord_user_id":"111","label":"Ada"},{"discord_user_id":"222","label":"Bo"}]}`)))
	if create.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", create.Code, create.Body)
	}
	var made CalendarFeedWithLink
	json.Unmarshal(create.Body.Bytes(), &made)
	if made.Token == "" || made.Path != "/calendars/"+made.Token+".ics" {
		t.Fatalf("created feed = %+v", made)
	}

	list := httptest.NewRecorder()
	mux.ServeHTTP(list, httptest.NewRequest(http.MethodGet, "/api/calendar-feeds", nil))
	if strings.Contains(list.Body.String(), made.Token) {
		t.Fatal("the list shows a token")
	}

	read := httptest.NewRecorder()
	mux.ServeHTTP(read, httptest.NewRequest(http.MethodGet, made.Path, nil))
	if read.Code != http.StatusOK || !strings.HasPrefix(read.Header().Get("Content-Type"), "text/calendar") {
		t.Fatalf("read: %d %s", read.Code, read.Header().Get("Content-Type"))
	}
	if !strings.Contains(read.Body.String(), "SUMMARY:Games (Ada)") {
		t.Fatalf("feed lacks the event:\n%s", read.Body)
	}

	for _, path := range []string{"/calendars/not-a-real-token.ics", "/calendars/" + made.Token, "/calendars/.ics"} {
		miss := httptest.NewRecorder()
		mux.ServeHTTP(miss, httptest.NewRequest(http.MethodGet, path, nil))
		if miss.Code != http.StatusNotFound {
			t.Errorf("%s answered %d, want 404", path, miss.Code)
		}
	}
}

func TestTheCalendarFeedLimiterSlowsOneAddress(t *testing.T) {
	limiter := newCalendarFeedLimiter(2, time.Minute)
	at := time.Now()
	if !limiter.allow("a", at) || !limiter.allow("a", at) || limiter.allow("a", at) {
		t.Fatal("the third read in a minute was allowed")
	}
	if !limiter.allow("b", at) || !limiter.allow("a", at.Add(time.Minute)) {
		t.Fatal("another address, or a later minute, was refused")
	}
}
