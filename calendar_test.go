package discordsignup

import (
	"net/http"
	"strings"
	"testing"
	"time"
)

func entriesOn(view calendarView, date string) []calendarEntry {
	for _, month := range view.Months {
		for _, week := range month.Weeks {
			for _, day := range week {
				if day.Date == date && day.InMonth {
					return day.Entries
				}
			}
		}
	}
	return nil
}

// TestTheCalendarPutsAnEveningOnItsOwnDay: an evening in Reno is the next
// morning in UTC, and the grid, laid out in the default zone, keeps it on the
// evening's day with the evening's time.
func TestTheCalendarPutsAnEveningOnItsOwnDay(t *testing.T) {
	pacific := mustZone(t, "America/Los_Angeles")
	newYears := Event{ID: 7, Name: "New year party", Status: StatusOpen, Timezone: "America/Los_Angeles",
		StartsAt: time.Date(2027, 1, 2, 4, 0, 0, 0, time.UTC).Unix(), AttendingCount: 3, Capacity: 10}
	first := time.Date(2027, 1, 1, 0, 0, 0, 0, pacific)
	view := buildCalendarView([]Event{newYears}, map[int64]string{7: StateAttending}, first, 1, pacific,
		"America/Los_Angeles", time.Date(2026, 12, 11, 12, 0, 0, 0, pacific), false)

	on := entriesOn(view, "2027-01-01")
	if len(on) != 1 || on[0].Clock != "8:00 PM" || on[0].MyState != StateAttending || on[0].Going != 3 {
		t.Fatalf("1 January = %+v, want the party at 8:00 PM with the viewer going", on)
	}
	if next := entriesOn(view, "2027-01-02"); len(next) != 0 {
		t.Errorf("2 January = %+v, want nothing: the party is on the evening before", next)
	}
	month := view.Months[0]
	if len(month.Weeks) != 6 || month.Weeks[0][0].Date != "2026-12-27" || month.Weeks[0][0].InMonth {
		t.Errorf("January 2027 starts its grid on %s over %d weeks, want Sunday 27 December over 6",
			month.Weeks[0][0].Date, len(month.Weeks))
	}
	if len(month.DaysWithEvents) != 1 || month.DaysWithEvents[0].Date != "2027-01-01" {
		t.Errorf("days with events = %+v", month.DaysWithEvents)
	}
	if view.ZoneLabel != "PST, America/Los_Angeles" {
		t.Errorf("zone label = %q", view.ZoneLabel)
	}
}

// TestTheCalendarListsTheLaterDatesOfAWeeklyEvent from its rule, with the
// roster's counts and the viewer's place only on the current date, and the
// poster lists it once instead.
func TestTheCalendarListsTheLaterDatesOfAWeeklyEvent(t *testing.T) {
	pacific := mustZone(t, "America/Los_Angeles")
	games := Event{ID: 32, Name: "Board games", Status: StatusOpen, Timezone: "America/Los_Angeles",
		RecurrenceRule: "FREQ=WEEKLY;BYDAY=TU", AttendingCount: 4,
		StartsAt: time.Date(2027, 1, 5, 17, 0, 0, 0, pacific).Unix()}
	called := Event{ID: 9, Name: "Called off", Status: StatusCancelled, Timezone: "America/Los_Angeles",
		StartsAt: time.Date(2027, 1, 9, 12, 0, 0, 0, pacific).Unix()}
	first := time.Date(2027, 1, 1, 0, 0, 0, 0, pacific)
	today := time.Date(2027, 1, 3, 9, 0, 0, 0, pacific)
	view := buildCalendarView([]Event{games, called}, map[int64]string{32: StateWaitlisted}, first, 1, pacific,
		"America/Los_Angeles", today, false)

	for _, date := range []string{"2027-01-05", "2027-01-12", "2027-01-19", "2027-01-26"} {
		on := entriesOn(view, date)
		if len(on) != 1 || on[0].Name != "Board games" || on[0].Clock != "5:00 PM" || on[0].Repeats != "weekly" {
			t.Fatalf("%s = %+v, want board games at 5:00 PM", date, on)
		}
		current := date == "2027-01-05"
		if on[0].LaterDate == current {
			t.Errorf("%s later date = %v", date, on[0].LaterDate)
		}
		if !current && (on[0].Going != 0 || on[0].MyState != "") {
			t.Errorf("%s carries the current date's roster: %+v", date, on[0])
		}
	}
	if on := entriesOn(view, "2027-01-05"); on[0].MyState != StateWaitlisted || on[0].Going != 4 {
		t.Errorf("the current date = %+v, want the viewer waiting and 4 going", on[0])
	}
	if on := entriesOn(view, "2027-01-09"); len(on) != 1 || on[0].Status != StatusCancelled {
		t.Errorf("the page leaves out the canceled event: %+v", on)
	}
	if !view.Months[0].Weeks[0][0].Past || view.Months[0].Weeks[1][0].Today != true {
		t.Errorf("3 January is not marked as today")
	}

	poster := buildCalendarView([]Event{games, called}, nil, first, 1, pacific, "America/Los_Angeles", today, true)
	if len(poster.Repeating) != 1 || poster.Repeating[0].When != "Tuesdays, 5:00 PM" {
		t.Fatalf("poster's weekly events = %+v, want board games on Tuesdays at 5:00 PM", poster.Repeating)
	}
	if on := entriesOn(poster, "2027-01-12"); len(on) != 0 {
		t.Errorf("the poster repeats the weekly event in the grid: %+v", on)
	}
	if on := entriesOn(poster, "2027-01-09"); len(on) != 0 {
		t.Errorf("the poster shows a canceled event: %+v", on)
	}
	if poster.Months[0].Weeks[1][0].Today {
		t.Error("the poster marks today, which is wrong by the next morning")
	}
}

// TestTheCalendarPageShowsTheViewersServersOnly, needs a login, and refuses a
// month it cannot read.
func TestTheCalendarPageShowsTheViewersServersOnly(t *testing.T) {
	srv, store, _, mux, _ := webTestServer(t)
	srv.SetDefaultTimezone("America/Los_Angeles")
	recordBotGuild(t, store, "g1", "One", "")
	recordBotGuild(t, store, "g2", "Two", "")
	starts := time.Date(2030, 3, 14, 19, 0, 0, 0, mustZone(t, "America/Los_Angeles")).Unix()
	if _, err := store.CreateEvent(Event{GuildID: "g1", ChannelID: "c", Name: "Pie night", Status: StatusOpen, StartsAt: starts}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateEvent(Event{GuildID: "g2", ChannelID: "c", Name: "Somebody else's night", Status: StatusOpen, StartsAt: starts}); err != nil {
		t.Fatal(err)
	}
	member, _ := store.CreateWebSession("ann", "Ann", "", map[string]uint64{"g1": 0})

	page := getPage(t, mux, member.Token, "/calendar?month=2030-03")
	if page.Code != http.StatusOK {
		t.Fatalf("calendar = %d: %s", page.Code, page.Body.String())
	}
	body := page.Body.String()
	if !strings.Contains(body, "Pie night") || !strings.Contains(body, "7:00 PM") || !strings.Contains(body, "March 2030") {
		t.Error("the calendar does not show pie night at 7:00 PM in March 2030")
	}
	if strings.Contains(body, "Somebody else") {
		t.Error("the calendar shows an event of a server the viewer is not in")
	}
	if !strings.Contains(body, `href="/calendar?month=2030-04"`) || !strings.Contains(body, `href="/calendar?month=2030-02"`) {
		t.Error("the calendar does not link the months either side")
	}
	if rec := getPage(t, mux, member.Token, "/calendar?month=March"); rec.Code != http.StatusBadRequest {
		t.Errorf("a month that is not 2006-01 = %d, want 400", rec.Code)
	}
	if rec := getPage(t, mux, "", "/calendar"); rec.Code != http.StatusFound {
		t.Errorf("the calendar without a login = %d, want a redirect to log in", rec.Code)
	}
}

// TestTheCalendarPosterIsOneServersMonths, and printing it leaves the pages
// working: a template set that has executed can no longer be cloned, which
// every page render does.
func TestTheCalendarPosterIsOneServersMonths(t *testing.T) {
	srv, store, _, mux, token := webTestServer(t)
	srv.SetDefaultTimezone("America/Los_Angeles")
	recordBotGuild(t, store, "g1", "Reno night owls", "")
	starts := time.Date(2030, 3, 14, 19, 0, 0, 0, mustZone(t, "America/Los_Angeles")).Unix()
	if _, err := store.CreateEvent(Event{GuildID: "g1", ChannelID: "c", Name: "Pie night", Status: StatusOpen, StartsAt: starts}); err != nil {
		t.Fatal(err)
	}

	poster := getPage(t, mux, "", "/api/guilds/g1/calendar-poster?from=2030-03&months=2")
	if poster.Code != http.StatusOK {
		t.Fatalf("poster = %d: %s", poster.Code, poster.Body.String())
	}
	body := poster.Body.String()
	for _, want := range []string{"Reno night owls", "Pie night", "March 2030", "April 2030"} {
		if !strings.Contains(body, want) {
			t.Errorf("the poster does not say %q", want)
		}
	}
	if rec := getPage(t, mux, "", "/api/guilds/nowhere/calendar-poster"); rec.Code != http.StatusNotFound {
		t.Errorf("a poster of a server the bot is not in = %d, want 404", rec.Code)
	}
	if rec := getPage(t, mux, "", "/api/guilds/g1/calendar-poster?months=9"); rec.Code != http.StatusBadRequest {
		t.Errorf("nine months = %d, want 400", rec.Code)
	}
	if rec := getPage(t, mux, token, "/"); rec.Code != http.StatusOK {
		t.Errorf("the home page after a poster = %d: %s", rec.Code, rec.Body.String())
	}
}

// TestTheServerFilterGoesBackOnlyToThisSite.
func TestTheServerFilterGoesBackOnlyToThisSite(t *testing.T) {
	for next, want := range map[string]string{
		"":                        "/",
		"/calendar?month=2027-01": "/calendar?month=2027-01",
		"//elsewhere.example":     "/",
		"/\\elsewhere.example":    "/",
		"https://elsewhere":       "/",
	} {
		if got := homeFilterReturnPath(next); got != want {
			t.Errorf("next %q goes to %q, want %q", next, got, want)
		}
	}
}
