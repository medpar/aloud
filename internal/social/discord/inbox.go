package discord

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/medpar/vocero/internal/social"
)

// Message types a person writes. The others are notes such as "Anna joined".
const (
	ordinary = 0
	answer   = 19
)

// snowflake is the smallest id a message sent at t can have.
func snowflake(t time.Time) string {
	return strconv.FormatInt(max(t.UnixMilli()-1420070400000, 0)<<22, 10)
}

// Comments reads what people wrote in the thread under each post, and direct
// replies to it in the channel.
func (provider) Comments(ctx context.Context, a *social.Account, q social.CommentQuery) ([]social.Comment, error) {
	if !isBot(a) {
		return nil, social.ErrUnsupported("Reading replies").WithFix("Connect a bot instead of a webhook.")
	}
	var out []social.Comment
	posts := map[string]map[string]bool{} // channel → our messages in it
	for _, id := range q.PostIDs {
		channel, msg := splitID(id)
		list, err := after(ctx, a, msg, q.Since, msg)
		if err != nil && !hasCode(err, unknownChannel) { // nobody opened a thread
			return nil, err
		}
		for _, m := range list {
			if c, ok := comment(a, m); ok && m.ID != msg {
				c.PostID = id
				if m.Type == answer && m.Reference != nil && m.Reference.Message != msg {
					c.ParentID = m.Channel + "/" + m.Reference.Message
				}
				out = append(out, c)
			}
		}
		if channel != msg {
			if posts[channel] == nil {
				posts[channel] = map[string]bool{}
			}
			posts[channel][msg] = true
		}
	}
	for channel, ours := range posts {
		oldest := ""
		for id := range ours {
			if oldest == "" || newer(oldest, id) {
				oldest = id
			}
		}
		list, err := after(ctx, a, channel, q.Since, oldest)
		if err != nil {
			return nil, err
		}
		above := map[string]string{} // reply → the post at the top
		for i := len(list) - 1; i >= 0; i-- {
			m := list[i] // oldest first, so answers to answers find their post
			if m.Type != answer || m.Reference == nil {
				continue
			}
			up := m.Reference.Message
			post, nested := above[up]
			if ours[up] {
				post = up
			}
			if post == "" {
				continue
			}
			above[m.ID] = post
			if c, ok := comment(a, m); ok {
				c.PostID = channel + "/" + post
				if nested {
					c.ParentID = channel + "/" + up
				}
				out = append(out, c)
			}
		}
	}
	return out, nil
}

func newer(a, b string) bool { return len(a) > len(b) || len(a) == len(b) && a > b }

// after returns the messages of a channel since a time or a message, whichever
// is later, newest first.
func after(ctx context.Context, a *social.Account, channel string, since time.Time, first string) ([]message, error) {
	from := first
	if s := snowflake(since); newer(s, from) {
		from = s
	}
	var all []message
	for range 10 {
		var page []message
		r := social.Request{URL: "/channels/" + channel + "/messages", Query: url.Values{"after": {from}, "limit": {"100"}}}
		if err := call(ctx, a, r, &page); err != nil {
			return nil, err
		}
		all = append(page, all...)
		if len(page) < 100 {
			break
		}
		from = page[0].ID
	}
	return all, nil
}

// comment converts a message. ok is false for notes and for the bot's own
// messages, which Vocero wrote and already has.
func comment(a *social.Account, m message) (c social.Comment, ok bool) {
	if m.Type != ordinary && m.Type != answer || m.Author.ID == a.Meta["bot"] {
		return c, false
	}
	text := m.Content
	if text == "" {
		switch {
		case len(m.Attachments) > 0:
			text = "[File] " + m.Attachments[0].Filename
		case len(m.Stickers) > 0:
			text = "[Sticker] " + m.Stickers[0].Name
		default:
			text = "[Discord hides this text until you turn on Message Content Intent for the bot]"
		}
	}
	who := social.Person{ID: m.Author.ID, Name: first(m.Author.GlobalName, m.Author.Username), Username: m.Author.Username, URL: "https://discord.com/users/" + m.Author.ID}
	if m.Author.Avatar != "" {
		who.Avatar = cdn + "/avatars/" + m.Author.ID + "/" + m.Author.Avatar + ".png"
	}
	c = social.Comment{ID: m.id(), Text: text, Author: who, At: m.Timestamp, URL: channelURL(a.Meta["guild"], m.Channel) + "/" + m.ID}
	for _, r := range m.Reactions {
		c.Likes += int(r.Count)
	}
	return c, true
}

func (provider) Reply(ctx context.Context, a *social.Account, c social.Comment, text string) (*social.Comment, error) {
	if !isBot(a) {
		return nil, social.ErrUnsupported("Replying").WithFix("Connect a bot instead of a webhook.")
	}
	channel, msg := splitID(first(c.ID, c.PostID))
	var m message
	err := call(ctx, a, social.Request{URL: "/channels/" + channel + "/messages", Publishes: true, JSON: map[string]any{
		"content": text, "allowed_mentions": map[string]any{"parse": []string{"users"}, "replied_user": true},
		"message_reference": map[string]any{"message_id": msg},
	}}, &m)
	if err != nil {
		return nil, err
	}
	return &social.Comment{
		ID: m.id(), PostID: c.PostID, ParentID: c.ID, Text: text, At: m.Timestamp, Mine: true, URL: channelURL(a.Meta["guild"], m.Channel) + "/" + m.ID,
		Author: social.Person{ID: m.Author.ID, Name: first(m.Author.GlobalName, m.Author.Username), Username: m.Author.Username},
	}, nil
}

// LikeComment reacts with a thumbs up.
func (provider) LikeComment(ctx context.Context, a *social.Account, c social.Comment, like bool) error {
	if !isBot(a) {
		return social.ErrUnsupported("Reacting to replies")
	}
	channel, msg := splitID(c.ID)
	method := http.MethodDelete
	if like {
		method = http.MethodPut
	}
	return call(ctx, a, social.Request{Method: method, URL: "/channels/" + channel + "/messages/" + msg + "/reactions/" + url.PathEscape("👍") + "/@me"}, nil)
}

// DeleteComment removes a reply. For other people's the bot needs to be
// allowed to manage messages.
func (provider) DeleteComment(ctx context.Context, a *social.Account, c social.Comment) error {
	if !isBot(a) {
		return social.ErrUnsupported("Deleting replies")
	}
	channel, msg := splitID(c.ID)
	err := call(ctx, a, social.Request{Method: http.MethodDelete, URL: "/channels/" + channel + "/messages/" + msg}, nil)
	if hasCode(err, unknownMessage) {
		return nil
	}
	return err
}

// PostMetrics counts every reaction as a like, and the messages in the post's
// thread as comments when there is one. Discord reports no views.
func (provider) PostMetrics(ctx context.Context, a *social.Account, ids []string) (map[string]social.Metrics, error) {
	if !isBot(a) {
		return nil, social.ErrUnsupported("Reading reactions").WithFix("Connect a bot instead of a webhook.")
	}
	out := map[string]social.Metrics{}
	for _, id := range ids {
		channel, msg := splitID(id)
		var m message
		err := call(ctx, a, social.Request{URL: "/channels/" + channel + "/messages/" + msg}, &m)
		if hasCode(err, unknownMessage, unknownChannel) {
			continue
		}
		if err != nil {
			return nil, err
		}
		var likes int64
		for _, r := range m.Reactions {
			likes += r.Count
		}
		out[id] = social.Metrics{social.Likes: likes}
		if m.Thread != nil {
			out[id][social.Comments] = m.Thread.Count
		}
	}
	return out, nil
}
