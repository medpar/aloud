package facebook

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

// Edit implements social.Editor.
func (provider) Edit(ctx context.Context, a *social.Account, postID, text string) error {
	return api(a).Post(ctx, "/"+postID, url.Values{"message": {text}}, nil)
}

// Delete implements social.Deleter.
func (provider) Delete(ctx context.Context, a *social.Account, postID string) error {
	return api(a).Delete(ctx, "/"+postID)
}

type person struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// Comments implements social.Commenter.
func (provider) Comments(ctx context.Context, a *social.Account, q social.CommentQuery) ([]social.Comment, error) {
	if !meta.Granted(a, canRead) {
		return nil, social.ErrUnsupported("Reading comments")
	}
	type comment struct {
		ID     string    `json:"id"`
		Text   string    `json:"message"`
		At     meta.Time `json:"created_time"`
		Likes  int       `json:"like_count"`
		Hidden bool      `json:"is_hidden"`
		Link   string    `json:"permalink_url"`
		From   person    `json:"from"` // missing when Facebook hides who wrote it
		Parent struct {
			ID string `json:"id"`
		} `json:"parent"`
	}
	var out []social.Comment
	err := meta.Each(q.PostIDs, func(post string) error {
		// stream lists replies next to comments, so the newest are always first.
		return meta.List(ctx, api(a), "/"+post+"/comments", url.Values{"filter": {"stream"}, "order": {"reverse_chronological"}, "limit": {"50"},
			"fields": {"id,message,created_time,like_count,is_hidden,permalink_url,from,parent{id}"}}, func(c comment) bool {
			if !c.At.After(q.Since) {
				return false
			}
			out = append(out, social.Comment{ID: c.ID, PostID: post, ParentID: c.Parent.ID, Text: c.Text, At: c.At.Time, Likes: c.Likes, Hidden: c.Hidden,
				URL: c.Link, Author: social.Person{ID: c.From.ID, Name: c.From.Name}, Mine: c.From.ID == a.ExternalID})
			return true
		})
	})
	return out, err
}

// Reply implements social.Commenter.
func (provider) Reply(ctx context.Context, a *social.Account, c social.Comment, text string) (*social.Comment, error) {
	if !meta.Granted(a, canComment) {
		return nil, social.ErrUnsupported("Answering comments")
	}
	to := c.ID
	if to == "" {
		to = c.PostID
	}
	id, err := api(a).Create(ctx, "/"+to+"/comments", url.Values{"message": {text}})
	if err != nil {
		return nil, err
	}
	return &social.Comment{ID: id, PostID: c.PostID, ParentID: c.ID, Text: text, At: time.Now().UTC(), Mine: true,
		Author: social.Person{ID: a.ExternalID, Username: a.Username, Name: a.Name, Avatar: a.Avatar, URL: a.URL}}, nil
}

// HideComment implements social.CommentHider.
func (provider) HideComment(ctx context.Context, a *social.Account, c social.Comment, hidden bool) error {
	return api(a).Post(ctx, "/"+c.ID, url.Values{"is_hidden": {strconv.FormatBool(hidden)}}, nil)
}

// LikeComment implements social.CommentLiker.
func (provider) LikeComment(ctx context.Context, a *social.Account, c social.Comment, like bool) error {
	if !like {
		return api(a).Delete(ctx, "/"+c.ID+"/likes")
	}
	return api(a).Post(ctx, "/"+c.ID+"/likes", url.Values{}, nil)
}

// DeleteComment implements social.CommentDeleter.
func (provider) DeleteComment(ctx context.Context, a *social.Account, c social.Comment) error {
	return api(a).Delete(ctx, "/"+c.ID)
}

func inbox(a *social.Account) meta.Inbox {
	return meta.Inbox{API: api(a), Owner: a.ExternalID, Platform: "messenger"}
}

// PrivateReply implements social.PrivateReplier.
func (provider) PrivateReply(ctx context.Context, a *social.Account, c social.Comment, text string) (*social.Message, error) {
	if !meta.Granted(a, canMessage) {
		return nil, social.ErrUnsupported("Sending messages")
	}
	return inbox(a).PrivateReply(ctx, c.ID, text)
}

// Conversations implements social.Messenger.
func (provider) Conversations(ctx context.Context, a *social.Account, since time.Time) ([]social.Conversation, error) {
	if !meta.Granted(a, canMessage) {
		return nil, social.ErrUnsupported("Reading messages")
	}
	return inbox(a).Conversations(ctx, since)
}

// Messages implements social.Messenger.
func (provider) Messages(ctx context.Context, a *social.Account, c social.Conversation, since time.Time) ([]social.Message, error) {
	return inbox(a).Messages(ctx, c, since)
}

// Send implements social.Messenger. A message holds text or one file, so they
// go separately.
func (provider) Send(ctx context.Context, a *social.Account, c social.Conversation, text string, files []social.Media) (*social.Message, error) {
	if n := social.Count(text, social.Runes); n > 2000 {
		return nil, social.Errf(social.Invalid, "A Messenger message can have 2,000 characters and this one has %d.", n).WithFix("Split it into two messages.")
	}
	to := map[string]string{"id": c.ID}
	var last *social.Message
	for _, f := range files {
		kind := f.Kind
		if kind == social.Document {
			kind = "file"
		}
		recipient, _ := json.Marshal(to)
		message, _ := json.Marshal(map[string]any{"attachment": map[string]any{"type": kind, "payload": map[string]bool{"is_reusable": true}}})
		m, err := inbox(a).Send(ctx, social.Request{Timeout: 5 * time.Minute, Multipart: []social.Part{
			{Name: "recipient", Value: string(recipient)}, {Name: "messaging_type", Value: "RESPONSE"}, {Name: "message", Value: string(message)},
			{Name: "filedata", Path: f.Path, Filename: f.Name, Mime: f.Mime},
		}}, "")
		if err != nil {
			return nil, err
		}
		m.Attachments = []social.Attachment{{Kind: kind, URL: f.URL}}
		last = m
	}
	if text == "" {
		return last, nil
	}
	return inbox(a).Send(ctx, social.Request{JSON: map[string]any{"recipient": to, "messaging_type": "RESPONSE", "message": map[string]string{"text": text}}}, text)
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
			var v struct {
				Item    string    `json:"item"`
				Verb    string    `json:"verb"`
				Post    string    `json:"post_id"`
				Comment string    `json:"comment_id"`
				Parent  string    `json:"parent_id"` // the post itself for a top comment
				Text    string    `json:"message"`
				At      meta.Time `json:"created_time"`
				From    person    `json:"from"`
			}
			if ch.Field != "feed" || json.Unmarshal(ch.Value, &v) != nil || v.Item != "comment" || v.Verb != "add" && v.Verb != "edited" {
				continue
			}
			c := &social.Comment{ID: v.Comment, PostID: v.Post, Text: v.Text, At: v.At.Time,
				Author: social.Person{ID: v.From.ID, Name: v.From.Name}, Mine: v.From.ID == string(e.ID)}
			if v.Parent != v.Post && !strings.HasSuffix(v.Post, "_"+v.Parent) {
				c.ParentID = v.Parent
			}
			out = append(out, social.InboundEvent{AccountExternalID: string(e.ID), Comment: c})
		}
	}
	return out, nil
}
