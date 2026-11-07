package discordsignup

import (
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"path/filepath"
	"strings"
	"time"
)

// Messaging the people on an event, from the web page: a post in the
// event's forum thread with each of them mentioned — the one place this
// service pings on an organizer's say-so — or a DM to each. Going always;
// the waitlist and Maybe if the organizer ticks them.
//
// Messages by DM are limited to messageLimit per event in any messageWindow,
// whoever sends them, so the page cannot be used to fill people's DMs. A post
// in the forum thread is not limited: it is one message, in a channel people
// can mute. The limit is checked and the send recorded in one transaction, so
// two organizers pressing Send at once cannot both slip under it.

const (
	messageLimit  = 2
	messageWindow = 10 * time.Minute
	// messageBodyLimit leaves room in Discord's 2000 characters for the
	// heading and a line of mentions.
	messageBodyLimit = 1500
	// messageImagesMaximumCount and messageImagesMaximumBytes bound the
	// images on one message. Discord takes 10 files and 10 MB a message from
	// a bot outside a boosted server; the total stays under that with room
	// for the text.
	messageImagesMaximumCount = 4
	messageImagesMaximumBytes = 8 << 20
)

// messageImageExtensions are the image types a message may carry, by the
// type read from the file's own bytes, with the extension Discord is given.
var messageImageExtensions = map[string]string{
	"image/jpeg": ".jpg",
	"image/png":  ".png",
	"image/gif":  ".gif",
	"image/webp": ".webp",
}

// Message routes and statuses.
const (
	MessageViaForum = "forum"
	MessageViaDM    = "dm"

	messageSending = "sending"
	messageSent    = "sent"
	messageFailed  = "failed"
)

// ErrMessageLimit is a message over the limit; the error says when the next
// one is allowed.
var ErrMessageLimit = errors.New("message limit reached")

// EventMessage is one message sent.
type EventMessage struct {
	ID         int64    `json:"id"`
	EventID    int64    `json:"event_id"`
	SentBy     string   `json:"sent_by"`
	Via        string   `json:"via"`
	Audience   []string `json:"audience"`
	Body       string   `json:"body"`
	Recipients int      `json:"recipients"`
	Delivered  int      `json:"delivered"`
	Failed     int      `json:"failed"`
	Status     string   `json:"status"`
	Detail     string   `json:"detail"`
	At         int64    `json:"at"`
	// Images are what was attached, in order; the images themselves are not
	// kept.
	Images []EventMessageImage `json:"images"`
	// Poll is set when the message was a poll; Body is then its question.
	Poll *EventPoll `json:"poll,omitempty"`
}

// EventMessageImage is one image attached to a message.
type EventMessageImage struct {
	Filename    string `json:"filename"`
	ContentType string `json:"content_type"`
	Bytes       int    `json:"bytes"`
}

// messageImagesOf says what each file attached to a message is, for the
// record.
func messageImagesOf(files []MessageFile) []EventMessageImage {
	out := make([]EventMessageImage, len(files))
	for i, f := range files {
		out[i] = EventMessageImage{Filename: f.Filename, ContentType: f.ContentType, Bytes: len(f.Data)}
	}
	return out
}

// ClaimMessage records a message about to go out and returns its id. A DM
// over the limit is refused with ErrMessageLimit, naming when the next is
// allowed.
func (s *Store) ClaimMessage(m EventMessage) (int64, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return 0, fmt.Errorf("begin: %w", err)
	}
	defer tx.Rollback()
	ts := now()
	since := ts - int64(messageWindow/time.Second)
	rows, err := tx.Query(`SELECT at FROM event_messages WHERE event_id = ? AND via = ? AND at > ? AND status != ?
		ORDER BY at ASC`, m.EventID, MessageViaDM, since, messageFailed)
	if err != nil {
		return 0, fmt.Errorf("read recent messages: %w", err)
	}
	var recent []int64
	for rows.Next() {
		var at int64
		if err := rows.Scan(&at); err != nil {
			rows.Close()
			return 0, fmt.Errorf("scan message time: %w", err)
		}
		recent = append(recent, at)
	}
	rows.Close()
	if m.Via == MessageViaDM && len(recent) >= messageLimit {
		next := recent[len(recent)-messageLimit] + int64(messageWindow/time.Second)
		return 0, fmt.Errorf("%w: %d in %d minutes; the next can go at %d", ErrMessageLimit,
			messageLimit, int(messageWindow/time.Minute), next)
	}
	res, err := tx.Exec(`INSERT INTO event_messages (event_id, sent_by, via, audience, body, recipients, status, at)
		VALUES (?,?,?,?,?,?,?,?)`, m.EventID, m.SentBy, m.Via, strings.Join(m.Audience, ","), m.Body,
		m.Recipients, messageSending, ts)
	if err != nil {
		return 0, fmt.Errorf("record message: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, fmt.Errorf("read message id: %w", err)
	}
	for position, image := range m.Images {
		if _, err := tx.Exec(`INSERT INTO event_message_images (event_message_id, position, filename, content_type, bytes)
			VALUES (?,?,?,?,?)`, id, position, image.Filename, image.ContentType, image.Bytes); err != nil {
			return 0, fmt.Errorf("record message image %s: %w", image.Filename, err)
		}
	}
	if m.Poll != nil {
		if err := insertPoll(tx, id, m.Poll); err != nil {
			return 0, err
		}
	}
	return id, tx.Commit()
}

// FinishMessage records how a message went. One that reached nobody is
// failed, and does not count against the limit.
func (s *Store) FinishMessage(id int64, delivered, failed int, detail string) error {
	status := messageSent
	if delivered == 0 {
		status = messageFailed
	}
	_, err := s.db.Exec(`UPDATE event_messages SET delivered = ?, failed = ?, status = ?, detail = ? WHERE id = ?`,
		delivered, failed, status, detail, id)
	if err != nil {
		return fmt.Errorf("record message result: %w", err)
	}
	return nil
}

// Messages lists an event's messages, oldest first.
func (s *Store) Messages(eventID int64) ([]EventMessage, error) {
	rows, err := s.db.Query(`SELECT id, event_id, sent_by, via, audience, body, recipients, delivered, failed,
		status, detail, at FROM event_messages WHERE event_id = ? ORDER BY at, id`, eventID)
	if err != nil {
		return nil, fmt.Errorf("list messages: %w", err)
	}
	defer rows.Close()
	out := []EventMessage{}
	for rows.Next() {
		var m EventMessage
		var audience string
		if err := rows.Scan(&m.ID, &m.EventID, &m.SentBy, &m.Via, &audience, &m.Body, &m.Recipients,
			&m.Delivered, &m.Failed, &m.Status, &m.Detail, &m.At); err != nil {
			return nil, fmt.Errorf("scan message: %w", err)
		}
		m.Audience = strings.Split(audience, ",")
		m.Images = []EventMessageImage{}
		out = append(out, m)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	byMessage := make(map[int64]int, len(out))
	for i, m := range out {
		byMessage[m.ID] = i
	}
	imageRows, err := s.db.Query(`SELECT i.event_message_id, i.filename, i.content_type, i.bytes
		FROM event_message_images i JOIN event_messages m ON m.id = i.event_message_id
		WHERE m.event_id = ? ORDER BY i.event_message_id, i.position`, eventID)
	if err != nil {
		return nil, fmt.Errorf("list message images: %w", err)
	}
	defer imageRows.Close()
	for imageRows.Next() {
		var messageID int64
		var image EventMessageImage
		if err := imageRows.Scan(&messageID, &image.Filename, &image.ContentType, &image.Bytes); err != nil {
			return nil, fmt.Errorf("scan message image: %w", err)
		}
		if i, ok := byMessage[messageID]; ok {
			out[i].Images = append(out[i].Images, image)
		}
	}
	if err := imageRows.Err(); err != nil {
		return nil, err
	}
	polls, err := s.pollsByMessage(eventID)
	if err != nil {
		return nil, err
	}
	for i := range out {
		out[i].Poll = polls[out[i].ID]
	}
	return out, nil
}

// messageAllowance is how many messages by DM an event may still send in
// the current window, and when the next is allowed once there are none left.
func messageAllowance(messages []EventMessage, at int64) (left int, nextAt int64) {
	since := at - int64(messageWindow/time.Second)
	var recent []int64
	for _, m := range messages {
		if m.Via == MessageViaDM && m.At > since && m.Status != messageFailed {
			recent = append(recent, m.At)
		}
	}
	left = max(0, messageLimit-len(recent))
	if left == 0 {
		nextAt = recent[len(recent)-messageLimit] + int64(messageWindow/time.Second)
	}
	return left, nextAt
}

// audienceWords says who a message went to.
func audienceWords(lists []string) string {
	words := map[string]string{StateAttending: "going", StateWaitlisted: "the waitlist", StateMaybe: "maybe"}
	var out []string
	for _, l := range lists {
		if w := words[l]; w != "" {
			out = append(out, w)
		}
	}
	switch len(out) {
	case 0:
		return "nobody"
	case 1:
		return out[0]
	}
	return strings.Join(out[:len(out)-1], ", ") + " and " + out[len(out)-1]
}

// handleWebMessage sends an organizer's message, and any images they
// attached, to the people on the lists they picked, by a post in the forum
// thread or by DM.
func (s *Server) handleWebMessage(w http.ResponseWriter, r *http.Request) {
	session := s.requireSession(w, r)
	if session == nil {
		return
	}
	// A message with images comes as a multipart form; read it, within the
	// limit, before anything reads a form value.
	var images []MessageFile
	var imagesProblem string
	if strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/form-data") {
		r.Body = http.MaxBytesReader(w, r.Body, messageImagesMaximumBytes+1<<20)
		if err := r.ParseMultipartForm(1 << 20); err != nil {
			imagesProblem = fmt.Sprintf("Nothing was sent: the images could not be read. Together they may be at most %d MB. (%v)",
				messageImagesMaximumBytes>>20, err)
		} else {
			images, imagesProblem = readMessageImages(r)
		}
	}
	ev, canManage := s.webEvent(w, r, session)
	if ev == nil {
		return
	}
	if !canManage {
		http.Error(w, "you cannot edit this event", http.StatusForbidden)
		return
	}
	if s.discord == nil {
		s.redirectWithNotice(w, r, ev.ID, "Nothing was sent: there is no Discord client configured.")
		return
	}
	if imagesProblem != "" {
		s.redirectWithNotice(w, r, ev.ID, imagesProblem)
		return
	}
	body := strings.TrimSpace(r.FormValue("body"))
	if body == "" && len(images) == 0 {
		s.redirectWithNotice(w, r, ev.ID, "Nothing was sent: the message is empty.")
		return
	}
	if n := len([]rune(body)); n > messageBodyLimit {
		s.redirectWithNotice(w, r, ev.ID, fmt.Sprintf("Nothing was sent: the message is %d characters; the most is %d.", n, messageBodyLimit))
		return
	}
	via := r.FormValue("via")
	if via != MessageViaForum && via != MessageViaDM {
		http.Error(w, "via is forum or dm", http.StatusBadRequest)
		return
	}
	if via == MessageViaForum && ev.ForumPostID == "" {
		s.redirectWithNotice(w, r, ev.ID, "Nothing was sent: this event has no forum post to write in. Send it by DM instead.")
		return
	}
	lists, people, err := s.messageAudience(r, ev)
	if err != nil {
		log.Printf("[discord-signup] message: roster %d: %v", ev.ID, err)
		http.Error(w, "could not read the roster", http.StatusInternalServerError)
		return
	}
	if len(people) == 0 {
		s.redirectWithNotice(w, r, ev.ID, "Nothing was sent: nobody is on "+audienceWords(lists)+".")
		return
	}

	id, err := s.store.ClaimMessage(EventMessage{EventID: ev.ID, SentBy: "web:" + session.DiscordUserID,
		Via: via, Audience: lists, Body: body, Recipients: len(people), Images: messageImagesOf(images)})
	if errors.Is(err, ErrMessageLimit) {
		_, next := messageAllowance(mustMessages(s.store, ev.ID), now())
		s.redirectWithNotice(w, r, ev.ID, fmt.Sprintf("Nothing was sent: an event can send %d messages by DM in any %d minutes. The next can go at %s.",
			messageLimit, int(messageWindow/time.Minute), time.Unix(next, 0).UTC().Format("15:04 UTC")))
		return
	}
	if err != nil {
		log.Printf("[discord-signup] claim message on %d: %v", ev.ID, err)
		http.Error(w, "could not record the message: "+err.Error(), http.StatusInternalServerError)
		return
	}

	var notice string
	var delivered, failed int
	var detail string
	switch via {
	case MessageViaForum:
		delivered, failed, detail, notice = s.postMessageInForum(ev, session, body, images, people, lists)
	case MessageViaDM:
		delivered, failed, detail, notice = s.sendMessageByDM(ev, session, body, images, people, lists)
	}
	if err := s.store.FinishMessage(id, delivered, failed, detail); err != nil {
		log.Printf("[discord-signup] finish message %d: %v", id, err)
	}
	s.redirectWithNotice(w, r, ev.ID, notice)
}

// readMessageImages reads the images attached to a message, in the order
// they were chosen. A problem comes back as what to tell the organizer.
func readMessageImages(r *http.Request) ([]MessageFile, string) {
	headers := r.MultipartForm.File["image"]
	if len(headers) > messageImagesMaximumCount {
		return nil, fmt.Sprintf("Nothing was sent: a message may carry %d images, and %d were attached.",
			messageImagesMaximumCount, len(headers))
	}
	var files []MessageFile
	total := 0
	for i, header := range headers {
		file, err := header.Open()
		if err != nil {
			return nil, "Nothing was sent: could not read " + header.Filename + ": " + err.Error()
		}
		data, err := io.ReadAll(io.LimitReader(file, messageImagesMaximumBytes+1))
		file.Close()
		if err != nil {
			return nil, "Nothing was sent: could not read " + header.Filename + ": " + err.Error()
		}
		if len(data) == 0 {
			// An empty file box sends a part with no bytes.
			continue
		}
		total += len(data)
		if total > messageImagesMaximumBytes {
			return nil, fmt.Sprintf("Nothing was sent: together the images are over %d MB.", messageImagesMaximumBytes>>20)
		}
		contentType := http.DetectContentType(data)
		extension, ok := messageImageExtensions[contentType]
		if !ok {
			return nil, fmt.Sprintf("Nothing was sent: %s is not a JPEG, PNG, GIF or WebP image.", header.Filename)
		}
		files = append(files, MessageFile{Filename: messageImageFilename(header.Filename, i+1, extension),
			ContentType: contentType, Data: data})
	}
	return files, ""
}

// messageImageFilename is the name Discord shows for an attached image: the
// organizer's own name for it in letters, digits, dots, dashes and
// underscores, ending in the extension of what it really is.
func messageImageFilename(uploaded string, position int, extension string) string {
	base := strings.TrimSuffix(filepath.Base(uploaded), filepath.Ext(uploaded))
	var cleaned strings.Builder
	for _, r := range base {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_', r == '.':
			cleaned.WriteRune(r)
		default:
			cleaned.WriteRune('-')
		}
	}
	name := strings.Trim(cleaned.String(), "-.")
	if r := []rune(name); len(r) > 60 {
		name = string(r[:60])
	}
	if name == "" {
		name = fmt.Sprintf("image-%d", position)
	}
	return name + extension
}

// messageSummary is a message in one line, for beside a reply to it.
func messageSummary(body string, images []MessageFile) string {
	if body != "" {
		return summarize(body)
	}
	return fmt.Sprintf("%d %s", len(images), plural(len(images), "image", "images"))
}

// messageHeading puts the heading over the text of a message, which may be
// only images.
func messageHeading(heading, body string) string {
	if body == "" {
		return heading
	}
	return heading + "\n" + body
}

// messageAudience is the lists a message or poll goes to — going always, the
// waitlist and Maybe when ticked — and the people on them.
func (s *Server) messageAudience(r *http.Request, ev *Event) ([]string, []Signup, error) {
	lists := []string{StateAttending}
	for _, l := range []string{StateWaitlisted, StateMaybe} {
		if r.FormValue("include_"+l) == "on" {
			lists = append(lists, l)
		}
	}
	roster, err := s.store.Roster(ev.ID, false)
	if err != nil {
		return nil, nil, err
	}
	var people []Signup
	for _, sg := range roster {
		for _, l := range lists {
			if sg.State == l {
				people = append(people, sg)
			}
		}
	}
	return lists, people, nil
}

func mustMessages(store *Store, eventID int64) []EventMessage {
	messages, err := store.Messages(eventID)
	if err != nil {
		log.Printf("[discord-signup] messages of %d: %v", eventID, err)
	}
	return messages
}

// postMessageInForum posts the message in the event's forum thread with
// everyone on the lists mentioned, and those mentions allowed to ping.
func (s *Server) postMessageInForum(ev *Event, session *WebSession, body string, images []MessageFile, people []Signup, lists []string) (delivered, failed int, detail, notice string) {
	ids := make([]string, 0, len(people))
	mentions := make([]string, 0, len(people))
	for _, sg := range people {
		ids = append(ids, sg.DiscordUserID)
		mentions = append(mentions, "<@"+sg.DiscordUserID+">")
	}
	content := messageHeading(fmt.Sprintf("📣 **From %s, to everyone %s:**", session.DisplayName, audienceWords(lists)), body) +
		"\n\n" + strings.Join(mentions, " ")
	// Discord allows 2000 characters and pings at most 100 users a message.
	if n := len([]rune(content)); n > 2000 || len(ids) > 100 {
		return 0, 0, "too long", fmt.Sprintf("Nothing was posted: with %d people mentioned the post would be %d characters, over Discord's 2000. Shorten the message, or send it by DM.", len(ids), n)
	}
	// A quiet thread is archived by Discord, and an archived thread takes no
	// messages until it is opened again.
	if err := s.discord.ModifyThread(ev.ForumPostID, map[string]any{"archived": false}); err != nil {
		log.Printf("[discord-signup] unarchive forum post of %d to message: %v", ev.ID, err)
	}
	payload := map[string]any{"content": content, "allowed_mentions": map[string]any{"users": ids}}
	if _, err := s.discord.CreateMessageWithFiles(ev.ForumPostID, payload, images); err != nil {
		log.Printf("[discord-signup] message in forum post of %d: %v", ev.ID, err)
		return 0, 1, err.Error(), "Discord refused the post: " + err.Error() + ". It does not count against the limit."
	}
	return 1, 0, "", fmt.Sprintf("Posted in the forum thread, pinging %d %s.", len(ids), plural(len(ids), "person", "people"))
}

// sendMessageByDM sends the message to each person, and says how many it
// reached.
func (s *Server) sendMessageByDM(ev *Event, session *WebSession, body string, images []MessageFile, people []Signup, lists []string) (delivered, failed int, detail, notice string) {
	heading := fmt.Sprintf("📣 **%s** sent a message to everyone %s at **%s**:", session.DisplayName, audienceWords(lists), ev.Name)
	content := heading
	if body != "" {
		content += "\n\n" + body
	}
	var closed, broken []string
	for _, sg := range people {
		_, _, err := s.sendEventDMWithFiles(ev, sg.DiscordUserID, map[string]any{"content": content}, images, DMKindMessage, messageSummary(body, images))
		switch {
		case err == nil:
			delivered++
		case errors.Is(err, ErrCannotMessageUser):
			closed = append(closed, sg.NameOnDiscord())
		default:
			log.Printf("[discord-signup] message DM to %s for %d: %v", sg.DiscordUserID, ev.ID, err)
			broken = append(broken, sg.NameOnDiscord())
		}
	}
	failed = len(closed) + len(broken)
	notice = fmt.Sprintf("Sent by DM to %d of %d.", delivered, len(people))
	if len(closed) > 0 {
		notice += " DMs closed: " + strings.Join(closed, ", ") + "."
		detail += "DMs closed: " + strings.Join(closed, ", ") + ". "
	}
	if len(broken) > 0 {
		notice += " Discord refused: " + strings.Join(broken, ", ") + "."
		detail += "Refused: " + strings.Join(broken, ", ") + "."
	}
	if delivered == 0 {
		notice += " It does not count against the limit."
	}
	return delivered, failed, strings.TrimSpace(detail), notice
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}
