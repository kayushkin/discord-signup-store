package discordsignup

import (
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// webEvent loads an event for whoever may edit it, or writes the response
// and returns nil: anyone else gets a 404, so the organizers' routes do not
// say which ids are in use.
func (s *Server) webEvent(w http.ResponseWriter, r *http.Request, session *WebSession) (*Event, bool) {
	ev, canManage := s.webEventForMember(w, r, session)
	if ev == nil {
		return nil, false
	}
	if !canManage {
		http.NotFound(w, r)
		return nil, false
	}
	return ev, canManage
}

// webEventForMember loads an event for anyone in its server, and whether
// they may edit it, or writes the response and returns nil.
func (s *Server) webEventForMember(w http.ResponseWriter, r *http.Request, session *WebSession) (*Event, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		http.Error(w, "id must be an integer", http.StatusBadRequest)
		return nil, false
	}
	ev, err := s.store.GetEvent(id)
	if errors.Is(err, ErrNotFound) {
		http.NotFound(w, r)
		return nil, false
	}
	if err != nil {
		log.Printf("[discord-signup] load event %d: %v", id, err)
		http.Error(w, "could not load that event", http.StatusInternalServerError)
		return nil, false
	}
	// Membership is the read gate. Someone who is not in the server has no
	// business seeing who signed up for its events.
	if viewable, err := s.mayViewGuild(session, ev.GuildID); err != nil || !viewable {
		http.Error(w, "that event is in a server you are not in", http.StatusForbidden)
		return nil, false
	}
	canManage, err := s.mayEditEvent(session.editActor(ev.GuildID), ev)
	if err != nil {
		log.Printf("[discord-signup] check edit rights on event %d for %s: %v", ev.ID, session.DiscordUserID, err)
		http.Error(w, "could not check whether you may edit this event: "+err.Error(), http.StatusBadGateway)
		return nil, false
	}
	return ev, canManage
}

// handleWebEventDetail shows one event: to whoever may edit it, its fields
// as the edit form, its roster, the tools for adding people, and its log;
// to anyone else in its server, the members' page.
func (s *Server) handleWebEventDetail(w http.ResponseWriter, r *http.Request) {
	session := s.requireSession(w, r)
	if session == nil {
		return
	}
	ev, canManage := s.webEventForMember(w, r, session)
	if ev == nil {
		return
	}
	if !canManage {
		s.renderMemberEventPage(w, session, ev, r.URL.Query().Get("notice"))
		return
	}
	s.renderEventPage(w, session, ev, canManage, nil, r.URL.Query().Get("notice"), "")
}

// eventFormValues are the edit fields as the page shows them: text, because
// a form that failed to save shows back what was typed, not what was stored.
type eventFormValues struct {
	Name, Description, StartsAt, EndsAt, Timezone, Capacity, Location string
	RecurrenceRule, AttendingRoleID, WaitlistRoleID                   string
	WaitlistDisabled                                                  bool
}

func eventFormFromEvent(ev *Event) eventFormValues {
	zone := ev.Timezone
	if zone == "" {
		zone = "UTC"
	}
	return eventFormValues{
		Name: ev.Name, Description: ev.Description,
		StartsAt: FormatEventTime(ev.StartsAt, zone), EndsAt: FormatEventTime(ev.EndsAt, zone),
		Timezone: zone, Capacity: strconv.Itoa(ev.Capacity), Location: ev.Location,
		RecurrenceRule: ev.RecurrenceRule, AttendingRoleID: ev.AttendingRoleID,
		WaitlistRoleID: ev.WaitlistRoleID, WaitlistDisabled: ev.WaitlistDisabled,
	}
}

func eventFormFromRequest(r *http.Request, ev *Event) eventFormValues {
	values := eventFormFromEvent(ev)
	values.Name, values.Description = r.FormValue("name"), r.FormValue("description")
	values.StartsAt, values.EndsAt = r.FormValue("starts_at"), r.FormValue("ends_at")
	values.Timezone, values.Capacity = r.FormValue("timezone"), r.FormValue("capacity")
	values.Location, values.RecurrenceRule = r.FormValue("location"), r.FormValue("recurrence_rule")
	values.AttendingRoleID, values.WaitlistRoleID = r.FormValue("attending_role_id"), r.FormValue("waitlist_role_id")
	if r.Form.Has("waitlist") {
		values.WaitlistDisabled = r.FormValue("waitlist") == "off"
	}
	return values
}

// renderEventPage draws the event page. submitted is the edit form as typed
// when saving it failed, nil otherwise.
func (s *Server) renderEventPage(w http.ResponseWriter, session *WebSession, ev *Event, canManage bool,
	submitted *eventFormValues, notice, errorText string) {
	// Before reading the lists, so they render names rather than snowflakes.
	s.backfillDisplayNames(ev)
	var problems []string
	if errorText != "" {
		problems = append(problems, errorText)
	}
	roster, err := s.store.Roster(ev.ID, false)
	if err != nil {
		log.Printf("[discord-signup] roster %d: %v", ev.ID, err)
		problems = append(problems, "Could not read the roster: "+err.Error())
	}
	signupUpdates, err := s.store.History(ev.ID, 1000)
	if err != nil {
		log.Printf("[discord-signup] history %d: %v", ev.ID, err)
		problems = append(problems, "Could not read the signup history: "+err.Error())
	}
	edits, err := s.store.EventUpdates(ev.ID)
	if err != nil {
		log.Printf("[discord-signup] event updates %d: %v", ev.ID, err)
		problems = append(problems, "Could not read the edit history: "+err.Error())
	}
	messages, err := s.store.Messages(ev.ID)
	if err != nil {
		log.Printf("[discord-signup] messages %d: %v", ev.ID, err)
		problems = append(problems, "Could not read the messages: "+err.Error())
	}
	regulars, err := s.store.Regulars(ev.ID)
	if err != nil {
		log.Printf("[discord-signup] regulars %d: %v", ev.ID, err)
		problems = append(problems, "Could not read the regulars: "+err.Error())
	}
	potluckRows, err := s.store.PotluckHistory(ev.ID)
	if err != nil {
		log.Printf("[discord-signup] potluck history %d: %v", ev.ID, err)
		problems = append(problems, "Could not read the potluck history: "+err.Error())
	}
	potluckReminders, err := s.store.PotluckReminderHistory(ev.ID)
	if err != nil {
		log.Printf("[discord-signup] potluck reminder history %d: %v", ev.ID, err)
		problems = append(problems, "Could not read the potluck reminders: "+err.Error())
	}
	organizers, err := s.store.EventOrganisers(ev.ID)
	if err != nil {
		log.Printf("[discord-signup] organizers %d: %v", ev.ID, err)
		problems = append(problems, "Could not read the organizers: "+err.Error())
	}
	requestHistory, err := s.store.PotluckRequestHistory(ev.ID)
	if err != nil {
		log.Printf("[discord-signup] potluck request history %d: %v", ev.ID, err)
		problems = append(problems, "Could not read the potluck requests: "+err.Error())
	}
	roleHistory, err := s.store.SheetRoleHistory(ev.ID)
	if err != nil {
		log.Printf("[discord-signup] sheet role history %d: %v", ev.ID, err)
		problems = append(problems, "Could not read the potluck roles: "+err.Error())
	}
	invites, err := s.store.Invites(ev.ID)
	if err != nil {
		log.Printf("[discord-signup] invites %d: %v", ev.ID, err)
		problems = append(problems, "Could not read the invites: "+err.Error())
	}

	actors := []string{}
	editsNameRoles := false
	for _, u := range signupUpdates {
		actors = append(actors, u.Actor)
	}
	for _, u := range edits {
		actors = append(actors, u.Actor)
		switch u.Field {
		case "created_by":
			// A host is recorded as a bare id, which names like an actor.
			actors = append(actors, u.FromValue, u.ToValue)
		case "attending_role_id", "waitlist_role_id":
			editsNameRoles = true
		}
	}
	for _, inv := range invites {
		actors = append(actors, inv.InvitedBy, inv.HoldEndedBy)
	}
	for _, p := range regulars {
		actors = append(actors, p.AddedBy, p.EndedBy)
	}
	for _, m := range messages {
		actors = append(actors, m.SentBy)
	}
	for _, h := range potluckRows {
		actors = append(actors, h.RemovedBy)
	}
	for _, h := range roleHistory {
		actors = append(actors, h.By, h.RemovedBy, h.JoinedBy)
	}
	for _, h := range requestHistory {
		actors = append(actors, h.CreatedBy, h.RemovedBy)
	}
	for _, o := range organizers {
		actors = append(actors, o.AddedBy, o.RemovedBy)
	}
	avatars, avatarsErr := s.store.ChosenAvatarUserIDs()
	if avatarsErr != nil {
		log.Printf("[discord-signup] chosen avatars: %v", avatarsErr)
	}
	names := eventLogNames{actors: s.historyActorNames(ev.GuildID, actors), people: map[string]actorName{},
		roles: map[string]string{}, avatars: avatars}
	for actor, name := range names.actors {
		if snowflake.MatchString(actor) {
			names.people[actor] = name
		}
	}
	if editsNameRoles && s.discord != nil {
		// Every role, not only the ones the bot can grant: a role in the log
		// may be one it could grant once.
		if roles, err := s.discord.ListGuildRoles(ev.GuildID); err != nil {
			log.Printf("[discord-signup] name roles in %s: %v", ev.GuildID, err)
		} else {
			for _, role := range roles {
				names.roles[role.ID] = role.Name
			}
		}
	}

	data := pageData{
		Title: ev.Name, Session: session, Event: ev, Roster: roster, Invites: invites,
		EventLog: buildEventLog(signupUpdates, edits, invites, regulars, messages,
			potluckLog{rows: potluckRows, reminders: potluckReminders, roles: roleHistory, requests: requestHistory},
			organizers, names),
		CanManage:         canManage,
		EventUnderway:     eventIsUnderway(ev),
		EventFull:         eventIsFull(ev),
		PlaceFreesOnLeave: ev.Capacity > 0 && ev.WaitlistCount > 0 && ev.AttendingCount+ev.HeldCount <= ev.Capacity,
		FreePlaces:        max(0, ev.Capacity-ev.AttendingCount-ev.HeldCount),
		HoldOutcomeWords:  holdOutcomeWords,
		DiscordEventURL:   DiscordEventURL(ev.GuildID, ev.DiscordScheduledEventID),
		Notice:            notice,
		Error:             strings.Join(problems, " "),
	}
	var unanswered []string
	for _, inv := range invites {
		if inv.CurrentState == "" {
			unanswered = append(unanswered, inv.DiscordUserID)
		}
	}
	data.InvitedIDs = strings.Join(unanswered, " ")
	if canManage {
		if data.Replies, err = s.store.DMReplies(ev.ID); err != nil {
			log.Printf("[discord-signup] dm replies %d: %v", ev.ID, err)
			data.Error = strings.TrimSpace(data.Error + " Could not read the replies: " + err.Error())
		}
		if data.RosterWatch, err = s.store.RosterWatcherFor(ev.ID, session.DiscordUserID); err != nil {
			log.Printf("[discord-signup] roster watch %d for %s: %v", ev.ID, session.DiscordUserID, err)
			data.Error = strings.TrimSpace(data.Error + " Could not read whether you get roster notices: " + err.Error())
		}
	}
	data.MessagesLeft, data.MessagesNextAt = messageAllowance(messages, now())
	data.MessageLimit, data.MessageWindowMinutes, data.MessageBodyLimit = messageLimit, int(messageWindow/time.Minute), messageBodyLimit
	data.MessageImagesMaximumCount, data.MessageImagesMaximumBytes = messageImagesMaximumCount, messageImagesMaximumBytes
	data.MessageImagesMaximumMegabytes = messageImagesMaximumBytes >> 20
	for i := len(messages) - 1; i >= 0; i-- {
		if messages[i].Poll != nil && messages[i].Status != messageFailed {
			data.Polls = append(data.Polls, messages[i])
		}
	}
	data.PollQuestionMaximumCharacters, data.PollAnswerMaximumCharacters = pollQuestionMaximumCharacters, pollAnswerMaximumCharacters
	data.PollAnswersMaximum, data.PollDurationMaximumHours, data.PollDurationDefaultHours = pollAnswersMaximum, pollDurationMaximumHours, pollDurationDefaultHours
	data.AvatarUserIDs = avatars
	if data.EventPicture, err = s.eventPicturePanelOf(ev); err != nil {
		log.Printf("[discord-signup] event picture %d: %v", ev.ID, err)
		data.Error = strings.TrimSpace(data.Error + " Could not read the picture of who is going: " + err.Error())
	}
	if avatarsErr != nil {
		data.Error = strings.TrimSpace(data.Error + " Could not read who has an avatar: " + avatarsErr.Error())
	}
	data.RegularIDs = map[string]bool{}
	going := map[string]bool{}
	for _, sg := range roster {
		if sg.State == StateAttending {
			going[sg.DiscordUserID] = true
		}
	}
	for _, p := range regulars {
		if p.EndedAt != 0 {
			continue
		}
		data.RegularIDs[p.DiscordUserID] = true
		if !going[p.DiscordUserID] {
			data.RegularsAway = append(data.RegularsAway, p)
		}
	}
	for _, sg := range roster {
		switch sg.State {
		case StateAttending:
			data.Going = append(data.Going, sg)
		case StateWaitlisted:
			data.Waiting = append(data.Waiting, sg)
		case StateMaybe:
			data.Maybes = append(data.Maybes, sg)
		}
	}
	data.OrganiserIDs = organizerIDsOf(ev, organizers)
	data.Roles = sheetRolesPageOf(ev, data.Going, append(append([]Signup{}, data.Waiting...), data.Maybes...), session.DiscordUserID)
	if data.Roles != nil && len(data.Roles.Roles) > 0 {
		data.RoleEmojiPicker = s.roleEmojiPickerFor(ev.GuildID)
	}
	if data.Potluck, err = s.potluckPageOf(ev, data.Going, session.DiscordUserID, true); err != nil {
		log.Printf("[discord-signup] potluck page %d: %v", ev.ID, err)
		data.Error = strings.TrimSpace(data.Error + " Could not read the potluck sheet: " + err.Error())
	}
	if canManage {
		data.Form = eventFormFromEvent(ev)
		if submitted != nil {
			data.Form = *submitted
		}
	}
	s.render(w, "detail.html", data)
}

// handleWebEditForm is where the edit form used to be. The fields are on the
// event page now; an old link or bookmark lands there.
func (s *Server) handleWebEditForm(w http.ResponseWriter, r *http.Request) {
	http.Redirect(w, r, "/events/"+r.PathValue("id"), http.StatusMovedPermanently)
}

// handleWebUpdateEvent saves the event page's fields.
func (s *Server) handleWebUpdateEvent(w http.ResponseWriter, r *http.Request) {
	session := s.requireSession(w, r)
	if session == nil {
		return
	}
	ev, canManage := s.webEvent(w, r, session)
	if ev == nil {
		return
	}
	if !canManage {
		http.Error(w, "you cannot edit this event", http.StatusForbidden)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "malformed form", http.StatusBadRequest)
		return
	}
	submitted := eventFormFromRequest(r, ev)
	failed := func(err error) {
		if wantsJSON(r) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": plainError(err)})
			return
		}
		s.renderEventPage(w, session, ev, true, &submitted, "", "Not saved: "+plainError(err))
	}
	// The page edits one field, or one group of fields, at a time, so only
	// what the request carries is changed. A field it leaves out is left
	// alone, never cleared.
	var patch EventPatch
	for field, target := range map[string]**string{
		"name": &patch.Name, "description": &patch.Description, "location": &patch.Location,
		"recurrence_rule": &patch.RecurrenceRule, "attending_role_id": &patch.AttendingRoleID,
		"waitlist_role_id": &patch.WaitlistRoleID,
		// Status has its own switch on the page; an old tab's form still sends it.
		"status": &patch.Status,
	} {
		if r.Form.Has(field) {
			*target = strPtr(r.FormValue(field))
		}
	}
	// The times are read in the zone, so the three travel together: a new
	// zone re-reads the times sent with it, and a time sent alone is read in
	// the event's own zone.
	if r.Form.Has("starts_at") || r.Form.Has("ends_at") || r.Form.Has("timezone") {
		zone := submitted.Timezone
		if r.Form.Has("timezone") {
			zone = strings.TrimSpace(r.FormValue("timezone"))
			patch.Timezone = &zone
		}
		if r.Form.Has("starts_at") {
			starts, err := ParseEventTime(r.FormValue("starts_at"), zone)
			if err != nil {
				failed(err)
				return
			}
			if err := requireStartTime(starts); err != nil {
				failed(err)
				return
			}
			if err := refuseStartInThePast(starts, ev.StartsAt, zone); err != nil {
				failed(err)
				return
			}
			patch.StartsAt = &starts
		}
		if r.Form.Has("ends_at") {
			ends, err := ParseEventTime(r.FormValue("ends_at"), zone)
			if err != nil {
				failed(err)
				return
			}
			patch.EndsAt = &ends
		}
	}
	if r.Form.Has("capacity") {
		capacity := 0
		if text := strings.TrimSpace(r.FormValue("capacity")); text != "" {
			var err error
			if capacity, err = strconv.Atoi(text); err != nil {
				failed(fmt.Errorf("%w: the limit must be a whole number, or 0 for no limit", ErrInvalidEvent))
				return
			}
		}
		patch.Capacity = &capacity
	}
	if r.Form.Has("waitlist") {
		patch.WaitlistDisabled = &submitted.WaitlistDisabled
	}
	if r.Form.Has("pictures") {
		off := r.FormValue("pictures") == "off"
		patch.PicturesDisabled = &off
	}
	if r.Form.Has("potluck") {
		on := r.FormValue("potluck") == "on"
		patch.PotluckEnabled = &on
	}
	if r.Form.Has("roles") {
		on := r.FormValue("roles") == "on"
		patch.RolesEnabled = &on
	}
	// Raising the limit here does exactly what raising it from Discord does,
	// because it is now the same function rather than a second copy of the
	// rule. The copy is what went wrong: it promoted people and redrew the
	// card, and never pushed the native scheduled event, so a name or a limit
	// changed on this page left Discord's own title stale until the next
	// signup happened to push it.
	_, promoted, err := s.applyEventEdit(ev, patch, "web:"+session.DiscordUserID)
	if err != nil {
		failed(err)
		return
	}
	notice := "Saved."
	if len(promoted) > 0 {
		notice = fmt.Sprintf("Saved. %d came off the waitlist and have been messaged.",
			len(promoted))
	}
	s.redirectWithNotice(w, r, ev.ID, notice)
}

// handleWebWaitlistMove moves someone to a place in the waitlist, 1 at the
// front, on the organizer's say-so.
func (s *Server) handleWebWaitlistMove(w http.ResponseWriter, r *http.Request) {
	session := s.requireSession(w, r)
	if session == nil {
		return
	}
	ev, canManage := s.webEvent(w, r, session)
	if ev == nil {
		return
	}
	if !canManage {
		http.Error(w, "you cannot edit this event", http.StatusForbidden)
		return
	}
	toPlace, err := strconv.Atoi(r.FormValue("to"))
	if err != nil {
		http.Error(w, "to must be a place in the waitlist, 1 at the front", http.StatusBadRequest)
		return
	}
	userID := r.FormValue("discord_user_id")
	place, err := s.store.MoveInWaitlist(ev.ID, userID, toPlace, "web:"+session.DiscordUserID)
	if errors.Is(err, ErrNotWaitlisted) {
		s.redirectWithNotice(w, r, ev.ID, "They are not on the waitlist any more.")
		return
	}
	if err != nil {
		log.Printf("[discord-signup] move %s in waitlist of %d: %v", userID, ev.ID, err)
		http.Error(w, "could not move them: "+err.Error(), http.StatusInternalServerError)
		return
	}
	// The line is on the Discord copies too.
	s.inBackground(func() { s.syncAfterChange(ev.ID, nil) })
	s.redirectWithNotice(w, r, ev.ID, fmt.Sprintf("Now number %d on the waitlist.", place))
}

// handleWebToggleSignups is the page's Open signups / Close signups button,
// the same toggle as the management row's.
func (s *Server) handleWebToggleSignups(w http.ResponseWriter, r *http.Request) {
	session := s.requireSession(w, r)
	if session == nil {
		return
	}
	ev, canManage := s.webEvent(w, r, session)
	if ev == nil {
		return
	}
	if !canManage {
		http.Error(w, "you cannot edit this event", http.StatusForbidden)
		return
	}
	// The page's switch sends the state it wants, so a double click or a
	// second tab cannot flip it back.
	if want := r.FormValue("open"); want != "" && (want == "true") == (ev.Status == StatusOpen) {
		s.redirectWithNotice(w, r, ev.ID, "Signups are already "+ev.Status+".")
		return
	}
	said, err := s.toggleSignups(ev, "web:"+session.DiscordUserID)
	if errors.Is(err, errSignupsNotToggleable) {
		s.redirectWithNotice(w, r, ev.ID, "It is "+ev.Status+", so there are no signups to open or close.")
		return
	}
	if err != nil {
		log.Printf("[discord-signup] web toggle signups for event %d: %v", ev.ID, err)
		s.redirectWithNotice(w, r, ev.ID, "Nothing was changed: "+err.Error())
		return
	}
	s.redirectWithNotice(w, r, ev.ID, strings.ReplaceAll(said, "**", ""))
}

// handleWebRosterNotices turns the viewer's own roster notices on or off.
// Turning them on sends a first DM at once, so DMs Discord refuses are found
// now rather than when the first person joins.
func (s *Server) handleWebRosterNotices(w http.ResponseWriter, r *http.Request) {
	session := s.requireSession(w, r)
	if session == nil {
		return
	}
	ev, canManage := s.webEvent(w, r, session)
	if ev == nil {
		return
	}
	if !canManage {
		http.Error(w, "you cannot edit this event", http.StatusForbidden)
		return
	}
	if r.FormValue("on") != "true" {
		if err := s.store.UnwatchRoster(ev.ID, session.DiscordUserID); err != nil {
			log.Printf("[discord-signup] web unwatch roster %d: %v", ev.ID, err)
			s.redirectWithNotice(w, r, ev.ID, "Nothing was changed: "+err.Error())
			return
		}
		s.redirectWithNotice(w, r, ev.ID, "You will not be told when people join or leave.")
		return
	}
	if s.discord == nil {
		s.redirectWithNotice(w, r, ev.ID, "Nothing was changed: this server has no Discord client to send DMs with.")
		return
	}
	if err := s.discord.SendDirectMessage(session.DiscordUserID, fmt.Sprintf(
		"I'll DM you here when people join or leave **%s**.", ev.Name)); err != nil {
		log.Printf("[discord-signup] first roster notice to %s about %d: %v", session.DiscordUserID, ev.ID, err)
		s.redirectWithNotice(w, r, ev.ID, "Nothing was changed. "+rosterNoticeFailure(err))
		return
	}
	if err := s.store.WatchRoster(ev.ID, session.DiscordUserID); err != nil {
		log.Printf("[discord-signup] web watch roster %d: %v", ev.ID, err)
		s.redirectWithNotice(w, r, ev.ID, "Nothing was changed: "+err.Error())
		return
	}
	s.redirectWithNotice(w, r, ev.ID, "You will get a DM when people join or leave. Check your DMs: the first one is there.")
}

// handleWebCancelEvent cancels, as the management row's Cancel does: the
// name typed back is the confirm, and the native Discord event is deleted.
func (s *Server) handleWebCancelEvent(w http.ResponseWriter, r *http.Request) {
	session := s.requireSession(w, r)
	if session == nil {
		return
	}
	ev, canManage := s.webEvent(w, r, session)
	if ev == nil {
		return
	}
	if !canManage {
		http.Error(w, "you cannot edit this event", http.StatusForbidden)
		return
	}
	if IsArchived(ev.Status) {
		s.redirectWithNotice(w, r, ev.ID, "It is already "+ev.Status+".")
		return
	}
	if !strings.EqualFold(strings.TrimSpace(r.FormValue("confirm_name")), strings.TrimSpace(ev.Name)) {
		s.redirectWithNotice(w, r, ev.ID, "That did not match the event's name — nothing was canceled.")
		return
	}
	actor := "web:" + session.DiscordUserID
	if err := s.cancelEventEverywhere(ev, "canceled by "+actor); err != nil {
		log.Printf("[discord-signup] web cancel event %d: %v", ev.ID, err)
		s.redirectWithNotice(w, r, ev.ID, "It is NOT canceled: "+err.Error())
		return
	}
	// cancelEventEverywhere writes the status straight to the store, as the
	// Discord confirm notes, so the person who did it is logged here.
	if after, err := s.store.GetEvent(ev.ID); err == nil {
		if err := s.store.LogEventUpdates(ev, after, actor); err != nil {
			log.Printf("[discord-signup] log cancel of event %d: %v", ev.ID, err)
		}
	}
	s.redirectWithNotice(w, r, ev.ID, "Canceled. Its Discord event is gone and nobody can join.")
}

// handleWebRosterPromote gives someone on the waitlist or the Maybe list a
// place, even past the limit — the organizer's call — and tells them.
func (s *Server) handleWebRosterPromote(w http.ResponseWriter, r *http.Request) {
	session := s.requireSession(w, r)
	if session == nil {
		return
	}
	ev, canManage := s.webEvent(w, r, session)
	if ev == nil {
		return
	}
	if !canManage {
		http.Error(w, "you cannot edit this event", http.StatusForbidden)
		return
	}
	notice, err := s.giveAPlace(ev, r.FormValue("discord_user_id"), "web:"+session.DiscordUserID)
	if err != nil {
		log.Printf("[discord-signup] web promote %s on %d: %v", r.FormValue("discord_user_id"), ev.ID, err)
		s.redirectWithNotice(w, r, ev.ID, "Nothing was changed: "+err.Error())
		return
	}
	s.redirectWithNotice(w, r, ev.ID, notice)
}

// errNotWaitingOrMaybe is giveAPlace's answer for someone on neither list.
var errNotWaitingOrMaybe = errors.New("they are not on the waitlist or the Maybe list")

// giveAPlace gives someone waiting or on Maybe a place now, past the limit
// if it comes to that, messages them, and says what happened. The page's
// Give a place and a roster notice's button both come here.
func (s *Server) giveAPlace(ev *Event, userID, actor string) (string, error) {
	promoted, from, err := s.store.GiveAPlace(ev.ID, userID, actor)
	if errors.Is(err, ErrNotFound) {
		return "", errNotWaitingOrMaybe
	}
	if err != nil {
		return "", err
	}
	s.inBackground(func() { s.notifyGivenAPlace(ev, promoted) })
	s.inBackground(func() {
		s.syncAfterChange(ev.ID, []stateChange{{UserID: userID, State: StateAttending}})
	})
	notice := fmt.Sprintf("%s is going now (was %s), and was messaged.", promoted.NameOnDiscord(), from)
	if after, err := s.store.GetEvent(ev.ID); err == nil && after.Capacity > 0 && after.AttendingCount > after.Capacity {
		notice += fmt.Sprintf(" That takes it to %d/%d, over the limit.", after.AttendingCount, after.Capacity)
	}
	return notice, nil
}

// handleWebRosterRemove takes someone off, promoting whoever is next.
func (s *Server) handleWebRosterRemove(w http.ResponseWriter, r *http.Request) {
	session := s.requireSession(w, r)
	if session == nil {
		return
	}
	ev, canManage := s.webEvent(w, r, session)
	if ev == nil {
		return
	}
	if !canManage {
		http.Error(w, "you cannot edit this event", http.StatusForbidden)
		return
	}
	userID := r.FormValue("discord_user_id")
	// The actor is the person who did it, by Discord id, so the history can
	// answer "who removed them" rather than a flat "operator".
	result, err := s.store.Leave(ev.ID, userID, "web:"+session.DiscordUserID)
	if errors.Is(err, ErrNotFound) {
		s.redirectWithNotice(w, r, ev.ID, "They were not on the roster.")
		return
	}
	if err != nil {
		log.Printf("[discord-signup] web remove %s from %d: %v", userID, ev.ID, err)
		http.Error(w, "could not remove them", http.StatusInternalServerError)
		return
	}
	changes := []stateChange{{UserID: userID, State: StateWithdrawn}}
	notice := "Removed."
	if result.Promoted != nil {
		changes = append(changes, stateChange{UserID: result.Promoted.DiscordUserID, State: StateAttending})
		notice = "Removed. The next person on the waitlist moved up and was messaged."
		s.inBackground(func() { s.notifyPromoted(ev, result.Promoted) })
	}
	s.inBackground(func() { s.syncAfterChange(ev.ID, changes) })
	s.redirectWithNotice(w, r, ev.ID, notice)
}

// memberSearchLimit is how many people the add box offers at once. Enough to
// find anyone by the first two or three letters of their name, few enough to
// read.
const memberSearchLimit = 10

// memberSuggestion is one line in the add box's list.
type memberSuggestion struct {
	MemberMatch
	// ReadableName is the short name set for them, if any.
	ReadableName string `json:"readable_name,omitempty"`
	// OnRoster is their current state on this event — attending or
	// waitlisted — or empty when adding them would be new.
	OnRoster string `json:"on_roster,omitempty"`
}

// handleWebMemberSearch answers the add box as someone types: the server's
// members found by findMembers — any part of a name, or a short name. The picked person travels
// back to roster/add as their Discord user id, never as the name — two
// people in one server can share a display name.
func (s *Server) handleWebMemberSearch(w http.ResponseWriter, r *http.Request) {
	session := s.requireSession(w, r)
	if session == nil {
		return
	}
	ev, canManage := s.webEvent(w, r, session)
	if ev == nil {
		return
	}
	if !canManage {
		http.Error(w, "you cannot edit this event", http.StatusForbidden)
		return
	}
	query := strings.TrimSpace(r.URL.Query().Get("q"))
	if query == "" {
		writeJSON(w, http.StatusOK, map[string]any{"members": []memberSuggestion{}})
		return
	}
	if s.discord == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "no Discord client configured"})
		return
	}
	matches, err := s.findMembers(ev.GuildID, query, memberSearchLimit)
	if err != nil {
		log.Printf("[discord-signup] member search in %s for %q: %v", ev.GuildID, query, err)
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "Discord member search failed: " + err.Error()})
		return
	}
	roster, err := s.store.Roster(ev.ID, false)
	if err != nil {
		writeStoreError(w, err)
		return
	}
	state := map[string]string{}
	for _, sg := range roster {
		state[sg.DiscordUserID] = sg.State
	}
	named, err := s.store.ReadableNames()
	if err != nil {
		writeStoreError(w, err)
		return
	}
	readable := map[string]string{}
	for _, n := range named {
		readable[n.DiscordUserID] = n.ReadableName
	}
	out := make([]memberSuggestion, 0, len(matches))
	for _, m := range matches {
		out = append(out, memberSuggestion{MemberMatch: m, OnRoster: state[m.UserID], ReadableName: readable[m.UserID]})
	}
	writeJSON(w, http.StatusOK, map[string]any{"members": out})
}

// handleWebRosterAdd puts someone on the list the organizer picks — going,
// maybe or the waitlist — by their Discord user id, and tells them. Going
// can take the event past its limit; that is the organizer's call. The id
// comes from the name picked in the box, or is pasted in directly.
//
// The id is checked against the server before anyone is added: a typo in a
// pasted id used to put a stranger's snowflake on the roster, where it sat as
// a bare number nobody could name. The same lookup gives the name the roster
// shows.
func (s *Server) handleWebRosterAdd(w http.ResponseWriter, r *http.Request) {
	session := s.requireSession(w, r)
	if session == nil {
		return
	}
	ev, canManage := s.webEvent(w, r, session)
	if ev == nil {
		return
	}
	if !canManage {
		http.Error(w, "you cannot edit this event", http.StatusForbidden)
		return
	}
	userIDs := pickedUserIDs(r)
	if len(userIDs) == 0 {
		s.redirectWithNotice(w, r, ev.ID, "Nobody was added: pick someone from the list under the box.")
		return
	}
	if IsArchived(ev.Status) {
		s.redirectWithNotice(w, r, ev.ID, "Nobody was added: the event is "+ev.Status+".")
		return
	}
	list := r.FormValue("list")
	// A regular is going on every date, so it goes with Going alone.
	regular := r.FormValue("regular") == "on"
	if regular && (list != StateAttending || ev.RecurrenceRule == "") {
		s.redirectWithNotice(w, r, ev.ID, "Nobody was added: a regular is added as going, on a repeating event.")
		return
	}
	lines := make([]string, 0, len(userIDs)+1)
	for _, userID := range userIDs {
		if regular {
			lines = append(lines, s.makePersonRegular(ev, session, userID))
			continue
		}
		lines = append(lines, s.placePerson(ev, session, userID, list))
	}
	if after, err := s.store.GetEvent(ev.ID); err == nil && after.Capacity > 0 && after.AttendingCount > after.Capacity {
		lines = append(lines, fmt.Sprintf("That takes it to %d/%d, over the limit.", after.AttendingCount, after.Capacity))
	}
	s.redirectWithNotice(w, r, ev.ID, strings.Join(lines, " "))
}

// placePerson puts one person on the list an organizer picked, tells them,
// and says what happened in a sentence.
func (s *Server) placePerson(ev *Event, session *WebSession, userID, list string) string {
	displayName := ""
	if s.discord != nil {
		name, err := s.discord.GuildMemberDisplayName(ev.GuildID, userID)
		if err != nil {
			return "Did not add " + userID + ": not a member of this server (" + err.Error() + ")."
		}
		displayName = name
	}
	// Without a Discord client there is no name to say; only tests run so.
	who := "They"
	if displayName != "" {
		who = displayName
	}
	result, err := s.store.PlaceOnList(ev.ID, userID, displayName, list, "web:"+session.DiscordUserID)
	switch {
	case errors.Is(err, ErrInvalidEvent), errors.Is(err, ErrEventNotOpen):
		return "Did not add " + who + ": " + plainError(err)
	case err != nil:
		log.Printf("[discord-signup] web add %s to %d: %v", userID, ev.ID, err)
		return "Could not add " + who + ": " + err.Error() + "."
	}
	if result.Unchanged {
		return fmt.Sprintf("%s is already %s — no change.", who, stateWords(result.Signup))
	}
	changes := []stateChange{{UserID: userID, State: result.Signup.State}}
	if result.Promoted != nil {
		changes = append(changes, stateChange{UserID: result.Promoted.DiscordUserID, State: StateAttending})
	}
	s.inBackground(func() { s.syncAfterChange(ev.ID, changes) })
	s.inBackground(func() { s.notifyPlacedOnList(ev, &result.Signup) })
	said := fmt.Sprintf("%s is %s now, and was messaged.", who, stateWords(result.Signup))
	if result.Promoted != nil {
		s.inBackground(func() { s.notifyPromoted(ev, result.Promoted) })
		said += " Their place went to the next person on the waitlist, who was messaged too."
	}
	return said
}

// stateWords says where someone is, as the page says it.
func stateWords(sg Signup) string {
	switch sg.State {
	case StateAttending:
		return "going"
	case StateWaitlisted:
		return fmt.Sprintf("on the waitlist, at number %d", sg.WaitlistPlace)
	case StateMaybe:
		return "down as maybe"
	}
	return sg.State
}

// handleWebPublish creates a native Discord scheduled event for this roster.
func (s *Server) handleWebPublish(w http.ResponseWriter, r *http.Request) {
	session := s.requireSession(w, r)
	if session == nil {
		return
	}
	ev, canManage := s.webEvent(w, r, session)
	if ev == nil {
		return
	}
	if !canManage {
		http.Error(w, "you cannot edit this event", http.StatusForbidden)
		return
	}
	if _, err := s.PublishToDiscord(ev.ID); err != nil {
		s.redirectWithNotice(w, r, ev.ID, "Could not publish it: "+err.Error())
		return
	}
	s.redirectWithNotice(w, r, ev.ID,
		"Published. The Discord event points back here and says that pressing Interested does not hold a place.")
}

// wantsJSON is a request from the page's own script, which updates the page
// in place rather than following a redirect.
func wantsJSON(r *http.Request) bool {
	return strings.Contains(r.Header.Get("Accept"), "application/json")
}

// redirectWithNotice sends the browser back to the event page with a notice,
// or, to the page's script, answers the notice as JSON.
func (s *Server) redirectWithNotice(w http.ResponseWriter, r *http.Request, eventID int64, notice string) {
	if wantsJSON(r) {
		writeJSON(w, http.StatusOK, map[string]string{"notice": notice})
		return
	}
	http.Redirect(w, r, fmt.Sprintf("/events/%d?%s", eventID, noticeQuery(notice)),
		http.StatusSeeOther)
}

// noticeQuery renders a notice as a complete, correctly encoded query string.
// The notice is not always ours: it carries event names, people's names and
// upstream error text, so it can hold any byte at all. Encoding it with
// url.Values is what keeps the message the reader gets identical to the
// message we sent — a hand-rolled replacement of the characters someone thought
// of loses the notice to a percent sign, truncates it at a hash, and drops it
// entirely at a "; ".
func noticeQuery(notice string) string {
	return url.Values{"notice": {notice}}.Encode()
}

func strPtr(s string) *string { return &s }

// backfillDisplayNames fills in names for anyone on the roster who was recorded
// as a bare id — added through the API, or seen over the gateway when the
// member lookup failed.
//
// Runs on the detail page rather than as a sweep because that is where the ids
// are actually read, and it writes what it finds — a name, or that they have
// left — so any given person costs one Discord call once and never again. A failure is logged and skipped: a roster
// showing a snowflake is worse than one showing a name, and far better than a
// page that will not load because Discord is slow.
func (s *Server) backfillDisplayNames(ev *Event) {
	if s.discord == nil {
		return
	}
	missing, err := s.store.UserIDsMissingDisplayName(ev.ID)
	if err != nil {
		log.Printf("[discord-signup] find missing names for %d: %v", ev.ID, err)
		return
	}
	if len(missing) == 0 {
		return
	}
	known, err := s.store.MemberNames(ev.GuildID)
	if err != nil {
		log.Printf("[discord-signup] read names for %d: %v", ev.ID, err)
		return
	}
	for _, userID := range missing {
		// Someone who left before anyone read their name has none to give.
		// Their id is all that is left of them and the history must still
		// show it.
		member := s.memberNameFor(ev.GuildID, userID, known)
		if member.DisplayName == "" {
			continue
		}
		if err := s.store.SetDisplayName(ev.ID, userID, member.DisplayName); err != nil {
			log.Printf("[discord-signup] store display name for %s: %v", userID, err)
		}
	}
}
