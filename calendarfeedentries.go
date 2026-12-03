package discordsignup

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// Hand-added calendar feed entries: events typed into a feed that are not
// Discord events (a friend's party), listed in the feed's .ics beside the
// members' Discord signups. An entry is either timed — a start and end given
// as wall-clock times in an IANA zone, kept as UTC instants plus the zone — or
// all-day — a first and last date, the last one included.

// CalendarFeedEntry is one hand-added event on a feed.
type CalendarFeedEntry struct {
	ID     int64  `json:"id"`
	FeedID int64  `json:"feed_id"`
	Title  string `json:"title"`
	AllDay bool   `json:"all_day"`
	// StartsAt and EndsAt are unix seconds, set for a timed entry only.
	StartsAt int64  `json:"starts_at,omitempty"`
	EndsAt   int64  `json:"ends_at,omitempty"`
	TimeZone string `json:"time_zone,omitempty"`
	// StartDate and EndDate (YYYY-MM-DD, EndDate included) are set for an
	// all-day entry only.
	StartDate   string `json:"start_date,omitempty"`
	EndDate     string `json:"end_date,omitempty"`
	Location    string `json:"location"`
	Notes       string `json:"notes"`
	RequestedBy string `json:"requested_by"`
	CreatedAt   int64  `json:"created_at"`
	UpdatedAt   int64  `json:"updated_at"`
}

// CalendarFeedEntryInput is what a caller sends to add or change an entry.
// A timed entry gives Start and End as local wall-clock times
// ("2026-12-05T16:00") and TimeZone; an all-day one sets AllDay and gives
// Start and End as dates ("2026-12-12"), End optional and included.
type CalendarFeedEntryInput struct {
	Title       string `json:"title"`
	AllDay      bool   `json:"all_day"`
	Start       string `json:"start"`
	End         string `json:"end"`
	TimeZone    string `json:"time_zone"`
	Location    string `json:"location"`
	Notes       string `json:"notes"`
	RequestedBy string `json:"requested_by"`
}

// ErrInvalidCalendarFeedEntry: an entry missing or contradicting what it needs.
var ErrInvalidCalendarFeedEntry = errors.New("invalid calendar feed entry")

const (
	calendarFeedEntryDateLayout      = "2006-01-02"
	calendarFeedEntryLocalTimeLayout = "2006-01-02T15:04"
)

// cleanCalendarFeedEntryInput checks an input and turns it into the stored
// fields of an entry (everything but ids and times of writing).
func cleanCalendarFeedEntryInput(input CalendarFeedEntryInput) (CalendarFeedEntry, error) {
	entry := CalendarFeedEntry{
		Title:       strings.TrimSpace(input.Title),
		AllDay:      input.AllDay,
		Location:    strings.TrimSpace(input.Location),
		Notes:       strings.TrimSpace(input.Notes),
		RequestedBy: strings.TrimSpace(input.RequestedBy),
	}
	invalid := func(format string, args ...any) (CalendarFeedEntry, error) {
		return CalendarFeedEntry{}, fmt.Errorf("%w: "+format, append([]any{ErrInvalidCalendarFeedEntry}, args...)...)
	}
	if entry.Title == "" {
		return invalid("an entry needs a title")
	}
	start, end := strings.TrimSpace(input.Start), strings.TrimSpace(input.End)
	if input.AllDay {
		if strings.TrimSpace(input.TimeZone) != "" {
			return invalid("an all-day entry takes no time zone")
		}
		first, err := time.Parse(calendarFeedEntryDateLayout, start)
		if err != nil {
			return invalid("start %q is not a date like 2026-12-12", input.Start)
		}
		last := first
		if end != "" {
			if last, err = time.Parse(calendarFeedEntryDateLayout, end); err != nil {
				return invalid("end %q is not a date like 2026-12-12", input.End)
			}
		}
		if last.Before(first) {
			return invalid("the last day %s is before the first day %s", end, start)
		}
		entry.StartDate = first.Format(calendarFeedEntryDateLayout)
		entry.EndDate = last.Format(calendarFeedEntryDateLayout)
		return entry, nil
	}
	zoneName := strings.TrimSpace(input.TimeZone)
	if zoneName == "" {
		return invalid("a timed entry needs a time zone, like America/Los_Angeles")
	}
	zone, err := time.LoadLocation(zoneName)
	if err != nil {
		return invalid("%q is not a time zone", zoneName)
	}
	startsAt, err := time.ParseInLocation(calendarFeedEntryLocalTimeLayout, start, zone)
	if err != nil {
		return invalid("start %q is not a time like 2026-12-05T16:00", input.Start)
	}
	endsAt, err := time.ParseInLocation(calendarFeedEntryLocalTimeLayout, end, zone)
	if err != nil {
		return invalid("end %q is not a time like 2026-12-05T23:00", input.End)
	}
	if !endsAt.After(startsAt) {
		return invalid("the end %s is not after the start %s", end, start)
	}
	entry.StartsAt, entry.EndsAt, entry.TimeZone = startsAt.Unix(), endsAt.Unix(), zone.String()
	return entry, nil
}

const calendarFeedEntryColumns = `id, feed_id, title, all_day, starts_at, ends_at, time_zone, start_date, end_date, location, notes, requested_by, created_at, updated_at`

func scanCalendarFeedEntry(row interface{ Scan(...any) error }) (CalendarFeedEntry, error) {
	var entry CalendarFeedEntry
	var allDay int
	err := row.Scan(&entry.ID, &entry.FeedID, &entry.Title, &allDay, &entry.StartsAt, &entry.EndsAt, &entry.TimeZone,
		&entry.StartDate, &entry.EndDate, &entry.Location, &entry.Notes, &entry.RequestedBy, &entry.CreatedAt, &entry.UpdatedAt)
	entry.AllDay = allDay == 1
	return entry, err
}

func boolInt(value bool) int {
	if value {
		return 1
	}
	return 0
}

func (s *Store) calendarFeedExists(feedID int64) error {
	var id int64
	err := s.db.QueryRow(`SELECT id FROM calendar_feeds WHERE id = ?`, feedID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	return err
}

// AddCalendarFeedEntry adds a hand-written entry to a feed.
func (s *Store) AddCalendarFeedEntry(feedID int64, input CalendarFeedEntryInput) (CalendarFeedEntry, error) {
	entry, err := cleanCalendarFeedEntryInput(input)
	if err != nil {
		return CalendarFeedEntry{}, err
	}
	if err := s.calendarFeedExists(feedID); err != nil {
		return CalendarFeedEntry{}, err
	}
	at := now()
	result, err := s.db.Exec(`INSERT INTO calendar_feed_entries (feed_id, title, all_day, starts_at, ends_at, time_zone, start_date, end_date, location, notes, requested_by, created_at, updated_at)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		feedID, entry.Title, boolInt(entry.AllDay), entry.StartsAt, entry.EndsAt, entry.TimeZone, entry.StartDate, entry.EndDate,
		entry.Location, entry.Notes, entry.RequestedBy, at, at)
	if err != nil {
		return CalendarFeedEntry{}, fmt.Errorf("add calendar feed entry: %w", err)
	}
	id, err := result.LastInsertId()
	if err != nil {
		return CalendarFeedEntry{}, err
	}
	return s.CalendarFeedEntry(feedID, id)
}

// CalendarFeedEntry reads one entry of a feed.
func (s *Store) CalendarFeedEntry(feedID, id int64) (CalendarFeedEntry, error) {
	entry, err := scanCalendarFeedEntry(s.db.QueryRow(`SELECT `+calendarFeedEntryColumns+` FROM calendar_feed_entries WHERE feed_id = ? AND id = ?`, feedID, id))
	if errors.Is(err, sql.ErrNoRows) {
		return CalendarFeedEntry{}, ErrNotFound
	}
	if err != nil {
		return CalendarFeedEntry{}, fmt.Errorf("read calendar feed entry: %w", err)
	}
	return entry, nil
}

// UpdateCalendarFeedEntry replaces an entry's fields with the input's.
func (s *Store) UpdateCalendarFeedEntry(feedID, id int64, input CalendarFeedEntryInput) (CalendarFeedEntry, error) {
	entry, err := cleanCalendarFeedEntryInput(input)
	if err != nil {
		return CalendarFeedEntry{}, err
	}
	result, err := s.db.Exec(`UPDATE calendar_feed_entries SET title = ?, all_day = ?, starts_at = ?, ends_at = ?, time_zone = ?, start_date = ?, end_date = ?,
		location = ?, notes = ?, requested_by = ?, updated_at = ? WHERE feed_id = ? AND id = ?`,
		entry.Title, boolInt(entry.AllDay), entry.StartsAt, entry.EndsAt, entry.TimeZone, entry.StartDate, entry.EndDate,
		entry.Location, entry.Notes, entry.RequestedBy, now(), feedID, id)
	if err != nil {
		return CalendarFeedEntry{}, fmt.Errorf("update calendar feed entry: %w", err)
	}
	if n, _ := result.RowsAffected(); n == 0 {
		return CalendarFeedEntry{}, ErrNotFound
	}
	return s.CalendarFeedEntry(feedID, id)
}

// DeleteCalendarFeedEntry removes an entry from a feed.
func (s *Store) DeleteCalendarFeedEntry(feedID, id int64) error {
	result, err := s.db.Exec(`DELETE FROM calendar_feed_entries WHERE feed_id = ? AND id = ?`, feedID, id)
	if err != nil {
		return fmt.Errorf("delete calendar feed entry: %w", err)
	}
	if n, _ := result.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// CalendarFeedEntries lists a feed's hand-added entries that start no earlier
// than since (an all-day entry by its first day, in UTC), soonest first.
func (s *Store) CalendarFeedEntries(feedID int64, since int64) ([]CalendarFeedEntry, error) {
	sinceDate := time.Unix(since, 0).UTC().Format(calendarFeedEntryDateLayout)
	rows, err := s.db.Query(`SELECT `+calendarFeedEntryColumns+` FROM calendar_feed_entries
		WHERE feed_id = ? AND ((all_day = 0 AND starts_at >= ?) OR (all_day = 1 AND start_date >= ?))
		ORDER BY CASE WHEN all_day = 1 THEN start_date ELSE strftime('%Y-%m-%d', starts_at, 'unixepoch') END, starts_at, id`,
		feedID, since, sinceDate)
	if err != nil {
		return nil, fmt.Errorf("list calendar feed entries: %w", err)
	}
	defer rows.Close()
	entries := []CalendarFeedEntry{}
	for rows.Next() {
		entry, err := scanCalendarFeedEntry(rows)
		if err != nil {
			return nil, fmt.Errorf("read calendar feed entry: %w", err)
		}
		entries = append(entries, entry)
	}
	return entries, rows.Err()
}

// renderCalendarFeedEntry writes one hand-added entry as a VEVENT.
func renderCalendarFeedEntry(line func(string), entry CalendarFeedEntry, uidDomain string, stamp time.Time) {
	line("BEGIN:VEVENT")
	line(fmt.Sprintf("UID:feed-entry-%d@%s", entry.ID, uidDomain))
	line("DTSTAMP:" + calendarTime(stamp))
	if entry.AllDay {
		first, _ := time.Parse(calendarFeedEntryDateLayout, entry.StartDate)
		last, _ := time.Parse(calendarFeedEntryDateLayout, entry.EndDate)
		line("DTSTART;VALUE=DATE:" + first.Format("20060102"))
		// DTEND of an all-day event is the day after the last one (RFC 5545 3.6.1).
		line("DTEND;VALUE=DATE:" + last.AddDate(0, 0, 1).Format("20060102"))
	} else {
		line("DTSTART:" + calendarTime(time.Unix(entry.StartsAt, 0)))
		line("DTEND:" + calendarTime(time.Unix(entry.EndsAt, 0)))
	}
	line("LAST-MODIFIED:" + calendarTime(time.Unix(entry.UpdatedAt, 0)))
	// SEQUENCE must rise with each change; the update time in seconds does.
	line("SEQUENCE:" + strconv.FormatInt(entry.UpdatedAt, 10))
	line("SUMMARY:" + escapeCalendarText(entry.Title))
	if entry.Location != "" {
		line("LOCATION:" + escapeCalendarText(entry.Location))
	}
	if entry.Notes != "" {
		line("DESCRIPTION:" + escapeCalendarText(entry.Notes))
	}
	line("END:VEVENT")
}

func calendarFeedEntryIDsFromPath(w http.ResponseWriter, r *http.Request) (feedID, entryID int64, ok bool) {
	feedID, ok = calendarFeedIDFromPath(w, r)
	if !ok {
		return 0, 0, false
	}
	entryID, err := strconv.ParseInt(r.PathValue("entry_id"), 10, 64)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad entry id"})
		return 0, 0, false
	}
	return feedID, entryID, true
}

func decodeCalendarFeedEntryInput(w http.ResponseWriter, r *http.Request) (CalendarFeedEntryInput, bool) {
	var input CalendarFeedEntryInput
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&input); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad body: " + err.Error()})
		return input, false
	}
	return input, true
}

func writeCalendarFeedEntryError(w http.ResponseWriter, err error) {
	if errors.Is(err, ErrInvalidCalendarFeedEntry) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeStoreError(w, err)
}

func (s *Server) handleListCalendarFeedEntries(w http.ResponseWriter, r *http.Request) {
	feedID, ok := calendarFeedIDFromPath(w, r)
	if !ok {
		return
	}
	if err := s.store.calendarFeedExists(feedID); err != nil {
		writeStoreError(w, err)
		return
	}
	// The admin list shows every entry, however old.
	entries, err := s.store.CalendarFeedEntries(feedID, 0)
	if err != nil {
		writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"entries": entries})
}

func (s *Server) handleAddCalendarFeedEntry(w http.ResponseWriter, r *http.Request) {
	feedID, ok := calendarFeedIDFromPath(w, r)
	if !ok {
		return
	}
	input, ok := decodeCalendarFeedEntryInput(w, r)
	if !ok {
		return
	}
	entry, err := s.store.AddCalendarFeedEntry(feedID, input)
	if err != nil {
		writeCalendarFeedEntryError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, entry)
}

func (s *Server) handleUpdateCalendarFeedEntry(w http.ResponseWriter, r *http.Request) {
	feedID, entryID, ok := calendarFeedEntryIDsFromPath(w, r)
	if !ok {
		return
	}
	input, ok := decodeCalendarFeedEntryInput(w, r)
	if !ok {
		return
	}
	entry, err := s.store.UpdateCalendarFeedEntry(feedID, entryID, input)
	if err != nil {
		writeCalendarFeedEntryError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, entry)
}

func (s *Server) handleDeleteCalendarFeedEntry(w http.ResponseWriter, r *http.Request) {
	feedID, entryID, ok := calendarFeedEntryIDsFromPath(w, r)
	if !ok {
		return
	}
	if err := s.store.DeleteCalendarFeedEntry(feedID, entryID); err != nil {
		writeStoreError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
