// Package discordsignup owns event signup rosters with a capacity and a
// waitlist — the thing Discord's own scheduled events cannot do.
//
// Discord's "Interested" button is a notification subscription, not a seat
// reservation: the scheduled event object has no capacity field, and the API
// offers no way to remove a subscriber. So a roster with a cap cannot be built
// on top of it and has to live here, with the Discord side reduced to a link.
package discordsignup

import (
	"database/sql"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "github.com/mattn/go-sqlite3"
)

// ErrNotFound is returned when a lookup finds no row.
var ErrNotFound = errors.New("not found")

// ErrInvalidEvent marks an event the caller described wrongly — no name, no
// guild, a status outside the vocabulary — so the HTTP layer answers 400
// rather than 500.
var ErrInvalidEvent = errors.New("invalid event")

// ErrEventNotOpen is returned when someone tries to join an event that is
// closed or canceled. Distinct from ErrInvalidEvent because the request was
// well formed and the answer is about timing, which is what the person on the
// other end needs to be told.
var ErrEventNotOpen = errors.New("event is not open for signups")

// ErrEventFull is returned when someone tries to join a full event whose
// organizer turned its waitlist off. Distinct from ErrEventNotOpen because
// signups are open: a place freeing up lets the next person to press Join in.
var ErrEventFull = errors.New("event is full and has no waitlist")

// Store is the roster database.
type Store struct {
	db      *sql.DB
	dataDir string
}

// Event is one signup roster.
type Event struct {
	ID int64 `json:"id"`
	// Ref is ID as other stores cite it (discord_event_000126), made on every
	// read and never stored; see eventref.go.
	Ref                     string `json:"ref"`
	GuildID                 string `json:"guild_id"`
	ChannelID               string `json:"channel_id"`
	MessageID               string `json:"message_id"`
	DiscordScheduledEventID string `json:"discord_scheduled_event_id"`
	Name                    string `json:"name"`
	Description             string `json:"description"`
	Capacity                int    `json:"capacity"` // 0 = unlimited
	Status                  string `json:"status"`
	AttendingRoleID         string `json:"attending_role_id"`
	WaitlistRoleID          string `json:"waitlist_role_id"`
	StartsAt                int64  `json:"starts_at"`
	EndsAt                  int64  `json:"ends_at"`
	// Location is free text for an EXTERNAL event, and empty for a voice or
	// stage one where the channel is the location.
	Location   string `json:"location"`
	EntityType string `json:"entity_type"`
	// RecurrenceRule is an RFC 5545 RRULE. Discord accepts a subset of the same
	// grammar on its native events, so one rule drives both.
	RecurrenceRule string `json:"recurrence_rule"`
	// Timezone is an IANA zone name and is required whenever RecurrenceRule is
	// set. Never defaulted — see the note on the column.
	Timezone string `json:"timezone"`
	Origin   string `json:"origin"`
	// ThreadID is the discussion thread on the signup card, "" until one is
	// made. Stored rather than derived from MessageID because a reposted card
	// gets a new message id while the old thread lives on.
	ThreadID string `json:"thread_id"`
	// ForumPostID is the event's post in the forum surface, "" until made.
	ForumPostID string `json:"forum_post_id"`
	// DiscordInterestedCount is Discord's own number, carried for display
	// beside ours. It is never the roster and never gates a capacity decision.
	DiscordInterestedCount int    `json:"discord_interested_count"`
	DiscordSyncedAt        int64  `json:"discord_synced_at"`
	CreatedBy              string `json:"created_by"`
	// PublishedSignature fingerprints what was last successfully written to
	// Discord for this event. Bookkeeping, not content: it is written by the
	// publisher and read only by the publisher.
	PublishedSignature string `json:"published_signature"`
	// RemindedBeforeAt and RemindedStartAt are when each reminder went out, or
	// when it was written off as too late. Zero means still owed.
	RemindedBeforeAt int64 `json:"reminded_before_at"`
	RemindedStartAt  int64 `json:"reminded_start_at"`
	// TitleWrittenAt, NativeTitleWritten and ForumTitleWritten are what the
	// titles last said and when, so a throttled rename knows whether it is due.
	TitleWrittenAt     int64  `json:"title_written_at"`
	NativeTitleWritten string `json:"native_title_written"`
	ForumTitleWritten  string `json:"forum_title_written"`
	// NativeWritten is what this service last wrote into the native event's
	// name, description, times and place. Comparing Discord's copy with it
	// tells an edit made in Discord's own event screen (Discord's copy moved
	// away from what we wrote) from a change of ours Discord has not taken yet
	// (Discord's copy still says what we wrote). Bookkeeping, like the titles.
	NativeWritten NativeWritten `json:"native_written"`
	// NewEventsMessageID is the event's message in the guild's #new-events
	// channel; '' when it has none.
	NewEventsMessageID string `json:"new_events_message_id"`
	// WaitlistDisabled refuses someone joining a full event instead of
	// putting them on the waitlist; anyone already waiting stays and still
	// moves up in order. Off — the zero value — is the ordinary waitlist.
	WaitlistDisabled bool `json:"waitlist_disabled"`
	// PicturesDisabled stops the picture of who is going: none is shown or
	// painted. Its scene and pictures are kept, inactive, for when it is
	// switched on again. Off — the zero value — makes one once someone going
	// has an avatar.
	PicturesDisabled bool `json:"pictures_disabled"`
	// PotluckEnabled shows the potluck sheet: who is bringing what. Off — the
	// zero value — is an ordinary event. See potluck.go.
	PotluckEnabled bool `json:"potluck_enabled"`
	// RolesEnabled shows the event's roles — setup, teardown and the like —
	// that people going sign up to. Off, the zero value, hides them and keeps
	// them. Apart from the potluck sheet: either can be on alone. See
	// sheetroles.go.
	RolesEnabled bool  `json:"roles_enabled"`
	CreatedAt    int64 `json:"created_at"`
	UpdatedAt    int64 `json:"updated_at"`

	// AttendingCount and WaitlistCount are computed by the read path. They are
	// never stored, so they can never disagree with the signups table.
	AttendingCount int `json:"attending_count"`
	WaitlistCount  int `json:"waitlist_count"`
	// HeldCount is places kept for invited people who have not answered.
	// They count against the limit like people going.
	HeldCount int `json:"held_count"`
	// Potluck is the sheet as it stands, read with the counts; nil when the
	// event has no sheet.
	Potluck *PotluckSheet `json:"potluck,omitempty"`
	// Roles are the event's roles with who going is in each, read with the
	// counts; nil when roles are off.
	Roles []SheetRole `json:"roles,omitempty"`
}

// Signup is one person's place on one roster.
type Signup struct {
	ID            int64  `json:"id"`
	EventID       int64  `json:"event_id"`
	DiscordUserID string `json:"discord_user_id"`
	// DisplayName is display only. Never join on it.
	DisplayName string `json:"display_name"`
	// ReadableName is the short name someone chose for this person — "Matt"
	// for "Lil' Fascist Matt 🌟" — from readable_names, joined on the Discord
	// user id. Empty when nobody has set one; Discord surfaces then show
	// DisplayName.
	ReadableName   string `json:"readable_name,omitempty"`
	State          string `json:"state"`
	SignedUpAt     int64  `json:"signed_up_at"`
	StateChangedAt int64  `json:"state_changed_at"`
	// JoinedVia records which door they came in through. It decides what
	// un-marking Interested on Discord does to them.
	JoinedVia string `json:"joined_via"`
	// DiscordInterested is what Discord currently says, not what this roster
	// says. The two can disagree permanently and there is no API to reconcile
	// them, so both are kept rather than one being derived from the other.
	DiscordInterested bool `json:"discord_interested"`

	// WaitlistPlace is 1 for the next person in line, 2 for the one after, and
	// 0 for anyone not waitlisted. Computed on read from position ordering, so
	// it stays true after a promotion without anything being renumbered.
	WaitlistPlace int `json:"waitlist_place"`
}

// NameOnDiscord is how a person is named on every Discord surface: their
// readable name when one is set, their display name otherwise, and the raw id
// only when there is genuinely no name — which shows as a number and is meant
// to, since inventing a name would be worse.
func (sg Signup) NameOnDiscord() string {
	switch {
	case sg.ReadableName != "":
		return sg.ReadableName
	case sg.DisplayName != "":
		return sg.DisplayName
	default:
		return sg.DiscordUserID
	}
}

// SignupUpdate is one row of the append-only history of a roster.
//
// Named for what it is an update TO. "Transition" said what the rows are in
// the abstract and nothing about what they are of, so beside a table called
// signups it read as a separate concept rather than that table's history.
type SignupUpdate struct {
	ID            int64  `json:"id"`
	EventID       int64  `json:"event_id"`
	DiscordUserID string `json:"discord_user_id"`
	Action        string `json:"action"`
	FromState     string `json:"from_state"`
	ToState       string `json:"to_state"`
	Actor         string `json:"actor"`
	At            int64  `json:"at"`
	// DisplayName is joined on read from the signup row, never stored on this
	// one. An update is a fact about an id; the name is how that id looked
	// when somebody last saw it, and copying it here would freeze a stale
	// spelling into an append-only table that can never be corrected.
	DisplayName string `json:"display_name"`
	// ReadableName is the short name set for them, joined on read for the
	// same reason.
	ReadableName string `json:"readable_name,omitempty"`
}

// JoinResult is what happened when someone pressed Join.
type JoinResult struct {
	Signup Signup `json:"signup"`
	// AlreadySignedUp is true when they already held this exact place and
	// nothing changed. The button is idempotent — a double click must not cost
	// someone their position or write a second history row.
	AlreadySignedUp bool `json:"already_signed_up"`
}

// LeaveResult is what happened when someone left, including the knock-on.
type LeaveResult struct {
	Signup Signup `json:"signup"`
	// FromState is where they were before leaving: going, waitlisted or maybe.
	FromState string `json:"from_state"`
	// Promoted is the person moved off the waitlist into the freed place, or
	// nil if there was no waitlist. The caller is responsible for telling them
	// — this store records the promotion, it does not deliver the news.
	Promoted *Signup `json:"promoted,omitempty"`
}

// defaultDataDir is ~/.config/discord-signup-store.
func defaultDataDir() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("resolve home: %w", err)
	}
	return filepath.Join(home, ".config", "discord-signup-store"), nil
}

// DefaultDataDir is the directory Open uses when given none, or empty when the
// home directory is unknown, in which case Open refuses rather than guess.
func DefaultDataDir() string {
	dataDir, err := defaultDataDir()
	if err != nil {
		return ""
	}
	return dataDir
}

// Open opens or creates the roster database. dataDir defaults to
// ~/.config/discord-signup-store.
func Open(dataDir string) (*Store, error) {
	if dataDir == "" {
		var err error
		if dataDir, err = defaultDataDir(); err != nil {
			return nil, err
		}
	}
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		return nil, fmt.Errorf("create data dir: %w", err)
	}
	path := filepath.Join(dataDir, "discord-signup-store.db")

	// _txlock=immediate is the whole concurrency design, so it is not a detail.
	//
	// SQLite's default deferred transaction takes its write lock at the first
	// write, which is AFTER the capacity check has read the count. Two people
	// pressing Join on the last place would both read 19-of-20, both decide
	// "there is room", and the second would get SQLITE_BUSY on upgrade — or,
	// worse, succeed and leave 21 people attending. BEGIN IMMEDIATE takes the
	// write lock up front, so the check and the insert are one atomic decision
	// and the second caller waits and then correctly reads 20-of-20.
	dsn := path + "?_journal_mode=WAL&_foreign_keys=on&_busy_timeout=5000&_txlock=immediate"
	db, err := sql.Open("sqlite3", dsn)
	if err != nil {
		return nil, fmt.Errorf("open database: %w", err)
	}
	if err := db.Ping(); err != nil {
		db.Close()
		return nil, fmt.Errorf("ping database: %w", err)
	}
	// Before the schema, not after. schema.sql creates the new table with IF
	// NOT EXISTS, so running it first would make an empty one, the rename would
	// then find its destination already present and skip, and every row of
	// history would be stranded in a table nothing reads.
	if err := renameRetiredTables(db); err != nil {
		db.Close()
		return nil, err
	}
	if _, err := db.Exec(schemaSQL); err != nil {
		db.Close()
		return nil, fmt.Errorf("apply schema: %w", err)
	}
	if err := dropRetiredTables(db); err != nil {
		return nil, err
	}
	if err := migrateSingleAvatarsTable(db); err != nil {
		db.Close()
		return nil, err
	}
	if err := migrateSinglePicturePerEvent(db); err != nil {
		db.Close()
		return nil, err
	}
	if err := ensureColumns(db); err != nil {
		db.Close()
		return nil, err
	}
	if err := dropRetiredColumns(db); err != nil {
		db.Close()
		return nil, err
	}
	store := &Store{db: db, dataDir: dataDir}
	if err := renameStoredPinValues(db); err != nil {
		db.Close()
		return nil, err
	}
	// Every boot, and a no-op after the first for each event: a host is made
	// a regular only if they never were one there, so stopping stands.
	if err := store.makeHostsOfRecurringEventsRegular(); err != nil {
		db.Close()
		return nil, err
	}
	return store, nil
}

// addedColumn is one column that arrived after a table already existed on some
// host. schema.sql is create-only, so editing it does nothing for a database
// that already has the table — these run as ALTERs instead.
type addedColumn struct {
	table  string
	column string
	// ddl is the column definition, minus the name. Every one of these must
	// carry a DEFAULT: SQLite refuses to add a NOT NULL column without one, and
	// a nullable column would put a NULL into a Go string scan and panic.
	ddl string
}

// columnsAddedAfterFirstRelease grows over time and is never reordered or
// pruned. A host that has been running since before any given line still needs
// that line to run.
var columnsAddedAfterFirstRelease = []addedColumn{
	// Everything Discord's own scheduled event carries that a locally-created
	// roster also wants, so an imported event and a hand-made one are the same
	// kind of row rather than two shapes the UI has to branch on.
	{"events", "ends_at", "INTEGER NOT NULL DEFAULT 0"},
	{"events", "location", "TEXT NOT NULL DEFAULT ''"},
	{"events", "entity_type", "TEXT NOT NULL DEFAULT ''"},
	{"events", "recurrence_rule", "TEXT NOT NULL DEFAULT ''"},
	// An IANA zone name, never a UTC offset. An offset cannot know what happens
	// at a DST transition, so a rule anchored to one silently drifts an hour
	// twice a year. Mandatory whenever recurrence_rule is set.
	{"events", "timezone", "TEXT NOT NULL DEFAULT ''"},
	// 'local' (created here) or 'discord' (imported from a native scheduled
	// event). Not derivable from discord_scheduled_event_id being set, because
	// a locally-created event can be published to Discord and then also carries
	// one — origin records who owns the thing, not whether a link exists.
	{"events", "origin", "TEXT NOT NULL DEFAULT 'local'"},
	// Discord's own Interested count, stored so the UI can show it next to our
	// roster and label both. It is NEVER the roster and never feeds a capacity
	// decision — Discord cannot cap it and cannot remove anyone from it.
	{"events", "discord_interested_count", "INTEGER NOT NULL DEFAULT 0"},
	{"events", "discord_synced_at", "INTEGER NOT NULL DEFAULT 0"},
	{"events", "created_by", "TEXT NOT NULL DEFAULT ''"},

	// A fingerprint of everything that feeds a rendered surface, stored when a
	// publish fully succeeds. It is what lets the reconcile sweep ask "is any
	// of this stale?" for the price of one query, and repair the one event
	// whose write was lost instead of rewriting every card every ten minutes.
	{"events", "published_signature", "TEXT NOT NULL DEFAULT ''"},

	// When each reminder went out, or was written off as too late to send.
	// Stamps rather than a boolean: knowing an event was reminded about is
	// worth less than knowing when, and a zero is the only value that means
	// "still owed".
	{"events", "reminded_before_at", "INTEGER NOT NULL DEFAULT 0"},
	{"events", "reminded_start_at", "INTEGER NOT NULL DEFAULT 0"},

	// Where the management table lives, beside the public table's channel.
	// On guild_tables because it is the same table drawn for a different
	// audience, not a second thing to configure from scratch.
	{"guild_tables", "management_channel_id", "TEXT NOT NULL DEFAULT ''"},
	// The board, past-events and reminder channels, per guild. Until
	// 2026-09-04 these were process-wide env vars, so a second server's
	// cards and reminders landed in the first server's channels.
	{"guild_tables", "board_channel_id", "TEXT NOT NULL DEFAULT ''"},
	{"guild_tables", "past_channel_id", "TEXT NOT NULL DEFAULT ''"},
	{"guild_tables", "reminder_channel_id", "TEXT NOT NULL DEFAULT ''"},

	// What the titles last said, and when. A title is a rename, and Discord
	// rate-limits thread renames to about two per ten minutes, so a count
	// change alone renames at most every ten; becoming Full renames at once.
	// Deciding that needs the last title written and when, which nothing else
	// records. Bookkeeping, like published_signature: written by the
	// publisher, read only by the publisher.
	{"events", "title_written_at", "INTEGER NOT NULL DEFAULT 0"},
	{"events", "native_title_written", "TEXT NOT NULL DEFAULT ''"},
	{"events", "forum_title_written", "TEXT NOT NULL DEFAULT ''"},

	// The discussion thread hanging off the signup card. Discord gives a
	// message thread the SAME id as its parent message, but it is stored
	// separately anyway: the card can be reposted (new message id) while the
	// old thread lives on, and a column that pretended they are one value
	// would silently point at nothing after the first repost.
	{"events", "thread_id", "TEXT NOT NULL DEFAULT ''"},

	// The event's post in the forum surface. A forum post is a thread whose
	// first message shares its id, so this one id reaches both the post (for
	// retitling and tag flips) and the card inside it (for edits).
	{"events", "forum_post_id", "TEXT NOT NULL DEFAULT ''"},

	// What the native event's fields last said as this service wrote them —
	// see NativeWritten. Each is set only when that field was actually sent:
	// times are not sent once an event has started, and a place only on an
	// external event.
	{"events", "native_name_written", "TEXT NOT NULL DEFAULT ''"},
	{"events", "native_description_written", "TEXT NOT NULL DEFAULT ''"},
	{"events", "native_starts_at_written", "INTEGER NOT NULL DEFAULT 0"},
	{"events", "native_ends_at_written", "INTEGER NOT NULL DEFAULT 0"},
	{"events", "native_location_written", "TEXT NOT NULL DEFAULT ''"},
	{"events", "native_written_at", "INTEGER NOT NULL DEFAULT 0"},

	// The #new-events channel, per guild, and each event's message in it. The
	// message is edited in place while the event is ahead or underway and
	// deleted when the event's line goes to past events. Bookkeeping: written by the
	// publisher, read only by the publisher.
	{"guild_tables", "new_events_channel_id", "TEXT NOT NULL DEFAULT ''"},
	{"events", "new_events_message_id", "TEXT NOT NULL DEFAULT ''"},

	// Whether a full event refuses people rather than taking them onto a
	// waitlist. Off by default, so every event made before the switch keeps
	// its waitlist.
	{"events", "waitlist_disabled", "INTEGER NOT NULL DEFAULT 0"},
	// Whether the event has a picture of who is going. See eventpictures.go.
	{"events", "pictures_disabled", "INTEGER NOT NULL DEFAULT 0"},
	// Whether the event has a potluck sheet. See potluck.go.
	{"events", "potluck_enabled", "INTEGER NOT NULL DEFAULT 0"},
	// Whether the event has roles people going sign up to. See sheetroles.go.
	// Roles were part of the potluck sheet until 2026-10-30; see
	// columnBackfills.
	{"events", "roles_enabled", "INTEGER NOT NULL DEFAULT 0"},
	// An organizer asking for an event's scene again, with a comment.
	{"event_scenes", "request_kind", "TEXT NOT NULL DEFAULT ''"},
	{"event_scenes", "request_comment", "TEXT NOT NULL DEFAULT ''"},
	{"event_scenes", "requested_at", "INTEGER NOT NULL DEFAULT 0"},
	{"event_scenes", "requested_by", "TEXT NOT NULL DEFAULT ''"},

	// An invite that keeps a place until the person answers. See holds.go.
	{"event_invites", "holds_place", "INTEGER NOT NULL DEFAULT 0"},
	{"event_invites", "hold_ended_at", "INTEGER NOT NULL DEFAULT 0"},
	{"event_invites", "hold_outcome", "TEXT NOT NULL DEFAULT ''"},
	{"event_invites", "hold_ended_by", "TEXT NOT NULL DEFAULT ''"},
	// An invite that lets them in past the limit: no place is kept, but their
	// Join is never turned away or waitlisted. See holds.go.
	{"event_invites", "past_limit", "INTEGER NOT NULL DEFAULT 0"},

	// A drawing is a whole poseable character or, as every drawing before
	// these was, a portrait only. See avatars.go.
	{"avatar_drawings", "format", "TEXT NOT NULL DEFAULT 'portrait'"},
	{"avatar_drawings", "full_body_webp", "BLOB"},

	// How this person got onto the roster. Not cosmetic: it decides what
	// un-marking Interested on Discord does to them. Someone who pressed Join
	// keeps their place regardless of their Discord RSVP; someone who only ever
	// clicked Interested came in through that door and leaves through it.
	{"signups", "joined_via", "TEXT NOT NULL DEFAULT 'button'"},

	// Whether Discord currently lists this person as Interested in the linked
	// scheduled event.
	//
	// Tracked separately from state because the two can disagree and there is
	// no way to make them agree: Discord has no endpoint to remove a
	// subscriber, so someone who presses Leave here stays Interested there
	// forever. Without this column, the next Interested signal would read as
	// fresh intent and put them straight back on a roster they chose to leave.
	{"signups", "discord_interested", "INTEGER NOT NULL DEFAULT 0"},

	// A place in the waitlist an organizer set by moving people up or down
	// on the web page. 0 means none: the person waits by arrival, behind
	// everyone who has one — they all arrived earlier, since a move ranks
	// the whole line. See waitlistOrder.
	{"signups", "waitlist_rank", "INTEGER NOT NULL DEFAULT 0"},

	// Where a potluck item came from: '' for a person saying it themselves,
	// 'sheet' for a row copied from a shared spreadsheet. See
	// potlucksheetimport.go.
	{"potluck_items", "source", "TEXT NOT NULL DEFAULT ''"},
	// What a copied row's role columns said, apart from its item, so a
	// change to one is not taken for a change to the other.
	{"potluck_sheet_rows", "role_signature", "TEXT NOT NULL DEFAULT ''"},
	// The organizer's request a potluck item answers; 0 for none. See
	// potluckrequests.go.
	{"potluck_items", "request_id", "INTEGER NOT NULL DEFAULT 0"},
	// Who put someone in a role: '' when they took it themselves or the
	// spreadsheet copied it, 'web:<id>' for an organizer. See sheetroles.go.
	{"sheet_role_signups", "joined_by", "TEXT NOT NULL DEFAULT ''"},
	// Each role's emoji, which an organizer can change; a new role takes the
	// next default. See sheetroles.go.
	{"sheet_roles", "emoji", "TEXT NOT NULL DEFAULT ''"},
	// Whether a role is part of the event or apart from its main list; every
	// role before 2026-11-04 was part of it. See sheetroles.go.
	{"sheet_roles", "takes_place", "INTEGER NOT NULL DEFAULT 1"},
	// Discord's name for someone when they took a role, for a role apart from
	// the main list, whose people may not be on the roster.
	{"sheet_role_signups", "display_name", "TEXT NOT NULL DEFAULT ''"},
	// When the bot last read a login's server permissions again, so a login
	// can outlast them. See websession.go.
	{"web_sessions", "permissions_checked_at", "INTEGER NOT NULL DEFAULT 0"},
}

// ensureColumns applies every ALTER that a pre-existing database is missing.
//
// Adding a column that is already there is an error in SQLite, not a no-op, so
// each one is checked against the live table first. A failure here is fatal at
// boot rather than swallowed: a service running against a database missing a
// column it reads would fail later, on a request, somewhere less obvious.
// tablesRetired are tables this service used to keep and no longer reads.
//
// Dropped rather than left, because a table nothing writes still gets created
// on every fresh database, still carries its indexes, and still turns up in any
// honest description of the schema — where it has to be explained every time.
//
// IF EXISTS, so this is a no-op on a database that never had them and on every
// boot after the first.
var tablesRetired = []string{
	// event_table_rows: one message per event, from before the consolidated
	// table was paged. Superseded by table_pages. Its rows pointed at messages
	// deleted when that change shipped, so none of them addressed anything that
	// still existed.
	"event_table_rows",
	// roster_table_pages: a second table that ran for one evening beside the
	// first so their shapes could be compared. The comparison settled it and
	// the first table took the second's shape. Its one message is deleted by
	// hand at the same deploy; nothing else ever pointed at it.
	"roster_table_pages",
	// guild_mascot_reactions: animated loops of a server's mascot, played in a
	// popup in the page's corner for two days in September 2026. The popup was
	// not wanted; the header's mascot moves on its own instead.
	"guild_mascot_reactions",
}

// tablesRenamed are tables that kept their contents and changed their name.
//
// "transitions" said what the rows are in the abstract and nothing about what
// they are OF. Beside a table called signups it read as a separate concept
// rather than that table's history, which is exactly what it is.
var tablesRenamed = []struct{ from, to string }{
	{"transitions", "signup_updates"},
}

// renameRetiredTables moves a table's contents under its new name, once.
//
// Guarded on the destination not existing, so it is a no-op on every boot after
// the first and on a database created fresh. The old indexes go with it: SQLite
// keeps index names across a table rename, so leaving them would mean
// idx_transitions_event pointing at signup_updates.
func renameRetiredTables(db *sql.DB) error {
	for _, r := range tablesRenamed {
		from, err := tableExists(db, r.from)
		if err != nil {
			return err
		}
		to, err := tableExists(db, r.to)
		if err != nil {
			return err
		}
		if !from || to {
			continue
		}
		if _, err := db.Exec("ALTER TABLE " + r.from + " RENAME TO " + r.to); err != nil {
			return fmt.Errorf("rename %s to %s: %w", r.from, r.to, err)
		}
		for _, idx := range []string{"idx_" + r.from + "_event", "idx_" + r.from + "_user"} {
			if _, err := db.Exec("DROP INDEX IF EXISTS " + idx); err != nil {
				return fmt.Errorf("drop stale index %s: %w", idx, err)
			}
		}
		log.Printf("[discord-signup] renamed table %s to %s", r.from, r.to)
	}
	return nil
}

func tableExists(db *sql.DB, name string) (bool, error) {
	var n int
	err := db.QueryRow(
		`SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = ?`, name).Scan(&n)
	if err != nil {
		return false, fmt.Errorf("look for table %s: %w", name, err)
	}
	return n > 0, nil
}

// columnsRetired are columns this service used to keep and no longer reads.
//
// Each names the indexes that mention it, because SQLite refuses to drop a
// column an index depends on. They are dropped first and the schema recreates
// them on the next boot — or rather, has already recreated them, since
// schema.sql runs before this does and its CREATE INDEX IF NOT EXISTS is a
// no-op only while the old index still exists. So the order here matters: drop
// the index, drop the column, create the index back.
var columnsRetired = []struct {
	table, column string
	indexes       []struct{ name, definition string }
}{
	{"signups", "position", []struct{ name, definition string }{
		{"idx_signups_roster", "CREATE INDEX idx_signups_roster ON signups(event_id, state, signed_up_at, id)"},
	}},
	{"signup_updates", "position", nil},
	// When the loops in guild_mascot_reactions last failed to print.
	{"guild_mascots", "reaction_failure", nil},
	{"guild_mascots", "reaction_failed_at", nil},
}

func dropRetiredColumns(db *sql.DB) error {
	for _, c := range columnsRetired {
		have, err := columnExists(db, c.table, c.column)
		if err != nil {
			return err
		}
		if !have {
			continue
		}
		for _, idx := range c.indexes {
			if _, err := db.Exec("DROP INDEX IF EXISTS " + idx.name); err != nil {
				return fmt.Errorf("drop index %s: %w", idx.name, err)
			}
		}
		if _, err := db.Exec("ALTER TABLE " + c.table + " DROP COLUMN " + c.column); err != nil {
			return fmt.Errorf("drop column %s.%s: %w", c.table, c.column, err)
		}
		for _, idx := range c.indexes {
			if _, err := db.Exec(idx.definition); err != nil {
				return fmt.Errorf("recreate index %s: %w", idx.name, err)
			}
		}
		log.Printf("[discord-signup] dropped column %s.%s", c.table, c.column)
	}
	return nil
}

func dropRetiredTables(db *sql.DB) error {
	for _, name := range tablesRetired {
		if _, err := db.Exec("DROP TABLE IF EXISTS " + name); err != nil {
			return fmt.Errorf("drop retired table %s: %w", name, err)
		}
	}
	return nil
}

// columnBackfills set a column for the rows already there, once, right after
// ensureColumns adds it; keyed "table.column".
var columnBackfills = map[string]string{
	// Roles from before emojis take the defaults in the order each event's
	// roles were added.
	"sheet_roles.emoji": sheetRoleEmojiBackfill(),
	// Roles were part of the potluck sheet until 2026-10-30, so an event
	// whose sheet was on and had roles keeps them on.
	// A login from before this column had its permissions read when it began.
	"web_sessions.permissions_checked_at": `UPDATE web_sessions SET permissions_checked_at = created_at`,
	"events.roles_enabled": `UPDATE events SET roles_enabled = 1 WHERE potluck_enabled = 1
		AND EXISTS (SELECT 1 FROM sheet_roles r WHERE r.event_id = events.id AND r.removed_at = 0)`,
}

func ensureColumns(db *sql.DB) error {
	for _, c := range columnsAddedAfterFirstRelease {
		have, err := columnExists(db, c.table, c.column)
		if err != nil {
			return err
		}
		if have {
			continue
		}
		stmt := fmt.Sprintf("ALTER TABLE %s ADD COLUMN %s %s", c.table, c.column, c.ddl)
		if _, err := db.Exec(stmt); err != nil {
			return fmt.Errorf("add column %s.%s: %w", c.table, c.column, err)
		}
		log.Printf("[discord-signup] added column %s.%s", c.table, c.column)
		if backfill, ok := columnBackfills[c.table+"."+c.column]; ok {
			if _, err := db.Exec(backfill); err != nil {
				return fmt.Errorf("fill new column %s.%s: %w", c.table, c.column, err)
			}
		}
	}
	return nil
}

func columnExists(db *sql.DB, table, column string) (bool, error) {
	rows, err := db.Query(fmt.Sprintf("PRAGMA table_info(%s)", table))
	if err != nil {
		return false, fmt.Errorf("inspect %s: %w", table, err)
	}
	defer rows.Close()
	for rows.Next() {
		var cid int
		var name, ctype string
		var notNull, pk int
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &ctype, &notNull, &dflt, &pk); err != nil {
			return false, fmt.Errorf("scan %s columns: %w", table, err)
		}
		if name == column {
			return true, nil
		}
	}
	return false, rows.Err()
}

// Close releases the database handle.
func (s *Store) Close() error { return s.db.Close() }

// DataDir reports where the database lives.
func (s *Store) DataDir() string { return s.dataDir }

func now() int64 { return time.Now().Unix() }

// ---------------------------------------------------------------- events

// CreateEvent stores a new roster.
func (s *Store) CreateEvent(e Event) (*Event, error) {
	e.Name = strings.TrimSpace(e.Name)
	e.GuildID = strings.TrimSpace(e.GuildID)
	e.ChannelID = strings.TrimSpace(e.ChannelID)
	if e.Name == "" {
		return nil, fmt.Errorf("%w: name is required", ErrInvalidEvent)
	}
	if e.GuildID == "" {
		return nil, fmt.Errorf("%w: guild_id is required", ErrInvalidEvent)
	}
	if e.ChannelID == "" {
		return nil, fmt.Errorf("%w: channel_id is required", ErrInvalidEvent)
	}
	if e.Capacity < 0 {
		return nil, fmt.Errorf("%w: capacity cannot be negative (0 means unlimited)", ErrInvalidEvent)
	}
	if e.Status == "" {
		e.Status = StatusOpen
	}
	if !validStatuses[e.Status] {
		return nil, fmt.Errorf("%w: status %q is not one of %v", ErrInvalidEvent, e.Status, ValidStatuses())
	}
	if e.Origin == "" {
		e.Origin = OriginLocal
	}
	if !validOrigins[e.Origin] {
		return nil, fmt.Errorf("%w: origin %q is not one of %v", ErrInvalidEvent, e.Origin, ValidOrigins())
	}
	if err := validateRecurrence(e.RecurrenceRule, e.Timezone); err != nil {
		return nil, err
	}
	// An event is a thing that happens at a time. Without one nothing can
	// say whether it is over, so it would sit in the live list forever, and
	// no reminder, table order or title could place it. The Discord form and
	// the web form both require it; this is where the machine API and the
	// import are held to the same rule.
	if e.StartsAt <= 0 {
		return nil, fmt.Errorf("%w: starts_at is required", ErrInvalidEvent)
	}
	if e.EndsAt != 0 && e.EndsAt < e.StartsAt {
		return nil, fmt.Errorf("%w: ends_at is before starts_at", ErrInvalidEvent)
	}

	ts := now()
	res, err := s.db.Exec(`
		INSERT INTO events (guild_id, channel_id, message_id, discord_scheduled_event_id,
		                    name, description, capacity, status,
		                    attending_role_id, waitlist_role_id, starts_at, ends_at,
		                    location, entity_type, recurrence_rule, timezone, origin,
		                    discord_interested_count, discord_synced_at, created_by,
		                    pictures_disabled, potluck_enabled, roles_enabled, created_at, updated_at)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		e.GuildID, e.ChannelID, e.MessageID, e.DiscordScheduledEventID,
		e.Name, e.Description, e.Capacity, e.Status,
		e.AttendingRoleID, e.WaitlistRoleID, e.StartsAt, e.EndsAt,
		e.Location, e.EntityType, e.RecurrenceRule, e.Timezone, e.Origin,
		e.DiscordInterestedCount, e.DiscordSyncedAt, e.CreatedBy, boolToInt(e.PicturesDisabled),
		boolToInt(e.PotluckEnabled), boolToInt(e.RolesEnabled), ts, ts)
	if err != nil {
		return nil, fmt.Errorf("insert event: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return nil, fmt.Errorf("read inserted id: %w", err)
	}
	return s.GetEvent(id)
}

const eventColumns = `id, guild_id, channel_id, message_id, discord_scheduled_event_id,
	name, description, capacity, status, attending_role_id, waitlist_role_id,
	starts_at, ends_at, location, entity_type, recurrence_rule, timezone, origin,
	thread_id, forum_post_id, discord_interested_count, discord_synced_at, created_by,
	published_signature, reminded_before_at, reminded_start_at,
	title_written_at, native_title_written, forum_title_written,
	native_name_written, native_description_written, native_starts_at_written,
	native_ends_at_written, native_location_written, native_written_at,
	new_events_message_id, waitlist_disabled, pictures_disabled, potluck_enabled, roles_enabled, created_at, updated_at`

func scanEvent(sc interface{ Scan(...any) error }) (*Event, error) {
	var e Event
	err := sc.Scan(&e.ID, &e.GuildID, &e.ChannelID, &e.MessageID, &e.DiscordScheduledEventID,
		&e.Name, &e.Description, &e.Capacity, &e.Status, &e.AttendingRoleID, &e.WaitlistRoleID,
		&e.StartsAt, &e.EndsAt, &e.Location, &e.EntityType, &e.RecurrenceRule, &e.Timezone,
		&e.Origin, &e.ThreadID, &e.ForumPostID, &e.DiscordInterestedCount, &e.DiscordSyncedAt, &e.CreatedBy,
		&e.PublishedSignature, &e.RemindedBeforeAt, &e.RemindedStartAt,
		&e.TitleWrittenAt, &e.NativeTitleWritten, &e.ForumTitleWritten,
		&e.NativeWritten.Name, &e.NativeWritten.Description, &e.NativeWritten.StartsAt,
		&e.NativeWritten.EndsAt, &e.NativeWritten.Location, &e.NativeWritten.At,
		&e.NewEventsMessageID, &e.WaitlistDisabled, &e.PicturesDisabled, &e.PotluckEnabled, &e.RolesEnabled, &e.CreatedAt, &e.UpdatedAt)
	if err != nil {
		return nil, err
	}
	e.Ref = EventRef(e.ID)
	return &e, nil
}

// GetEvent returns one roster with its live counts.
func (s *Store) GetEvent(id int64) (*Event, error) {
	row := s.db.QueryRow(`SELECT `+eventColumns+` FROM events WHERE id = ? AND deleted_at = 0`, id)
	e, err := scanEvent(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("scan event: %w", err)
	}
	if err := s.fillCounts(e); err != nil {
		return nil, err
	}
	return e, nil
}

// EventByDiscordScheduledEventID finds the local roster linked to a native
// Discord scheduled event. This is the join the importer uses, and it is on the
// id Discord assigned — never on the name, which two events can share.
func (s *Store) EventByDiscordScheduledEventID(discordEventID string) (*Event, error) {
	row := s.db.QueryRow(`SELECT `+eventColumns+`
		FROM events WHERE discord_scheduled_event_id = ? AND deleted_at = 0`, discordEventID)
	e, err := scanEvent(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("scan event: %w", err)
	}
	if err := s.fillCounts(e); err != nil {
		return nil, err
	}
	return e, nil
}

// EventByForumPostID finds the event a forum post belongs to — the lookup a
// reaction goes through, since a reaction carries only the message it landed
// on, and a post's first message shares the post's id.
func (s *Store) EventByForumPostID(forumPostID string) (*Event, error) {
	row := s.db.QueryRow(`SELECT `+eventColumns+`
		FROM events WHERE forum_post_id = ? AND deleted_at = 0`, forumPostID)
	e, err := scanEvent(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("scan event: %w", err)
	}
	if err := s.fillCounts(e); err != nil {
		return nil, err
	}
	return e, nil
}

// EventByMessage finds the roster a signup message belongs to. This is the
// lookup the interaction handler uses, because a button click arrives carrying
// the message it sits on.
func (s *Store) EventByMessage(messageID string) (*Event, error) {
	row := s.db.QueryRow(`SELECT `+eventColumns+` FROM events WHERE message_id = ? AND deleted_at = 0`, messageID)
	e, err := scanEvent(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("scan event: %w", err)
	}
	if err := s.fillCounts(e); err != nil {
		return nil, err
	}
	return e, nil
}

func (s *Store) fillCounts(e *Event) error {
	err := s.db.QueryRow(`
		SELECT
			COUNT(*) FILTER (WHERE state = ?),
			COUNT(*) FILTER (WHERE state = ?),
			(SELECT COUNT(*) FROM event_invites
			 WHERE event_id = ? AND holds_place = 1 AND hold_ended_at = 0)
		FROM signups WHERE event_id = ?`,
		StateAttending, StateWaitlisted, e.ID, e.ID,
	).Scan(&e.AttendingCount, &e.WaitlistCount, &e.HeldCount)
	if err != nil {
		return fmt.Errorf("count signups: %w", err)
	}
	if e.PotluckEnabled {
		if e.Potluck, err = s.PotluckSheetOf(e.ID); err != nil {
			return err
		}
	}
	if e.RolesEnabled {
		if e.Roles, err = s.readSheetRoles(e.ID); err != nil {
			return err
		}
	}
	return nil
}

// pageLimit is the number of rows a list returns: requested, or defaultRows
// when the caller sent none. A limit above maximumRows, or a negative one, is
// an error that names the problem, never a quiet cap: a caller that pages
// until a short page would read the capped page as the last one and stop with
// rows unread.
func pageLimit(requested, defaultRows, maximumRows int) (int, error) {
	switch {
	case requested < 0:
		return 0, fmt.Errorf("%w: limit must not be negative, got %d", ErrInvalidEvent, requested)
	case requested == 0:
		return defaultRows, nil
	case requested > maximumRows:
		return 0, fmt.Errorf("%w: limit must be at most %d, got %d", ErrInvalidEvent, maximumRows, requested)
	}
	return requested, nil
}

// ListEvents returns rosters, newest first. guildID and status are optional
// filters; empty means no filter.
func (s *Store) ListEvents(guildID, status string, limit int) ([]Event, error) {
	limit, err := pageLimit(limit, 100, 500)
	if err != nil {
		return nil, err
	}
	query := `SELECT ` + eventColumns + ` FROM events WHERE deleted_at = 0`
	args := []any{}
	if guildID != "" {
		query += ` AND guild_id = ?`
		args = append(args, guildID)
	}
	if status != "" {
		if !validStatuses[status] {
			return nil, fmt.Errorf("%w: status %q is not one of %v", ErrInvalidEvent, status, ValidStatuses())
		}
		query += ` AND status = ?`
		args = append(args, status)
	}
	query += ` ORDER BY created_at DESC, id DESC LIMIT ?`
	args = append(args, limit)

	rows, err := s.db.Query(query, args...)
	if err != nil {
		return nil, fmt.Errorf("list events: %w", err)
	}
	defer rows.Close()

	out := []Event{}
	for rows.Next() {
		e, err := scanEvent(rows)
		if err != nil {
			return nil, fmt.Errorf("scan event: %w", err)
		}
		out = append(out, *e)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate events: %w", err)
	}
	for i := range out {
		if err := s.fillCounts(&out[i]); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// UpdateEvent applies the non-nil fields of patch.
//
// Lowering capacity below the number already attending is allowed and does NOT
// demote anyone: those people were told they had a place. The cap governs the
// next join, so the roster simply stops admitting until attrition brings it
// back under. Silently demoting someone who is holding a confirmation message
// would make that message a lie.
func (s *Store) UpdateEvent(id int64, patch EventPatch) (*Event, error) {
	existing, err := s.GetEvent(id)
	if err != nil {
		return nil, err
	}
	sets := []string{}
	args := []any{}
	add := func(col string, val any) { sets = append(sets, col+" = ?"); args = append(args, val) }

	if patch.Name != nil {
		if strings.TrimSpace(*patch.Name) == "" {
			return nil, fmt.Errorf("%w: name cannot be blank", ErrInvalidEvent)
		}
		add("name", strings.TrimSpace(*patch.Name))
	}
	if patch.Description != nil {
		add("description", *patch.Description)
	}
	if patch.Capacity != nil {
		if *patch.Capacity < 0 {
			return nil, fmt.Errorf("%w: capacity cannot be negative (0 means unlimited)", ErrInvalidEvent)
		}
		add("capacity", *patch.Capacity)
	}
	if patch.Status != nil {
		if !validStatuses[*patch.Status] {
			return nil, fmt.Errorf("%w: status %q is not one of %v", ErrInvalidEvent, *patch.Status, ValidStatuses())
		}
		add("status", *patch.Status)
	}
	if patch.MessageID != nil {
		add("message_id", *patch.MessageID)
	}
	if patch.ChannelID != nil {
		add("channel_id", *patch.ChannelID)
	}
	if patch.DiscordScheduledEventID != nil {
		add("discord_scheduled_event_id", *patch.DiscordScheduledEventID)
	}
	if patch.AttendingRoleID != nil {
		add("attending_role_id", *patch.AttendingRoleID)
	}
	if patch.WaitlistRoleID != nil {
		add("waitlist_role_id", *patch.WaitlistRoleID)
	}
	if patch.StartsAt != nil {
		if *patch.StartsAt <= 0 {
			return nil, fmt.Errorf("%w: starts_at cannot be cleared", ErrInvalidEvent)
		}
		add("starts_at", *patch.StartsAt)
	}
	if patch.EndsAt != nil {
		add("ends_at", *patch.EndsAt)
	}
	// Checked against the values the row will end up with, as CreateEvent
	// checks a new one. Discord refuses an event that ends before it starts,
	// so a row like that can never be published.
	startsAt, endsAt := existing.StartsAt, existing.EndsAt
	if patch.StartsAt != nil {
		startsAt = *patch.StartsAt
	}
	if patch.EndsAt != nil {
		endsAt = *patch.EndsAt
	}
	if (patch.StartsAt != nil || patch.EndsAt != nil) && endsAt != 0 && endsAt < startsAt {
		return nil, fmt.Errorf("%w: ends_at is before starts_at", ErrInvalidEvent)
	}
	if patch.Location != nil {
		add("location", *patch.Location)
	}
	if patch.EntityType != nil {
		add("entity_type", *patch.EntityType)
	}
	if patch.RecurrenceRule != nil || patch.Timezone != nil {
		// Validated as a pair against the values the row will END UP with, not
		// against what the request happened to mention. Patching a rule onto an
		// event that already has a zone must pass; clearing the zone from under
		// a live rule must not.
		rule, zone := existing.RecurrenceRule, existing.Timezone
		if patch.RecurrenceRule != nil {
			rule = *patch.RecurrenceRule
		}
		if patch.Timezone != nil {
			zone = *patch.Timezone
		}
		if err := validateRecurrence(rule, zone); err != nil {
			return nil, err
		}
		add("recurrence_rule", rule)
		add("timezone", zone)
	}
	if patch.ThreadID != nil {
		add("thread_id", *patch.ThreadID)
	}
	if patch.ForumPostID != nil {
		add("forum_post_id", *patch.ForumPostID)
	}
	if patch.CreatedBy != nil {
		add("created_by", strings.TrimSpace(*patch.CreatedBy))
	}
	if patch.WaitlistDisabled != nil {
		add("waitlist_disabled", boolToInt(*patch.WaitlistDisabled))
	}
	if patch.PicturesDisabled != nil {
		add("pictures_disabled", boolToInt(*patch.PicturesDisabled))
	}
	if patch.PotluckEnabled != nil {
		add("potluck_enabled", boolToInt(*patch.PotluckEnabled))
	}
	if patch.RolesEnabled != nil {
		add("roles_enabled", boolToInt(*patch.RolesEnabled))
	}
	if patch.DiscordInterestedCount != nil {
		add("discord_interested_count", *patch.DiscordInterestedCount)
		add("discord_synced_at", now())
	}
	if len(sets) == 0 {
		return existing, nil
	}
	add("updated_at", now())
	args = append(args, id)

	if _, err := s.db.Exec(`UPDATE events SET `+strings.Join(sets, ", ")+` WHERE id = ?`, args...); err != nil {
		return nil, fmt.Errorf("update event: %w", err)
	}
	return s.GetEvent(id)
}

// EventPatch carries a partial update. Every field is a pointer so that
// "absent" and "set to the zero value" stay distinguishable — without that,
// omitting capacity from a PATCH body would silently reset it to unlimited.
type EventPatch struct {
	Name        *string `json:"name"`
	Description *string `json:"description"`
	Capacity    *int    `json:"capacity"`
	Status      *string `json:"status"`
	MessageID   *string `json:"message_id"`
	// ChannelID moves with the card. It changes exactly once in an event's
	// life, when the event finishes and its card is reposted to past events.
	ChannelID               *string `json:"channel_id"`
	DiscordScheduledEventID *string `json:"discord_scheduled_event_id"`
	AttendingRoleID         *string `json:"attending_role_id"`
	WaitlistRoleID          *string `json:"waitlist_role_id"`
	StartsAt                *int64  `json:"starts_at"`
	EndsAt                  *int64  `json:"ends_at"`
	Location                *string `json:"location"`
	EntityType              *string `json:"entity_type"`
	RecurrenceRule          *string `json:"recurrence_rule"`
	Timezone                *string `json:"timezone"`
	DiscordInterestedCount  *int    `json:"discord_interested_count"`
	ThreadID                *string `json:"thread_id"`
	ForumPostID             *string `json:"forum_post_id"`
	// CreatedBy hands an event to another organizer: who may edit it as its
	// creator. A Discord user id, never a name. Only the machine API sets it;
	// neither the web form nor the Discord modal builds it.
	CreatedBy *string `json:"created_by"`
	// WaitlistDisabled turns the waitlist off or back on. Turning it back
	// on promotes nobody: the waitlist only fills from new joins.
	WaitlistDisabled *bool `json:"waitlist_disabled"`
	// PicturesDisabled stops or starts the picture of who is going. Stopping
	// it hides the picture and pauses painting; the scene and every picture
	// are kept, inactive, and starting it again shows them once more.
	PicturesDisabled *bool `json:"pictures_disabled"`
	// PotluckEnabled shows or hides the potluck sheet. Hiding it keeps what
	// people said, for when it is shown again.
	PotluckEnabled *bool `json:"potluck_enabled"`
	// RolesEnabled shows or hides the roles. Hiding them keeps the roles and
	// who took them, for when they are shown again.
	RolesEnabled *bool `json:"roles_enabled"`
}

// validateRecurrence enforces the one rule that cannot be defaulted: a
// recurrence rule without a zone is a rule that drifts an hour at every DST
// transition, so it is refused at write time rather than left to surprise
// someone in November.
func validateRecurrence(rule, timezone string) error {
	rule = strings.TrimSpace(rule)
	if rule == "" {
		return nil
	}
	if strings.TrimSpace(timezone) == "" {
		return fmt.Errorf("%w: recurrence_rule needs a timezone (an IANA name like "+
			"\"America/Los_Angeles\", never a UTC offset)", ErrInvalidEvent)
	}
	if _, err := time.LoadLocation(timezone); err != nil {
		return fmt.Errorf("%w: timezone %q is not an IANA zone name: %v", ErrInvalidEvent, timezone, err)
	}
	// Only a rule this service can describe, send to Discord and roll forward
	// is stored. Anything else would sit on a row as text nothing can act on
	// — which is how the table came to show "FREQ=DAILY" beside "weekly".
	if _, ok := parseRRule(rule); !ok {
		return fmt.Errorf("%w: recurrence_rule %q is not one this service can act on — "+
			"daily (or a weekday set Discord allows), weekly on one day (interval 1 or 2), "+
			"monthly on the nth weekday, or yearly on one date", ErrInvalidEvent, rule)
	}
	return nil
}

// DeleteEvent soft-deletes a roster. The rows stay so the history stays
// readable; use status 'cancelled' if you mean the event is off but the record
// should remain visible.
// GuildsWithEvents lists every guild this service holds an event for.
//
// The repair sweep's guild list, taken from here rather than from Discord: the
// sweep runs every minute, and asking Discord which servers the bot is in sixty
// times an hour to learn something that changes about once a year is a call
// spent on nothing.
//
// Deliberately not filtered to live events. Which statuses count as over lives
// in vocabulary.go and is applied by liveEventsFor, and a second copy of that
// list written in SQL is how the two would come to disagree. A guild whose
// events are all finished costs the sweep one query and no Discord calls.
func (s *Store) GuildsWithEvents() ([]string, error) {
	rows, err := s.db.Query(`SELECT DISTINCT guild_id FROM events
		WHERE deleted_at = 0 AND guild_id != ''`)
	if err != nil {
		return nil, fmt.Errorf("list guilds with live events: %w", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var guildID string
		if err := rows.Scan(&guildID); err != nil {
			return nil, fmt.Errorf("scan guild id: %w", err)
		}
		out = append(out, guildID)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate guilds: %w", err)
	}
	return out, nil
}

// ImportedEventIDsWithoutTimezone lists the events imported from Discord
// that carry no zone. Before 2026-09-28 the import stamped one only on a
// repeating event, so every one-off import printed its start in UTC.
func (s *Store) ImportedEventIDsWithoutTimezone() ([]int64, error) {
	rows, err := s.db.Query(`SELECT id FROM events
		WHERE deleted_at = 0 AND origin = ? AND timezone = ''`, OriginDiscord)
	if err != nil {
		return nil, fmt.Errorf("list imported events without a timezone: %w", err)
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("scan event id: %w", err)
		}
		out = append(out, id)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate imported events without a timezone: %w", err)
	}
	return out, nil
}

// StampReminder records that a reminder stage is settled — sent, or written
// off. Both are the same fact to everything downstream: nothing more is owed.
func (s *Store) StampReminder(id int64, stage string) error {
	column := "reminded_before_at"
	if stage == reminderStageStart {
		column = "reminded_start_at"
	}
	// The column name is chosen here from a closed set, never taken from a
	// caller, so it cannot carry anything into the statement.
	_, err := s.db.Exec(
		`UPDATE events SET `+column+` = ? WHERE id = ? AND `+column+` = 0`, now(), id)
	if err != nil {
		return fmt.Errorf("stamp %s reminder: %w", stage, err)
	}
	return nil
}

// SetTitlesWritten records what the two titles now say on Discord and when.
//
// updated_at is deliberately left alone, for the same reason as the publish
// signature: this is the publisher noting what it did, not an edit.
func (s *Store) SetTitlesWritten(id int64, native, forum string) error {
	_, err := s.db.Exec(`UPDATE events SET title_written_at = ?, native_title_written = ?,
		forum_title_written = ? WHERE id = ?`, now(), native, forum, id)
	if err != nil {
		return fmt.Errorf("set titles written: %w", err)
	}
	return nil
}

// NativeWritten is what this service last wrote into an event's native
// Discord event, in this store's own terms: the name without its count, the
// description without the roster appended to it, the end as sent (the
// assumed run time when the event has none), the place without the
// placeholder. A zero or empty value means that field has not been written
// since this was first recorded; At is 0 until anything has been.
type NativeWritten struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	StartsAt    int64  `json:"starts_at"`
	EndsAt      int64  `json:"ends_at"`
	Location    string `json:"location"`
	At          int64  `json:"at"`
}

// NativeWrite names the fields one write to Discord carried. A nil field was
// not sent, and its record is left as it was.
type NativeWrite struct {
	Name        *string
	Description *string
	StartsAt    *int64
	EndsAt      *int64
	Location    *string
}

// RecordNativeWrite notes what a successful write put into the native event.
// updated_at is left alone: this is the publisher noting what it did.
func (s *Store) RecordNativeWrite(id int64, w NativeWrite) error {
	sets := []string{"native_written_at = ?"}
	args := []any{now()}
	add := func(col string, val any) { sets = append(sets, col+" = ?"); args = append(args, val) }
	if w.Name != nil {
		add("native_name_written", *w.Name)
	}
	if w.Description != nil {
		add("native_description_written", *w.Description)
	}
	if w.StartsAt != nil {
		add("native_starts_at_written", *w.StartsAt)
	}
	if w.EndsAt != nil {
		add("native_ends_at_written", *w.EndsAt)
	}
	if w.Location != nil {
		add("native_location_written", *w.Location)
	}
	args = append(args, id)
	if _, err := s.db.Exec(`UPDATE events SET `+strings.Join(sets, ", ")+` WHERE id = ?`, args...); err != nil {
		return fmt.Errorf("record native write: %w", err)
	}
	return nil
}

// SetNewEventsMessageID records the event's message in #new-events, or empty
// once it is deleted. updated_at is left alone: this is the publisher noting what
// it did.
func (s *Store) SetNewEventsMessageID(id int64, messageID string) error {
	if _, err := s.db.Exec(`UPDATE events SET new_events_message_id = ? WHERE id = ?`, messageID, id); err != nil {
		return fmt.Errorf("set new-events message: %w", err)
	}
	return nil
}

// SetPublishedSignature records what was last successfully written to Discord.
//
// updated_at is deliberately not touched. This is the publisher noting what it
// did, not somebody editing the event, and bumping the timestamp would make
// every publish look like an edit to anything sorting or syncing on it.
func (s *Store) SetPublishedSignature(id int64, signature string) error {
	_, err := s.db.Exec(`UPDATE events SET published_signature = ? WHERE id = ?`, signature, id)
	if err != nil {
		return fmt.Errorf("set published signature: %w", err)
	}
	return nil
}

func (s *Store) DeleteEvent(id int64) error {
	res, err := s.db.Exec(`UPDATE events SET deleted_at = ?, updated_at = ? WHERE id = ? AND deleted_at = 0`, now(), now(), id)
	if err != nil {
		return fmt.Errorf("delete event: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("read rows affected: %w", err)
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}
