# discord-signup-store — route table

Listens on `127.0.0.1:8312`. **Three surfaces**, and which nginx vhost reaches which is the security boundary:

- `/interactions` — public on `YOUR_EXISTING_DOMAIN/discord/interactions`. Ed25519-verified.
- `/api/*` — the machine API. **No auth of its own; never proxy it.** Loopback only.
- everything else — the browser surface on `YOUR_DOMAIN`. Every route needs a Discord login and checks guild membership.

Exactly one route is published to the internet (through nginx, as
`https://YOUR_EXISTING_DOMAIN/discord/interactions`). Everything else is loopback
only and has **no auth of its own** — that is the deployment's job, not this
service's, and proxying any other route publishes roster editing to the world.

## Public

| Method | Path | Purpose |
|---|---|---|
| POST | `/interactions` | Discord's Interactions Endpoint URL. Ed25519-verified; a bad or missing signature is **401**, which is what Discord requires before it will save the URL. Answers PING with PONG, button clicks with an ephemeral reply, and the **Limit** button with a modal. |

## Machine API (loopback only — never proxied)

| Method | Path | Purpose |
|---|---|---|
| GET | `/healthz` | Liveness, whether the Discord client and verifier are wired, and `gateway`: the gateway socket's `state` (`connected`, `connecting`, `down`, `disabled`), `since`, `last_connected_at`, `last_error`, `opens` and `abandoned_sessions`. Always 200 — the rest of the service works without the gateway, so a reader that cares about Discord's Interested button reads `gateway.state`. |
| GET | `/calendars/{token}.ics` | **Public** (the public vhost proxies it). A calendar feed: RFC 5545 iCalendar (`text/calendar`) of every event any of the feed's members is attending, waitlisted on or maybe for — not deleted, not cancelled, with a start, starting no more than 60 days ago — one `VEVENT` each, `UID` `discord-event-<id>@<site host>`, times in UTC, `SUMMARY` `<name> (<who>)` (`Kat & Slava`, `Kat, Slava waitlisted`), `DTEND` from `ends_at` or else two hours after the start, and the event page as `URL`; then the feed's hand-added entries starting no more than 60 days ago (`UID` `feed-entry-<id>@<site host>`, `SUMMARY` the title, a timed entry in UTC, an all-day one as `DTSTART;VALUE=DATE` with `DTEND;VALUE=DATE` the day after its last day). The token is the only key; an unknown one is a plain 404. 30 reads a minute per address (nginx's `X-Real-IP`), 429 past it. |
| GET | `/api/settings` | Every environment variable the service reads, as `servicesettings` describes it: key, variable, kind, value in force and where it came from. A secret shows only whether it is set. Read-only; `PUT` is not mounted. Under `/api/` so the public vhost refuses it. |
| GET | `/api/calendar-feeds` | Every calendar feed, without tokens: `{"calendar_feeds":[{id, name, members:[{discord_user_id, label}], created_at, token_rotated_at}]}`. |
| POST | `/api/calendar-feeds` | `{"name","members":[{"discord_user_id","label"}]}` makes a feed. **201** with the feed plus `token`, `path` (`/calendars/<token>.ics`) and `url` (the public link, when the service knows its web origin) — the only time the token is shown. 400 without a name, without members, with a member id that is not digits, without a label, or with a member twice. |
| DELETE | `/api/calendar-feeds/{id}` | Removes a feed; its link stops working. 204, 404 if none. |
| POST | `/api/calendar-feeds/{id}/rotate-token` | A new token for the feed, answered like creation; the old link stops working. |
| GET | `/api/calendar-feeds/{id}/entries` | The feed's hand-added entries, every one however old: `{"entries":[{id, feed_id, title, all_day, starts_at, ends_at, time_zone, start_date, end_date, location, notes, requested_by, created_at, updated_at}]}` (`starts_at`/`ends_at`/`time_zone` for a timed entry, `start_date`/`end_date` for an all-day one). 404 if no feed. |
| POST | `/api/calendar-feeds/{id}/entries` | `{"title","start","end","time_zone","all_day","location","notes","requested_by"}` adds an event that is no Discord event. Timed: `start` and `end` are wall-clock times in `time_zone` (`"2026-12-05T16:00"`, IANA zone), kept as UTC instants; `end` must be after `start`. All-day: `all_day: true`, `start` a date (`"2026-12-12"`), `end` the last day, included (optional, default `start`), no `time_zone`. 201 with the entry; 400 on anything missing or contradicting, an unknown field included; 404 if no feed. |
| PUT | `/api/calendar-feeds/{id}/entries/{entry_id}` | Replaces an entry with the same body as adding it. 200, 400, 404. |
| DELETE | `/api/calendar-feeds/{id}/entries/{entry_id}` | Removes an entry. 204, 404 if none. |
| GET | `/api/events?guild_id=&status=&limit=` | List rosters, newest first, with live counts. `limit` defaults to 100 and may be at most 500; more, a negative number or one that is not a whole number is a 400, never a shorter page. |
| POST | `/api/events` | Create a roster. `name`, `guild_id`, `channel_id` required. |
| GET | `/api/events/{id}` | One roster with `attending_count` and `waitlist_count`. |
| GET | `/api/discord-events/{ref}` | The same roster by its ref, `discord_event_000126`: the id as other stores cite it, so a journal timeline or a note can name an event and a chat draws it as a chip. Every event body carries its `ref`. kanban-store's entity-type registry holds the pattern and dash resolves chips through this route. Anything that is not a ref is 400; a deleted or missing event is 404. |
| GET | `/api/attendance?event_id=&discord_user_id=` | Who went: live attendance records, by date. `{"attendance":[{id, ref, event_id, event_ref, occurrence_starts_at, discord_user_id, display_name, basis, evidence, marked_by, marked_at, updated_at, removed_at}], "bases":[…]}`. A record means the person went; someone who did not go has none. |
| PUT | `/api/events/{id}/attendance/{userID}` | Record that someone went, or change what the record rests on: `{"basis","evidence","marked_by","display_name"?,"occurrence_starts_at"?}`. `basis` is `roster` (on the roster as going when it started; nothing says they stayed away), `evidence` (a photo, a phone's location, a message, named by id in `evidence`) or `confirmed` (they or an organizer who was there said so; say who in `evidence`). `marked_by` is who records it. `occurrence_starts_at` is the date's start, required for a repeating event and the event's start otherwise. A date still to come is 400. Answers the record. |
| GET | `/api/discord-attendance/{ref}` | One record by its ref, `discord_attendance_000001`, removed ones too; the chip route. |
| DELETE | `/api/discord-attendance/{ref}?actor=` | The record was wrong: they did not go. Kept with `removed_at` set; lists leave it out. **204**. |
| PATCH | `/api/events/{id}` | Partial update. Every field is optional; omitting one leaves it alone. `created_by` hands the event to another organizer (a Discord user id) and is logged in its history; only this route can change it. |
| DELETE | `/api/events/{id}` | Soft delete. Prefer `status: "cancelled"` if the record should stay visible. |
| GET · PUT · DELETE | `/api/events/{id}/potluck-sheet-import` | A one-off, offered on no page: copy an event's potluck sheet from a shared Google Sheet until it starts. `PUT {"csv_url":"https://docs.google.com/spreadsheets/d/<id>/export?format=csv"}` starts it; `GET` says when it last polled, its last error and the names on the sheet that fit nobody going, or several; `DELETE` stops it and keeps what it copied. The sheet needs a header row with NAME, DRINKS, FOOD and EXPLAIN. See `potlucksheetimport.go`. |
| POST | `/api/potluck-sheet-imports/poll` | Copy every such sheet whose event has not started. `{"changed": n}` is how many people's rows were copied. |
| GET | `/api/events/{id}/signups?include_withdrawn=` | The roster: attending first, then the waitlist in promotion order. |
| POST | `/api/events/{id}/signups` | Add someone by id. Goes through the same cap and waitlist as a click. |
| DELETE | `/api/events/{id}/signups/{userID}?actor=` | Remove someone. Promotes the next in line, same as a click. |
| POST | `/api/events/{id}/maybe` | Put someone on the Maybe list by id (`discord_user_id`, `display_name`), same as pressing Maybe. Moves someone going or waitlisted to Maybe. |
| GET | `/api/site-admins` | Site admins: `{"site_admins":[{"discord_user_id","added_at"}]}`. |
| PUT | `/api/site-admins/{userID}` | Make someone a site admin: they may see every event in every server the bot is in, member or not, and edit, end, cancel, create and name anywhere, whatever their Discord roles. Only this route grants it. |
| DELETE | `/api/site-admins/{userID}` | Take it away. 404 if they were not one. |
| GET | `/api/auto-reactions` | Every auto-reaction rule, on or off: `{"auto_reactions":[{"id","guild_id","guild_name","discord_user_id","member_display_name","emoji","enabled","reaction_count","last_reacted_at","last_error","last_error_at","created_at","updated_at"}]}`. The two names are for display, read from `bot_guilds` and `member_names`; `""` when unseen. |
| POST | `/api/auto-reactions` | `{"guild_id","discord_user_id","emoji","enabled"?,"member_display_name"?}` → 201 and the rule. The bot then reacts with `emoji` (unicode, or a custom one as `name:id`) to every message that person posts in that server, in any channel or thread it can see. `enabled` is true when left out; `member_display_name` is recorded in `member_names`. 400 for a missing field, an unknown field, an emoji that cannot be one, or a rule that already exists. dash carries this and the next five routes behind its login. |
| PATCH | `/api/auto-reactions/{id}` | `{"emoji"?,"enabled"?}`. A new emoji clears `last_error`. 404 if no such rule. |
| DELETE | `/api/auto-reactions/{id}` | Remove a rule. 204, or 404. |
| GET | `/api/presence-changes?guild_id=&discord_user_id=&after=&before=&limit=` | Recorded changes of members' Discord status, oldest first: `{"recording_enabled","presence_changes":[{"id","guild_id","discord_user_id","member_display_name","status","desktop_status","mobile_status","web_status","source","observed_at"}]}`. Every parameter is optional; `after` (included) and `before` (not) are unix seconds; `limit` is 1 to 5000, 500 when left out. `status` is Discord's word (`online`, `idle`, `dnd`, `offline`) and each `*_status` is that kind of client's, `""` when it is not connected. `source` is `presence_update` (the change as it happened) or `guild_snapshot` (found when the socket was opened fresh, so it happened some time before `observed_at`). `recording_enabled` is false, and the list holds only older rows, unless `DISCORD_PRESENCE_RECORDING_ENABLED` is true. 400 for a bad number. |
| GET | `/api/guilds/{guildID}/calendar-poster?from=2026-12&months=` | One server's calendar as an HTML page made to be printed to a picture (`art/render-calendar-poster.mjs`) and posted in Discord: the site's masthead with the server's name and the site's address, the server's repeating events listed once under **Every week**, then `months` month grids (1 to 3, default 2) from `from` (default the current month), in the default timezone. It shows no counts; canceled events and the later dates of repeating ones are left out of the grid, and no day is marked as today. Each event's picture of who is going heads its chip as on the page, loaded from `/api/events/{id}/picture.webp`, and the weekly events' pictures head their cards. 404 for a server the bot is not in, 400 for a bad month or count. |
| GET | `/api/events/{id}/picture.webp?v=` | An event's picture of who is going, the print `v` names or else the one printed last, for the poster's renderer, which has no login. 404 for an unknown event, one with pictures switched off, or one with no picture. |
| GET | `/api/guilds/{guildID}/presence?at=` | What each member of a server was at a moment (`at`, unix seconds; now when left out): `{"recording_enabled","at","members":[…]}`, one row per member, the same shape as above, being their last change up to then, most recent first. A member never seen has no row. |
| GET | `/api/guilds` | The servers the bot is in: `{"guilds":[{"id","name"}]}`, from `bot_guilds`. |
| GET | `/api/guilds/{guildID}/members/search?q=` | Members whose name starts with `q` (Discord's search), plus people this service knows whose name contains it: `{"members":[{"user_id","display_name","username","avatar_url"}]}`. 502 when Discord refuses. |
| GET | `/api/readable-names` | Every short name set: `{"readable_names":[{"discord_user_id","readable_name","updated_at"}]}`. |
| PUT | `/api/readable-names/{userID}` | Set the short name a person is shown by on Discord (`{"readable_name":"Matt"}`). Every surface that lists names uses it — the tables, Details, the forum post, the Discord event description, and the web pages, which show the Discord name behind it. |
| DELETE | `/api/readable-names/{userID}` | Remove it, so their display name shows again. 404 if none was set. |
| GET | `/api/events/{id}/history?limit=` | The append-only transition log. `limit` defaults to 500 and may be at most 1000; more, a negative number or one that is not a whole number is a 400. |
| POST | `/api/forum-posts/follow` | Make everyone going to an open or closed event follow its forum post (a thread member, as pressing Follow), reopening an archived post first, and record them in `forum_post_follows`. Getting a place does this by itself; this is for people who got one before it did. `{"followed":n,"failed":n}`; each failure is in the log. |
| POST | `/api/forum-posts/unfollow-due` | Take off each person this service made follow a post whose time is up: at once for someone who left or is no longer going, a day after the event ended or was canceled, a day after a repeating event's date rolled them off. An archived post is reopened for it and archived again. `{"removed":n,"failed":n}`. The scheduler calls it every five minutes. |
| POST | `/api/roster-notices` | DM each organizer who turned on roster notices the joins and leaves that have settled: a person's own changes, once they have left them alone for a minute, compared from where they started to where they ended. One DM per organizer per event, with a **Give … a place** button under each person who joined the waitlist and is still on it, and **Turn off**, which stops the presser's own notices for that event. Anyone who may no longer edit the event is taken off. `{"sent":n}`. The scheduler calls it every minute. |
| GET | `/api/dm-handoffs` | Every DM handoff, newest first: `{"dm_handoffs":[{id, discord_user_id, handled_by, reason, since, ended_at, created_at}]}`. |
| POST | `/api/dm-handoffs` | `{"discord_user_id","handled_by","reason","since"}` (since: unix seconds, 0 or absent for now). Hands one person's DMs to another service: while active, their DMs are not put with any event and get no 📨, and event pages leave out what they wrote from `since` on. `handled_by` names the record that answers them by its owner's id (an llm-bridge-server chat link). 201; 409 if one is already active for them; 400 without `discord_user_id` or `handled_by`. |
| POST | `/api/dm-replies/keep-attachments` | Keep the files on every reply that says it carried some but has none recorded — from before replies kept images, or whose recording failed: reads each message from Discord again for fresh links, keeps the images in file-store and notes the rest. `{"replies":[{reply_id, kept, noted, error?}]}`. Safe to repeat. |
| POST | `/api/dm-handoffs/{id}/end` | Ends a handoff: their DMs go with events again. What they wrote while it was active stays off event pages. 404 if not active. |
| POST | `/api/sync` | Pull native events from **every** server the bot is in and post a card for any new one, then look up everyone on a live event in Discord and record the name they go by now (`renamed` in the answer). What the scheduler job calls; names no guild, so adding a server needs no change. |
| POST | `/api/guilds/{guildID}/sync` | The same, for one guild. |
| PUT | `/api/guilds/{guildID}/channels` | Record the guild's board, past-events, reminder and new-events channels: `{"board_channel_id","past_channel_id","reminder_channel_id","new_events_channel_id"}`. Board is required; the others may be empty, and an empty reminder or new-events channel turns that off for the guild. A PUT is the whole value, so one that leaves out a channel clears it. Needs no table first. |
| POST | `/api/guilds/{guildID}/setup` | Make a server ready in one call: an **Events** category with `#events` (board and table), `#event-management`, `#event-forum` (tags added), `#past-events`, `#event-reminders` and `#new-events` — each reused if a channel of that name exists, created otherwise — then the row written, the forum adopted and both tables drawn. Runs by itself when the bot joins a server. Safe to repeat. |
| GET | `/api/guilds/{guildID}/channels` | The guild's row back: table, management and the three channels. |
| GET | `/api/guilds/{guildID}/editing` | The server's editing rule: `{"guild_id","editor_role_id","anyone_may_create","updated_at"}`. A server with none answers the default (`""`, `false`). |
| PUT | `/api/guilds/{guildID}/editing` | Replace it. Both `editor_role_id` (`""` for the default) and `anyone_may_create` are required; an unknown field, or a role that is not one of the server's, is **400**. |
| GET | `/api/avatars` | Everyone with avatars: `{"avatars":[{"discord_user_id","photo_file_id","photo_consented_at","chosen_drawing_id","updated_at"}]}`. `chosen_drawing_id` 0 shows none. |
| GET | `/api/avatars/{userID}` | `{"person":{…},"drawings":[{"id","format","drawing_code","request_id","created_at","kind","comment"}]}`, newest first. `format` is `character` (a whole poseable person, `art/CHARACTER.md`) or `portrait` (an older head-and-shoulders drawing). 404 when they have none. |
| GET | `/api/avatars/{userID}/image` | The chosen drawing's print, WebP. 404 when none is chosen. |
| PUT | `/api/avatars/{userID}` | `{"format","drawing_code","image_webp":"<base64>","full_body_webp":"<base64>","reason"}` — `full_body_webp` for a character only, required for one: add a drawing made outside the requests to their gallery and show it (the mascot's, for one). The reason goes in `avatar_updates`. Answers `{"drawing_id"}`. |
| POST | `/api/avatars/{userID}/requests` | `{"kind","base_drawing_id","comment","reason"}`: a drawing asked for on the person's behalf, `redraw_photo` or `edit_drawing` (never `new_photo`: only they upload). Held to one request at a time but not the daily limit; lands in their gallery unchosen. Answers `{"request_id"}`. |
| GET | `/api/avatar-requests/to-draw` | What `discord-character-drawer` should draw: requests waiting, and drawings started over an hour ago (their run is gone), oldest first, each with `kind`, `comment`, `has_photo` and, for `edit_drawing`, `base_drawing_code` and `base_drawing_format`. |
| POST | `/api/avatar-requests/{id}/started` | Claim a request. 409 unless it is waiting (or its drawing is over an hour old), so two drawers cannot both draw one. |
| GET | `/api/avatar-requests/{id}/photo` | The person's kept photo, relayed from file-store, **only while the request is being drawn** (409 otherwise; 404 when no photo is kept). |
| PUT | `/api/avatar-requests/{id}/drawing` | `{"format","drawing_code","image_webp":"<base64>","full_body_webp":"<base64>"}`: the finished drawing — a character, with its portrait and its whole body printed — added to their gallery, not shown until they choose it. WebP, at most 2 MB. 409 unless it is being drawn. Answers `{"drawing_id"}`. |
| POST | `/api/avatar-requests/{id}/failed` | `{"reason":"…"}`: the drawing did not come out. The page shows the reason. 409 unless it is being drawn. |
| GET | `/api/guilds/{guildID}/mascot` | The server's mascot: `{"guild_id","mascot_drawing_id","avatar_drawing_id","avatar_owner_id","format","set_by","set_at"}`. 404 when it shows the site's own. |
| GET | `/api/mascot-requests/to-draw` | Mascot drawings for `discord-character-drawer`, as `/api/avatar-requests/to-draw`, each with `guild_id`, `guild_name`, `requested_by`, `requested_at`, `kind` (`describe`, `from_photo`, `edit_drawing`), `comment`, `has_photo` and, for an edit, `base_drawing_code`. |
| POST | `/api/mascot-requests/{id}/started` · GET `…/photo` · PUT `…/drawing` · POST `…/failed` | As the avatar request routes. A finished drawing must be a `character`; the server's first becomes its mascot. The photo is purged from file-store once the drawing is saved or fails. |
| GET | `/api/event-pictures/due` | What `discord-event-picture-painter` should do: every event not over, with someone going who chose an avatar, whose stored picture does not show its scene and who is going now. `{"pictures":[{"event_id","people":[{"discord_user_id","drawing_code"}],"needs_scene","details":{"name","description","location","starts_at","ends_at","timezone","recurrence_rule"},"details_signature","scene_code","signature"}]}`. `needs_scene` asks for a scene written from `details` first — with `update_existing`, by changing the scene in `scene_code` only where it no longer fits the details or the scene format, since the event has one; and, with `request` (`kind`, `comment`, `requested_at`), as an organizer asked, a `change` starting from `scene_code`; otherwise print `scene_code` and send `signature` back. `stages` are the crowd sizes the scene gives fixed places for, from the event's limit (`eventPictureStages`: 6 or fewer → that one; up to 12 → half and all; else 5, 10, 20, 40 stopped at the limit). People are those going with a chosen avatar, in sign-up order, each with its `format`, then a `{"format":"background"}` stand-in for each of the rest going, at most the largest stage in all; an event nobody going has an avatar for is never due. A print already saved for the same scene and the same people — stand-ins counted, not named — is shown again, never repainted. A scene that failed is not asked for again for an hour; the old one is printed meanwhile. |
| PUT | `/api/events/{id}/scene` | `{"details_signature","scene_code","answered"}`: a scene written for the event (`art/SCENE.md`); `answered` is the `requested_at` of the organizer's request it was written for, which it clears, 0 for none. 409 when the details have changed since. Answers `{"signature"}`, the picture's to print it with. |
| POST | `/api/events/{id}/scene-failed` | `{"details_signature","reason","answered"}`: the scene did not come out; a request it answered is cleared and its failure shown. |
| PUT | `/api/events/{id}/picture` | `{"signature","image_webp":"<base64>"}`: a painted picture, an animated WebP loop, at most 6 MB. 409 when the signature no longer matches the scene and who is going; the next run paints it again. |
| POST | `/api/events/complete-finished` | Archive events whose time has passed and strip the buttons off their cards. Also runs on a five-minute ticker. |

## Browser surface (YOUR_DOMAIN — Discord login required)

| Method | Path | Purpose |
|---|---|---|
| GET | `/` | Every event in the servers you are in (every server, for a site admin), each with your place on it, **Join** or **Leave** while signups are open, and the picture of who is going. Every event opens. |
| GET | `/calendar?month=2026-12&months=` | The same events as month grids, Sunday first, laid out in the default timezone (`DISCORD_DEFAULT_TIMEZONE`) with every time printed in it and the zone named; narrowed by the saved server filter like `/`. An event sits on the day it starts. A repeating event still taking signups shows its current date with the roster's counts and the viewer's place, and its later dates from the rule, outlined, with neither. Canceled events are struck through and finished ones faded. An event's picture of who is going heads its chip on a day with two events or fewer, and always on the narrow list; a later date of a repeating event has none. `months` is 1 (default) to 3; a month that is not `YYYY-MM` or a bad count is a 400. Below 640px wide the grid is a list of the days that have events. |
| GET | `/login` · `/auth/callback` · POST `/logout` | Discord OAuth2, scopes `identify guilds`. |
| GET | `/art/{file}` · `/favicon.ico` | A drawing the pages show, or the tab icon (`static/art/`, painted by `art/render.mjs`). No login. |
| GET | `/fonts/{file}` | A web font, cut down to the characters the pages use, or its license (`static/fonts/`, built by `fonts/subset.sh`). No login. |
| GET · POST | `/events/new` | Create, with a real date picker and an IANA timezone. The form has the event page's **Add someone** picker: each picked `discord_user_id` (repeated), and `people_action` — `invite`, `attending` or `maybe` — is done once the event exists, exactly as on the event page, and the event page says what happened to each. |
| — | `/events/new` `pictures` | The create form offers `pictures=on` (a checkbox, on) with `pictures_offered=1`; unticked makes the event with pictures off. A create that does not offer it leaves them on. |
| GET | `/events/new/members?guild_id=&q=` | The create form's search: members of the server picked on the form, for someone who may create events there (403 otherwise). |
| GET | `/events/{id}` | For whoever may edit it, the event, its roster, invites and log (signups, edits and invites, newest first), with the fields as the edit form. For anyone else in its server, the members' page (`member.html`): details, Join/Leave, the potluck sheet and who is going. 403 outside the server. Every other `/events/{id}/…` route but the three below and Join/Leave is still a 404 to someone who may not edit. |
| POST | `/events/{id}/potluck/mine` | The viewer, if going, adds one thing: `category` (`food`, `drinks`, `supplies`, `other`) and `item` (at most 100 characters). |
| POST | `/events/{id}/potluck/mine/nothing` | The viewer, if going, is bringing nothing; their items come off. |
| POST | `/events/{id}/potluck/mine/remove` | The viewer takes one of their own rows off: `item_id`. Someone else's row is refused. |
| POST | `/events/{id}` | Save fields. **Only the fields the request carries change**; the page sends one field, or one group (starts, ends and timezone together), at a time. With `Accept: application/json` every event-page route answers `{"notice":…}` or `{"error":…}` instead of redirecting, and the page's script redraws in place. `waitlist` is `on` or `off`; `pictures` is `on` or `off` (off hides the picture of who is going and stops painting it, keeping the scene and every picture, inactive; on again shows them); `potluck` and `roles` are each `on` or `off`, apart from each other (off hides the sheet or the roles and keeps every row); `status` is honored if sent but the page no longer sends it. A failed save shows the page again with what was typed. |
| GET | `/events/{id}/edit` | 301 to `/events/{id}`, where the fields now are. |
| POST | `/events/{id}/signups` | Open or close signups — the management row's toggle, through the same function. |
| POST | `/events/{id}/cancel` | Cancel, as the management row's Cancel does: `confirm_name` must match the event's name (any case), and the native Discord event is deleted. |
| POST | `/events/{id}/roster/remove` | Take someone off; removal promotes the next in line. |
| POST | `/events/{id}/roster/add` | **Add now**: one or more `discord_user_id` (repeated) and `list`; `regular=on` (Going, repeating events) makes them regulars too (`attending`, `maybe` or `waitlisted`). Going ignores the limit; the waitlist is refused unless the event is full, counting everyone else going, and has a waitlist. Logged as `added` by `web:<organiser id>`, and they are told by DM (a channel mention if going and DMs are closed). Refuses an id that is not a member of the event's server; the name shown comes from that lookup. |
| POST | `/events/{id}/waitlist/move` | Move `discord_user_id` to place `to` in the waitlist, 1 at the front (past either end is that end). Ranks the whole line in `waitlist_rank`, logs `moved` by `web:<organiser id>`, and republishes the Discord copies. Messages nobody. |
| POST | `/events/{id}/message` | Message the people on the event: `body` (at most 1500 characters; may be empty when there are images), `image` (repeated, in a `multipart/form-data` form: up to 4 JPEG, PNG, GIF or WebP images, 8 MB in all, checked by their bytes, sent with the forum post or with each DM and listed in the log; anything else is refused before anything is sent), `via` (`forum` posts in the event's forum thread mentioning each of them, so they are pinged; `dm` sends each a DM), and `include_waitlisted` / `include_maybe` to reach those lists as well as going. **By DM, at most 2 per event in any 10 minutes**, whoever sends them; a send that reached nobody does not count. Forum posts are not limited. Recorded in `event_messages` and shown in the log. |
| POST | `/events/{id}/potluck/needs` | How many of each potluck category the event wants: `wanted_food`, `wanted_drinks`, `wanted_supplies`, `wanted_other`, each 0–99; empty or 0 asks for no number. The switch itself is `potluck=on|off` on `POST /events/{id}`. |
| POST | `/events/{id}/potluck/edit` | Change what an item says: `item_id`, `item`. Any item for whoever may edit the event; only their own for anyone else. Logged as the old wording taken off and the new added. |
| POST | `/events/{id}/organisers` | Make `discord_user_id` an organizer of this event (`organiser=true`), or take it back (`organiser=false`). For anyone who may edit it; an organizer may do on that event what its creator may, including this. The host cannot be made one. Logged. |
| POST | `/events/{id}/potluck/requests` · `/potluck/requests/remove` | Ask for something specific (`category`, `item` at most 100 characters, `wanted` 1–99 people, at most 25 requests), or stop asking (`request_id`; what people said they'd bring for it stays). Organizers only. |
| POST | `/events/{id}/potluck/requests/take` | The viewer, if going, brings the request `request_id`: an item in its category, named as asked. Refused once as many as want it have taken it, or if they already have. |
| POST | `/events/{id}/roles` · `/roles/remove` | Add a role to the event (`name`, `takes_place` `true` or `false`, true when left out,, at most 40 characters; `capacity`, empty or 0 for no cap; at most 5 roles), or take one off (`role_id`). Organizers only. Roles show only while the event's `roles=on`. |
| POST | `/events/{id}/roles/toggle` | The viewer, if going, takes the role `role_id`, or leaves it if they are in it. Refused when full or when the event's roles are off. From either event page. |
| POST | `/events/{id}/roles/put-in` · `/roles/take-out` | Put `discord_user_id` into the role `role_id`, or take them out of it, for whoever may edit the event. Put-in refuses someone not going, someone already in it, a full role (the cap holds; take someone out first) and an event whose roles are off or that is over; take-out refuses only someone not in it. Recorded as `joined_by` / `left_by` = `web:<organiser id>` and shown in the log. Messages nobody. |
| POST | `/events/{id}/roles/edit` | Change a role, for whoever may edit the event. **Only the fields the request carries change**: `emoji` (a standard emoji, or one of the server's own as `<:name:id>`, found in the server's list by id and stored with Discord's name for it; anything else is refused), `capacity` (empty or 0 for no cap; lowering it takes nobody out) and `takes_place` (`true` or `false`: whether the role counts toward Going). Each change is a row in `sheet_role_updates`, shown in the log. |
| POST | `/events/{id}/potluck/remove` | Take one row off the potluck sheet: `item_id`. |
| POST | `/events/{id}/potluck/nudge` | Ask everyone going who has not answered the potluck sheet. `via=dm` DMs each, with the What I'm bringing button, and counts as one message by DM against the limit above. `via=forum` posts once in the event's forum thread — the counts, what is still needed, who is bringing what by name, and who has not said as mentions — pinging only them, with What I'm bringing and Event page buttons; not limited, and it does not stand in for the DM a day before. Both are recorded in `event_messages`. |
| DELETE | `/api/events/{id}/regulars/{userID}` | Stops someone being a regular of a repeating event (`?actor=` names who asked, default `operator`): they keep the current date's place and are not put on the next one. 204; 404 if they are not a regular. |
| POST | `/events/{id}/regulars` | `discord_user_id` and `regular` (`true`/`false`). An organizer may name anyone; anyone else in the server only themselves (403 otherwise). An organizer making someone a regular puts them on the current date as going, past the limit if need be; someone making themselves one joins the current date as Join does (the waitlist when full). Stopping leaves this date alone. Repeating events only. |
| POST | `/events/{id}/holds/release` | Give back the place an invite held for `discord_user_id`; the next person waiting takes it and is messaged. The invite stands. |
| POST | `/events/{id}/invite` | `reserve=hold` keeps a place for each person until they answer, while places are free — past that, the invite is not sent and the notice says so; `reserve=past_limit` keeps nothing but lets their Join past the limit. **Send invite**: DMs each `discord_user_id` (repeated for several people; the notice says what happened to each) the event with its Join and Maybe buttons. Holds nothing. Refused while signups are not open, or if they are already going or waitlisted. Recorded in `event_invites` whether or not Discord delivered it; no channel mention when DMs are closed. |
| POST | `/events/{id}/roster-notices` | `on` (`true`/`false`): turn the viewer's own roster notices on or off. Turning them on sends a first DM at once and is refused if Discord will not deliver it. Each organizer chooses for themselves. |
| POST | `/events/{id}/roster/promote` | Give someone on the waitlist or the Maybe list a place, on the organizer's say-so: not checked against the limit, logged as `promoted` by `web:<organiser id>`, and they are told by DM. Anyone else is a notice, not a change. |
| GET | `/events/{id}/members?q=` | The add box's suggestions, up to 10: Discord's member search, which matches the **start** of a username, display name or nickname (listing members needs the privileged GUILD_MEMBERS intent, which this application does not have), then anyone seen in the server — on a roster, invited or a regular — whose recorded name or short name **contains** `q`, each looked up in Discord so it shows as they are now (anyone who has left is dropped, and a changed name is written back). Each with `on_roster` and `readable_name`. Editors only. |
| POST | `/events/{id}/publish` | Create a native Discord event linked to this roster. |
| POST | `/events/{id}/end` | End an underway event now: the same finishing as its end time passing, and the native Discord event is ended too. A recurring event ends this date and moves to its next. Offered on the page only while the event is underway. |
| GET · POST | `/names` | The names page, for site admins (every server the bot is in) and server owners (their own server): everyone going, maybe or waitlisted on any event there, each with a box for the short name they are shown by. POST `discord_user_id` and `readable_name` saves one; an empty name removes it. Anyone else's id is 403, and anyone who is neither gets a 404. |
| POST | `/events/{id}/picture/scene` | Ask for the event's scene again: `kind` `change` (the scene there is, changed as `comment` says; the comment is required) or `new` (a new scene, `comment` to go by, optional), at most 600 characters. Whoever may edit the event. The picture stays up until the new one is painted; the page shows the request waiting, or why it failed. |
| POST | `/events/{id}/join` · `/events/{id}/leave` | **Join** and **Leave** on the home page, for anyone in the event's server: the same as the Discord buttons, recorded as `joined_via = web` under the name Discord gives them in the server now (a 403 for anyone not in it). Redirects home with a notice, or back to the event's page when the form sends `back=event`. |
| POST | `/events/{id}/poll` | Send a Discord poll to the people on the event: `question` (at most 300 characters), `answer` (repeated, 2 to 10 after empty ones are dropped, at most 55 characters each), `duration_hours` (1 to 768, 24 when left out), `allow_multiselect` (`on`), and `via`, `include_waitlisted`, `include_maybe` as for a message. In the forum thread it is one poll mentioning each person; by DM each gets their own copy, and it counts as one message against the DM limit. Recorded in `event_messages` with its `event_polls` row and each copy. |
| GET | `/events/{id}/polls/{pollID}/results` | A poll's votes as a piece of the page, read from every copy in Discord and added up, for whoever may edit the event. 404 for a poll not on this event. |
| GET | `/events/{id}/forum-chat` | The event's forum thread as a piece of the page, read from Discord each time: the latest 50 messages oldest first, without the event card or Discord's join notices, mentions as names, images from Discord's CDN, polls with their votes and Discord's notice when one ends. For whoever may edit the event; 404 without a forum post, 502 when Discord refuses. |
| GET | `/events/{id}/replies/{replyID}/files/{position}` | An image someone sent back with a reply, from file-store, to whoever may edit the event; 404 for a file not kept, a reply not on this event or hidden by a DM handoff. `private` cache, `nosniff`. |
| GET | `/events/{id}/picture.webp?v=` | The picture of who is going, an animated loop — the saved print with signature `v`, or the last one painted — to anyone signed in who is in the event's server; 404 otherwise. The home page shows the last one painted while a new one is painted, and none once nobody going has an avatar. |
| GET | `/avatar` | Your avatar: every drawing made for you, which one shows, the last request and how it went, and the request form. Anyone signed in may open it; only a member of a server the bot is in may ask for drawings. While a drawing is under way the page's script asks `/avatar/status` every few seconds and adds the drawing when it is done. |
| GET | `/avatar/status` | `{"request":{…}}`: your newest request, for that script. 401 JSON when signed out. |
| POST | `/avatar/requests` | Multipart. `kind` is `new_photo` (with `photo`, JPEG, PNG or WebP by its bytes, at most 15 MB, and `consent=yes`, required; it replaces any kept photo), `redraw_photo` (from the kept photo) or `edit_drawing` (with `base_drawing_id`, one of yours, and a `comment`, required). `comment`, at most 600 characters, says how it should look. One request at a time; at most 6 per person in any 24 hours. |
| POST | `/avatar/choose` | `drawing_id`: show that drawing of yours beside your name; `0` shows none. |
| POST | `/avatar/drawings/delete` | `drawing_id`: delete one of your drawings. |
| POST | `/avatar/photo/delete` | Purge your kept photo from file-store. Drawings stay; changes to them still work. Refused while a drawing from the photo is under way. |
| POST | `/avatar/remove` | Purge the photo, then delete every drawing and request. |
| GET | `/avatar/drawings/{id}.webp` · `{id}-full.webp` | One of your own drawings, its portrait or a character's whole body; anyone else's is a 404. |
| GET | `/mascot?guild_id=` | A server's mascot: the current one, buttons that move the header's mascot as each reaction does, the server's mascot drawings, the request form, and the avatars its members show. For the server's owner or a site admin; 403 for anyone else. Without `guild_id`, the viewer's home server if they may set it, or the first they may. |
| GET | `/mascot/status?guild_id=` | `{"request":{…}}`: the server's newest mascot request, for the page's script. |
| POST | `/mascot/requests` | Multipart: `guild_id`; `kind` `describe` (with `comment`, required), `from_photo` (with `photo` and `consent=yes`) or `edit_drawing` (with `base_drawing_id`, one of the server's, and `comment`). One at a time per server; at most 6 per server in any 24 hours. |
| POST | `/mascot/choose` | `guild_id`, `source` `drawing` (one of the server's, `drawing_id`), `avatar` (the drawing a member of the server shows beside their name, `drawing_id`) or `site` (the site's own again). |
| POST | `/mascot/drawings/delete` | `guild_id`, `drawing_id`. If it was the mascot, the server shows the site's own. |
| GET | `/mascot/drawings/{id}.webp` · `{id}-full.webp` | One of a server's mascot drawings, to whoever may set its mascot; 404 otherwise. |
| GET | `/mascots/{guildID}/portrait.webp` · `full.webp` | A server's mascot, to anyone, no login; 404 when it has none. A page opened with `?mascot=<reaction>` (`hello`, `joined`, `waitlisted`, `left`, `created`, `poked`) moves the header's mascot; a web Join or Leave sends the browser home with `joined`, `waitlisted` or `left`, and a new event opens with `created`. |
| GET | `/avatars/{userID}.webp` | The drawing a person chose to show, to anyone, no login; 404 when none is chosen. Shown beside their name on the event pages, the names page and the header. |
| POST | `/preferences/home-server` | Save which server the home page and the calendar show (`guild_id`, `""` for every server), then go back to `next` — a path on this site; anything else, or none, is the home page. Kept per Discord user in `user_preferences`, so it holds across logins. |
| GET | `/names/members?guild_id=&q=` | The names page's search: members of one server where you may name people, each with the short name set for them. |

**Authorization.** The web pages show an event only to whoever may edit it; anyone else gets a 404. Editing needs `MANAGE_EVENTS` (or `ADMINISTRATOR`) in that guild, or having created the event — matched on `created_by`, the Discord user id, never on a name. Creating needs `CREATE_EVENTS`, `MANAGE_EVENTS` or `ADMINISTRATOR` (the web page used to want the last two only).

A site admin (`site_admins`, below) may do all of it in every server. A server can replace that with its own rule (`PUT /api/guilds/{guildID}/editing`, stored in `guild_editing_rules`). With an **editor role** set, an event is edited by its creator, anyone holding that role, or the server's owner — and `MANAGE_EVENTS` and `ADMINISTRATOR` no longer count there. With **anyone may create** set, every member may create. The same rule governs the Discord buttons and the web pages. In a server with an editor role, the web pages read the person's roles and the server's owner from Discord on each check rather than from the login, so taking the role away takes the right away at once.

## Status codes

| Code | Meaning |
|---|---|
| 400 | Malformed JSON, a non-integer id, or a field outside its vocabulary. The body names the accepted values. |
| 401 | `/interactions` only: the signature did not verify. |
| 404 | No such event, or no such signup on it. |
| 409 | The event is not open for signups. |
| 500 | Anything unmapped. The real error is in the body **and** the log — never a 200 with an empty body. |

## Vocabularies

Closed sets, defined in `vocabulary.go` and validated on write.

- **signup state** — `attending`, `waitlisted`, `withdrawn`. Un-marking
  Interested on Discord removes someone **however they joined**, matching Leave.
- **event status** — `open`, `closed`, `completed`, `cancelled`. When an event
  becomes `completed`, its card is reposted to `DISCORD_PAST_CHANNEL_ID` and the
  original deleted; `message_id` and `channel_id` follow it, because they mean
  "where this event's card is". `closed` means signups are shut on an event that has **not happened yet**; `completed` means it has. The web page collapses `completed` and `cancelled` into the archive and leaves `closed` in the live list.
- **transition action** — `joined`, `waitlisted`, `withdrew`, `promoted`, `rejoined`
- **actor** — `user` (they pressed the button), `promotion` (this service moved
  them), or an operator name from the API's `?actor=`

## Buttons on the signup card

| Button | custom_id | Who |
|---|---|---|
| Join | `signup:join:{id}` | anyone |
| Maybe | `signup:maybe:{id}` | anyone — on the #events table while signups are open. Holds no place; from going it gives the place up and promotes the next in line, from the waitlist it leaves the line. Join from Maybe is an ordinary join. |
| Leave | `signup:leave:{id}` | anyone |
| Edit | `signup:edit:{id}` | `MANAGE_EVENTS`, `ADMINISTRATOR`, or the event's creator — or the server's own rule, see **Authorization** |
| Create an event | `signup:create:0` | `CREATE_EVENTS`, `MANAGE_EVENTS` or `ADMINISTRATOR` — or anyone, where the server allows it |
| 🙋 *role* · *count* | `signup:potluck-role-{roleID}:{id}` | anyone going; one per role on the potluck sheet, in a second row on the card. Takes the role, or leaves it, and answers privately; a full role refuses. The same buttons in the What I'm bringing view are `signup:potluck-rolev-{roleID}:{id}` and edit the view. |
| 📌 Bring something that was asked for… | `signup:potluck-take:{id}` | a menu in the What I'm bringing view, of the open requests the viewer has not taken; picking one adds it as theirs and edits the view. The view's text leads with what is asked for, and each category's form shows that category's open requests as its example. |
| What I'm bringing | `signup:potluck:{id}` | anyone; only on an event with the potluck sheet on, and kept when signups close. Beside it on the forum card, a link button, **Event page**, to the members' page, where the whole sheet is. Opens a private view of the sheet. Its buttons — `signup:potluck-add-{food,drinks,supplies,other}:{id}` (each opens a one-line form, `signup:potluck-modal-{category}:{id}`), `signup:potluck-nothing:{id}` and `signup:potluck-clear:{id}` — work only for people going, and edit the view in place. The reminder DMs carry the same button. |

**Edit** and **Create an event** open the same five-field modal — Name, Starts,
Max attendees, Location, Description — prefilled when editing and empty when
creating. There is no end-time field, and `ApplyEventForm` deliberately omits
`EndsAt` from its patch: sending zero for a field the form never collected is
how an end time set on the web page would get silently wiped. Moving the
start moves an existing end with it, keeping the event's length, on every edit
surface: an end left behind a moved start is an event Discord refuses. Five is
Discord's hard ceiling on a modal, so description, recurrence and roles live on
the web page instead.

Times are read in the zone set by `DISCORD_DEFAULT_TIMEZONE`, which the form's
own label prints, and one parser reads them for both the modal and the web page
— `ParseEventTime`. It accepts a date, a time, or both, in any of:

    date   9/29 · 09/29 · 9/29/26 · 9/29/2026 · 2026-09-29 · sep 29 · 29 sep
           sept 29th · today · tomorrow · friday · fri
    time   5pm · 5 pm · 5:30pm · 5:30 · 14:30 · 1730 · 1330pm · noon · midnight

A date with no time is midnight. A time with no date is the next day that time
comes round. A date with no year is the next year it comes round, compared by
**day** and not by instant, so `9/2` typed on 2 September is today.

⚠️ **A time with no am/pm and an hour of 1–11 is read as PM.** This field only
schedules events and 5:30am is not one. The rule does not turn on a leading
zero — `09:00` is 21:00, exactly as `9:00` is — because two nearly identical
strings landing twelve hours apart is worse than one rule that is always
stated. Consequently `FormatEventTime` **always writes an explicit am/pm**: a
form prefilled with `09:00` would read back as 21:00, so opening an event and
saving it unchanged would move it. That pairing is the contract between the
parser and the renderer, and `TestEveryRenderedTimeSurvivesBeingReadBack` holds
it.

Whoever fills in the form is **put on their own roster** as they create it,
`joined_via = organiser` — they are going to their own event, and an organizer
who forgets to press Join leaves a card reading "0 places taken" under an event
they are running. It applies to the Discord form and the web form, and
deliberately not to an event imported from a native Discord one (its creator
made a Discord event, not a roster) nor to `POST /api/events` (`created_by`
there is whatever a script sent, and a script is not going).

`signup:capacity:{id}` is still accepted, because cards posted before the button
was widened are sitting in channels and their button must keep working.

Permission is checked on the press *and* on the submit, because they are
separate requests and nothing stops the second arriving alone.

Raising a limit promotes people off the waitlist in arrival order and messages
each of them. Lowering it promotes nobody and removes nobody.

That holds on **every** surface — the Discord form, the web page and
`PATCH /api/events/{id}` — because all three run the same edit path. That path
also republishes every copy of the event afterwards: the signup card, the table
row, the forum post, and the count in the native scheduled event's title.

## The consolidated table

**As many events per message as fit.** **Join · Leave · Details · Edit**, wrapped in a Components V2 container. Past
five it spills onto another message.

The line is exactly `{slots} · {title} · {location} · {time}`, in **one** text
component, with a divider between events. No heading, no event count, no note
about sorting — the rows already say all of it.

The time is `8/29 4pm`, formatted in the **event's own zone** rather than
Discord's `<t:…>` markup. That markup localises per reader — the right default
everywhere else — but expands to "August 29, 2026 4:00 PM" with no short form
on offer, and a table row is for glancing. Details still carries the localised
time. An uncapped event shows **no count at all**: a bare number next to
nothing read as nothing.

Five per page now that dividers cost a component each: container + 5×6 + 4
separators = 35 of the measured 40-component budget; six would need 42. The five-action-row limit that caps
an ordinary message does **not** apply under Components V2 — the total budget
replaces it, which is what makes six rows of buttons in one message possible.

Everything about one event is **one** text block. Splitting it into title,
description and time would cost three components each and cut the page from six
events to two — identical to read, a third as much held.

**The table sorts itself.** Every page is rewritten in place on each change, so
events move *between* pages while the messages stay where they are. A page is
only ever posted when the table grows past its current page count, and a new
message belongs at the bottom anyway. `signup:table-rebuild:0` is now a repair
tool for when the recorded messages and the channel disagree, not the way to
sort.

A closed event keeps Details and Edit and loses Join and Leave: a button that
cannot act is a trap, not an affordance.

## The management table

## Per-guild channels

Every channel this service posts into is recorded **per guild**, on the
`guild_tables` row: the event table and the management table (below), and
since 2026-09-04 the **board** (where cards go and what a native event's
description points at), **past-events** (where a finished event's line goes)
and **reminders** (where the hour-before and starting-now messages go); and
since 2026-09-24 **new-events** (where each event not yet in past-events keeps
a message of its own: its #events text as plain content, edited in place). Until
then the last three were one process-wide env var each, which made the
service single-guild in every way but the tables — a second server's cards,
past lines and reminders all landed in the first server's channels.

`PUT /api/guilds/{guildID}/channels` sets the three. A guild with no board
recorded refuses the Create form ("no board channel set up yet") rather than
posting somewhere else; a guild with no past channel keeps finished cards
where they are; a guild with no reminder channel is skipped by the reminder
tick and nothing is stamped, so setting it later starts reminding about
events that already exist.

`PUT /api/guilds/{guildID}/management {"channel_id"}` points the management
table at a channel and draws it. It is the event table drawn for organisers:
the same events, the same packing, with **Edit**, **Repeat**, **Close signups** /
**Reopen signups** (**Close waitlist** / **Reopen waitlist** while the event is
full, since then a new signup can only be waitlisted), **End** (only once the event has started) and **Cancel** on
each row instead of Join, Leave and Details, and **Create an event** on the last
page. That is five buttons, all one action row holds. End asks first, privately,
then does what the end time passing would do and ends the native Discord event
(starting it first if Discord never did, since Discord completes only an active
event); on a recurring event it ends this date and moves on. Cancel opens a confirm that asks for the
event's name typed back — it deletes the native Discord event and cannot be
undone, and that is the one gesture Discord offers that cannot happen by
accident. Close is reversible with the same button and is not cancel: the event
still happens, everyone on it stays, nobody new can join. Closed is a decision
Discord cannot represent — its event stays "scheduled" — so a native update
never reopens a closed event; only *completed* or *cancelled* from Discord
override a local status.
It hangs off the event table — `management_channel_id` on `guild_tables` — so
the call is a 404 until `PUT .../table` has been made. One trigger redraws both
tables, so they cannot show different rosters.

A row on either table is the thread link with the location beside it, then the
live count and who is going, then whoever is waiting:

    <#thread>  📍  in my butt
    2/10 👥 Twili Midna, Slava
    ⏳ Dan

**Details is read-only** — the roster, as a text input that is not required and
says so, because a modal cannot show read-only text any other way. Editing is
the management table's job.

## The personal dashboard

Gone, with the standing how-to message that carried its button (retired
2026-09-04: the how-to told people to press a Create button that had moved
to the management table). Nothing per-viewer is left on any channel
message; Details is the per-viewer surface and is opened from a row.

## Discussion threads

Every open event's signup card grows a public thread, named after the event and
seeded with one line saying what it is for. Created from `RefreshSignupMessage`
— the choke point every maintained card passes through — so events that predate
the feature grow a thread on their next activity, with no backfill pass to
write or forget. Idempotent via `thread_id`, which is stored even though Discord
gives a message thread the same id as its parent: a reposted card gets a new
message id while the old thread lives on.

When the event completes, the sweep archives the thread (not locked — a
late "how did it go?" reopens it, and locking would turn that into a
permission error).

## The forum surface

`PUT /api/guilds/{guildID}/forum {"channel_id"}` adopts a forum channel: the
managed tags (`open`, `full`, `finished`, `cancelled` — the last two moderated,
since they state facts this service asserts) are created if missing, matched by
name once, and joined by id ever after. Every live event then gets a post.

A forum post is a thread whose required first message **shares the thread's
id**. That message is `RenderSignupMessage` verbatim — the same card and the
same button custom_ids as the board, so one handler serves both surfaces. The
post's title carries the count at the end (`Games — 8/29 4pm [3/8]`), renamed
at most every ten minutes, or `[Full]` at the front the moment it fills — and
its tag flips with the roster; the sweep tags `finished` and archives.

⚠️ Discord rate-limits **thread renames** to roughly two per ten minutes per
thread — far harder than message edits. Under signup churn the title badge may
lag; the card inside stays current. Every rename also leaves a *"changed the
title"* system message in the post, and those **cannot be deleted by anyone**
(`403 code 50021`, measured 2026-09-03) — the count in the title is judged
worth them, and the throttle is what keeps them to a few.

⚠️ The `finished` and `cancelled` tags are **moderated**, and applying a
moderated tag needs **Manage Threads** on the forum channel for the bot's
role. Without it the PATCH is `403 code 50001 Missing Access` — measured, the
same PATCH with the `open` tag succeeds — and a finished event's post stays
tagged `open` and unarchived. The log names the permission to grant. There is
no moving a post to another forum: Discord has no API for it.

⚠️ `429 code 30046` — "Maximum number of edits to messages older than 1 hour
reached" — exists, and **is not what its name suggests**. Measured 2026-09-02
against a message 196 hours old: **120 consecutive edits, one every ten seconds,
over twenty minutes, zero failures.** Discord documents none of this; the
clarification request (discord/discord-api-docs#4413) has been unanswered since
2022, and every third-party write-up repeats "a handful of edits per hour",
which is wrong by roughly two orders of magnitude.

Both times this service hit it, the write was part of a burst that rewrote the
table and several cards together — so the budget is far likelier to be
per-channel or shared than per-message-age. An hourly delete-and-repost of the
table was tried as a workaround and **removed**: it moved the table to the
bottom of the channel every hour to dodge something age-based, and age is
demonstrably not the limit. What actually reduces the pressure is
`published_signature`, which skips writes that would change nothing.

## The ✅ reaction

React ✅ on a forum post to join; remove it to leave. The forum's
`default_reaction_emoji` makes ✅ a click target on the **list view**, so
joining needs neither opening the post nor scrolling past its discussion.

The "only this emoji" restriction is permissions, not filtering: the channel
denies `ADD_REACTIONS` to `@everyone`, and a denied user can still click a
reaction that already exists — so the bot seeds ✅ on every post and that seed
is the only reaction there is. The bot's own role carries a counter-allow,
because a channel deny on `@everyone` binds the bot too (measured: the seeding
403'd until the allow was added).

Removing ✅ leaves **however the person joined**, matching the Interested rule.
Leaving by any other door clears the person's ✅ (needs `MANAGE_MESSAGES`), so
the reaction stays truthful; the bot's own removals echo back through the
gateway, land on an already-withdrawn row, and no-op — that is what breaks the
loop. A reaction carries no interaction token, so a waitlisted clicker is told
by DM, with the card as fallback.

## Native-event reconciliation

The sync's reconcile pass keeps this store and Discord's event list from
drifting, in both directions, within one sync interval:

| Local | Native | Action |
|---|---|---|
| live, unlinked, starts in the future | — | publish |
| live | **gone** (direct GET 404) | cancel locally, everywhere |
| live | CANCELED | cancel locally |
| live | COMPLETED | left to the time sweep, which owns completion |
| cancelled | still listed | delete the native event |
| live | name, description, times or place differ | per field: Discord moved away from what we last wrote → an edit made in Discord, taken through the edit path (actor `discord-event-screen`); Discord still holds what we wrote → ours has not reached it, push ours |

Absence from the LIST endpoint proves nothing — completed events drop out of it
too — so a missing id is checked with a direct GET, where a 404 is unambiguous.
The gateway's GUILD_SCHEDULED_EVENT_DELETE handler does the same cancellation
instantly; the poll is the backstop for socket downtime. Deleting a native
event is how a person cancels in Discord's own UI, and it now means that here
too.

## The native event's title, and the forum post's

Both carry the count — at the **end**, as `[3/8]` — and both are **renames**,
which Discord rate-limits to about two per ten minutes per thread. So the count
is renamed at most **every ten minutes**, and the live number lives on the card
and the table row meanwhile, which are message edits and have no such limit.

Two changes rename at once, because they are rare and they are what a reader
most needs: becoming **Full**, which replaces the count with `[Full]` at the
**front**, and a rename by the organizer. Everything else waits its ten
minutes — the count moving, a **moved date**, and **ceasing to be Full**. The
last is deliberate: a place that opens is usually taken within minutes, and a
title that says open after the place has gone sends people to a waitlist they
were told did not exist; `[Full]` for ten minutes after someone leaves is the
smaller lie. Ten and not five because one count rename every five plus one
fill in the same window is three, which is a 429 and the writer asleep for as
long as Discord says, with every change to that event queued behind it.

    Board game night — 8/29 4pm [3/8]           capped, room left
    [Full] Board game night — 8/29 4pm          capped, no room
    Open house — 8/29 4pm                       no limit

`title_written_at`, `native_title_written` and `forum_title_written` on the
event row are what makes the decision possible; `titleRenameDue` is the whole
of it, and reads both records — the native pair says whether the name changed,
the forum pair (which carries the date) whether anything a forum reader sees
did. A due-but-throttled rename is picked up by the minute sweep, which wakes
an event for that alone even when nothing else about it has changed.

Every form this service has ever written — `[3/8]` at the front, `· 8 places` at
the end — is still stripped on import, or a name read back would round-trip and
grow a decoration per publish.

## Conventions

- **Capacity `0` means unlimited**, matching Discord's own convention for
  channel `user_limit` and invite `max_uses`. It does not mean "unset".
- **Snowflakes are text**, never JSON numbers — a 64-bit id does not survive a
  round trip through a double.
- **`discord_scheduled_event_id` is a link, not a source.** Discord's Interested
  count will disagree with this roster and there is no way to make it agree.

## Recurrence

Stored as an RFC 5545 RRULE and **sent to Discord** on every publish — until
2026-09-03 it was stored, displayed, and never sent. What is understood is
exactly what Discord's own form can make, from its documented business rules:
`daily` (every day, or one of the six weekday sets Discord allows — `weekdays`
is Mon–Fri), `weekly` on one day, `every 2 weeks`, `monthly` on the nth
weekday, `yearly` on one date, and `never`, each taking its day, week or date
from the event's start **in its own zone**. `never` sends `recurrence_rule:
null`, which is how Discord stops repeating. **Anything else is refused at
write time** — an interval over two, several days on a weekly rule, `COUNT`,
`UNTIL`, a daily set Discord does not know — so a rule nothing can describe,
send or roll is never stored, and no surface ever shows an RRULE. Until
2026-09-04 an event made "every day" in Discord's form came in as
`FREQ=DAILY` that nothing understood, and the table showed it raw beside
"weekly". An imported rule takes the server's default zone, not UTC: a
Friday-evening Los Angeles event worked out in UTC is a Saturday.

Discord reads a rule's weekday, week of the month and date **in UTC** —
measured 2026-10-20: Discord's own form made a Wednesday 11:45pm Los Angeles
event `by_weekday: [3]`, Thursday. The store keeps the rule in the event's
zone, so the days move between the two at the edge: the import shifts them
into the zone, and every publish shifts them back to UTC
(`moveRuleDays`). Until then they crossed unchanged, and an evening event
west of Greenwich rolled onto the next day.

A recurring event is **one row**, the way Discord holds it as one scheduled
event, and it is never completed by the sweep. When an occurrence ends — its
end time passes, or start + 6 h with no end — the row **rolls forward**
(`Store.RollOverOccurrence`): the start and end move to the next date the rule
gives, keeping the run time; status goes back to `open`; **everyone on the
roster is withdrawn** (actor `recurrence` in `signup_updates`), their roles
revoked and their ✅ cleared; the reminder stamps clear so the next date gets
its own; and the occurrence that ran leaves its line in past events. The
roster does not carry over, deliberately — a capped weekly event that kept
last week's people would be full forever after the first week.

Discord does the same to its own copy — measured 2026-09-03: a weekly probe
kept its id and its `scheduled_start_time` moved a week on within a minute of
the occurrence ending — so the import treats a native start that moved
**forward past an occurrence that had ended** as the same rollover, with
Discord's date, and whichever of the sweep or the import notices first does
the whole job. A moved date that has not happened yet is an organizer's edit
and resets nothing.

There is **no series end**: Discord accepts neither `COUNT` nor `UNTIL` from
a client, so none is offered. The Repeat form's second field is how long
each occurrence lasts — `30 mins`, `4 hours`, `3:30`, `60m`, `4h30m`, `1 day`,
`1.5h`; blank for no set length — and the end follows from the start. A bare
number is refused, since it could be hours or minutes. To stop a series, set it to `never`.
Every surface that shows the event says it repeats — `🔁 weekly`, `🔁 every 2
weeks`, `🔁 monthly` — on the table row, the card, Details and the web pages;
the forum title does not, because that would be a rename.

Every event has a start: `CreateEvent` refuses `starts_at = 0` and a PATCH
cannot clear it, so "is it over" always has an answer.
