package discordsignup

import (
	"errors"
	"fmt"
	"html/template"
	"log"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
)

// The calendar is the events as month grids: the page at /calendar, for the
// servers a viewer sees, and the poster at /api/guilds/{guildID}/calendar-poster,
// one server's months as a picture to post in Discord.
//
// Both lay the grid out in the service's default timezone and print every time
// in it, saying which zone that is. A grid has to be in one zone — which day an
// evening event falls on depends on it — and the poster is a picture, which no
// script can rewrite into the reader's zone the way the other pages do. The
// default timezone is the community's own, the one an imported event gets.
//
// An event sits on the day it starts. Its end is not drawn across the days
// after: ends are often typed loosely, and one weekly night stored with an end
// a week later would cover the whole week.
//
// A repeating event is one row whose start moves on when a date ends, so only
// its current date has a roster. The calendar lists the dates after it from
// the rule, the same arithmetic the rollover does, marked as later dates with
// no roster yet; they open the event, which takes signups for the current
// date. Dates before the current one are not kept anywhere and are not shown.

// calendarMaximumMonths is the most months one page or poster shows.
const calendarMaximumMonths = 3

// calendarMaximumDatesPerRepeatingEvent bounds how many dates one repeating
// event can put on a calendar: a daily one over the most months shown.
const calendarMaximumDatesPerRepeatingEvent = 31 * calendarMaximumMonths

// calendarEntry is one date of one event on the calendar.
type calendarEntry struct {
	EventID  int64
	Name     string
	StartsAt int64
	// Clock is the start's time of day in the calendar's zone.
	Clock    string
	Location string
	Status   string
	// Ink is the spot ink of the event's chip, the same one its home page
	// card is printed in.
	Ink int64
	// Repeats is how a repeating event repeats, in words, and "" for one that
	// does not.
	Repeats string
	// LaterDate is a date of a repeating event after its current one: it has
	// no roster yet, so it carries no counts and no place of the viewer's.
	LaterDate bool
	// MyState is the viewer's place on the current date, "" when not on it.
	MyState                  string
	Going, Capacity, Waiting int
	// PictureAddress is the event's picture of who is going, the one its home
	// page card shows, or "" when it has none. Only the current date has one:
	// the picture is of that date's roster.
	PictureAddress string
}

// calendarDay is one square of a month grid.
type calendarDay struct {
	// Date is the day as 2006-01-02.
	Date    string
	Day     int
	Weekday string
	// MonthShort is the day's month as "Dec", for the narrow list's stamp.
	MonthShort string
	// InMonth is false for the days of the months either side that fill the
	// grid's first and last weeks.
	InMonth bool
	Today   bool
	Past    bool
	Entries []calendarEntry
	// Roomy is whether the day's square has room to show its events'
	// pictures: two entries or fewer.
	Roomy bool
}

// calendarRoomyDayMaximumEntries is the most entries a day's square shows
// pictures with; a busier day shows its chips alone.
const calendarRoomyDayMaximumEntries = 2

// calendarMonth is one month as weeks of seven days, Sunday first.
type calendarMonth struct {
	// Title is "December 2026"; Key is "2026-12".
	Title, Key string
	Weeks      [][]calendarDay
	// DaysWithEvents are the month's own days that have an entry, in order,
	// for the list a narrow screen shows instead of the grid.
	DaysWithEvents []calendarDay
}

// calendarRepeatingEvent is a repeating event as the poster lists it once,
// rather than on every date.
type calendarRepeatingEvent struct {
	EventID int64
	Name    string
	// When is "Tuesdays, 5:00 PM".
	When string
	Ink  int64
	// PictureAddress is its picture of who is going on its current date, or "".
	PictureAddress string
	// order sorts the list by weekday and then time of day.
	order int
}

// calendarView is what the calendar page and the poster draw.
type calendarView struct {
	Months   []calendarMonth
	Weekdays []string
	// Zone is the IANA zone the grid is laid out in and ZoneLabel what the
	// page calls it.
	Zone, ZoneLabel string
	// PreviousKey, NextKey and ThisMonthKey are the months the page's arrows
	// and Today button open; PreviousTitle and NextTitle name the first two.
	PreviousKey, NextKey, ThisMonthKey string
	PreviousTitle, NextTitle           string
	ShowingThisMonth                   bool
	// MonthCount is how many months the page shows, kept on its links.
	MonthCount int
	// Repeating are the repeating events listed apart from the grid, which
	// the poster does so that one-off events are not lost among them. Empty
	// on the page, which draws every date in the grid.
	Repeating []calendarRepeatingEvent
	// GuildName is the poster's server, and SiteHost where its web pages
	// are, "" when they are off.
	GuildName, SiteHost string
}

// calendarPictures is where the calendar finds each event's picture of who
// is going: the signature of the print to show, by event, and the address
// that serves it.
type calendarPictures struct {
	Signatures map[int64]string
	Address    func(eventID int64, signature string) string
}

func (p calendarPictures) addressOf(eventID int64) string {
	signature, ok := p.Signatures[eventID]
	if !ok {
		return ""
	}
	return p.Address(eventID, signature)
}

// webPictureAddress is the address the web pages load an event's picture
// from, behind the viewer's login.
func webPictureAddress(eventID int64, signature string) string {
	return fmt.Sprintf("/events/%d/picture.webp?v=%s", eventID, url.QueryEscape(signature))
}

// machinePictureAddress is the address on this host's loopback the poster's
// renderer loads an event's picture from.
func machinePictureAddress(eventID int64, signature string) string {
	return fmt.Sprintf("/api/events/%d/picture.webp?v=%s", eventID, url.QueryEscape(signature))
}

// EventsForCalendar is every event of the given servers that starts in
// [from, to), and every repeating event still taking signups whose current
// date is before `to`, since its later dates may fall inside. Deleted events
// are left out; canceled and finished ones stay, so a past month shows what
// happened.
func (s *Store) EventsForCalendar(guildIDs []string, from, to int64) ([]Event, error) {
	if len(guildIDs) == 0 {
		return nil, nil
	}
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(guildIDs)), ",")
	args := make([]any, 0, len(guildIDs)+5)
	for _, id := range guildIDs {
		args = append(args, id)
	}
	args = append(args, from, to, StatusOpen, StatusClosed, to)
	rows, err := s.db.Query(`SELECT `+eventColumns+` FROM events
		WHERE deleted_at = 0 AND guild_id IN (`+placeholders+`)
		  AND ((starts_at >= ? AND starts_at < ?)
		    OR (recurrence_rule != '' AND status IN (?, ?) AND starts_at > 0 AND starts_at < ?))
		ORDER BY starts_at, id`, args...)
	if err != nil {
		return nil, fmt.Errorf("list events for the calendar: %w", err)
	}
	defer rows.Close()
	var out []Event
	for rows.Next() {
		ev, err := scanEvent(rows)
		if err != nil {
			return nil, fmt.Errorf("scan event: %w", err)
		}
		out = append(out, *ev)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate events for the calendar: %w", err)
	}
	for i := range out {
		if err := s.fillCounts(&out[i]); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// parseCalendarMonth reads a month as 2006-01, the first of it at midnight
// in loc.
func parseCalendarMonth(value string, loc *time.Location) (time.Time, error) {
	t, err := time.ParseInLocation("2006-01", value, loc)
	if err != nil {
		return time.Time{}, fmt.Errorf("month %q is not a year and month like 2026-12", value)
	}
	return t, nil
}

// parseCalendarMonthCount reads how many months to show: "" is one.
func parseCalendarMonthCount(value string) (int, error) {
	if value == "" {
		return 1, nil
	}
	n, err := strconv.Atoi(value)
	if err != nil || n < 1 || n > calendarMaximumMonths {
		return 0, fmt.Errorf("months %q is not a number from 1 to %d", value, calendarMaximumMonths)
	}
	return n, nil
}

// calendarDates is every date an event has from `from` up to `to`: its start,
// and for a repeating event still taking signups the dates its rule gives
// after that. Each date is a unix start; the first is the event's own.
func calendarDates(ev Event, defaultZone string, to int64) []int64 {
	dates := []int64{ev.StartsAt}
	if ev.RecurrenceRule == "" || (ev.Status != StatusOpen && ev.Status != StatusClosed) {
		return dates
	}
	start := startInZone(&ev, defaultZone)
	previous := start
	for len(dates) < calendarMaximumDatesPerRepeatingEvent {
		next, ok := nextOccurrence(ev.RecurrenceRule, start, previous)
		if !ok || next.Unix() >= to {
			break
		}
		dates = append(dates, next.Unix())
		previous = next
	}
	return dates
}

// buildCalendarView lays events out as `count` months from `first`, in loc.
// myStates is the viewer's place on each event, nil for the poster. For the
// poster, which is posted and then read for weeks, repeating events are listed
// once instead of on every date, canceled events are left out, and no day is
// marked as today, since that would be wrong by the next morning.
func buildCalendarView(events []Event, myStates map[int64]string, pictures calendarPictures, first time.Time, count int,
	loc *time.Location, defaultZone string, today time.Time, poster bool) calendarView {
	end := first.AddDate(0, count, 0)
	view := calendarView{
		Weekdays:   []string{"Sun", "Mon", "Tue", "Wed", "Thu", "Fri", "Sat"},
		Zone:       loc.String(),
		ZoneLabel:  calendarZoneLabel(loc, first),
		MonthCount: count,
	}
	byDate := map[string][]calendarEntry{}
	for _, ev := range events {
		if ev.StartsAt == 0 {
			continue
		}
		// The poster says what is on; a canceled event is not.
		if poster && ev.Status == StatusCancelled {
			continue
		}
		if poster && ev.RecurrenceRule != "" && (ev.Status == StatusOpen || ev.Status == StatusClosed) {
			start := time.Unix(ev.StartsAt, 0).In(loc)
			hour, minute, _ := start.Clock()
			view.Repeating = append(view.Repeating, calendarRepeatingEvent{
				EventID: ev.ID, Name: ev.Name, Ink: ev.ID % 4,
				When:           repeatingWhen(ev.RecurrenceRule, start),
				PictureAddress: pictures.addressOf(ev.ID),
				order:          int(start.Weekday())*24*60 + hour*60 + minute,
			})
			continue
		}
		repeats := ""
		if ev.RecurrenceRule != "" {
			repeats = describeRepeat(ev.RecurrenceRule)
		}
		for i, startsAt := range calendarDates(ev, defaultZone, end.Unix()) {
			at := time.Unix(startsAt, 0).In(loc)
			if at.Before(first) || !at.Before(end) {
				continue
			}
			entry := calendarEntry{
				EventID: ev.ID, Name: ev.Name, StartsAt: startsAt, Clock: calendarClock(at),
				Location: ev.Location, Status: ev.Status, Ink: ev.ID % 4, Repeats: repeats,
				LaterDate: i > 0,
			}
			if !entry.LaterDate {
				entry.MyState = myStates[ev.ID]
				entry.Going, entry.Capacity, entry.Waiting = ev.AttendingCount, ev.Capacity, ev.WaitlistCount
				entry.PictureAddress = pictures.addressOf(ev.ID)
			} else {
				// A later date takes signups only once the one before it ends.
				entry.Status = StatusOpen
			}
			key := at.Format("2006-01-02")
			byDate[key] = append(byDate[key], entry)
		}
	}
	for key := range byDate {
		sort.SliceStable(byDate[key], func(i, j int) bool { return byDate[key][i].StartsAt < byDate[key][j].StartsAt })
	}
	sort.SliceStable(view.Repeating, func(i, j int) bool { return view.Repeating[i].order < view.Repeating[j].order })

	todayKey := today.In(loc).Format("2006-01-02")
	for m := 0; m < count; m++ {
		monthStart := first.AddDate(0, m, 0)
		month := calendarMonth{Title: monthStart.Format("January 2006"), Key: monthStart.Format("2006-01")}
		day := monthStart.AddDate(0, 0, -int(monthStart.Weekday()))
		for {
			week := make([]calendarDay, 7)
			for i := range week {
				key := day.Format("2006-01-02")
				week[i] = calendarDay{
					Date: key, Day: day.Day(), Weekday: day.Format("Mon"), MonthShort: day.Format("Jan"),
					InMonth: day.Month() == monthStart.Month(),
					Today:   key == todayKey && !poster, Past: key < todayKey,
				}
				if week[i].InMonth {
					week[i].Entries = byDate[key]
					week[i].Roomy = len(week[i].Entries) <= calendarRoomyDayMaximumEntries
					if len(week[i].Entries) > 0 {
						month.DaysWithEvents = append(month.DaysWithEvents, week[i])
					}
				}
				day = day.AddDate(0, 0, 1)
			}
			month.Weeks = append(month.Weeks, week)
			if day.Month() != monthStart.Month() {
				break
			}
		}
		view.Months = append(view.Months, month)
	}
	return view
}

// calendarClock is a time of day as the pages say it: "7:30 PM".
func calendarClock(at time.Time) string { return at.Format("3:04 PM") }

// calendarZoneLabel names the zone for the people reading: its abbreviation
// in the month shown and the zone itself, "PST, America/Los_Angeles".
func calendarZoneLabel(loc *time.Location, inMonth time.Time) string {
	abbreviation := inMonth.AddDate(0, 0, 14).In(loc).Format("MST")
	if abbreviation == loc.String() {
		return abbreviation
	}
	return abbreviation + ", " + loc.String()
}

// repeatingWhen says when a repeating event comes round, from its current
// date: "Tuesdays, 5:00 PM" for a weekly one, the rule's words otherwise.
func repeatingWhen(rule string, start time.Time) string {
	clock := calendarClock(start)
	parsed, ok := parseRRule(rule)
	if ok && parsed.freq == "WEEKLY" {
		day := start.Weekday().String() + "s"
		if parsed.interval == 2 {
			day = "Every other " + start.Weekday().String()
		}
		return day + ", " + clock
	}
	words := describeRepeat(rule)
	return strings.ToUpper(words[:1]) + words[1:] + ", " + clock
}

// viewerGuildScope is the servers whose events the home page and the calendar
// show a viewer: every server they are in — every server the bot is in, for a
// site admin — narrowed to the home server they chose while they may still see
// it. On an error it returns what it could read with the error beside it, so
// the page can say what is missing and show the rest.
func (s *Server) viewerGuildScope(session *WebSession) (guildIDs map[string]bool, homeGuildID string, err error) {
	guildIDs = map[string]bool{}
	for guildID := range session.GuildPermissions {
		guildIDs[guildID] = true
	}
	var problems []error
	if admin, adminErr := s.store.IsSiteAdmin(session.DiscordUserID); adminErr != nil {
		problems = append(problems, adminErr)
	} else if admin {
		botGuilds, botErr := s.store.BotGuilds()
		if botErr != nil {
			problems = append(problems, botErr)
		}
		for _, g := range botGuilds {
			guildIDs[g.ID] = true
		}
	}
	home, homeErr := s.store.HomeGuildOf(session.DiscordUserID)
	if homeErr != nil {
		problems = append(problems, homeErr)
	}
	if home != "" && guildIDs[home] {
		guildIDs = map[string]bool{home: true}
		homeGuildID = home
	}
	return guildIDs, homeGuildID, errors.Join(problems...)
}

// handleWebCalendar shows the viewer's events as month grids:
// ?month=2026-12 picks the first month, and ?months= how many (default one).
func (s *Server) handleWebCalendar(w http.ResponseWriter, r *http.Request) {
	session := s.requireSession(w, r)
	if session == nil {
		return
	}
	loc, err := time.LoadLocation(s.DefaultTimezone())
	if err != nil {
		http.Error(w, "the service's default timezone does not load: "+err.Error(), http.StatusInternalServerError)
		return
	}
	today := time.Unix(now(), 0).In(loc)
	thisMonth := time.Date(today.Year(), today.Month(), 1, 0, 0, 0, 0, loc)
	first := thisMonth
	if value := r.URL.Query().Get("month"); value != "" {
		if first, err = parseCalendarMonth(value, loc); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
	}
	count, err := parseCalendarMonthCount(r.URL.Query().Get("months"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	data := pageData{Title: "Calendar", Session: session}
	guildIDs, homeGuildID, err := s.viewerGuildScope(session)
	if err != nil {
		data.Error = err.Error()
	}
	data.HomeGuildID = homeGuildID
	if choices, err := s.viewableGuilds(session); err != nil {
		log.Printf("[discord-signup] calendar server choices for %s: %v", session.DiscordUserID, err)
	} else {
		data.HomeGuildChoices = choices
	}
	ids := make([]string, 0, len(guildIDs))
	for id := range guildIDs {
		ids = append(ids, id)
	}
	events, err := s.store.EventsForCalendar(ids, first.Unix(), first.AddDate(0, count, 0).Unix())
	if err != nil {
		data.Error = strings.TrimSpace(data.Error + " " + err.Error())
	}
	myStates, err := s.store.SignupStatesOf(session.DiscordUserID)
	if err != nil {
		data.Error = strings.TrimSpace(data.Error + " Could not read which events you are on: " + err.Error())
	}
	signatures, err := s.store.currentEventPictures(events)
	if err != nil {
		data.Error = strings.TrimSpace(data.Error + " Could not read the pictures of who is going: " + err.Error())
	}
	view := buildCalendarView(events, myStates, calendarPictures{Signatures: signatures, Address: webPictureAddress},
		first, count, loc, s.DefaultTimezone(), today, false)
	previous, next := first.AddDate(0, -1, 0), first.AddDate(0, 1, 0)
	view.PreviousKey, view.PreviousTitle = previous.Format("2006-01"), previous.Format("January")
	view.NextKey, view.NextTitle = next.Format("2006-01"), next.Format("January")
	view.ThisMonthKey = thisMonth.Format("2006-01")
	view.ShowingThisMonth = first.Equal(thisMonth)
	data.Calendar = &view
	s.render(w, "calendar.html", data)
}

// handleCalendarPoster is one server's months as a page made to be printed to
// a picture and posted in Discord: ?from=2026-12 is the first month (the
// current one by default) and ?months= how many (default two). It names
// nobody and shows no counts, only what is on and when. Under /api/ like the
// other machine routes, so the public site never serves it; the renderer
// reads it on this host.
func (s *Server) handleCalendarPoster(w http.ResponseWriter, r *http.Request) {
	guildID := r.PathValue("guildID")
	guilds, err := s.store.BotGuilds()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	var guild *Guild
	for i := range guilds {
		if guilds[i].ID == guildID {
			guild = &guilds[i]
		}
	}
	if guild == nil {
		http.Error(w, "the bot is in no server "+guildID, http.StatusNotFound)
		return
	}
	loc, err := time.LoadLocation(s.DefaultTimezone())
	if err != nil {
		http.Error(w, "the service's default timezone does not load: "+err.Error(), http.StatusInternalServerError)
		return
	}
	today := time.Unix(now(), 0).In(loc)
	first := time.Date(today.Year(), today.Month(), 1, 0, 0, 0, 0, loc)
	if value := r.URL.Query().Get("from"); value != "" {
		if first, err = parseCalendarMonth(value, loc); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
	}
	count := 2
	if value := r.URL.Query().Get("months"); value != "" {
		if count, err = parseCalendarMonthCount(value); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
	}
	events, err := s.store.EventsForCalendar([]string{guildID}, first.Unix(), first.AddDate(0, count, 0).Unix())
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	signatures, err := s.store.currentEventPictures(events)
	if err != nil {
		http.Error(w, "could not read the pictures of who is going: "+err.Error(), http.StatusInternalServerError)
		return
	}
	view := buildCalendarView(events, nil, calendarPictures{Signatures: signatures, Address: machinePictureAddress},
		first, count, loc, s.DefaultTimezone(), today, true)
	view.GuildName = guild.Name
	view.SiteHost = strings.TrimPrefix(strings.TrimPrefix(s.webOrigin(), "https://"), "http://")
	data := pageData{Title: "Calendar", Calendar: &view, MascotGuildID: guildID}
	mascot, err := s.pageMascot(data)
	if err != nil {
		log.Printf("[discord-signup] the calendar poster's mascot for %s: %v", guildID, err)
	}
	data.Mascot = mascot
	// A clone, as render does: a template set that has executed can no
	// longer be cloned, and every page render clones the shared one.
	tmpl, err := templates.Clone()
	if err != nil {
		http.Error(w, "template error: "+err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := tmpl.ExecuteTemplate(w, "calendar-poster", data); err != nil {
		log.Printf("[discord-signup] render the calendar poster: %v", err)
	}
}

// calendarQuery is the calendar page's address for a month, keeping how many
// months it shows.
func calendarQuery(month string, count int) template.URL {
	query := url.Values{"month": {month}}
	if count > 1 {
		query.Set("months", strconv.Itoa(count))
	}
	return template.URL("/calendar?" + query.Encode())
}

// handleEventPictureForMachines serves an event's picture of who is going on
// this host's loopback, for the poster's renderer, which has no login: the
// print ?v= names, or the one printed last. A 404 for an event with pictures
// switched off. Under /api/, so the public site never serves it.
func (s *Server) handleEventPictureForMachines(w http.ResponseWriter, r *http.Request) {
	eventID, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	ev, err := s.store.GetEvent(eventID)
	if errors.Is(err, ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if ev.PicturesDisabled {
		http.NotFound(w, r)
		return
	}
	image, err := s.store.EventPicture(eventID, r.URL.Query().Get("v"))
	if errors.Is(err, ErrNotFound) {
		image, err = s.store.EventPicture(eventID, "")
	}
	if errors.Is(err, ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeWebPImage(w, image, "no-store")
}
