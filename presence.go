package discordsignup

import (
	"database/sql"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"strings"
)

// Presence recording: who was online, idle, on do-not-disturb or offline in a
// server, and when it changed. Off unless the operator switches it on
// (SettingPresenceRecordingEnabled), because it needs the privileged
// GUILD_PRESENCES intent and keeps a history of when each member was online.
// The gateway feeds it (onPresenceUpdate and onGuildCreate in gateway.go); the
// two routes at the end read it. Only the status is kept. What someone is
// playing or listening to, and their custom status text, arrive in the same
// event and are never read.

// How the service learned a status.
const (
	// PresenceSourceUpdate is a PRESENCE_UPDATE: Discord sent the change as it
	// happened, so observed_at is when the status changed.
	PresenceSourceUpdate = "presence_update"
	// PresenceSourceGuildSnapshot is the list of members who are not offline
	// that comes with GUILD_CREATE when the socket is opened fresh. The status
	// changed some time before observed_at, while nothing was listening.
	PresenceSourceGuildSnapshot = "guild_snapshot"
)

var presenceSources = map[string]bool{
	PresenceSourceUpdate:        true,
	PresenceSourceGuildSnapshot: true,
}

// PresenceStatusOffline is Discord's word for a member with no client
// connected, or one who chose to appear so. The other statuses are stored as
// Discord sends them and never compared against a list here.
const PresenceStatusOffline = "offline"

// PresenceObservation is one member's status in one server as the gateway
// reported it. The three client fields are "" for a client that is not
// connected.
type PresenceObservation struct {
	GuildID       string
	DiscordUserID string
	Status        string
	DesktopStatus string
	MobileStatus  string
	WebStatus     string
}

// sameStatusAs reports whether two observations of one member say the same
// thing, which is what makes the second one not worth a row.
func (p PresenceObservation) sameStatusAs(other PresenceObservation) bool {
	return p.Status == other.Status && p.DesktopStatus == other.DesktopStatus &&
		p.MobileStatus == other.MobileStatus && p.WebStatus == other.WebStatus
}

func (p PresenceObservation) check() error {
	if p.GuildID == "" || p.DiscordUserID == "" {
		return fmt.Errorf("%w: a presence needs a guild id and a user id", ErrInvalidEvent)
	}
	if p.Status == "" {
		return fmt.Errorf("%w: presence of %s in %s has no status", ErrInvalidEvent, p.DiscordUserID, p.GuildID)
	}
	return nil
}

// PresenceChange is one presence_changes row. MemberDisplayName is for
// display only, read from member_names by id; "" when this service has not
// seen the member's name.
type PresenceChange struct {
	ID                int64  `json:"id"`
	GuildID           string `json:"guild_id"`
	DiscordUserID     string `json:"discord_user_id"`
	MemberDisplayName string `json:"member_display_name"`
	Status            string `json:"status"`
	DesktopStatus     string `json:"desktop_status"`
	MobileStatus      string `json:"mobile_status"`
	WebStatus         string `json:"web_status"`
	Source            string `json:"source"`
	ObservedAt        int64  `json:"observed_at"`
}

const presenceChangeColumns = `p.id, p.guild_id, p.discord_user_id, COALESCE(m.display_name, ''),
	p.status, p.desktop_status, p.mobile_status, p.web_status, p.source, p.observed_at`

const presenceChangeFrom = `presence_changes p
	LEFT JOIN member_names m ON m.guild_id = p.guild_id AND m.discord_user_id = p.discord_user_id`

func scanPresenceChanges(rows *sql.Rows) ([]PresenceChange, error) {
	defer rows.Close()
	out := []PresenceChange{}
	for rows.Next() {
		var c PresenceChange
		if err := rows.Scan(&c.ID, &c.GuildID, &c.DiscordUserID, &c.MemberDisplayName,
			&c.Status, &c.DesktopStatus, &c.MobileStatus, &c.WebStatus, &c.Source, &c.ObservedAt); err != nil {
			return nil, fmt.Errorf("scan presence change: %w", err)
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

type presenceRowWriter interface {
	Exec(query string, args ...any) (sql.Result, error)
}

func insertPresenceChange(writer presenceRowWriter, p PresenceObservation, source string, observedAt int64) error {
	if !presenceSources[source] {
		return fmt.Errorf("record presence of %s in %s: %q is not a presence source", p.DiscordUserID, p.GuildID, source)
	}
	_, err := writer.Exec(`INSERT INTO presence_changes
		(guild_id, discord_user_id, status, desktop_status, mobile_status, web_status, source, observed_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		p.GuildID, p.DiscordUserID, p.Status, p.DesktopStatus, p.MobileStatus, p.WebStatus, source, observedAt)
	if err != nil {
		return fmt.Errorf("record presence of %s in %s: %w", p.DiscordUserID, p.GuildID, err)
	}
	return nil
}

// RecordPresenceUpdate writes a row for a status Discord just reported, unless
// it says what the member's last row in that server already says. It reports
// whether a row was written.
func (s *Store) RecordPresenceUpdate(p PresenceObservation, observedAt int64) (bool, error) {
	if err := p.check(); err != nil {
		return false, err
	}
	tx, err := s.db.Begin()
	if err != nil {
		return false, fmt.Errorf("record presence: %w", err)
	}
	defer tx.Rollback()
	last := PresenceObservation{GuildID: p.GuildID, DiscordUserID: p.DiscordUserID}
	err = tx.QueryRow(`SELECT status, desktop_status, mobile_status, web_status FROM presence_changes
		WHERE guild_id = ? AND discord_user_id = ? ORDER BY id DESC LIMIT 1`, p.GuildID, p.DiscordUserID).
		Scan(&last.Status, &last.DesktopStatus, &last.MobileStatus, &last.WebStatus)
	switch {
	case errors.Is(err, sql.ErrNoRows):
	case err != nil:
		return false, fmt.Errorf("read last presence of %s in %s: %w", p.DiscordUserID, p.GuildID, err)
	case last.sameStatusAs(p):
		return false, nil
	}
	if err := insertPresenceChange(tx, p, PresenceSourceUpdate, observedAt); err != nil {
		return false, err
	}
	return true, tx.Commit()
}

// RecordPresenceSnapshot brings a server's record in line with the list of
// members who are not offline, which Discord sends when the socket is opened
// fresh. A listed member whose last row says something else gets a row, and a
// member whose last row is not offline and who is not listed gets an offline
// row: they left while nothing was listening. It reports how many rows it
// wrote.
func (s *Store) RecordPresenceSnapshot(guildID string, notOffline []PresenceObservation, observedAt int64) (int, error) {
	if guildID == "" {
		return 0, fmt.Errorf("%w: a presence snapshot needs a guild id", ErrInvalidEvent)
	}
	listed := map[string]bool{}
	for _, p := range notOffline {
		if err := p.check(); err != nil {
			return 0, err
		}
		if p.GuildID != guildID {
			return 0, fmt.Errorf("%w: presence of %s is for %s, in a snapshot of %s", ErrInvalidEvent, p.DiscordUserID, p.GuildID, guildID)
		}
		listed[p.DiscordUserID] = true
	}
	tx, err := s.db.Begin()
	if err != nil {
		return 0, fmt.Errorf("record presence snapshot: %w", err)
	}
	defer tx.Rollback()

	rows, err := tx.Query(`SELECT discord_user_id, status, desktop_status, mobile_status, web_status
		FROM presence_changes WHERE id IN (
			SELECT MAX(id) FROM presence_changes WHERE guild_id = ? GROUP BY discord_user_id)`, guildID)
	if err != nil {
		return 0, fmt.Errorf("read last presences in %s: %w", guildID, err)
	}
	last := map[string]PresenceObservation{}
	for rows.Next() {
		p := PresenceObservation{GuildID: guildID}
		if err := rows.Scan(&p.DiscordUserID, &p.Status, &p.DesktopStatus, &p.MobileStatus, &p.WebStatus); err != nil {
			rows.Close()
			return 0, fmt.Errorf("scan last presence in %s: %w", guildID, err)
		}
		last[p.DiscordUserID] = p
	}
	if err := rows.Close(); err != nil {
		return 0, fmt.Errorf("read last presences in %s: %w", guildID, err)
	}

	written := 0
	for _, p := range notOffline {
		if known, seen := last[p.DiscordUserID]; seen && known.sameStatusAs(p) {
			continue
		}
		if err := insertPresenceChange(tx, p, PresenceSourceGuildSnapshot, observedAt); err != nil {
			return 0, err
		}
		// A member listed twice in one snapshot is written once.
		last[p.DiscordUserID] = p
		written++
	}
	for userID, known := range last {
		if listed[userID] || known.Status == PresenceStatusOffline {
			continue
		}
		gone := PresenceObservation{GuildID: guildID, DiscordUserID: userID, Status: PresenceStatusOffline}
		if err := insertPresenceChange(tx, gone, PresenceSourceGuildSnapshot, observedAt); err != nil {
			return 0, err
		}
		written++
	}
	return written, tx.Commit()
}

// Limits on one page of presence changes.
const (
	DefaultPresenceChangesLimit = 500
	MaximumPresenceChangesLimit = 5000
)

// PresenceChangeFilter narrows GET /api/presence-changes. An empty id matches
// every server or member; After and Before are unix seconds, After included
// and Before not, and 0 leaves that side open.
type PresenceChangeFilter struct {
	GuildID       string
	DiscordUserID string
	After         int64
	Before        int64
	Limit         int
}

// PresenceChanges lists recorded changes, oldest first.
func (s *Store) PresenceChanges(filter PresenceChangeFilter) ([]PresenceChange, error) {
	if filter.Limit == 0 {
		filter.Limit = DefaultPresenceChangesLimit
	}
	if filter.Limit < 1 || filter.Limit > MaximumPresenceChangesLimit {
		return nil, fmt.Errorf("%w: limit must be from 1 to %d", ErrInvalidEvent, MaximumPresenceChangesLimit)
	}
	where, args := []string{"1 = 1"}, []any{}
	if filter.GuildID != "" {
		where, args = append(where, "p.guild_id = ?"), append(args, filter.GuildID)
	}
	if filter.DiscordUserID != "" {
		where, args = append(where, "p.discord_user_id = ?"), append(args, filter.DiscordUserID)
	}
	if filter.After != 0 {
		where, args = append(where, "p.observed_at >= ?"), append(args, filter.After)
	}
	if filter.Before != 0 {
		where, args = append(where, "p.observed_at < ?"), append(args, filter.Before)
	}
	rows, err := s.db.Query(`SELECT `+presenceChangeColumns+` FROM `+presenceChangeFrom+`
		WHERE `+strings.Join(where, " AND ")+` ORDER BY p.id LIMIT ?`, append(args, filter.Limit)...)
	if err != nil {
		return nil, fmt.Errorf("list presence changes: %w", err)
	}
	return scanPresenceChanges(rows)
}

// GuildPresenceAt gives, for every member of a server with a row at or before
// a time, their last row up to then: what each was at that moment, and since
// when. Members never seen have no row and are left out.
func (s *Store) GuildPresenceAt(guildID string, at int64) ([]PresenceChange, error) {
	rows, err := s.db.Query(`SELECT `+presenceChangeColumns+` FROM `+presenceChangeFrom+`
		WHERE p.id IN (
			SELECT MAX(id) FROM presence_changes WHERE guild_id = ? AND observed_at <= ? GROUP BY discord_user_id)
		ORDER BY p.observed_at DESC, p.id DESC`, guildID, at)
	if err != nil {
		return nil, fmt.Errorf("read presence in %s: %w", guildID, err)
	}
	return scanPresenceChanges(rows)
}

// EnablePresenceRecording makes the gateway ask Discord for members' presence
// and keep each change. Call it before the gateway supervisor is built.
func (s *Server) EnablePresenceRecording() { s.presenceRecordingEnabled = true }

// recordPresenceUpdate keeps a status Discord just reported. A failure is
// logged, since a gateway event has nobody to answer.
func (s *Server) recordPresenceUpdate(p PresenceObservation) {
	if _, err := s.store.RecordPresenceUpdate(p, now()); err != nil {
		log.Printf("[discord-signup] %v", err)
	}
}

// recordPresenceSnapshot keeps the list of members who are not offline that
// came with a server when the socket was opened fresh.
func (s *Server) recordPresenceSnapshot(guildID string, notOffline []PresenceObservation) {
	written, err := s.store.RecordPresenceSnapshot(guildID, notOffline, now())
	if err != nil {
		log.Printf("[discord-signup] %v", err)
		return
	}
	log.Printf("[discord-signup] presence snapshot of %s: %d not offline, %d rows written", guildID, len(notOffline), written)
}

// queryUnixSeconds reads an optional unix-seconds query parameter; absent is 0.
func queryUnixSeconds(r *http.Request, name string) (int64, error) {
	raw := r.URL.Query().Get(name)
	if raw == "" {
		return 0, nil
	}
	value, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || value < 0 {
		return 0, fmt.Errorf("%w: %s must be unix seconds, got %q", ErrInvalidEvent, name, raw)
	}
	return value, nil
}

// handleListPresenceChanges is GET /api/presence-changes.
func (s *Server) handleListPresenceChanges(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	filter := PresenceChangeFilter{GuildID: query.Get("guild_id"), DiscordUserID: query.Get("discord_user_id")}
	var err error
	if filter.After, err = queryUnixSeconds(r, "after"); err != nil {
		writeStoreError(w, err)
		return
	}
	if filter.Before, err = queryUnixSeconds(r, "before"); err != nil {
		writeStoreError(w, err)
		return
	}
	if raw := query.Get("limit"); raw != "" {
		limit, err := strconv.Atoi(raw)
		if err != nil || limit < 1 {
			writeStoreError(w, fmt.Errorf("%w: limit must be from 1 to %d, got %q", ErrInvalidEvent, MaximumPresenceChangesLimit, raw))
			return
		}
		filter.Limit = limit
	}
	changes, err := s.store.PresenceChanges(filter)
	if err != nil {
		writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"recording_enabled": s.presenceRecordingEnabled,
		"presence_changes":  changes,
	})
}

// handleGuildPresence is GET /api/guilds/{guildID}/presence.
func (s *Server) handleGuildPresence(w http.ResponseWriter, r *http.Request) {
	at, err := queryUnixSeconds(r, "at")
	if err != nil {
		writeStoreError(w, err)
		return
	}
	if at == 0 {
		at = now()
	}
	members, err := s.store.GuildPresenceAt(r.PathValue("guildID"), at)
	if err != nil {
		writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"recording_enabled": s.presenceRecordingEnabled,
		"at":                at,
		"members":           members,
	})
}
