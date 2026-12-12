package discordsignup

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"
)

// testCalendarPictures has a picture for event 32 only.
var testCalendarPictures = calendarPictures{
	Signatures: map[int64]string{32: "sig"},
	Address:    webPictureAddress,
}

// paintTestPicture gives an event a picture of who is going, the way the
// painter does: an avatar for someone going, a scene, then the print.
func paintTestPicture(t *testing.T, mux http.Handler, store *Store, ev *Event, personGoing string) {
	t.Helper()
	if _, err := store.SetAvatarByOperator(personGoing, newAvatarDrawing{Format: AvatarFormatPortrait, Code: "const DRAWING = {}", ImageWebP: testWebP}, "test"); err != nil {
		t.Fatal(err)
	}
	var due struct {
		Pictures []eventPictureDue `json:"pictures"`
	}
	json.Unmarshal(callAPI(mux, http.MethodGet, "/api/event-pictures/due", "").Body.Bytes(), &due)
	if len(due.Pictures) != 1 {
		t.Fatalf("pictures due = %+v", due.Pictures)
	}
	scene, _ := json.Marshal(map[string]string{"details_signature": due.Pictures[0].DetailsSignature, "scene_code": "const SCENE = {}"})
	rec := callAPI(mux, http.MethodPut, fmt.Sprintf("/api/events/%d/scene", ev.ID), string(scene))
	var saved struct {
		Signature string `json:"signature"`
	}
	json.Unmarshal(rec.Body.Bytes(), &saved)
	print, _ := json.Marshal(map[string]any{"signature": saved.Signature, "image_webp": testWebP})
	if rec := callAPI(mux, http.MethodPut, fmt.Sprintf("/api/events/%d/picture", ev.ID), string(print)); rec.Code != http.StatusNoContent {
		t.Fatalf("save picture = %d %s", rec.Code, rec.Body.String())
	}
}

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
	view := buildCalendarView([]Event{newYears}, map[int64]string{7: StateAttending}, calendarPictures{}, first, 1, pacific,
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
	view := buildCalendarView([]Event{games, called}, map[int64]string{32: StateWaitlisted}, testCalendarPictures, first, 1, pacific,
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
	if on := entriesOn(view, "2027-01-05"); on[0].MyState != StateWaitlisted || on[0].Going != 4 ||
		on[0].PictureAddress != "/events/32/picture.webp?v=sig" {
		t.Errorf("the current date = %+v, want the viewer waiting, 4 going and the picture", on[0])
	}
	if on := entriesOn(view, "2027-01-12"); on[0].PictureAddress != "" {
		t.Errorf("a later date shows the current date's picture of who is going: %+v", on[0])
	}
	if on := entriesOn(view, "2027-01-09"); len(on) != 1 || on[0].Status != StatusCancelled {
		t.Errorf("the page leaves out the canceled event: %+v", on)
	}
	if !view.Months[0].Weeks[0][0].Past || view.Months[0].Weeks[1][0].Today != true {
		t.Errorf("3 January is not marked as today")
	}

	poster := buildCalendarView([]Event{games, called}, nil, testCalendarPictures, first, 1, pacific, "America/Los_Angeles", today, true)
	if len(poster.Repeating) != 1 || poster.Repeating[0].When != "Tuesdays, 5:00 PM" || poster.Repeating[0].PictureAddress == "" {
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

// TestABusyDayLeavesItsPicturesOut: up to two events a day show their
// pictures in the grid, and a busier day shows its chips alone.
func TestABusyDayLeavesItsPicturesOut(t *testing.T) {
	pacific := mustZone(t, "America/Los_Angeles")
	at := func(day, hour int) int64 { return time.Date(2027, 2, day, hour, 0, 0, 0, pacific).Unix() }
	events := []Event{
		{ID: 1, Name: "a", Status: StatusOpen, StartsAt: at(3, 10)},
		{ID: 2, Name: "b", Status: StatusOpen, StartsAt: at(3, 12)},
		{ID: 3, Name: "c", Status: StatusOpen, StartsAt: at(4, 10)},
		{ID: 4, Name: "d", Status: StatusOpen, StartsAt: at(4, 12)},
		{ID: 5, Name: "e", Status: StatusOpen, StartsAt: at(4, 14)},
	}
	view := buildCalendarView(events, nil, calendarPictures{}, time.Date(2027, 2, 1, 0, 0, 0, 0, pacific), 1, pacific,
		"America/Los_Angeles", time.Date(2027, 2, 1, 9, 0, 0, 0, pacific), false)
	for _, week := range view.Months[0].Weeks {
		for _, day := range week {
			want := day.Date != "2027-02-04"
			if day.InMonth && day.Roomy != want {
				t.Errorf("%s with %d entries roomy = %v, want %v", day.Date, len(day.Entries), day.Roomy, want)
			}
		}
	}
}

// TestTheCalendarShowsEventPictures on the page and the poster, and not for
// an event whose pictures are switched off.
func TestTheCalendarShowsEventPictures(t *testing.T) {
	_, store, _, mux, _ := webTestServer(t)
	recordBotGuild(t, store, "g1", "One", "")
	ev := publishedEvent(t, store, 5, "ann")
	paintTestPicture(t, mux, store, ev, "ann")
	member, _ := store.CreateWebSession("ann", "Ann", "", map[string]uint64{"g1": 0})
	month := time.Unix(ev.StartsAt, 0).UTC().Format("2006-01")

	page := getPage(t, mux, member.Token, "/calendar?month="+month).Body.String()
	if !strings.Contains(page, fmt.Sprintf("/events/%d/picture.webp?v=", ev.ID)) {
		t.Error("the calendar page does not show the event's picture")
	}
	poster := getPage(t, mux, "", "/api/guilds/g1/calendar-poster?from="+month).Body.String()
	machinePath := fmt.Sprintf("/api/events/%d/picture.webp", ev.ID)
	if !strings.Contains(poster, machinePath+"?v=") {
		t.Error("the poster does not load the event's picture from the loopback route")
	}
	rec := getPage(t, mux, "", machinePath)
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "image/webp" {
		t.Errorf("the loopback picture = %d %s", rec.Code, rec.Header().Get("Content-Type"))
	}

	store.db.Exec(`UPDATE events SET pictures_disabled = 1 WHERE id = ?`, ev.ID)
	if rec := getPage(t, mux, "", machinePath); rec.Code != http.StatusNotFound {
		t.Errorf("the loopback picture of an event with pictures off = %d, want 404", rec.Code)
	}
	if page := getPage(t, mux, member.Token, "/calendar?month="+month).Body.String(); strings.Contains(page, "picture.webp") {
		t.Error("the calendar shows a picture the organizer switched off")
	}
}
