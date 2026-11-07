package discordsignup

import (
	"encoding/json"
	"html/template"
	"log"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// The event's forum thread, read from Discord when an organizer opens it on
// the event page: the latest messages, oldest first, with their images and
// any polls and their votes. Nothing is stored; each opening reads the
// thread again, so the page never shows a copy that disagrees with Discord.
// The thread's first message is the event card, which the page already is,
// and is left out.

// forumChatMessages is how many of the latest messages the page shows; the
// rest are a link to Discord away.
const forumChatMessages = 50

// Discord message types the chat shows: an ordinary message, a reply, and
// the notice Discord posts when a poll ends.
const (
	discordMessageDefault    = 0
	discordMessageReply      = 19
	discordMessagePollResult = 46
)

// discordChannelMessage is what the chat reads of a message in a channel.
type discordChannelMessage struct {
	ID        string `json:"id"`
	Type      int    `json:"type"`
	Content   string `json:"content"`
	Timestamp string `json:"timestamp"`
	Author    struct {
		ID         string `json:"id"`
		Username   string `json:"username"`
		GlobalName string `json:"global_name"`
		Bot        bool   `json:"bot"`
	} `json:"author"`
	Mentions []struct {
		ID         string `json:"id"`
		Username   string `json:"username"`
		GlobalName string `json:"global_name"`
	} `json:"mentions"`
	Attachments []DMAttachment `json:"attachments"`
	Poll        *discordPoll   `json:"poll"`
	Embeds      []struct {
		Type   string `json:"type"`
		Fields []struct {
			Name  string `json:"name"`
			Value string `json:"value"`
		} `json:"fields"`
	} `json:"embeds"`
}

// ChannelMessages reads the latest messages in a channel or thread, newest
// first, as Discord answers.
func (c *DiscordClient) ChannelMessages(channelID string, limit int) ([]discordChannelMessage, error) {
	raw, err := c.do(http.MethodGet, "/channels/"+escapePathSegment(channelID)+"/messages?"+
		url.Values{"limit": {strconv.Itoa(limit)}}.Encode(), nil)
	if err != nil {
		return nil, err
	}
	var messages []discordChannelMessage
	if err := json.Unmarshal(raw, &messages); err != nil {
		return nil, err
	}
	return messages, nil
}

// ForumChatEntry is one message as the page shows it.
type ForumChatEntry struct {
	Author   string
	Bot      bool
	At       int64
	Body     template.HTML
	Images   []ForumChatFile
	Files    []ForumChatFile
	Poll     *PollTally
	PollDone string // what Discord's notice says a finished poll was
}

// ForumChatFile is an attachment, linked to Discord's copy.
type ForumChatFile struct {
	Name string
	URL  string
}

// ForumChat is the piece of the event page the thread is drawn in.
type ForumChat struct {
	Entries    []ForumChatEntry
	DiscordURL string
	More       bool // older messages are not shown
}

var discordUserMention = regexp.MustCompile(`<@!?(\d+)>`)

// forumChatEntries turns Discord's messages, newest first, into the page's
// entries, oldest first, leaving out the thread's opening card.
func forumChatEntries(threadID string, messages []discordChannelMessage) []ForumChatEntry {
	entries := []ForumChatEntry{}
	for i := len(messages) - 1; i >= 0; i-- {
		m := messages[i]
		if m.ID == threadID {
			continue
		}
		if m.Type != discordMessageDefault && m.Type != discordMessageReply && m.Type != discordMessagePollResult {
			continue
		}
		e := ForumChatEntry{Author: m.Author.GlobalName, Bot: m.Author.Bot}
		if e.Author == "" {
			e.Author = m.Author.Username
		}
		if at, err := time.Parse(time.RFC3339, m.Timestamp); err == nil {
			e.At = at.Unix()
		}
		if m.Type == discordMessagePollResult {
			e.PollDone = pollResultNotice(m)
			entries = append(entries, e)
			continue
		}
		// Mentions read as names, as Discord shows them.
		names := map[string]string{}
		for _, who := range m.Mentions {
			name := who.GlobalName
			if name == "" {
				name = who.Username
			}
			names[who.ID] = name
		}
		content := discordUserMention.ReplaceAllStringFunc(m.Content, func(mention string) string {
			id := discordUserMention.FindStringSubmatch(mention)[1]
			if name := names[id]; name != "" {
				return "@" + name
			}
			return "@someone"
		})
		if strings.TrimSpace(content) != "" {
			body, err := descriptionHTML(content)
			if err != nil {
				body = template.HTML(template.HTMLEscapeString(content))
			}
			e.Body = body
		}
		for _, a := range m.Attachments {
			if !discordAttachmentLink(a.URL) {
				continue
			}
			f := ForumChatFile{Name: a.Filename, URL: a.URL}
			if _, image := messageImageExtensions[a.ContentType]; image {
				e.Images = append(e.Images, f)
			} else {
				e.Files = append(e.Files, f)
			}
		}
		if m.Poll != nil {
			tally := tallyDiscordPolls([]discordPoll{*m.Poll})
			e.Poll = &tally
		}
		entries = append(entries, e)
	}
	return entries
}

// pollResultNotice reads Discord's notice that a poll ended: its question
// and the winning answer, from the fields of its embed.
func pollResultNotice(m discordChannelMessage) string {
	fields := map[string]string{}
	for _, embed := range m.Embeds {
		for _, f := range embed.Fields {
			fields[f.Name] = f.Value
		}
	}
	question := fields["poll_question_text"]
	winner := fields["victor_answer_text"]
	switch {
	case question != "" && winner != "":
		return "The poll “" + question + "” ended: " + winner + " won."
	case question != "":
		return "The poll “" + question + "” ended."
	}
	return "A poll ended."
}

// discordAttachmentLink says whether a link is on Discord's CDN, the only
// place the page will point an image at.
func discordAttachmentLink(link string) bool {
	parsed, err := url.Parse(link)
	return err == nil && parsed.Scheme == "https" && discordAttachmentHosts[parsed.Host]
}

// handleWebForumChat answers the event's forum thread as a piece of the
// event page, for whoever may edit the event.
func (s *Server) handleWebForumChat(w http.ResponseWriter, r *http.Request) {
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
	if ev.ForumPostID == "" {
		http.Error(w, "this event has no forum post", http.StatusNotFound)
		return
	}
	if s.discord == nil {
		http.Error(w, "no Discord client configured", http.StatusServiceUnavailable)
		return
	}
	messages, err := s.discord.ChannelMessages(ev.ForumPostID, forumChatMessages)
	if err != nil {
		log.Printf("[discord-signup] read forum post of %d: %v", ev.ID, err)
		http.Error(w, "Discord would not show the thread: "+err.Error(), http.StatusBadGateway)
		return
	}
	chat := ForumChat{Entries: forumChatEntries(ev.ForumPostID, messages),
		DiscordURL: "https://discord.com/channels/" + url.PathEscape(ev.GuildID) + "/" + url.PathEscape(ev.ForumPostID),
		More:       len(messages) == forumChatMessages}
	renderFragment(w, "forumchat", chat)
}
