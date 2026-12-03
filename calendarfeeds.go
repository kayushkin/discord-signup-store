package discordsignup

import (
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// Calendar feeds. A feed is a private link — https://<site>/calendars/<token>.ics
// — that a phone or desktop calendar subscribes to and polls. It lists every
// event any of the feed's members is signed up for (attending, waitlisted or
// maybe), so two people can share one calendar of the events either of them
// joined. The token is the only key: whoever has the link reads the feed, so it
// is long, random, shown once, and only its SHA-256 is stored.

// CalendarFeed is one feed. The token never appears here; it is answered once
// in CalendarFeedWithLink when the feed is made or its token rotated.
type CalendarFeed struct {
	ID             int64                `json:"id"`
	Name           string               `json:"name"`
	Members        []CalendarFeedMember `json:"members"`
	CreatedAt      int64                `json:"created_at"`
	TokenRotatedAt int64                `json:"token_rotated_at"`
}

// CalendarFeedMember is someone whose signups a feed follows.
type CalendarFeedMember struct {
	DiscordUserID string `json:"discord_user_id"`
	Label         string `json:"label"`
}

// CalendarFeedWithLink is a feed with its secret link, answered only on
// creation and on token rotation.
type CalendarFeedWithLink struct {
	CalendarFeed
	Token string `json:"token"`
	// Path is always set; URL only when the service knows its public origin.
	Path string `json:"path"`
	URL  string `json:"url,omitempty"`
}

// ErrInvalidCalendarFeed: a feed missing what it needs.
var ErrInvalidCalendarFeed = errors.New("invalid calendar feed")

// calendarFeedTokenBytes is the token's randomness: 32 bytes, 43 URL-safe characters.
const calendarFeedTokenBytes = 32

// calendarFeedPastWindow is how far back a feed still lists finished events.
const calendarFeedPastWindow = 60 * 24 * time.Hour

// calendarFeedDefaultLength is the length given to an event whose end the
// store does not know (ends_at 0): calendars need an end, and two hours is a
// typical meetup.
const calendarFeedDefaultLength = 2 * time.Hour

func newCalendarFeedToken() (token, digest string, err error) {
	buf := make([]byte, calendarFeedTokenBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", "", fmt.Errorf("make calendar feed token: %w", err)
	}
	token = base64.RawURLEncoding.EncodeToString(buf)
	return token, calendarFeedTokenDigest(token), nil
}

func calendarFeedTokenDigest(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

func cleanCalendarFeedInput(name string, members []CalendarFeedMember) (string, []CalendarFeedMember, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return "", nil, fmt.Errorf("%w: a feed needs a name", ErrInvalidCalendarFeed)
	}
	if len(members) == 0 {
		return "", nil, fmt.Errorf("%w: a feed needs at least one member", ErrInvalidCalendarFeed)
	}
	seen := map[string]bool{}
	cleaned := make([]CalendarFeedMember, 0, len(members))
	for _, member := range members {
		id := strings.TrimSpace(member.DiscordUserID)
		label := strings.TrimSpace(member.Label)
		if id == "" || strings.Trim(id, "0123456789") != "" {
			return "", nil, fmt.Errorf("%w: %q is not a Discord user id", ErrInvalidCalendarFeed, member.DiscordUserID)
		}
		if label == "" {
			return "", nil, fmt.Errorf("%w: member %s needs a label", ErrInvalidCalendarFeed, id)
		}
		if seen[id] {
			return "", nil, fmt.Errorf("%w: member %s is listed twice", ErrInvalidCalendarFeed, id)
		}
		seen[id] = true
		cleaned = append(cleaned, CalendarFeedMember{DiscordUserID: id, Label: label})
	}
	return name, cleaned, nil
}

// CreateCalendarFeed makes a feed and answers it with its token.
func (s *Store) CreateCalendarFeed(name string, members []CalendarFeedMember) (CalendarFeed, string, error) {
	name, members, err := cleanCalendarFeedInput(name, members)
	if err != nil {
		return CalendarFeed{}, "", err
	}
	token, digest, err := newCalendarFeedToken()
	if err != nil {
		return CalendarFeed{}, "", err
	}
	at := now()
	transaction, err := s.db.Begin()
	if err != nil {
		return CalendarFeed{}, "", err
	}
	defer transaction.Rollback()
	result, err := transaction.Exec(`INSERT INTO calendar_feeds (name, token_sha256, created_at, token_rotated_at) VALUES (?,?,?,?)`, name, digest, at, at)
	if err != nil {
		return CalendarFeed{}, "", fmt.Errorf("create calendar feed: %w", err)
	}
	id, err := result.LastInsertId()
	if err != nil {
		return CalendarFeed{}, "", err
	}
	for position, member := range members {
		if _, err := transaction.Exec(`INSERT INTO calendar_feed_members (feed_id, discord_user_id, label, position) VALUES (?,?,?,?)`,
			id, member.DiscordUserID, member.Label, position); err != nil {
			return CalendarFeed{}, "", fmt.Errorf("add calendar feed member: %w", err)
		}
	}
	if err := transaction.Commit(); err != nil {
		return CalendarFeed{}, "", err
	}
	return CalendarFeed{ID: id, Name: name, Members: members, CreatedAt: at, TokenRotatedAt: at}, token, nil
}

func (s *Store) calendarFeedMembers(feedID int64) ([]CalendarFeedMember, error) {
	rows, err := s.db.Query(`SELECT discord_user_id, label FROM calendar_feed_members WHERE feed_id = ? ORDER BY position`, feedID)
	if err != nil {
		return nil, fmt.Errorf("read calendar feed members: %w", err)
	}
	defer rows.Close()
	members := []CalendarFeedMember{}
	for rows.Next() {
		var member CalendarFeedMember
		if err := rows.Scan(&member.DiscordUserID, &member.Label); err != nil {
			return nil, err
		}
		members = append(members, member)
	}
	return members, rows.Err()
}

func (s *Store) calendarFeedFromRow(row interface{ Scan(...any) error }) (CalendarFeed, error) {
	var feed CalendarFeed
	if err := row.Scan(&feed.ID, &feed.Name, &feed.CreatedAt, &feed.TokenRotatedAt); err != nil {
		return CalendarFeed{}, err
	}
	members, err := s.calendarFeedMembers(feed.ID)
	if err != nil {
		return CalendarFeed{}, err
	}
	feed.Members = members
	return feed, nil
}

// CalendarFeeds lists every feed, oldest first, without tokens.
func (s *Store) CalendarFeeds() ([]CalendarFeed, error) {
	rows, err := s.db.Query(`SELECT id, name, created_at, token_rotated_at FROM calendar_feeds ORDER BY id`)
	if err != nil {
		return nil, fmt.Errorf("list calendar feeds: %w", err)
	}
	var ids []int64
	byID := map[int64]CalendarFeed{}
	for rows.Next() {
		var feed CalendarFeed
		if err := rows.Scan(&feed.ID, &feed.Name, &feed.CreatedAt, &feed.TokenRotatedAt); err != nil {
			rows.Close()
			return nil, err
		}
		ids = append(ids, feed.ID)
		byID[feed.ID] = feed
	}
	rows.Close()
	feeds := []CalendarFeed{}
	for _, id := range ids {
		feed := byID[id]
		members, err := s.calendarFeedMembers(id)
		if err != nil {
			return nil, err
		}
		feed.Members = members
		feeds = append(feeds, feed)
	}
	return feeds, nil
}

// CalendarFeedByToken finds the feed a link's token opens.
func (s *Store) CalendarFeedByToken(token string) (CalendarFeed, error) {
	feed, err := s.calendarFeedFromRow(s.db.QueryRow(`SELECT id, name, created_at, token_rotated_at FROM calendar_feeds WHERE token_sha256 = ?`, calendarFeedTokenDigest(token)))
	if errors.Is(err, sql.ErrNoRows) {
		return CalendarFeed{}, ErrNotFound
	}
	return feed, err
}

// DeleteCalendarFeed removes a feed; its link stops working.
func (s *Store) DeleteCalendarFeed(id int64) error {
	result, err := s.db.Exec(`DELETE FROM calendar_feeds WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("delete calendar feed: %w", err)
	}
	if n, _ := result.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// RotateCalendarFeedToken gives a feed a new token; the old link stops working.
func (s *Store) RotateCalendarFeedToken(id int64) (CalendarFeed, string, error) {
	token, digest, err := newCalendarFeedToken()
	if err != nil {
		return CalendarFeed{}, "", err
	}
	result, err := s.db.Exec(`UPDATE calendar_feeds SET token_sha256 = ?, token_rotated_at = ? WHERE id = ?`, digest, now(), id)
	if err != nil {
		return CalendarFeed{}, "", fmt.Errorf("rotate calendar feed token: %w", err)
	}
	if n, _ := result.RowsAffected(); n == 0 {
		return CalendarFeed{}, "", ErrNotFound
	}
	feed, err := s.calendarFeedFromRow(s.db.QueryRow(`SELECT id, name, created_at, token_rotated_at FROM calendar_feeds WHERE id = ?`, id))
	return feed, token, err
}

// calendarFeedSignedUpEvent is one Discord event in a feed, with the feed members signed up for it.
type calendarFeedSignedUpEvent struct {
	Event   Event
	Members []calendarFeedSignedUpMember
}

type calendarFeedSignedUpMember struct {
	Label string
	State string
}

// CalendarFeedSignedUpEvents lists the Discord events a feed shows: not deleted, not
// cancelled, with a known start no earlier than since, and with at least one
// member attending, waitlisted or maybe. Ordered by start.
func (s *Store) CalendarFeedSignedUpEvents(feed CalendarFeed, since int64) ([]calendarFeedSignedUpEvent, error) {
	if len(feed.Members) == 0 {
		return []calendarFeedSignedUpEvent{}, nil
	}
	labels := map[string]string{}
	order := map[string]int{}
	placeholders := make([]string, 0, len(feed.Members))
	args := []any{}
	for index, member := range feed.Members {
		labels[member.DiscordUserID] = member.Label
		order[member.DiscordUserID] = index
		placeholders = append(placeholders, "?")
		args = append(args, member.DiscordUserID)
	}
	args = append(args, StateAttending, StateWaitlisted, StateMaybe, StatusCancelled, since)
	rows, err := s.db.Query(`SELECT s.event_id, s.discord_user_id, s.state FROM signups s JOIN events e ON e.id = s.event_id
		WHERE s.discord_user_id IN (`+strings.Join(placeholders, ",")+`) AND s.state IN (?,?,?)
		  AND e.deleted_at = 0 AND e.status != ? AND e.starts_at > 0 AND e.starts_at >= ?
		ORDER BY e.starts_at, e.id`, args...)
	if err != nil {
		return nil, fmt.Errorf("read calendar feed signups: %w", err)
	}
	var eventIDs []int64
	membersByEvent := map[int64][]struct {
		order int
		calendarFeedSignedUpMember
	}{}
	for rows.Next() {
		var eventID int64
		var userID, state string
		if err := rows.Scan(&eventID, &userID, &state); err != nil {
			rows.Close()
			return nil, err
		}
		if _, seen := membersByEvent[eventID]; !seen {
			eventIDs = append(eventIDs, eventID)
		}
		membersByEvent[eventID] = append(membersByEvent[eventID], struct {
			order int
			calendarFeedSignedUpMember
		}{order[userID], calendarFeedSignedUpMember{Label: labels[userID], State: state}})
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	entries := make([]calendarFeedSignedUpEvent, 0, len(eventIDs))
	for _, eventID := range eventIDs {
		event, err := s.GetEvent(eventID)
		if err != nil {
			return nil, fmt.Errorf("read event %d for calendar feed: %w", eventID, err)
		}
		found := membersByEvent[eventID]
		members := make([]calendarFeedSignedUpMember, len(feed.Members))
		present := make([]bool, len(feed.Members))
		for _, member := range found {
			members[member.order] = member.calendarFeedSignedUpMember
			present[member.order] = true
		}
		inOrder := []calendarFeedSignedUpMember{}
		for index, member := range members {
			if present[index] {
				inOrder = append(inOrder, member)
			}
		}
		entries = append(entries, calendarFeedSignedUpEvent{Event: *event, Members: inOrder})
	}
	return entries, nil
}

// calendarFeedWho says who from the feed is on an event, for the title:
// "Kat & Slava", "Kat, Slava waitlisted", "Slava maybe".
func calendarFeedWho(members []calendarFeedSignedUpMember) string {
	var attending, others []string
	for _, member := range members {
		switch member.State {
		case StateAttending:
			attending = append(attending, member.Label)
		case StateWaitlisted:
			others = append(others, member.Label+" waitlisted")
		case StateMaybe:
			others = append(others, member.Label+" maybe")
		}
	}
	parts := []string{}
	if len(attending) > 0 {
		parts = append(parts, strings.Join(attending, " & "))
	}
	return strings.Join(append(parts, others...), ", ")
}

// renderCalendarFeed writes a feed as RFC 5545 iCalendar: CRLF line endings,
// lines folded at 75 octets, text values escaped, times in UTC.
func renderCalendarFeed(feed CalendarFeed, entries []calendarFeedSignedUpEvent, handEntries []CalendarFeedEntry, uidDomain, webOrigin string, stamp time.Time) string {
	var b strings.Builder
	line := func(content string) { writeFoldedLine(&b, content) }
	line("BEGIN:VCALENDAR")
	line("VERSION:2.0")
	line("PRODID:-//discord-signup-store//calendar feed//EN")
	line("CALSCALE:GREGORIAN")
	line("METHOD:PUBLISH")
	line("X-WR-CALNAME:" + escapeCalendarText(feed.Name))
	line("REFRESH-INTERVAL;VALUE=DURATION:PT1H")
	line("X-PUBLISHED-TTL:PT1H")
	for _, entry := range entries {
		event := entry.Event
		start := time.Unix(event.StartsAt, 0).UTC()
		end := start.Add(calendarFeedDefaultLength)
		if event.EndsAt > event.StartsAt {
			end = time.Unix(event.EndsAt, 0).UTC()
		}
		who := calendarFeedWho(entry.Members)
		summary := event.Name
		if who != "" {
			summary += " (" + who + ")"
		}
		page := ""
		if webOrigin != "" {
			page = fmt.Sprintf("%s/events/%d", webOrigin, event.ID)
		}
		description := "From " + feed.Name + ": " + who
		if page != "" {
			description += "\nEvent page: " + page
		}
		line("BEGIN:VEVENT")
		line(fmt.Sprintf("UID:discord-event-%d@%s", event.ID, uidDomain))
		line("DTSTAMP:" + calendarTime(stamp))
		line("DTSTART:" + calendarTime(start))
		line("DTEND:" + calendarTime(end))
		if event.UpdatedAt > 0 {
			line("LAST-MODIFIED:" + calendarTime(time.Unix(event.UpdatedAt, 0)))
			// SEQUENCE must rise with each change; the update time in seconds does.
			line("SEQUENCE:" + strconv.FormatInt(event.UpdatedAt, 10))
		}
		line("SUMMARY:" + escapeCalendarText(summary))
		if strings.TrimSpace(event.Location) != "" {
			line("LOCATION:" + escapeCalendarText(event.Location))
		}
		line("DESCRIPTION:" + escapeCalendarText(description))
		if page != "" {
			line("URL:" + page)
		}
		if event.Status == StatusCompleted {
			line("STATUS:CONFIRMED")
		}
		line("END:VEVENT")
	}
	for _, entry := range handEntries {
		renderCalendarFeedEntry(line, entry, uidDomain, stamp)
	}
	line("END:VCALENDAR")
	return b.String()
}

func calendarTime(t time.Time) string { return t.UTC().Format("20060102T150405Z") }

// escapeCalendarText escapes a TEXT value (RFC 5545 3.3.11).
func escapeCalendarText(text string) string {
	return strings.NewReplacer(`\`, `\\`, ";", `\;`, ",", `\,`, "\r\n", `\n`, "\n", `\n`, "\r", `\n`).Replace(text)
}

// writeFoldedLine writes one content line, folded so no physical line passes
// 75 octets, never splitting a UTF-8 character, each line ended with CRLF.
func writeFoldedLine(b *strings.Builder, content string) {
	limit := 75
	for len(content) > limit {
		cut := limit
		for cut > 0 && !utf8.RuneStart(content[cut]) {
			cut--
		}
		b.WriteString(content[:cut])
		b.WriteString("\r\n ")
		content = content[cut:]
		limit = 74 // a continuation line starts with the folding space
	}
	b.WriteString(content)
	b.WriteString("\r\n")
}

// calendarFeedLimiter allows each address a few feed reads a minute;
// calendar apps poll at most hourly, so this only stops guessing and floods.
type calendarFeedLimiter struct {
	mutex  sync.Mutex
	window time.Duration
	limit  int
	seen   map[string][]time.Time
}

func newCalendarFeedLimiter(limit int, window time.Duration) *calendarFeedLimiter {
	return &calendarFeedLimiter{window: window, limit: limit, seen: map[string][]time.Time{}}
}

func (l *calendarFeedLimiter) allow(key string, at time.Time) bool {
	l.mutex.Lock()
	defer l.mutex.Unlock()
	kept := l.seen[key][:0]
	for _, t := range l.seen[key] {
		if at.Sub(t) < l.window {
			kept = append(kept, t)
		}
	}
	if len(kept) >= l.limit {
		l.seen[key] = kept
		return false
	}
	l.seen[key] = append(kept, at)
	if len(l.seen) > 10000 { // forget idle addresses rather than grow forever
		for address, times := range l.seen {
			if len(times) == 0 || at.Sub(times[len(times)-1]) >= l.window {
				delete(l.seen, address)
			}
		}
	}
	return true
}

// calendarFeedClientAddress is the reader's address: nginx's X-Real-IP when
// the request came through it on loopback, else the connection's own.
func calendarFeedClientAddress(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() {
		if real := strings.TrimSpace(r.Header.Get("X-Real-IP")); real != "" {
			return real
		}
	}
	return host
}

func (s *Server) calendarFeedLink(token string) (path, url string) {
	path = "/calendars/" + token + ".ics"
	if origin := s.webOrigin(); origin != "" {
		url = origin + path
	}
	return path, url
}

// handleCalendarFeed: GET /calendars/{file}, file "<token>.ics". Public: the
// token is the key. Unknown tokens are a plain 404.
func (s *Server) handleCalendarFeed(w http.ResponseWriter, r *http.Request) {
	if !s.calendarFeedReads.allow(calendarFeedClientAddress(r), time.Now()) {
		http.Error(w, "too many requests", http.StatusTooManyRequests)
		return
	}
	token, isCalendar := strings.CutSuffix(r.PathValue("file"), ".ics")
	if !isCalendar || token == "" {
		http.NotFound(w, r)
		return
	}
	feed, err := s.store.CalendarFeedByToken(token)
	if errors.Is(err, ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		log.Printf("[discord-signup] calendar feed: %v", err)
		http.Error(w, "could not read the calendar", http.StatusInternalServerError)
		return
	}
	since := time.Now().Add(-calendarFeedPastWindow).Unix()
	entries, err := s.store.CalendarFeedSignedUpEvents(feed, since)
	if err != nil {
		log.Printf("[discord-signup] calendar feed %d: %v", feed.ID, err)
		http.Error(w, "could not read the calendar", http.StatusInternalServerError)
		return
	}
	handEntries, err := s.store.CalendarFeedEntries(feed.ID, since)
	if err != nil {
		log.Printf("[discord-signup] calendar feed %d entries: %v", feed.ID, err)
		http.Error(w, "could not read the calendar", http.StatusInternalServerError)
		return
	}
	// UIDs name the host the feed is read from, so they stay the same for
	// every reader of the same link.
	uidDomain := r.Host
	if origin := s.webOrigin(); origin != "" {
		uidDomain = strings.TrimPrefix(strings.TrimPrefix(origin, "https://"), "http://")
	}
	w.Header().Set("Content-Type", "text/calendar; charset=utf-8")
	w.Header().Set("Cache-Control", "private, max-age=300")
	w.Header().Set("X-Robots-Tag", "noindex")
	_, _ = w.Write([]byte(renderCalendarFeed(feed, entries, handEntries, uidDomain, s.webOrigin(), time.Now())))
}

func (s *Server) handleListCalendarFeeds(w http.ResponseWriter, r *http.Request) {
	feeds, err := s.store.CalendarFeeds()
	if err != nil {
		writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"calendar_feeds": feeds})
}

func (s *Server) handleCreateCalendarFeed(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Name    string               `json:"name"`
		Members []CalendarFeedMember `json:"members"`
	}
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad body: " + err.Error()})
		return
	}
	feed, token, err := s.store.CreateCalendarFeed(body.Name, body.Members)
	if errors.Is(err, ErrInvalidCalendarFeed) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	if err != nil {
		writeStoreError(w, err)
		return
	}
	path, url := s.calendarFeedLink(token)
	writeJSON(w, http.StatusCreated, CalendarFeedWithLink{CalendarFeed: feed, Token: token, Path: path, URL: url})
}

func calendarFeedIDFromPath(w http.ResponseWriter, r *http.Request) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad id"})
		return 0, false
	}
	return id, true
}

func (s *Server) handleDeleteCalendarFeed(w http.ResponseWriter, r *http.Request) {
	id, ok := calendarFeedIDFromPath(w, r)
	if !ok {
		return
	}
	if err := s.store.DeleteCalendarFeed(id); err != nil {
		writeStoreError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleRotateCalendarFeedToken(w http.ResponseWriter, r *http.Request) {
	id, ok := calendarFeedIDFromPath(w, r)
	if !ok {
		return
	}
	feed, token, err := s.store.RotateCalendarFeedToken(id)
	if err != nil {
		writeStoreError(w, err)
		return
	}
	path, url := s.calendarFeedLink(token)
	writeJSON(w, http.StatusOK, CalendarFeedWithLink{CalendarFeed: feed, Token: token, Path: path, URL: url})
}
