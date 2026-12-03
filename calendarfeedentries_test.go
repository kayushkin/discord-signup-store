package discordsignup

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
)

func calendarFeedForEntries(t *testing.T, store *Store) CalendarFeed {
	t.Helper()
	feed, _, err := store.CreateCalendarFeed("Ada & Bo", []CalendarFeedMember{{DiscordUserID: "111", Label: "Ada"}})
	if err != nil {
		t.Fatalf("create feed: %v", err)
	}
	return feed
}

// TestATimedEntryIsKeptInUTCFromItsZoneAcrossDaylightSaving: wall-clock times
// in the entry's zone become the right instants, on either side of a change.
func TestATimedEntryIsKeptInUTCFromItsZoneAcrossDaylightSaving(t *testing.T) {
	store := testStore(t)
	feed := calendarFeedForEntries(t, store)
	winter, err := store.AddCalendarFeedEntry(feed.ID, CalendarFeedEntryInput{Title: "Winter party", Start: "2030-12-07T16:00", End: "2030-12-07T23:00", TimeZone: "America/Los_Angeles", RequestedBy: "Ada"})
	if err != nil {
		t.Fatalf("add winter entry: %v", err)
	}
	if got := time.Unix(winter.StartsAt, 0).UTC().Format(time.RFC3339); got != "2030-12-08T00:00:00Z" {
		t.Errorf("winter start = %s, want 2030-12-08T00:00:00Z (UTC-8)", got)
	}
	if got := time.Unix(winter.EndsAt, 0).UTC().Format(time.RFC3339); got != "2030-12-08T07:00:00Z" {
		t.Errorf("winter end = %s, want 2030-12-08T07:00:00Z", got)
	}
	// 2030-03-10 is the US spring-forward day: 01:00 is PST, 04:00 is PDT, three hours of wall clock but two hours apart.
	spring, err := store.AddCalendarFeedEntry(feed.ID, CalendarFeedEntryInput{Title: "Over the change", Start: "2030-03-10T01:00", End: "2030-03-10T04:00", TimeZone: "America/Los_Angeles"})
	if err != nil {
		t.Fatalf("add spring entry: %v", err)
	}
	if spring.EndsAt-spring.StartsAt != 2*3600 {
		t.Errorf("spring entry lasts %d seconds, want 7200 across the change", spring.EndsAt-spring.StartsAt)
	}
	if got := time.Unix(spring.EndsAt, 0).UTC().Format(time.RFC3339); got != "2030-03-10T11:00:00Z" {
		t.Errorf("spring end = %s, want 2030-03-10T11:00:00Z (UTC-7)", got)
	}
	if winter.TimeZone != "America/Los_Angeles" || winter.RequestedBy != "Ada" || winter.AllDay {
		t.Errorf("winter entry = %+v", winter)
	}
}

// TestCalendarFeedEntryInputIsChecked: what an entry needs is required, and an
// end must come after its start.
func TestCalendarFeedEntryInputIsChecked(t *testing.T) {
	store := testStore(t)
	feed := calendarFeedForEntries(t, store)
	bad := map[string]CalendarFeedEntryInput{
		"no title":                  {Start: "2030-12-07T16:00", End: "2030-12-07T17:00", TimeZone: "UTC"},
		"no zone":                   {Title: "x", Start: "2030-12-07T16:00", End: "2030-12-07T17:00"},
		"bad zone":                  {Title: "x", Start: "2030-12-07T16:00", End: "2030-12-07T17:00", TimeZone: "Mars/Olympus"},
		"end before start":          {Title: "x", Start: "2030-12-07T16:00", End: "2030-12-07T15:00", TimeZone: "UTC"},
		"end equals start":          {Title: "x", Start: "2030-12-07T16:00", End: "2030-12-07T16:00", TimeZone: "UTC"},
		"timed with a date":         {Title: "x", Start: "2030-12-07", End: "2030-12-07T16:00", TimeZone: "UTC"},
		"all-day bad date":          {Title: "x", AllDay: true, Start: "12/12/2030"},
		"all-day last before first": {Title: "x", AllDay: true, Start: "2030-12-12", End: "2030-12-11"},
		"all-day with a zone":       {Title: "x", AllDay: true, Start: "2030-12-12", TimeZone: "UTC"},
	}
	for name, input := range bad {
		if _, err := store.AddCalendarFeedEntry(feed.ID, input); !errors.Is(err, ErrInvalidCalendarFeedEntry) {
			t.Errorf("%s: err = %v, want ErrInvalidCalendarFeedEntry", name, err)
		}
	}
	if _, err := store.AddCalendarFeedEntry(feed.ID+99, CalendarFeedEntryInput{Title: "x", AllDay: true, Start: "2030-12-12"}); !errors.Is(err, ErrNotFound) {
		t.Errorf("an entry on a missing feed: %v, want ErrNotFound", err)
	}
	oneDay, err := store.AddCalendarFeedEntry(feed.ID, CalendarFeedEntryInput{Title: "Party", AllDay: true, Start: "2030-12-12"})
	if err != nil || oneDay.StartDate != "2030-12-12" || oneDay.EndDate != "2030-12-12" || oneDay.StartsAt != 0 {
		t.Fatalf("one-day entry = %+v, %v", oneDay, err)
	}
	weekend, err := store.AddCalendarFeedEntry(feed.ID, CalendarFeedEntryInput{Title: "Trip", AllDay: true, Start: "2030-12-13", End: "2030-12-15"})
	if err != nil || weekend.EndDate != "2030-12-15" {
		t.Fatalf("weekend entry = %+v, %v", weekend, err)
	}
}

// TestCalendarFeedEntriesAreUpdatedDeletedAndGoWithTheirFeed.
func TestCalendarFeedEntriesAreUpdatedDeletedAndGoWithTheirFeed(t *testing.T) {
	store := testStore(t)
	feed := calendarFeedForEntries(t, store)
	entry, err := store.AddCalendarFeedEntry(feed.ID, CalendarFeedEntryInput{Title: "Party", AllDay: true, Start: "2030-12-12"})
	if err != nil {
		t.Fatal(err)
	}
	changed, err := store.UpdateCalendarFeedEntry(feed.ID, entry.ID, CalendarFeedEntryInput{Title: "Big party", Start: "2030-12-12T18:00", End: "2030-12-12T22:00", TimeZone: "UTC", Location: "Bo's"})
	if err != nil || changed.Title != "Big party" || changed.AllDay || changed.StartDate != "" || changed.Location != "Bo's" {
		t.Fatalf("updated = %+v, %v", changed, err)
	}
	if _, err := store.UpdateCalendarFeedEntry(feed.ID, entry.ID+50, CalendarFeedEntryInput{Title: "x", AllDay: true, Start: "2030-12-12"}); !errors.Is(err, ErrNotFound) {
		t.Errorf("update of a missing entry: %v", err)
	}
	if err := store.DeleteCalendarFeedEntry(feed.ID, entry.ID); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if err := store.DeleteCalendarFeedEntry(feed.ID, entry.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("second delete: %v, want ErrNotFound", err)
	}
	if _, err := store.AddCalendarFeedEntry(feed.ID, CalendarFeedEntryInput{Title: "Stays with the feed", AllDay: true, Start: "2030-12-12"}); err != nil {
		t.Fatal(err)
	}
	if err := store.DeleteCalendarFeed(feed.ID); err != nil {
		t.Fatal(err)
	}
	var left int
	store.db.QueryRow(`SELECT COUNT(*) FROM calendar_feed_entries`).Scan(&left)
	if left != 0 {
		t.Errorf("%d entries outlived their feed", left)
	}
}

// TestHandAddedEntriesAppearInTheFeed: a timed entry in UTC, an all-day one
// with the day after as its end, old ones left out, all through the public link.
func TestHandAddedEntriesAppearInTheFeed(t *testing.T) {
	srv, store, _, mux, _ := webTestServer(t)
	_ = srv
	feed, token, err := store.CreateCalendarFeed("Ada & Bo", []CalendarFeedMember{{DiscordUserID: "111", Label: "Ada"}})
	if err != nil {
		t.Fatal(err)
	}
	year := time.Now().Year() + 1
	date := func(month, day int) string {
		return time.Date(year, time.Month(month), day, 0, 0, 0, 0, time.UTC).Format("2006-01-02")
	}
	timed, err := store.AddCalendarFeedEntry(feed.ID, CalendarFeedEntryInput{Title: "Brigit's party, upstairs", Start: date(12, 5) + "T16:00", End: date(12, 5) + "T23:00", TimeZone: "America/Los_Angeles", Notes: "Bring a gift; no gifts over $20"})
	if err != nil {
		t.Fatal(err)
	}
	allDay, err := store.AddCalendarFeedEntry(feed.ID, CalendarFeedEntryInput{Title: "Clara's party", AllDay: true, Start: date(12, 12)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.AddCalendarFeedEntry(feed.ID, CalendarFeedEntryInput{Title: "Long ago", AllDay: true, Start: time.Now().AddDate(0, -6, 0).Format("2006-01-02")}); err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodGet, "/calendars/"+token+".ics", nil)
	recorder := httptest.NewRecorder()
	mux.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK {
		t.Fatalf("feed answered %d", recorder.Code)
	}
	body := strings.ReplaceAll(recorder.Body.String(), "\r\n ", "") // unfold
	startUTC := time.Unix(timed.StartsAt, 0).UTC().Format("20060102T150405Z")
	endUTC := time.Unix(timed.EndsAt, 0).UTC().Format("20060102T150405Z")
	for _, want := range []string{
		"UID:feed-entry-" + strconv.FormatInt(timed.ID, 10) + "@",
		"DTSTART:" + startUTC,
		"DTEND:" + endUTC,
		`SUMMARY:Brigit's party\, upstairs`,
		`DESCRIPTION:Bring a gift\; no gifts over $20`,
		"UID:feed-entry-" + strconv.FormatInt(allDay.ID, 10) + "@",
		"DTSTART;VALUE=DATE:" + strings.ReplaceAll(date(12, 12), "-", ""),
		"DTEND;VALUE=DATE:" + strings.ReplaceAll(date(12, 13), "-", ""),
		"SUMMARY:Clara's party",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("feed lacks %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, "Long ago") {
		t.Error("an entry older than the feed's window is listed")
	}
	if strings.Count(body, "BEGIN:VEVENT") != strings.Count(body, "END:VEVENT") {
		t.Error("unbalanced VEVENTs")
	}
	// Times in Pacific winter: 16:00 is 00:00Z the next day.
	if !strings.HasSuffix(startUTC, "T000000Z") {
		t.Errorf("16:00 Pacific in December became %s, want midnight UTC", startUTC)
	}
}

// TestCalendarFeedEntryRoutes: create, list, update and delete over /api.
func TestCalendarFeedEntryRoutes(t *testing.T) {
	_, store, _, mux, _ := webTestServer(t)
	feed := calendarFeedForEntries(t, store)
	base := "/api/calendar-feeds/" + strconv.FormatInt(feed.ID, 10) + "/entries"
	call := func(method, path, body string) *httptest.ResponseRecorder {
		recorder := httptest.NewRecorder()
		mux.ServeHTTP(recorder, httptest.NewRequest(method, path, strings.NewReader(body)))
		return recorder
	}
	if got := call(http.MethodPost, base, `{"title":"Party","all_day":true,"start":"2030-12-12"}`); got.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", got.Code, got.Body)
	}
	if got := call(http.MethodPost, base, `{"title":"Party","start":"2030-12-12T10:00","end":"2030-12-12T09:00","time_zone":"UTC"}`); got.Code != http.StatusBadRequest {
		t.Errorf("end before start answered %d", got.Code)
	}
	if got := call(http.MethodPost, base, `{"title":"Party","colour":"red"}`); got.Code != http.StatusBadRequest {
		t.Errorf("an unknown field answered %d", got.Code)
	}
	if got := call(http.MethodPost, "/api/calendar-feeds/9999/entries", `{"title":"x","all_day":true,"start":"2030-12-12"}`); got.Code != http.StatusNotFound {
		t.Errorf("a missing feed answered %d", got.Code)
	}
	list := call(http.MethodGet, base, "")
	if list.Code != http.StatusOK || !strings.Contains(list.Body.String(), `"title":"Party"`) {
		t.Fatalf("list: %d %s", list.Code, list.Body)
	}
	entries, _ := store.CalendarFeedEntries(feed.ID, 0)
	path := base + "/" + strconv.FormatInt(entries[0].ID, 10)
	if got := call(http.MethodPut, path, `{"title":"Bigger party","all_day":true,"start":"2030-12-12","end":"2030-12-13"}`); got.Code != http.StatusOK || !strings.Contains(got.Body.String(), "Bigger party") {
		t.Errorf("update: %d %s", got.Code, got.Body)
	}
	if got := call(http.MethodDelete, path, ""); got.Code != http.StatusNoContent {
		t.Errorf("delete: %d", got.Code)
	}
	if got := call(http.MethodDelete, path, ""); got.Code != http.StatusNotFound {
		t.Errorf("second delete: %d", got.Code)
	}
}
