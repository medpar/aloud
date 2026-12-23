package meta

import (
	"context"
	"net/url"
	"time"

	"github.com/medpar/vocero/internal/social"
)

// Window is how long after a person's last message an account may answer.
const Window = 24 * time.Hour

// Inbox reads the direct messages of an Instagram account or a Page. A
// conversation is identified by the person's scoped id, because that is what
// webhooks carry and what sending needs. Meta's own thread id goes in Extra.
type Inbox struct {
	API
	Owner    string // id of the account
	Username string // the account's own name, to recognise its messages
	Platform string // "instagram" or "messenger"
}

type party struct {
	ID       ID     `json:"id"`
	Name     string `json:"name"`
	Username string `json:"username"`
}

func (p party) person() social.Person {
	return social.Person{ID: string(p.ID), Name: p.Name, Username: p.Username}
}

type link struct {
	URL string `json:"url"`
}

type message struct {
	ID   string `json:"id"`
	At   Time   `json:"created_time"`
	Text string `json:"message"`
	From party  `json:"from"`
	To   struct {
		Data []party `json:"data"`
	} `json:"to"`
	Attachments struct {
		Data []struct {
			File  string `json:"file_url"`
			Image link   `json:"image_data"`
			Video link   `json:"video_data"`
		} `json:"data"`
	} `json:"attachments"`
}

type thread struct {
	ID       string `json:"id"`
	Updated  Time   `json:"updated_time"`
	Messages struct {
		Data []message `json:"data"`
	} `json:"messages"`
}

func (b Inbox) mine(m message) bool {
	return string(m.From.ID) == b.Owner || b.Username != "" && m.From.Username == b.Username
}

// Conversations lists the ones with news after since, newest first.
func (b Inbox) Conversations(ctx context.Context, since time.Time) ([]social.Conversation, error) {
	var out []social.Conversation
	q := url.Values{"platform": {b.Platform}, "limit": {"25"}, "fields": {"id,updated_time,messages.limit(10){id,created_time,from,to}"}}
	err := List(ctx, b.API, "/"+b.Owner+"/conversations", q, func(t thread) bool {
		if t.Updated.Before(since) {
			return false
		}
		c := social.Conversation{At: t.Updated.Time, Extra: map[string]string{"thread": t.ID}}
		for _, m := range t.Messages.Data { // newest first
			if !b.mine(m) {
				c.Person, c.Until = m.From.person(), m.At.Add(Window)
				break
			}
			if len(m.To.Data) > 0 {
				c.Person = m.To.Data[0].person()
			}
		}
		c.ID = c.Person.ID
		// None of the last messages is theirs, so their window closed no later
		// than a day after the oldest of these.
		if n := len(t.Messages.Data); c.Until.IsZero() && n > 0 {
			c.Until = t.Messages.Data[n-1].At.Add(Window)
		}
		if c.ID != "" {
			out = append(out, c)
		}
		return true
	})
	return out, err
}

// Messages reads a conversation. Meta only opens the 20 latest messages.
func (b Inbox) Messages(ctx context.Context, c social.Conversation, since time.Time) ([]social.Message, error) {
	id := c.Extra["thread"]
	if id == "" { // the conversation came from a webhook
		var found struct {
			Data []thread `json:"data"`
		}
		if err := b.Get(ctx, "/"+b.Owner+"/conversations", url.Values{"platform": {b.Platform}, "user_id": {c.ID}}, &found); err != nil {
			return nil, err
		}
		if len(found.Data) == 0 {
			return nil, nil
		}
		id = found.Data[0].ID
	}
	var t thread
	err := b.Get(ctx, "/"+id, messageFields(",attachments"), &t)
	if Refused(err) { // the Instagram guide lists the other fields only
		err = b.Get(ctx, "/"+id, messageFields(""), &t)
	}
	if err != nil {
		return nil, err
	}
	var out []social.Message
	for _, m := range t.Messages.Data {
		if m.At.Before(since) {
			continue
		}
		x := social.Message{ID: m.ID, ConversationID: c.ID, Text: m.Text, From: m.From.person(), Mine: b.mine(m), At: m.At.Time}
		for _, a := range m.Attachments.Data {
			for _, f := range []social.Attachment{{Kind: social.Image, URL: a.Image.URL}, {Kind: social.Video, URL: a.Video.URL}, {Kind: "file", URL: a.File}} {
				if f.URL != "" {
					x.Attachments = append(x.Attachments, f)
					break
				}
			}
		}
		out = append(out, x)
	}
	return out, nil
}

func messageFields(more string) url.Values {
	return url.Values{"fields": {"messages.limit(20){id,created_time,from,to,message" + more + "}"}}
}

// Send posts one message. body is the request to the Send API and text what
// to show for it.
func (b Inbox) Send(ctx context.Context, r social.Request, text string) (*social.Message, error) {
	r.URL, r.Publishes = "/"+b.Owner+"/messages", true
	var out struct {
		To ID     `json:"recipient_id"`
		ID string `json:"message_id"`
	}
	if err := b.Call(ctx, r, &out); err != nil {
		return nil, err
	}
	return &social.Message{ID: out.ID, ConversationID: string(out.To), Text: text, Mine: true, At: time.Now().UTC(),
		From: social.Person{ID: b.Owner, Username: b.Username}}, nil
}

// PrivateReply answers a comment with a message. Meta allows one per comment,
// within seven days.
func (b Inbox) PrivateReply(ctx context.Context, commentID, text string) (*social.Message, error) {
	return b.Send(ctx, social.Request{JSON: map[string]any{
		"recipient": map[string]string{"comment_id": commentID},
		"message":   map[string]string{"text": text},
	}}, text)
}
