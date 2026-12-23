package slack

import (
	"context"
	"html"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/medpar/vocero/internal/social"
)

type item struct {
	TS        string `json:"ts"`
	User      string `json:"user"`
	BotID     string `json:"bot_id"`
	Username  string `json:"username"` // apps that post under their own name
	Text      string `json:"text"`
	Replies   int64  `json:"reply_count"`
	Reactions []struct {
		Count int64 `json:"count"`
	} `json:"reactions"`
	Files []struct {
		Name string `json:"name"`
	} `json:"files"`
}

func (m item) likes() (n int64) {
	for _, r := range m.Reactions {
		n += r.Count
	}
	return n
}

func (m item) at() time.Time {
	sec, micro, _ := strings.Cut(m.TS, ".")
	s, _ := strconv.ParseInt(sec, 10, 64)
	us, _ := strconv.ParseInt(micro, 10, 64)
	return time.Unix(s, us*1000).UTC()
}

// people looks up members once per read. Messages only carry their ids.
type people map[string]social.Person

func (known people) get(ctx context.Context, a *social.Account, id string) social.Person {
	if p, ok := known[id]; ok {
		return p
	}
	var out struct {
		User struct {
			Name    string `json:"name"`
			Real    string `json:"real_name"`
			Profile struct {
				Display string `json:"display_name"`
				Image   string `json:"image_72"`
			} `json:"profile"`
		} `json:"user"`
	}
	p := social.Person{ID: id}
	// A name is nice to have. Without it the comment is still worth showing.
	if call(ctx, a, "users.info", social.Request{Form: url.Values{"user": {id}}}, &out) == nil {
		p.Name = first(out.User.Profile.Display, out.User.Real, out.User.Name)
		p.Username, p.Avatar = out.User.Name, out.User.Profile.Image
	}
	known[id] = p
	return p
}

var token = regexp.MustCompile(`<([@#!]?)([^<>|]+)(?:\|([^<>]*))?>`)

// readable turns Slack's markup into what people see.
func readable(text string, name func(id string) string) string {
	text = token.ReplaceAllStringFunc(text, func(s string) string {
		m := token.FindStringSubmatch(s)
		switch kind, target, label := m[1], m[2], m[3]; {
		case kind == "@":
			return "@" + first(label, name(target), target)
		case kind == "#":
			return "#" + first(label, target)
		case kind == "!":
			return "@" + strings.TrimPrefix(first(label, target), "@")
		case label != "" && label != target:
			return label + " (" + target + ")"
		default:
			return target
		}
	})
	return html.UnescapeString(text)
}

// Comments reads the answers in the thread of each post.
func (provider) Comments(ctx context.Context, a *social.Account, q social.CommentQuery) ([]social.Comment, error) {
	if !isBot(a) {
		return nil, social.ErrUnsupported("Reading replies").WithFix("Connect Slack with a bot token instead of a webhook.")
	}
	var out []social.Comment
	known := people{}
	for _, id := range q.PostIDs {
		channel, ts := splitID(id)
		if isFile(ts) {
			continue
		}
		form := url.Values{"channel": {channel}, "ts": {ts}, "limit": {"200"}}
		if !q.Since.IsZero() {
			form.Set("oldest", strconv.FormatInt(q.Since.Unix(), 10))
		}
		for range 10 {
			var page struct {
				Messages []item `json:"messages"`
				More     cursor `json:"response_metadata"`
			}
			err := call(ctx, a, "conversations.replies", social.Request{Form: form}, &page)
			if hasCode(err, "thread_not_found", "message_not_found") {
				break
			}
			if err != nil {
				return nil, err
			}
			for _, m := range page.Messages {
				if m.TS == ts || m.User == a.Meta["user"] || m.BotID != "" && m.BotID == a.Meta["bot"] || !m.at().After(q.Since) {
					continue // the post itself, or what Vocero wrote and already has
				}
				who := social.Person{ID: m.BotID, Name: m.Username}
				if m.User != "" {
					who = known.get(ctx, a, m.User)
				}
				text := readable(m.Text, func(id string) string { return known.get(ctx, a, id).Name })
				if text == "" && len(m.Files) > 0 {
					text = "[File] " + m.Files[0].Name
				}
				out = append(out, social.Comment{
					ID: channel + "/" + m.TS, PostID: id, Text: text, Author: who, At: m.at(), Likes: int(m.likes()), URL: threadLink(a, channel, m.TS, ts),
				})
			}
			if page.More.Next == "" {
				break
			}
			form.Set("cursor", page.More.Next)
		}
	}
	return out, nil
}

// threadLink has the shape of the links Slack's "Copy link" gives.
func threadLink(a *social.Account, channel, ts, thread string) string {
	base, _, ok := strings.Cut(a.URL, "archives/")
	if !ok {
		return ""
	}
	return base + "archives/" + channel + "/p" + strings.Replace(ts, ".", "", 1) + "?thread_ts=" + thread + "&cid=" + channel
}

// Reply answers in the thread. Slack threads have one level, so an answer to
// an answer goes there too.
func (provider) Reply(ctx context.Context, a *social.Account, c social.Comment, text string) (*social.Comment, error) {
	if !isBot(a) {
		return nil, social.ErrUnsupported("Replying").WithFix("Connect Slack with a bot token instead of a webhook.")
	}
	channel, ts := splitID(first(c.PostID, c.ID))
	id, err := publishText(ctx, a, text, nil, channel, ts)
	if err != nil {
		return nil, err
	}
	_, mine := splitID(id)
	return &social.Comment{
		ID: id, PostID: c.PostID, ParentID: c.ID, Text: text, At: item{TS: mine}.at(), Mine: true, URL: threadLink(a, channel, mine, ts),
		Author: social.Person{ID: a.Meta["user"], Name: a.Username},
	}, nil
}

// LikeComment reacts with a thumbs up.
func (provider) LikeComment(ctx context.Context, a *social.Account, c social.Comment, like bool) error {
	if !isBot(a) {
		return social.ErrUnsupported("Reacting to replies")
	}
	channel, ts := splitID(c.ID)
	method, done := "reactions.remove", "no_reaction"
	if like {
		method, done = "reactions.add", "already_reacted"
	}
	err := call(ctx, a, method, social.Request{Form: url.Values{"channel": {channel}, "timestamp": {ts}, "name": {"thumbsup"}}}, nil)
	if hasCode(err, done) {
		return nil
	}
	return err
}

// DeleteComment removes a reply the app wrote.
func (p provider) DeleteComment(ctx context.Context, a *social.Account, c social.Comment) error {
	return p.Delete(ctx, a, c.ID)
}

// PostMetrics counts reactions as likes and the answers in the thread as
// comments. Slack reports nothing else.
func (provider) PostMetrics(ctx context.Context, a *social.Account, ids []string) (map[string]social.Metrics, error) {
	if !isBot(a) {
		return nil, social.ErrUnsupported("Reading reactions").WithFix("Connect Slack with a bot token instead of a webhook.")
	}
	out := map[string]social.Metrics{}
	for _, id := range ids {
		channel, ts := splitID(id)
		if isFile(ts) {
			continue
		}
		var page struct {
			Messages []item `json:"messages"`
		}
		err := call(ctx, a, "conversations.replies", social.Request{Form: url.Values{"channel": {channel}, "ts": {ts}, "limit": {"1"}}}, &page)
		if hasCode(err, "thread_not_found", "message_not_found") {
			continue
		}
		if err != nil {
			return nil, err
		}
		for _, m := range page.Messages {
			if m.TS == ts {
				out[id] = social.Metrics{social.Likes: m.likes(), social.Comments: m.Replies}
			}
		}
	}
	return out, nil
}
