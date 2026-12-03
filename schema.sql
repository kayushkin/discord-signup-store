PRAGMA foreign_keys = ON;

-- Create-only. Every statement here is IF NOT EXISTS, so this file is what an
-- empty database gets and nothing more: a column added to a table that already
-- exists on this host will never appear by editing this file. Those go in the
-- ensureColumn loop in Open(), and any index naming such a column goes in the
-- index loop that runs after it.

-- events: one signup roster. Deliberately NOT a copy of a Discord scheduled
-- event — it is the thing Discord has no field for, a roster with a cap.
--
-- discord_scheduled_event_id is optional and is a LINK, never a source. Discord
-- has no capacity field and no endpoint to remove a subscriber, so its
-- "Interested" list will disagree with this roster and there is no way to make
-- it agree. Store the id so a human can follow it; never read a count back off
-- it and never treat it as the roster.
CREATE TABLE IF NOT EXISTS events (
    id                         INTEGER PRIMARY KEY AUTOINCREMENT,
    guild_id                   TEXT NOT NULL,               -- snowflake, as text: 64-bit ids do not survive JSON numbers
    channel_id                 TEXT NOT NULL,               -- where the signup message lives
    message_id                 TEXT NOT NULL DEFAULT '',    -- the signup message carrying the buttons; '' until posted
    discord_scheduled_event_id TEXT NOT NULL DEFAULT '',    -- link only; see above
    name                       TEXT NOT NULL,
    description                TEXT NOT NULL DEFAULT '',
    -- 0 means unlimited, matching Discord's own convention for channel
    -- user_limit and invite max_uses. It does not mean "unset".
    capacity                   INTEGER NOT NULL DEFAULT 0,
    status                     TEXT NOT NULL DEFAULT 'open',-- 'open' | 'closed' | 'completed' | 'cancelled'
    -- Roles this service grants and revokes as people move between states.
    -- Both optional: leave them '' and the roster is the only record. The bot's
    -- own highest role must sit ABOVE these in the guild's role list or every
    -- assignment returns 403 with the permission looking correctly granted.
    attending_role_id          TEXT NOT NULL DEFAULT '',
    waitlist_role_id           TEXT NOT NULL DEFAULT '',
    starts_at                  INTEGER NOT NULL DEFAULT 0,  -- unix seconds; 0 = unknown
    created_at                 INTEGER NOT NULL,
    updated_at                 INTEGER NOT NULL,
    deleted_at                 INTEGER NOT NULL DEFAULT 0   -- soft delete: 0 = live
);
CREATE INDEX IF NOT EXISTS idx_events_guild  ON events(guild_id, deleted_at);
CREATE INDEX IF NOT EXISTS idx_events_status ON events(status, deleted_at);
CREATE INDEX IF NOT EXISTS idx_events_message ON events(message_id);

-- signups: one row per user per event, for the life of the event.
--
-- (signed_up_at, id) is arrival order and the ONLY ordering that exists. It is
-- not recoverable from anywhere else: Discord's own subscriber endpoint returns
-- users ascending by user_id, which is snowflake order — account creation date
-- — so rebuilding a waitlist from Discord would sort the oldest accounts to the
-- front.
--
-- There was a `position` column holding that order as a number. It was a second
-- copy of what signed_up_at already said, able to disagree with it, and the
-- rule that rejoining sends you to the back was written twice: the position was
-- bumped AND signed_up_at was reset. The id breaks ties, and ties are not
-- hypothetical — two rows on one event already share a second on this host.
--
-- state is STORED rather than derived from arrival order and capacity, and that is not
-- redundancy. It records a decision that was made and then communicated to a
-- person. Lower the capacity from 20 to 15 and the five people already told
-- they were in stay attending; a derived view would silently demote them and
-- the message they are holding would become a lie.
--
-- display_name is display only, captured at signup for the roster message. It
-- is never a join key — discord_user_id is. Names change; ids do not.
CREATE TABLE IF NOT EXISTS signups (
    id               INTEGER PRIMARY KEY AUTOINCREMENT,
    event_id         INTEGER NOT NULL REFERENCES events(id) ON DELETE CASCADE,
    discord_user_id  TEXT NOT NULL,
    display_name     TEXT NOT NULL DEFAULT '',
    state            TEXT NOT NULL,               -- 'attending' | 'waitlisted' | 'maybe' | 'withdrawn'
    signed_up_at     INTEGER NOT NULL,
    state_changed_at INTEGER NOT NULL,
    UNIQUE(event_id, discord_user_id)
);
CREATE INDEX IF NOT EXISTS idx_signups_roster ON signups(event_id, state, signed_up_at, id);

-- signup_updates: append-only. Every state change, with the time this service
-- received it.
--
-- This table is the durable record Discord does not keep. Its own gateway tells
-- you a subscription happened *now* and its REST endpoint tells you the current
-- set; neither carries a timestamp, and someone who joins and leaves between
-- two reads leaves no trace at all. Nothing updates or deletes a row here.
CREATE TABLE IF NOT EXISTS signup_updates (
    id              INTEGER PRIMARY KEY AUTOINCREMENT,
    event_id        INTEGER NOT NULL REFERENCES events(id) ON DELETE CASCADE,
    discord_user_id TEXT NOT NULL,
    action          TEXT NOT NULL,               -- see action.go for the vocabulary
    from_state      TEXT NOT NULL DEFAULT '',    -- '' when there was no prior row
    to_state        TEXT NOT NULL,
    -- Who caused it: 'user' for a button click, 'promotion' for an automatic
    -- move off the waitlist, or an operator name for an API override. Without
    -- this, an automatic promotion and an admin's manual add are the same row.
    actor           TEXT NOT NULL DEFAULT 'user',
    at              INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_signup_updates_event ON signup_updates(event_id, at);
CREATE INDEX IF NOT EXISTS idx_signup_updates_user  ON signup_updates(discord_user_id, at);

-- web_sessions: browser logins on YOUR_DOMAIN.
--
-- Opaque random tokens in a table rather than a signed cookie carrying claims.
-- A signed cookie needs a signing secret to manage and cannot be revoked before
-- it expires; a row can be deleted. The cookie holds nothing but the token, so
-- there is no payload to tamper with and nothing to verify.
--
-- guild_permissions is the user's permission bits per guild, as JSON: what
-- Discord reported at login, then what the bot reads again once
-- permissions_checked_at is 12 hours old. Cached deliberately: asking Discord
-- on every request would put a network call in every page load and hit rate
-- limits under any real use. expires_at moves forward as the person keeps
-- using the site; the session ends after 30 days without a visit.
CREATE TABLE IF NOT EXISTS web_sessions (
    token             TEXT PRIMARY KEY,          -- opaque, 32 random bytes hex
    discord_user_id   TEXT NOT NULL,
    display_name      TEXT NOT NULL DEFAULT '',  -- display only, never a key
    avatar            TEXT NOT NULL DEFAULT '',
    guild_permissions TEXT NOT NULL DEFAULT '{}',-- JSON: {guild_id: permission_bits_as_string}
    created_at        INTEGER NOT NULL,
    expires_at        INTEGER NOT NULL,
    permissions_checked_at INTEGER NOT NULL DEFAULT 0 -- when guild_permissions was last read from Discord
);
CREATE INDEX IF NOT EXISTS idx_web_sessions_user    ON web_sessions(discord_user_id);
CREATE INDEX IF NOT EXISTS idx_web_sessions_expires ON web_sessions(expires_at);

-- oauth_states: one row per login attempt in flight.
--
-- The state parameter is the CSRF defence for the authorization code flow, and
-- it only works if it is single-use: a state that can be replayed lets an
-- attacker finish someone else's login. Consumed on callback and deleted.
CREATE TABLE IF NOT EXISTS oauth_states (
    state      TEXT PRIMARY KEY,
    redirect   TEXT NOT NULL DEFAULT '/',  -- where to land after login
    created_at INTEGER NOT NULL
);

-- One local roster per native Discord event, and no more.
--
-- Without this, two rosters can claim the same scheduled event and
-- EventByDiscordScheduledEventID — the lookup every RSVP goes through — picks
-- one of them arbitrarily. Half the Interested presses would land on one roster
-- and half on the other, with nothing in either to say why. Measured, not
-- hypothetical: it happened on this host the first time an imported event and a
-- hand-made one were pointed at the same id.
--
-- Partial, because the column is '' for every roster that has no native event
-- and a plain UNIQUE would allow only one of those.
CREATE UNIQUE INDEX IF NOT EXISTS idx_events_one_roster_per_discord_event
    ON events(discord_scheduled_event_id)
    WHERE discord_scheduled_event_id != '' AND deleted_at = 0;

-- guild_tables: where each guild's consolidated event table lives.
--
-- One row per guild, holding the message that gets rewritten in place rather
-- than reposted. A table that reposted itself on every signup would push the
-- channel down and lose its position in everyone's client.
--
-- Kept in its own table rather than as columns on events, because it belongs to
-- the guild and not to any one event — the whole point of it is that it outlives
-- the events it lists.
CREATE TABLE IF NOT EXISTS guild_tables (
    guild_id   TEXT PRIMARY KEY,
    channel_id TEXT NOT NULL,
    message_id TEXT NOT NULL DEFAULT '',
    updated_at INTEGER NOT NULL
);


-- table_pages: the consolidated table, which is more than one message when it
-- has to be.
--
-- Six events fit in a message — measured, not inferred: each costs a text
-- block, an action row and four buttons, and Discord allows 40 components in
-- total. Page 0 is posted first and stays first, and because a redraw rewrites
-- every page in place, events move BETWEEN pages while the messages stay put.
-- That is what keeps the table sorted without ever reposting it.
CREATE TABLE IF NOT EXISTS table_pages (
    guild_id   TEXT NOT NULL,
    page       INTEGER NOT NULL,
    message_id TEXT NOT NULL,
    updated_at INTEGER NOT NULL,
    PRIMARY KEY (guild_id, page)
);

-- guild_forums: the forum-channel surface, running alongside the cards and the
-- table so the two shapes can be compared on the same events.
--
-- The tag ids are stored, not the tag names: tags are joined on the id Discord
-- assigned, and a rename in the Discord UI must not orphan every post.
CREATE TABLE IF NOT EXISTS guild_forums (
    guild_id      TEXT PRIMARY KEY,
    channel_id    TEXT NOT NULL,
    tag_open      TEXT NOT NULL DEFAULT '',
    tag_full      TEXT NOT NULL DEFAULT '',
    tag_finished  TEXT NOT NULL DEFAULT '',
    tag_cancelled TEXT NOT NULL DEFAULT '',
    updated_at    INTEGER NOT NULL
);

-- standing_messages: the messages this service keeps written rather than
-- posts once, keyed by what they are and where they live.
--
-- Without this the how-to could only ever be re-posted, because the code has no
-- way to find a message it wrote and forgot. Every copy change meant a second
-- pinned how-to and somebody deleting the first by hand. A stored id means the
-- message is edited where it already sits, which is also what people expect of
-- a pinned message: it does not move when its wording improves.
CREATE TABLE IF NOT EXISTS standing_messages (
    kind       TEXT NOT NULL,
    channel_id TEXT NOT NULL,
    message_id TEXT NOT NULL,
    updated_at INTEGER NOT NULL,
    PRIMARY KEY (kind, channel_id)
);

-- event_updates: append-only. Every change to what an event IS, beside
-- signup_updates which is every change to who is on it.
--
-- One row per field per edit, so "who moved this to Tuesday" is a question with
-- an answer. Nothing here recorded that before: an event's name, time, place
-- and limit could all change and the only trace was the new value.
--
-- Bookkeeping is deliberately not logged — message ids, thread and forum ids,
-- the publish signature, reminder stamps. Those are this service noting what it
-- did, not somebody editing the event, and mixing them in would bury the four
-- rows a person cares about under a hundred nobody does.
CREATE TABLE IF NOT EXISTS event_updates (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    event_id   INTEGER NOT NULL REFERENCES events(id) ON DELETE CASCADE,
    field      TEXT NOT NULL,
    from_value TEXT NOT NULL DEFAULT '',
    to_value   TEXT NOT NULL DEFAULT '',
    -- Who did it, by Discord id where there is one: 'web:<id>' from the page,
    -- the raw id from a Discord form, 'api' from the machine API.
    actor      TEXT NOT NULL DEFAULT '',
    at         INTEGER NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_event_updates_event ON event_updates(event_id, at);

-- roster_table_pages: the messages of the roster table, which is the event
-- table with everyone's names on it.
--
-- Its own pages rather than a second guild_tables row, because it is not a
-- second place to configure — it lives in the SAME channel as the event table
-- and is drawn from the same events. Only the messages differ, so only the
-- messages are stored.
--
-- Paged like table_pages, but NOT a fixed number of events per message: a row
-- carrying twenty names is many times the size of one carrying none, so the
-- packer measures each block and starts a new message when the next one would
-- not fit.
CREATE TABLE IF NOT EXISTS roster_table_pages (
    guild_id   TEXT NOT NULL,
    page       INTEGER NOT NULL,
    message_id TEXT NOT NULL,
    updated_at INTEGER NOT NULL,
    PRIMARY KEY (guild_id, page)
);

-- management_pages: the messages of the management table — the same events
-- as table_pages, drawn in the management channel with Edit on each row and
-- Create on the end. Same shape as table_pages for the same reason: a packed
-- table is more than one message when it has to be.
CREATE TABLE IF NOT EXISTS management_pages (
    guild_id   TEXT NOT NULL,
    page       INTEGER NOT NULL,
    message_id TEXT NOT NULL,
    updated_at INTEGER NOT NULL,
    PRIMARY KEY (guild_id, page)
);

-- guild_editing_rules: who may edit and create events in one server, when it
-- is not Discord's default (Manage Events edits everything, creators edit
-- their own). editor_role_id replaces Manage Events and Administrator with a
-- role of the server's choosing, alongside the owner; anyone_may_create lets
-- every member create. No row is the default rule.
CREATE TABLE IF NOT EXISTS guild_editing_rules (
    guild_id          TEXT PRIMARY KEY,
    editor_role_id    TEXT NOT NULL DEFAULT '',
    anyone_may_create INTEGER NOT NULL DEFAULT 0,
    updated_at        INTEGER NOT NULL
);

-- readable_names: the short name a person is shown by on Discord — "Matt" for
-- "Lil' Fascist Matt 🌟". Keyed on the Discord user id, so it follows them
-- across events and servers and survives a change of nickname. No row means
-- their Discord display name is shown.
CREATE TABLE IF NOT EXISTS readable_names (
    discord_user_id TEXT PRIMARY KEY,
    readable_name   TEXT NOT NULL,
    updated_at      INTEGER NOT NULL
);

-- site_admins: people who may do everything in every server the bot is in,
-- whatever their Discord roles say — whoever runs the bot. Set through the
-- machine API only.
CREATE TABLE IF NOT EXISTS site_admins (
    discord_user_id TEXT PRIMARY KEY,
    added_at        INTEGER NOT NULL
);

-- user_preferences: choices a person makes on the web pages, by Discord user
-- id so they hold across logins. home_guild_id narrows the home page to one
-- server; '' shows every server.
CREATE TABLE IF NOT EXISTS user_preferences (
    discord_user_id TEXT PRIMARY KEY,
    home_guild_id   TEXT NOT NULL DEFAULT '',
    updated_at      INTEGER NOT NULL
);

-- event_invites: an organizer asking someone to come, by DM with Join and
-- Maybe buttons. Append-only: a second invite to the same person is a second
-- row. Whether they came is not stored here — it is their row in signups, read
-- when the page is drawn. delivery says whether Discord took the DM: 'sent',
-- 'dms-closed' (error 50007, their DMs from server members are off) or
-- 'failed', with Discord's words in delivery_error.
CREATE TABLE IF NOT EXISTS event_invites (
    id              INTEGER PRIMARY KEY AUTOINCREMENT,
    event_id        INTEGER NOT NULL REFERENCES events(id) ON DELETE CASCADE,
    discord_user_id TEXT NOT NULL,
    display_name    TEXT NOT NULL DEFAULT '',
    -- 'web:<id>', as event_updates records it.
    invited_by      TEXT NOT NULL,
    delivery        TEXT NOT NULL,
    delivery_error  TEXT NOT NULL DEFAULT '',
    at              INTEGER NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_event_invites_event ON event_invites(event_id, at);

-- event_pins: people who get a place on every date of a recurring event. When
-- a date rolls over and the roster clears, each person with a live pin is put
-- back on as going. The host is pinned the first time the event repeats; an
-- unpin is kept (unpinned_at), so it is never pinned back by that rule. A
-- live pin is one with unpinned_at 0; at most one per person per event.
CREATE TABLE IF NOT EXISTS event_pins (
    id              INTEGER PRIMARY KEY AUTOINCREMENT,
    event_id        INTEGER NOT NULL REFERENCES events(id) ON DELETE CASCADE,
    discord_user_id TEXT NOT NULL,
    display_name    TEXT NOT NULL DEFAULT '',
    pinned_by       TEXT NOT NULL,
    pinned_at       INTEGER NOT NULL,
    unpinned_at     INTEGER NOT NULL DEFAULT 0,
    unpinned_by     TEXT NOT NULL DEFAULT ''
);

CREATE INDEX IF NOT EXISTS idx_event_pins_event ON event_pins(event_id, unpinned_at);

-- event_messages: an organizer's message to the people on an event, from the
-- web page — posted in its forum thread with each of them mentioned, or sent
-- to each by DM. Kept for the event's log, and to limit how often: at most
-- messageLimit in any messageWindow per event, counting every send that did
-- not fail outright. status is 'sending' while it goes out, then 'sent' or
-- 'failed'; delivered and failed count people (DMs) or are 1/0 (the post).
CREATE TABLE IF NOT EXISTS event_messages (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    event_id   INTEGER NOT NULL REFERENCES events(id) ON DELETE CASCADE,
    sent_by    TEXT NOT NULL,
    via        TEXT NOT NULL,                -- 'forum' | 'dm'
    audience   TEXT NOT NULL,                -- lists, comma separated: attending,waitlisted,maybe
    body       TEXT NOT NULL,
    recipients INTEGER NOT NULL DEFAULT 0,
    delivered  INTEGER NOT NULL DEFAULT 0,
    failed     INTEGER NOT NULL DEFAULT 0,
    status     TEXT NOT NULL,
    detail     TEXT NOT NULL DEFAULT '',
    at         INTEGER NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_event_messages_event ON event_messages(event_id, at);

-- event_message_images: the images an organizer attached to a message, in the
-- order they were attached. Only what each was is kept — its name, type and
-- size — not the image: Discord holds the copies people received.
CREATE TABLE IF NOT EXISTS event_message_images (
    id               INTEGER PRIMARY KEY AUTOINCREMENT,
    event_message_id INTEGER NOT NULL REFERENCES event_messages(id) ON DELETE CASCADE,
    position         INTEGER NOT NULL,
    filename         TEXT NOT NULL,
    content_type     TEXT NOT NULL,
    bytes            INTEGER NOT NULL,
    UNIQUE (event_message_id, position)
);

-- event_polls: a poll an organizer sent from the event page; the message it
-- went out as is its event_messages row, whose body is the question. Its
-- answers are event_poll_answers, in order; Discord numbers them from 1 the
-- same way. event_poll_copies is each copy in Discord — the forum post, or
-- one DM per person (discord_user_id) — which the page reads for the votes.
CREATE TABLE IF NOT EXISTS event_polls (
    id                INTEGER PRIMARY KEY AUTOINCREMENT,
    event_message_id  INTEGER NOT NULL UNIQUE REFERENCES event_messages(id) ON DELETE CASCADE,
    question          TEXT NOT NULL,
    duration_hours    INTEGER NOT NULL,
    allow_multiselect INTEGER NOT NULL DEFAULT 0
);

CREATE TABLE IF NOT EXISTS event_poll_answers (
    id       INTEGER PRIMARY KEY AUTOINCREMENT,
    poll_id  INTEGER NOT NULL REFERENCES event_polls(id) ON DELETE CASCADE,
    position INTEGER NOT NULL,
    text     TEXT NOT NULL,
    UNIQUE (poll_id, position)
);

CREATE TABLE IF NOT EXISTS event_poll_copies (
    id              INTEGER PRIMARY KEY AUTOINCREMENT,
    poll_id         INTEGER NOT NULL REFERENCES event_polls(id) ON DELETE CASCADE,
    channel_id      TEXT NOT NULL,
    message_id      TEXT NOT NULL UNIQUE,
    discord_user_id TEXT NOT NULL DEFAULT '',
    sent_at         INTEGER NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_event_poll_copies_poll ON event_poll_copies(poll_id);

-- event_dms: every DM this service sent a person about an event — an
-- organizer's message, an invite, being put on a list or given a place — so a
-- reply in that DM can be traced to its event. summary is a short line saying
-- what the DM was, shown beside a reply.
CREATE TABLE IF NOT EXISTS event_dms (
    message_id      TEXT PRIMARY KEY,
    channel_id      TEXT NOT NULL,
    event_id        INTEGER NOT NULL REFERENCES events(id) ON DELETE CASCADE,
    discord_user_id TEXT NOT NULL,
    kind            TEXT NOT NULL,
    summary         TEXT NOT NULL DEFAULT '',
    sent_at         INTEGER NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_event_dms_user ON event_dms(discord_user_id, sent_at);

-- event_dm_replies: what people wrote back in those DMs. matched says how
-- the event was found: 'reply' — they used Discord's Reply on one of our DMs,
-- so replied_to is that DM — or 'latest' — a plain message, put with the
-- latest DM we sent them in the last two weeks.
CREATE TABLE IF NOT EXISTS event_dm_replies (
    id              INTEGER PRIMARY KEY AUTOINCREMENT,
    event_id        INTEGER NOT NULL REFERENCES events(id) ON DELETE CASCADE,
    discord_user_id TEXT NOT NULL,
    display_name    TEXT NOT NULL DEFAULT '',
    message_id      TEXT NOT NULL UNIQUE,
    content         TEXT NOT NULL DEFAULT '',
    attachments     INTEGER NOT NULL DEFAULT 0,
    replied_to      TEXT NOT NULL DEFAULT '',
    matched         TEXT NOT NULL,
    at              INTEGER NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_event_dm_replies_event ON event_dm_replies(event_id, at);

-- event_dm_reply_attachments: the files on a reply, in Discord's order. An
-- image is downloaded when the reply comes and kept in file-store (file_id);
-- anything else, or an image that could not be kept, is noted with not_kept
-- saying why, and stays only in the DM.
CREATE TABLE IF NOT EXISTS event_dm_reply_attachments (
    id                    INTEGER PRIMARY KEY AUTOINCREMENT,
    reply_id              INTEGER NOT NULL REFERENCES event_dm_replies(id) ON DELETE CASCADE,
    position              INTEGER NOT NULL,
    discord_attachment_id TEXT NOT NULL,
    filename              TEXT NOT NULL,
    content_type          TEXT NOT NULL DEFAULT '',
    bytes                 INTEGER NOT NULL DEFAULT 0,
    file_id               TEXT NOT NULL DEFAULT '',
    not_kept              TEXT NOT NULL DEFAULT '',
    recorded_at           INTEGER NOT NULL,
    UNIQUE (reply_id, position)
);

-- roster_watchers: organizers who asked, on an event's page, to be told by DM
-- when people join or leave it. One row per organizer per event; turning it
-- off deletes the row. A join or leave is told only once the person has left
-- it alone for a minute, so someone who presses Join and then Leave is not
-- reported. reported_through is the time up to which changes have been
-- considered; watching_since is when it was turned on, and nothing before it
-- is told. last_error is why the last DM could not be sent, '' when it was.
CREATE TABLE IF NOT EXISTS roster_watchers (
    event_id         INTEGER NOT NULL REFERENCES events(id) ON DELETE CASCADE,
    discord_user_id  TEXT NOT NULL,
    watching_since   INTEGER NOT NULL,
    reported_through INTEGER NOT NULL,
    last_sent_at     INTEGER NOT NULL DEFAULT 0,
    last_error       TEXT NOT NULL DEFAULT '',
    PRIMARY KEY (event_id, discord_user_id)
);

-- forum_post_follows: people this service made follow an event's forum post
-- (a thread member). Getting a place adds a row; leaving takes them off the
-- post at once, and everyone is taken off a day after the event ends — or,
-- on a repeating event, a day after the date they were on rolls over. Only
-- people in this table are ever taken off, so someone who followed a post
-- by themselves is left alone. A live row has unfollowed_at 0.
CREATE TABLE IF NOT EXISTS forum_post_follows (
    event_id        INTEGER NOT NULL REFERENCES events(id) ON DELETE CASCADE,
    discord_user_id TEXT NOT NULL,
    followed_at     INTEGER NOT NULL,
    unfollowed_at   INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (event_id, discord_user_id)
);

-- bot_guilds: the servers the bot is in, with each one's name and owner. The
-- gateway keeps it current — GUILD_CREATE for every server on each connect and
-- on joining one, GUILD_UPDATE on a rename or a new owner, GUILD_DELETE on
-- leaving — and the ten-minute sync refreshes it over REST, so it holds with
-- the gateway off too. Read on every web page instead of asking Discord, whose
-- list of the bot's servers allows one call a second: three of them on one
-- page load cost two seconds of waiting on 429s. owner_id is '' until the
-- gateway or a sync has read it.
CREATE TABLE IF NOT EXISTS bot_guilds (
    guild_id   TEXT PRIMARY KEY,
    name       TEXT NOT NULL,
    owner_id   TEXT NOT NULL DEFAULT '',
    updated_at INTEGER NOT NULL
);

-- member_names: what each person is called in a server, as Discord last said,
-- for the people this service shows — anyone named in an event's history or on
-- a roster. left = 1 is someone Discord no longer has in the server; the row
-- keeps the last name seen. A page reads this instead of asking Discord for
-- each person on every load, and asks only for someone with no row yet; the
-- ten-minute sync looks everyone up again, so a new nickname, a departure or a
-- return shows within ten minutes.
CREATE TABLE IF NOT EXISTS member_names (
    guild_id        TEXT NOT NULL,
    discord_user_id TEXT NOT NULL,
    display_name    TEXT NOT NULL DEFAULT '',
    left_guild      INTEGER NOT NULL DEFAULT 0,
    updated_at      INTEGER NOT NULL,
    PRIMARY KEY (guild_id, discord_user_id)
);

-- Avatars: drawings of a person in the site's print style, made from a photo
-- they upload, kept in a gallery from which they choose the one shown beside
-- their name. All of it exists only because they asked, and removing it
-- deletes it. (Until 2026-09-28 one row per person in a table named avatars;
-- migrateSingleAvatarsTable moves such rows here.)

-- avatar_people: one row per person with an avatar. photo_file_id is their
-- uploaded photo's file-store id, kept so they can ask for new drawings from
-- it, '' once they delete it; photo_consented_at is when they ticked consent
-- with it. chosen_drawing_id is the drawing shown beside their name, 0 for
-- none.
CREATE TABLE IF NOT EXISTS avatar_people (
    discord_user_id    TEXT PRIMARY KEY,
    photo_file_id      TEXT NOT NULL DEFAULT '',
    photo_consented_at INTEGER NOT NULL DEFAULT 0,
    chosen_drawing_id  INTEGER NOT NULL DEFAULT 0,
    updated_at         INTEGER NOT NULL
);

-- avatar_drawings: every drawing made for a person, until they delete it.
-- format says what drawing_code is: 'character', a whole person drawn part by
-- part on the kit's skeleton, poseable in any scene (art/CHARACTER.md), or
-- 'portrait', a head-and-shoulders DRAWING that can only be shown as it is —
-- every drawing made before 2026-09-28's characters. The code is kept so a
-- picture of who is going can draw them again and a later request can change
-- it. image_webp is the round portrait printed at 256 pixels; full_body_webp
-- the character standing, for the gallery, NULL for a portrait. request_id is
-- the request that made it, 0 for one an operator set.
CREATE TABLE IF NOT EXISTS avatar_drawings (
    id              INTEGER PRIMARY KEY AUTOINCREMENT,
    discord_user_id TEXT NOT NULL,
    format          TEXT NOT NULL DEFAULT 'portrait',
    drawing_code    TEXT NOT NULL,
    image_webp      BLOB NOT NULL,
    full_body_webp  BLOB,
    request_id      INTEGER NOT NULL DEFAULT 0,
    created_at      INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS avatar_drawings_by_person ON avatar_drawings (discord_user_id, id);

-- avatar_requests: each drawing a person asked for. kind is one of
-- avatarRequestKinds (avatars.go): new_photo, redraw_photo or edit_drawing,
-- which starts from base_drawing_id. comment is what they want it to look
-- like, in their words. state is waiting, drawing, done or failed; a person
-- has at most one waiting or drawing at a time. drawing_id is what it made.
CREATE TABLE IF NOT EXISTS avatar_requests (
    id              INTEGER PRIMARY KEY AUTOINCREMENT,
    discord_user_id TEXT NOT NULL,
    kind            TEXT NOT NULL,
    base_drawing_id INTEGER NOT NULL DEFAULT 0,
    comment         TEXT NOT NULL DEFAULT '',
    state           TEXT NOT NULL,
    failure         TEXT NOT NULL DEFAULT '',
    requested_at    INTEGER NOT NULL,
    started_at      INTEGER NOT NULL DEFAULT 0,
    finished_at     INTEGER NOT NULL DEFAULT 0,
    drawing_id      INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS avatar_requests_by_person ON avatar_requests (discord_user_id, id);
CREATE INDEX IF NOT EXISTS avatar_requests_by_state ON avatar_requests (state, id);

-- avatar_updates: what happened to each person's avatars, append-only, and
-- kept after they are removed: the record of who consented when.
CREATE TABLE IF NOT EXISTS avatar_updates (
    id              INTEGER PRIMARY KEY AUTOINCREMENT,
    discord_user_id TEXT NOT NULL,
    action          TEXT NOT NULL,
    detail          TEXT NOT NULL DEFAULT '',
    at              INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS avatar_updates_by_person ON avatar_updates (discord_user_id, at);

-- event_scenes: the scene an event's picture is set in, written as drawing
-- code by a model from the event's name, description, place and time, with a
-- place for each person going. details_signature names the details it was
-- written from (eventDetailsSignature, eventpictures.go); a change to them
-- asks for a new scene, and a change to who is going only prints this one
-- again. failure, failed_details_signature and failed_at record the last
-- scene that did not come out, and from which details, so a failing event is
-- tried again an hour later rather than every minute; the scene already there
-- stays in use meanwhile. request_kind, request_comment, requested_at and
-- requested_by are an organizer asking for the scene again: 'change' this
-- one as the comment says, or a 'new' one with the comment to go by; '' when
-- nothing is asked. A request that fails is cleared, and its failure shown.
CREATE TABLE IF NOT EXISTS event_scenes (
    event_id                 INTEGER PRIMARY KEY REFERENCES events(id) ON DELETE CASCADE,
    details_signature        TEXT NOT NULL,
    scene_code               TEXT NOT NULL DEFAULT '',
    failure                  TEXT NOT NULL DEFAULT '',
    failed_details_signature TEXT NOT NULL DEFAULT '',
    failed_at                INTEGER NOT NULL DEFAULT 0,
    request_kind             TEXT NOT NULL DEFAULT '',
    request_comment          TEXT NOT NULL DEFAULT '',
    requested_at             INTEGER NOT NULL DEFAULT 0,
    requested_by             TEXT NOT NULL DEFAULT '',
    updated_at               INTEGER NOT NULL
);

-- event_scene_history: every scene an event had before its current one,
-- written when a new or updated scene replaces it. Scenes and their pictures
-- are never deleted: an event whose pictures are switched off keeps both,
-- inactive, and shows them again when they are switched on.
CREATE TABLE IF NOT EXISTS event_scene_history (
    id                INTEGER PRIMARY KEY AUTOINCREMENT,
    event_id          INTEGER NOT NULL REFERENCES events(id) ON DELETE CASCADE,
    details_signature TEXT NOT NULL,
    scene_code        TEXT NOT NULL,
    written_at        INTEGER NOT NULL,
    replaced_at       INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS event_scene_history_by_event ON event_scene_history (event_id, id);

-- event_picture_prints: every picture painted of an event's scenes,
-- the people going with avatars and faceless stand-ins for the rest printed
-- into it by cmd/discord-event-picture-painter. signature names the scene,
-- each person with an avatar and which drawing, and how many stand-ins
-- (eventPictureSignature, eventpictures.go), so a roster that comes back to
-- one already painted shows that print again with nothing repainted.
-- scene_version is the scene's updated_at. Nothing here is deleted: a print
-- of an older scene, or of an event whose pictures are off, is kept, inactive. A page shows the print of
-- who is going now, or the last one painted while that is painted, and none
-- once nobody going has an avatar. (Until 2026-09-28 one picture per event, in
-- a table named event_pictures; migrateSinglePicturePerEvent moves it here.)
CREATE TABLE IF NOT EXISTS event_picture_prints (
    event_id      INTEGER NOT NULL REFERENCES events(id) ON DELETE CASCADE,
    signature     TEXT NOT NULL,
    scene_version INTEGER NOT NULL,
    image_webp    BLOB NOT NULL,
    painted_at    INTEGER NOT NULL,
    PRIMARY KEY (event_id, signature)
);

-- Mascots: each server's own mascot, shown in the masthead and on the home
-- page for that server, and set by its owner or a site admin. A server with
-- no row shows the site's own mascot, Maleeha (art/drawings/maleeha.js).

-- guild_mascots: which drawing is the server's mascot. Exactly one of
-- mascot_drawing_id (a drawing made for the server, mascot_drawings) and
-- avatar_drawing_id (a member's avatar, avatar_drawings) is set; the other is
-- 0. A member's drawing stays the mascot only while it exists: deleting it
-- deletes this row. set_by is who chose it.
CREATE TABLE IF NOT EXISTS guild_mascots (
    guild_id           TEXT PRIMARY KEY,
    mascot_drawing_id  INTEGER NOT NULL DEFAULT 0,
    avatar_drawing_id  INTEGER NOT NULL DEFAULT 0,
    set_by             TEXT NOT NULL,
    set_at             INTEGER NOT NULL
);

-- mascot_drawings: every drawing made for a server's mascot, until someone
-- who may set the mascot deletes it. The columns mean what they do in
-- avatar_drawings; every one is a character.
CREATE TABLE IF NOT EXISTS mascot_drawings (
    id             INTEGER PRIMARY KEY AUTOINCREMENT,
    guild_id       TEXT NOT NULL,
    format         TEXT NOT NULL,
    drawing_code   TEXT NOT NULL,
    image_webp     BLOB NOT NULL,
    full_body_webp BLOB NOT NULL,
    request_id     INTEGER NOT NULL,
    created_at     INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS mascot_drawings_by_guild ON mascot_drawings (guild_id, id);

-- mascot_requests: each mascot drawing asked for. kind is one of
-- mascotRequestKinds (mascots.go): describe, drawn from comment alone;
-- from_photo, from the photo uploaded with it (photo_file_id, in
-- file-store, purged when the drawing is done or fails); or edit_drawing,
-- which changes base_drawing_id as comment says. requested_by is who asked.
-- state, failure and the times are as in avatar_requests; a server has at
-- most one waiting or drawing at a time.
CREATE TABLE IF NOT EXISTS mascot_requests (
    id              INTEGER PRIMARY KEY AUTOINCREMENT,
    guild_id        TEXT NOT NULL,
    requested_by    TEXT NOT NULL,
    kind            TEXT NOT NULL,
    base_drawing_id INTEGER NOT NULL DEFAULT 0,
    comment         TEXT NOT NULL DEFAULT '',
    photo_file_id   TEXT NOT NULL DEFAULT '',
    state           TEXT NOT NULL,
    failure         TEXT NOT NULL DEFAULT '',
    requested_at    INTEGER NOT NULL,
    started_at      INTEGER NOT NULL DEFAULT 0,
    finished_at     INTEGER NOT NULL DEFAULT 0,
    drawing_id      INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS mascot_requests_by_guild ON mascot_requests (guild_id, id);
CREATE INDEX IF NOT EXISTS mascot_requests_by_state ON mascot_requests (state, id);

-- guild_mascot_updates: what happened to each server's mascot and who did
-- it, append-only.
CREATE TABLE IF NOT EXISTS guild_mascot_updates (
    id              INTEGER PRIMARY KEY AUTOINCREMENT,
    guild_id        TEXT NOT NULL,
    discord_user_id TEXT NOT NULL,
    action          TEXT NOT NULL,
    detail          TEXT NOT NULL DEFAULT '',
    at              INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS guild_mascot_updates_by_guild ON guild_mascot_updates (guild_id, at);

-- auto_reactions: the bot reacts with emoji to every message one person posts
-- in one server, in every channel and thread it can see. Keyed on Discord ids;
-- the person's name is read from member_names for display. The counters and
-- the last error say whether a rule is working, since a reaction Discord
-- refuses has nobody else to tell.
CREATE TABLE IF NOT EXISTS auto_reactions (
    id              INTEGER PRIMARY KEY AUTOINCREMENT,
    guild_id        TEXT NOT NULL,
    discord_user_id TEXT NOT NULL,
    emoji           TEXT NOT NULL,
    enabled         INTEGER NOT NULL DEFAULT 1,
    reaction_count  INTEGER NOT NULL DEFAULT 0,
    last_reacted_at INTEGER NOT NULL DEFAULT 0,
    last_error      TEXT NOT NULL DEFAULT '',
    last_error_at   INTEGER NOT NULL DEFAULT 0,
    created_at      INTEGER NOT NULL,
    updated_at      INTEGER NOT NULL,
    UNIQUE (guild_id, discord_user_id, emoji)
);
CREATE INDEX IF NOT EXISTS auto_reactions_by_author ON auto_reactions (guild_id, discord_user_id) WHERE enabled = 1;

-- The potluck sheet: who is bringing what, on an event an organizer switched
-- it on for (events.potluck_enabled). See potluck.go.
--
-- potluck_needs is the organizer's list of how many of each category the
-- event wants. It belongs to the event, not the date, so a repeating event
-- keeps it from one date to the next.
CREATE TABLE IF NOT EXISTS potluck_needs (
    event_id INTEGER NOT NULL REFERENCES events(id) ON DELETE CASCADE,
    category TEXT NOT NULL,                      -- see potluckCategories
    wanted   INTEGER NOT NULL,
    PRIMARY KEY (event_id, category)
);

-- potluck_items: one row per thing a person said they will bring, or one
-- 'nothing' row for someone who said they are bringing nothing. A row is
-- never deleted: removing it, or the date rolling over, stamps removed_at.
-- Only rows of people going are shown or counted, so someone who leaves
-- drops off the sheet and comes back on it if they rejoin.
CREATE TABLE IF NOT EXISTS potluck_items (
    id              INTEGER PRIMARY KEY AUTOINCREMENT,
    event_id        INTEGER NOT NULL REFERENCES events(id) ON DELETE CASCADE,
    discord_user_id TEXT NOT NULL,
    category        TEXT NOT NULL,               -- a potluckCategories key, or 'nothing'
    item            TEXT NOT NULL DEFAULT '',    -- what they typed; '' for 'nothing'
    added_at        INTEGER NOT NULL,
    removed_at      INTEGER NOT NULL DEFAULT 0,  -- 0 = on the sheet
    removed_by      TEXT NOT NULL DEFAULT ''     -- 'user', 'web:<id>', or 'recurrence'
);
CREATE INDEX IF NOT EXISTS idx_potluck_items_event ON potluck_items(event_id, removed_at);

-- potluck_reminders: each DM asking someone going what they are bringing,
-- sent by the 24-hour reminder ('automatic') or an organizer's nudge
-- ('nudge'). The automatic one goes once per person per date: the date
-- rolling over stamps cleared_at, and an uncleared row means they have had it.
CREATE TABLE IF NOT EXISTS potluck_reminders (
    id              INTEGER PRIMARY KEY AUTOINCREMENT,
    event_id        INTEGER NOT NULL REFERENCES events(id) ON DELETE CASCADE,
    discord_user_id TEXT NOT NULL,
    kind            TEXT NOT NULL,               -- 'automatic' | 'nudge'
    outcome         TEXT NOT NULL,               -- 'sent' | 'dms-closed' | 'failed'
    sent_at         INTEGER NOT NULL,
    cleared_at      INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS idx_potluck_reminders_event ON potluck_reminders(event_id, cleared_at);

-- potluck_sheet_imports: an event whose potluck sheet is copied from a shared
-- spreadsheet until it starts. Set only through the loopback API, for a one-off;
-- no web page offers it. See potlucksheetimport.go.
CREATE TABLE IF NOT EXISTS potluck_sheet_imports (
    event_id       INTEGER PRIMARY KEY REFERENCES events(id) ON DELETE CASCADE,
    csv_url        TEXT NOT NULL,               -- the sheet's CSV export address
    last_polled_at INTEGER NOT NULL DEFAULT 0,
    last_error     TEXT NOT NULL DEFAULT '',    -- '' when the last poll worked
    unmatched      TEXT NOT NULL DEFAULT '[]',  -- JSON: names on the sheet that fit nobody going, or several
    created_at     INTEGER NOT NULL
);

-- potluck_sheet_rows: what a person's row said when it was last copied, so a
-- row that has not changed is not copied again — and an item they removed
-- themselves stays removed until their row changes.
CREATE TABLE IF NOT EXISTS potluck_sheet_rows (
    event_id        INTEGER NOT NULL REFERENCES events(id) ON DELETE CASCADE,
    discord_user_id TEXT NOT NULL,
    row_signature   TEXT NOT NULL,
    copied_at       INTEGER NOT NULL,
    PRIMARY KEY (event_id, discord_user_id)
);

-- sheet_roles: roles on an event's potluck sheet that people going can take
-- themselves — a job such as setup or teardown, or coming for part of the
-- event — with an optional cap. Not Discord roles: nothing is granted on
-- Discord. A removed role is stamped, never deleted. See sheetroles.go.
CREATE TABLE IF NOT EXISTS sheet_roles (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    event_id    INTEGER NOT NULL REFERENCES events(id) ON DELETE CASCADE,
    name        TEXT NOT NULL,
    capacity    INTEGER NOT NULL DEFAULT 0,      -- 0 = no cap
    created_at  INTEGER NOT NULL,
    created_by  TEXT NOT NULL DEFAULT '',
    removed_at  INTEGER NOT NULL DEFAULT 0,      -- 0 = on the sheet
    removed_by  TEXT NOT NULL DEFAULT '',
    emoji       TEXT NOT NULL DEFAULT '',        -- a standard emoji or <:name:id>; see roleemoji.go
    takes_place INTEGER NOT NULL DEFAULT 1       -- 1: for people going, counts toward the event; 0: apart, anyone
);
CREATE INDEX IF NOT EXISTS idx_sheet_roles_event ON sheet_roles(event_id, removed_at);

-- sheet_role_signups: who took a role, and when they left it. Only rows of
-- people going are shown or counted, as on the potluck sheet. Never deleted.
CREATE TABLE IF NOT EXISTS sheet_role_signups (
    id              INTEGER PRIMARY KEY AUTOINCREMENT,
    role_id         INTEGER NOT NULL REFERENCES sheet_roles(id) ON DELETE CASCADE,
    event_id        INTEGER NOT NULL REFERENCES events(id) ON DELETE CASCADE,
    discord_user_id TEXT NOT NULL,
    source          TEXT NOT NULL DEFAULT '',    -- '' they took it; 'sheet' copied from a spreadsheet
    joined_at       INTEGER NOT NULL,
    left_at         INTEGER NOT NULL DEFAULT 0,  -- 0 = in the role
    left_by         TEXT NOT NULL DEFAULT '',    -- 'user', 'web:<id>', 'sheet-import' or 'recurrence'
    joined_by       TEXT NOT NULL DEFAULT '',    -- '' they took it or the sheet copied it; 'web:<id>' an organizer put them in
    display_name    TEXT NOT NULL DEFAULT ''     -- Discord's name for them when they took it, for someone not on the roster
);
CREATE INDEX IF NOT EXISTS idx_sheet_role_signups_role ON sheet_role_signups(role_id, left_at);
CREATE INDEX IF NOT EXISTS idx_sheet_role_signups_event ON sheet_role_signups(event_id, left_at);

-- sheet_role_updates: each change an organizer made to a role after adding
-- it — its emoji or its cap. Append-only, as event_updates is.
CREATE TABLE IF NOT EXISTS sheet_role_updates (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    role_id     INTEGER NOT NULL REFERENCES sheet_roles(id) ON DELETE CASCADE,
    event_id    INTEGER NOT NULL REFERENCES events(id) ON DELETE CASCADE,
    field       TEXT NOT NULL,                   -- 'emoji', 'capacity' or 'takes_place'
    from_value  TEXT NOT NULL,
    to_value    TEXT NOT NULL,
    actor       TEXT NOT NULL,                   -- 'web:<id>'
    at          INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_sheet_role_updates_event ON sheet_role_updates(event_id, at);

-- potluck_requests: specific things an organizer asked for on the potluck
-- sheet, each in a category and wanted by how many people. Someone going
-- takes one by bringing it: their potluck_items row carries the request's
-- id. Never deleted; a removed request is stamped. See potluckrequests.go.
CREATE TABLE IF NOT EXISTS potluck_requests (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    event_id    INTEGER NOT NULL REFERENCES events(id) ON DELETE CASCADE,
    category    TEXT NOT NULL,
    item        TEXT NOT NULL,
    wanted      INTEGER NOT NULL DEFAULT 1,
    created_at  INTEGER NOT NULL,
    created_by  TEXT NOT NULL DEFAULT '',
    removed_at  INTEGER NOT NULL DEFAULT 0,
    removed_by  TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_potluck_requests_event ON potluck_requests(event_id, removed_at);

-- event_organisers: people an organizer of an event made organizers of it
-- too. They may do whatever its creator may on that event, including making
-- others organizers. Never deleted; removing someone stamps removed_at. The
-- creator (events.created_by) and the server's own editors are organizers
-- without a row. See eventorganizers.go.
CREATE TABLE IF NOT EXISTS event_organisers (
    id              INTEGER PRIMARY KEY AUTOINCREMENT,
    event_id        INTEGER NOT NULL REFERENCES events(id) ON DELETE CASCADE,
    discord_user_id TEXT NOT NULL,
    added_at        INTEGER NOT NULL,
    added_by        TEXT NOT NULL,
    removed_at      INTEGER NOT NULL DEFAULT 0,
    removed_by      TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_event_organisers_event ON event_organisers(event_id, removed_at);

-- dm_handoffs: a person whose DMs to the bot another service answers, from
-- since until ended_at (0 while active). While one is active their DMs are not
-- put with events, and event pages leave out what they wrote in that time.
-- handled_by names the record that answers them, by its owner's id (for
-- example an llm-bridge-server chat link).
CREATE TABLE IF NOT EXISTS dm_handoffs (
    id              INTEGER PRIMARY KEY AUTOINCREMENT,
    discord_user_id TEXT NOT NULL,
    handled_by      TEXT NOT NULL,
    reason          TEXT NOT NULL DEFAULT '',
    since           INTEGER NOT NULL,
    ended_at        INTEGER NOT NULL DEFAULT 0,
    created_at      INTEGER NOT NULL
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_dm_handoffs_active ON dm_handoffs(discord_user_id) WHERE ended_at = 0;

-- Who went to an event: one row per person per date they were there. A row
-- means they went; someone who did not go has no row. occurrence_starts_at is
-- the start of the date they went to, which for a repeating event is a date
-- the event has since moved on from. basis says what the row rests on
-- (attendanceBases in attendance.go) and evidence names it, by ids where it
-- can. Other stores cite a row as discord_attendance_000001 (its id written
-- out, as an event's ref is).
CREATE TABLE IF NOT EXISTS attendance (
    id                   INTEGER PRIMARY KEY AUTOINCREMENT,
    event_id             INTEGER NOT NULL REFERENCES events(id),
    occurrence_starts_at INTEGER NOT NULL,
    discord_user_id      TEXT NOT NULL,
    display_name         TEXT NOT NULL DEFAULT '',
    basis                TEXT NOT NULL,
    evidence             TEXT NOT NULL DEFAULT '',
    marked_by            TEXT NOT NULL,
    marked_at            INTEGER NOT NULL,
    updated_at           INTEGER NOT NULL,
    removed_at           INTEGER NOT NULL DEFAULT 0,
    UNIQUE (event_id, occurrence_starts_at, discord_user_id)
);
CREATE INDEX IF NOT EXISTS idx_attendance_user ON attendance(discord_user_id);

-- Every change to an attendance row, the row as it was before.
CREATE TABLE IF NOT EXISTS attendance_updates (
    id            INTEGER PRIMARY KEY AUTOINCREMENT,
    attendance_id INTEGER NOT NULL REFERENCES attendance(id),
    action        TEXT NOT NULL,
    row_json      TEXT NOT NULL,
    actor         TEXT NOT NULL,
    at            INTEGER NOT NULL
);

-- presence_changes: each change in a member's Discord status in a server, as
-- the gateway reported it. Append-only, and written only when the service is
-- set to record presence (DISCORD_PRESENCE_RECORDING_ENABLED). status is the
-- member's overall status in Discord's own words (online, idle, dnd, offline)
-- and the three *_status columns are the status of each kind of client, ''
-- for a client that is not connected. A row is written only when one of the
-- four differs from the member's last row in that server, so an update that
-- only changes what someone is playing writes nothing. source says how the
-- service learned it (presenceSources in presence.go): presence_update is a
-- change Discord sent as it happened, so observed_at is when it happened;
-- guild_snapshot is the state Discord gave when the socket was opened fresh,
-- so the change itself happened some time before observed_at, while the
-- service was not connected.
CREATE TABLE IF NOT EXISTS presence_changes (
    id              INTEGER PRIMARY KEY AUTOINCREMENT,
    guild_id        TEXT NOT NULL,
    discord_user_id TEXT NOT NULL,
    status          TEXT NOT NULL,
    desktop_status  TEXT NOT NULL DEFAULT '',
    mobile_status   TEXT NOT NULL DEFAULT '',
    web_status      TEXT NOT NULL DEFAULT '',
    source          TEXT NOT NULL,
    observed_at     INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS presence_changes_by_member ON presence_changes (guild_id, discord_user_id, id);
CREATE INDEX IF NOT EXISTS presence_changes_by_time ON presence_changes (guild_id, observed_at);

-- calendar_feeds: a private calendar link (an .ics feed a phone calendar
-- subscribes to) that lists every event any of its members is signed up for.
-- Only the SHA-256 of the link's secret token is kept; the token itself is
-- shown once, when the feed is made or its token rotated.
CREATE TABLE IF NOT EXISTS calendar_feeds (
    id               INTEGER PRIMARY KEY AUTOINCREMENT,
    name             TEXT NOT NULL,
    token_sha256     TEXT NOT NULL UNIQUE,
    created_at       INTEGER NOT NULL,
    token_rotated_at INTEGER NOT NULL
);

-- calendar_feed_members: whose signups a feed follows, with the label the feed
-- shows for them ("Kat", "Slava"), in the order given.
CREATE TABLE IF NOT EXISTS calendar_feed_members (
    feed_id         INTEGER NOT NULL REFERENCES calendar_feeds(id) ON DELETE CASCADE,
    discord_user_id TEXT NOT NULL,
    label           TEXT NOT NULL,
    position        INTEGER NOT NULL,
    PRIMARY KEY (feed_id, discord_user_id)
);

-- calendar_feed_entries: events typed into a feed by hand (a friend's party
-- that is no Discord event), listed beside the members' Discord signups. A
-- timed entry keeps its instants in UTC (starts_at, ends_at) and the IANA zone
-- it was given in (time_zone); an all-day entry keeps its first and last day
-- (start_date, end_date, both YYYY-MM-DD, end inclusive) and starts_at 0.
CREATE TABLE IF NOT EXISTS calendar_feed_entries (
    id           INTEGER PRIMARY KEY AUTOINCREMENT,
    feed_id      INTEGER NOT NULL REFERENCES calendar_feeds(id) ON DELETE CASCADE,
    title        TEXT NOT NULL,
    all_day      INTEGER NOT NULL DEFAULT 0,
    starts_at    INTEGER NOT NULL DEFAULT 0,
    ends_at      INTEGER NOT NULL DEFAULT 0,
    time_zone    TEXT NOT NULL DEFAULT '',
    start_date   TEXT NOT NULL DEFAULT '',
    end_date     TEXT NOT NULL DEFAULT '',
    location     TEXT NOT NULL DEFAULT '',
    notes        TEXT NOT NULL DEFAULT '',
    requested_by TEXT NOT NULL DEFAULT '',
    created_at   INTEGER NOT NULL,
    updated_at   INTEGER NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_calendar_feed_entries_feed ON calendar_feed_entries(feed_id);
