package mastodon

import (
	"context"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/medpar/vocero/internal/social"
)

type thread struct {
	Ancestors   []status `json:"ancestors"`
	Descendants []status `json:"descendants"`
}

func threadOf(ctx context.Context, a *social.Account, id string) (thread, error) {
	var t thread
	err := get(ctx, a, "/api/v1/statuses/"+id+"/context", nil, &t)
	return t, err
}

// Comments reads mentions and quotes. A reply always mentions the person it
// answers, so replies are in there too.
func (*provider) Comments(ctx context.Context, a *social.Account, q social.CommentQuery) ([]social.Comment, error) {
	var out []social.Comment
	posts := map[string]string{} // status replied to → our post at the top of it
	for _, id := range q.PostIDs {
		posts[id] = id
	}
	query := url.Values{"types[]": {"mention", "quote"}, "limit": {"80"}}
	for range 10 {
		var page []struct {
			CreatedAt time.Time `json:"created_at"`
			Type      string    `json:"type"`
			Status    *status   `json:"status"`
		}
		res, err := call(ctx, a, social.Request{URL: "/api/v1/notifications", Query: query}, &page)
		if err != nil {
			return nil, err
		}
		for _, n := range page {
			if !n.CreatedAt.After(q.Since) {
				return out, nil // newest first
			}
			if n.Status == nil || n.Status.Visibility == "direct" {
				continue // private mentions are conversations
			}
			c := comment(a, *n.Status)
			c.At = n.CreatedAt
			up := n.Status.ReplyTo
			if up != "" {
				post, known := posts[up]
				if !known {
					if post, err = ourPost(ctx, a, n.Status.ID); err != nil && !gone(err) {
						return nil, err
					}
					posts[up] = post
				}
				if post != "" {
					c.PostID, c.Mention = post, n.Type == "quote"
					if up != post {
						c.ParentID = up
					}
				}
			}
			out = append(out, c)
		}
		if query = next(res); query == nil || len(page) == 0 {
			break
		}
	}
	return out, nil
}

// ourPost finds the account's earliest post above a reply.
func ourPost(ctx context.Context, a *social.Account, id string) (string, error) {
	t, err := threadOf(ctx, a, id)
	if err != nil {
		return "", err
	}
	for _, s := range t.Ancestors {
		if s.Account.ID == a.Meta["id"] {
			return s.ID, nil
		}
	}
	return "", nil
}

// comment describes a status as a mention; the caller knows if it is a reply.
func comment(a *social.Account, s status) social.Comment {
	return social.Comment{
		ID: s.ID, PostID: s.ID, Text: plain(s.Content), Author: s.Account.person(), At: s.CreatedAt, Likes: int(s.Favourites),
		Mine: s.Account.ID == a.Meta["id"], Mention: true, URL: first(s.URL, s.URI),
		Extra: map[string]string{"acct": s.Account.Acct, "visibility": s.Visibility},
	}
}

// Reply answers with the same visibility and mentions the person, because
// Mastodon only notifies people who are mentioned.
func (*provider) Reply(ctx context.Context, a *social.Account, c social.Comment, text string) (*social.Comment, error) {
	target := first(c.ID, c.PostID)
	acct, visibility := c.Extra["acct"], c.Extra["visibility"]
	if visibility == "" {
		var s status
		if err := get(ctx, a, "/api/v1/statuses/"+target, nil, &s); err != nil {
			return nil, err
		}
		visibility = s.Visibility
		if s.Account.ID != a.Meta["id"] {
			acct = s.Account.Acct
		}
	}
	s, err := say(ctx, a, mention(text, acct), target, visibility, nil)
	if err != nil {
		return nil, err
	}
	r := comment(a, *s)
	r.PostID, r.ParentID, r.Mention, r.Mine = first(c.PostID, target), c.ID, false, true
	return &r, nil
}

// mention puts "@acct" in front unless the text already has it.
func mention(text, acct string) string {
	if acct == "" || strings.Contains(strings.ToLower(text)+" ", "@"+strings.ToLower(acct)+" ") {
		return text
	}
	return "@" + acct + " " + text
}

func say(ctx context.Context, a *social.Account, text, replyTo, visibility string, media []string) (*status, error) {
	in := map[string]any{"status": text, "in_reply_to_id": replyTo, "visibility": visibility}
	if len(media) > 0 {
		in["media_ids"] = media
	}
	var s status
	_, err := call(ctx, a, social.Request{URL: "/api/v1/statuses", JSON: in, Publishes: true}, &s)
	return &s, err
}

func (*provider) LikeComment(ctx context.Context, a *social.Account, c social.Comment, like bool) error {
	verb := "/unfavourite"
	if like {
		verb = "/favourite"
	}
	return send(ctx, a, "/api/v1/statuses/"+c.ID+verb, nil)
}

func (*provider) DeleteComment(ctx context.Context, a *social.Account, c social.Comment) error {
	if !c.Mine {
		return social.Errf(social.Unsupported, "Mastodon only lets people delete their own replies.")
	}
	_, err := call(ctx, a, social.Request{Method: http.MethodDelete, URL: "/api/v1/statuses/" + c.ID}, nil)
	if gone(err) {
		return nil
	}
	return err
}

type conversation struct {
	ID         string    `json:"id"`
	Accounts   []account `json:"accounts"`
	LastStatus *status   `json:"last_status"`
}

// Conversations lists private mentions, which is what Mastodon has instead of
// a separate message service.
func (*provider) Conversations(ctx context.Context, a *social.Account, since time.Time) ([]social.Conversation, error) {
	var out []social.Conversation
	query := url.Values{"limit": {"40"}}
	for range 5 {
		var page []conversation
		res, err := call(ctx, a, social.Request{URL: "/api/v1/conversations", Query: query}, &page)
		if err != nil {
			return nil, err
		}
		fresh := false
		for _, c := range page {
			if c.LastStatus == nil || !c.LastStatus.CreatedAt.After(since) || len(c.Accounts) == 0 {
				continue
			}
			fresh = true
			var accts, names []string
			for _, p := range c.Accounts {
				accts = append(accts, p.Acct)
				names = append(names, first(p.DisplayName, p.Username))
			}
			person := c.Accounts[0].person()
			person.Name = strings.Join(names, ", ")
			out = append(out, social.Conversation{
				ID: c.ID, Person: person, At: c.LastStatus.CreatedAt,
				Extra: map[string]string{"status": c.LastStatus.ID, "accts": strings.Join(accts, " ")},
			})
		}
		if query = next(res); query == nil || !fresh {
			break
		}
	}
	return out, nil
}

// leading matches the mentions a private message has to start with.
var leading = regexp.MustCompile(`^(?:@[\w.-]+(?:@[\w.-]+)?\s+)+`)

func (*provider) Messages(ctx context.Context, a *social.Account, c social.Conversation, since time.Time) ([]social.Message, error) {
	last := c.Extra["status"]
	if last == "" {
		return nil, nil
	}
	var s status
	if err := get(ctx, a, "/api/v1/statuses/"+last, nil, &s); err != nil {
		if gone(err) {
			return nil, nil
		}
		return nil, err
	}
	t, err := threadOf(ctx, a, last)
	if err != nil {
		return nil, err
	}
	var out []social.Message
	for _, s := range append(append(t.Ancestors, s), t.Descendants...) {
		if s.Visibility == "direct" && s.CreatedAt.After(since) {
			out = append(out, message(a, c.ID, s))
		}
	}
	return out, nil
}

func message(a *social.Account, conversation string, s status) social.Message {
	m := social.Message{
		ID: s.ID, ConversationID: conversation, Text: leading.ReplaceAllString(plain(s.Content), ""),
		From: s.Account.person(), Mine: s.Account.ID == a.Meta["id"], At: s.CreatedAt,
	}
	for _, f := range s.Attachments {
		kind := social.Document
		switch f.Type {
		case "image":
			kind = social.Image
		case "video", "gifv":
			kind = social.Video
		}
		m.Attachments = append(m.Attachments, social.Attachment{Kind: kind, URL: f.URL})
	}
	return m
}

func (*provider) Send(ctx context.Context, a *social.Account, c social.Conversation, text string, media []social.Media) (*social.Message, error) {
	var ids []string
	for _, m := range media {
		id, done, err := sendFile(ctx, a, m)
		if err == nil && !done {
			err = ready(ctx, a, id)
		}
		if err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	accts := strings.Fields(first(c.Extra["accts"], c.Person.Username))
	for i := len(accts) - 1; i >= 0; i-- {
		text = mention(text, accts[i])
	}
	s, err := say(ctx, a, text, c.Extra["status"], "direct", ids)
	if err != nil {
		return nil, err
	}
	m := message(a, c.ID, *s)
	return &m, nil
}

// PrivateReply answers a public post with one only its author can see.
func (*provider) PrivateReply(ctx context.Context, a *social.Account, c social.Comment, text string) (*social.Message, error) {
	s, err := say(ctx, a, mention(text, first(c.Extra["acct"], c.Author.Username)), c.ID, "direct", nil)
	if err != nil {
		return nil, err
	}
	m := message(a, "", *s)
	// The answer does not say which conversation it opened. Failing to find
	// out must not look like the message was not sent.
	var recent []conversation
	if get(ctx, a, "/api/v1/conversations", url.Values{"limit": {"5"}}, &recent) == nil {
		for _, r := range recent {
			if r.LastStatus != nil && r.LastStatus.ID == s.ID {
				m.ConversationID = r.ID
			}
		}
	}
	return &m, nil
}
