package instagram

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/medpar/vocero/internal/social"
	"github.com/medpar/vocero/internal/social/meta"
)

type comment struct {
	ID        meta.ID   `json:"id"`
	CommentID meta.ID   `json:"comment_id"` // the name of ID in some webhooks
	Text      string    `json:"text"`
	At        meta.Time `json:"timestamp"`
	Likes     int       `json:"like_count"`
	Hidden    bool      `json:"hidden"`
	Parent    meta.ID   `json:"parent_id"`
	Username  string    `json:"username"`
	From      struct {
		ID       meta.ID `json:"id"`
		Username string  `json:"username"`
	} `json:"from"`
	Media struct {
		ID meta.ID `json:"id"`
	} `json:"media"`
	Replies struct {
		Data []comment `json:"data"`
	} `json:"replies"`
}

func (c comment) social(a *social.Account, post, parent string) social.Comment {
	name := c.From.Username
	if name == "" {
		name = c.Username
	}
	id := string(c.ID)
	if id == "" {
		id = string(c.CommentID)
	}
	return social.Comment{ID: id, PostID: post, ParentID: parent, Text: c.Text, At: c.At.Time, Likes: c.Likes, Hidden: c.Hidden,
		Author: social.Person{ID: string(c.From.ID), Username: name, URL: "https://www.instagram.com/" + name + "/"},
		Mine:   string(c.From.ID) == a.ExternalID || name == a.Username}
}

const commentFields = "id,text,timestamp,like_count,hidden,username,from"

// Comments implements social.Commenter. It includes posts of other people that
// mention the account.
func (provider) Comments(ctx context.Context, a *social.Account, q social.CommentQuery) ([]social.Comment, error) {
	if !can(a, canComment) {
		return nil, social.ErrUnsupported("Reading comments")
	}
	g := api(a)
	var out []social.Comment
	add := func(c social.Comment) {
		if c.At.After(q.Since) {
			out = append(out, c)
		}
	}
	err := meta.Each(q.PostIDs, func(post string) error {
		fields := url.Values{"fields": {commentFields + ",replies{" + commentFields + "}"}, "limit": {"50"}}
		// All pages are read because a new reply can sit below an old comment.
		return meta.List(ctx, g, "/"+post+"/comments", fields, func(c comment) bool {
			add(c.social(a, post, ""))
			for _, r := range c.Replies.Data {
				add(r.social(a, post, string(c.ID)))
			}
			return true
		})
	})
	if err != nil {
		return nil, err
	}
	type tagged struct {
		media
		Username string `json:"username"`
	}
	err = meta.List(ctx, g, "/"+a.ExternalID+"/tags", url.Values{"fields": {"id,username,caption,permalink,timestamp"}, "limit": {"25"}}, func(m tagged) bool {
		if !m.At.After(q.Since) {
			return false
		}
		out = append(out, social.Comment{ID: m.ID, PostID: m.ID, Text: m.Caption, At: m.At.Time, URL: m.Permalink, Mention: true,
			Author: social.Person{Username: m.Username, URL: "https://www.instagram.com/" + m.Username + "/"}})
		return true
	})
	if meta.Refused(err) { // mentions are extra: the comments still count
		err = nil
	}
	return out, err
}

// Reply implements social.Commenter.
func (provider) Reply(ctx context.Context, a *social.Account, c social.Comment, text string) (*social.Comment, error) {
	if !can(a, canComment) {
		return nil, social.ErrUnsupported("Answering comments")
	}
	path, form := "/"+c.ID+"/replies", url.Values{"message": {text}}
	switch {
	case c.Mention:
		if !strings.Contains(strings.ToLower(c.Text), "@"+strings.ToLower(a.Username)) {
			return nil, social.Errf(social.Invalid, "Instagram only allows answers to posts whose caption mentions you. This one tags you in the picture.").
				WithFix("Answer it in the Instagram app.")
		}
		path = "/" + a.ExternalID + "/mentions"
		form.Set("media_id", c.PostID)
	case c.ID == "":
		path = "/" + c.PostID + "/comments"
	}
	id, err := api(a).Create(ctx, path, form)
	if err != nil {
		return nil, err
	}
	return &social.Comment{ID: id, PostID: c.PostID, ParentID: c.ID, Text: text, At: time.Now().UTC(), Mine: true,
		Author: social.Person{ID: a.ExternalID, Username: a.Username, Name: a.Name, Avatar: a.Avatar, URL: a.URL}}, nil
}

// HideComment implements social.CommentHider.
func (provider) HideComment(ctx context.Context, a *social.Account, c social.Comment, hidden bool) error {
	return api(a).Post(ctx, "/"+c.ID, url.Values{"hide": {strconv.FormatBool(hidden)}}, nil)
}

// DeleteComment implements social.CommentDeleter.
func (provider) DeleteComment(ctx context.Context, a *social.Account, c social.Comment) error {
	return api(a).Delete(ctx, "/"+c.ID)
}

func inbox(a *social.Account) meta.Inbox {
	return meta.Inbox{API: api(a), Owner: a.ExternalID, Username: a.Username, Platform: "instagram"}
}

// PrivateReply implements social.PrivateReplier.
func (provider) PrivateReply(ctx context.Context, a *social.Account, c social.Comment, text string) (*social.Message, error) {
	if !can(a, canMessage) {
		return nil, social.ErrUnsupported("Sending messages")
	}
	return inbox(a).PrivateReply(ctx, c.ID, text)
}

// Conversations implements social.Messenger.
func (provider) Conversations(ctx context.Context, a *social.Account, since time.Time) ([]social.Conversation, error) {
	if !can(a, canMessage) {
		return nil, social.ErrUnsupported("Reading messages")
	}
	return inbox(a).Conversations(ctx, since)
}

// Messages implements social.Messenger.
func (provider) Messages(ctx context.Context, a *social.Account, c social.Conversation, since time.Time) ([]social.Message, error) {
	return inbox(a).Messages(ctx, c, since)
}

// Send implements social.Messenger. Instagram downloads the files itself and
// takes one kind of content per message, so text and files go separately.
func (provider) Send(ctx context.Context, a *social.Account, c social.Conversation, text string, files []social.Media) (*social.Message, error) {
	if len(text) > 1000 {
		return nil, social.Errf(social.Invalid, "An Instagram message can have 1,000 bytes and this one has %d.", len(text)).WithFix("Split it into two messages.")
	}
	var last *social.Message
	send := func(message map[string]any, shown string) error {
		m, err := inbox(a).Send(ctx, social.Request{JSON: map[string]any{"recipient": map[string]string{"id": c.ID}, "message": message}}, shown)
		if err == nil {
			last = m
		}
		return err
	}
	for _, f := range files {
		if f.URL == "" {
			return nil, social.Errf(social.Invalid, "Instagram downloads files itself, and this server has no public address.").WithFix("Set the public HTTPS address of this server.")
		}
	}
	var images []map[string]any
	var shown []social.Attachment
	for _, f := range files {
		kind := f.Kind
		if kind == social.Document {
			kind = "file"
		}
		x := map[string]any{"type": kind, "payload": map[string]string{"url": f.URL}}
		if kind == social.Image { // images travel together, the rest one by one
			images = append(images, x)
			shown = append(shown, social.Attachment{Kind: kind, URL: f.URL})
			continue
		}
		if err := send(map[string]any{"attachment": x}, ""); err != nil {
			return nil, err
		}
		last.Attachments = []social.Attachment{{Kind: kind, URL: f.URL}}
	}
	if images != nil {
		if err := send(map[string]any{"attachments": images}, ""); err != nil {
			return nil, err
		}
		last.Attachments = shown
	}
	if text != "" {
		if err := send(map[string]any{"text": text}, text); err != nil {
			return nil, err
		}
	}
	return last, nil
}

// Challenge implements social.Webhooker.
func (provider) Challenge(r *http.Request, _ []byte, app map[string]string) (int, []byte, bool) {
	return meta.Challenge(r, app)
}

// Receive implements social.Webhooker.
func (provider) Receive(r *http.Request, body []byte, app map[string]string) ([]social.InboundEvent, error) {
	if err := meta.Verify(r, body, app); err != nil {
		return nil, err
	}
	var d meta.Delivery
	if err := json.Unmarshal(body, &d); err != nil {
		return nil, err
	}
	var out []social.InboundEvent
	for _, e := range d.Entry {
		out = append(out, e.Messages()...)
		for _, ch := range e.All() {
			var c comment
			if ch.Field != "comments" || json.Unmarshal(ch.Value, &c) != nil {
				continue
			}
			if c.At.IsZero() {
				c.At = e.Time
			}
			got := c.social(&social.Account{ExternalID: string(e.ID)}, string(c.Media.ID), string(c.Parent))
			if got.ID != "" {
				out = append(out, social.InboundEvent{AccountExternalID: string(e.ID), Comment: &got})
			}
		}
	}
	return out, nil
}
