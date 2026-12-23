package threads

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/medpar/vocero/internal/social"
	"github.com/medpar/vocero/internal/social/meta"
)

type post struct {
	ID        meta.ID   `json:"id"`
	Text      string    `json:"text"`
	Type      string    `json:"media_type"`
	URL       string    `json:"media_url"`
	Thumbnail string    `json:"thumbnail_url"`
	Permalink string    `json:"permalink"`
	At        meta.Time `json:"timestamp"`
	Username  string    `json:"username"`
	Status    string    `json:"hide_status"`
	RepliedTo struct {
		ID meta.ID `json:"id"`
	} `json:"replied_to"`
	Root struct {
		ID       meta.ID `json:"id"`
		Owner    meta.ID `json:"owner_id"` // only in webhooks, like Username
		Username string  `json:"username"`
	} `json:"root_post"`
}

func (p post) comment(username, root string) social.Comment {
	c := social.Comment{ID: string(p.ID), PostID: root, Text: p.Text, At: p.At.Time, URL: p.Permalink, Mine: username != "" && p.Username == username,
		Author: social.Person{Username: p.Username, URL: profile(p.Username)}}
	if parent := string(p.RepliedTo.ID); parent != root {
		c.ParentID = parent
	}
	switch p.Status {
	case "HIDDEN", "COVERED", "BLOCKED", "RESTRICTED":
		c.Hidden = true
	}
	return c
}

const replyFields = "id,text,username,permalink,timestamp,replied_to{id},root_post{id}"

// Comments implements social.Commenter.
func (provider) Comments(ctx context.Context, a *social.Account, q social.CommentQuery) ([]social.Comment, error) {
	if !meta.Granted(a, canRead) {
		return nil, social.ErrUnsupported("Reading replies")
	}
	g := api(a)
	var out []social.Comment
	err := meta.Each(q.PostIDs, func(id string) error {
		// conversation has the replies to replies too, newest first.
		return meta.List(ctx, g, "/"+id+"/conversation", url.Values{"fields": {replyFields + ",hide_status"}, "reverse": {"true"}}, func(p post) bool {
			if !p.At.After(q.Since) {
				return false
			}
			out = append(out, p.comment(a.Username, id))
			return true
		})
	})
	if err != nil || !meta.Granted(a, canMention) {
		return out, err
	}
	m := url.Values{"fields": {replyFields}}
	if !q.Since.IsZero() {
		m.Set("since", strconv.FormatInt(q.Since.Unix(), 10))
	}
	err = meta.List(ctx, g, "/"+a.ExternalID+"/mentions", m, func(p post) bool {
		if p.At.After(q.Since) {
			c := p.comment(a.Username, string(p.ID))
			c.ParentID, c.Mention = "", true
			out = append(out, c)
		}
		return true
	})
	if meta.Refused(err) { // mentions are extra: the replies still count
		err = nil
	}
	return out, err
}

// Reply implements social.Commenter.
func (provider) Reply(ctx context.Context, a *social.Account, c social.Comment, text string) (*social.Comment, error) {
	if !meta.Granted(a, canManage) {
		return nil, social.ErrUnsupported("Answering replies")
	}
	to := c.ID
	if to == "" {
		to = c.PostID
	}
	p := &social.Post{Text: text, State: map[string]string{}}
	p.Save = func(k, v string) error { p.State[k] = v; return nil }
	if err := check(p); err != nil {
		return nil, err
	}
	id, err := send(ctx, a, p, "", social.ThreadItem{Text: text}, url.Values{"reply_to_id": {to}})
	if err != nil {
		return nil, err
	}
	return &social.Comment{ID: id, PostID: c.PostID, ParentID: c.ID, Text: text, At: time.Now().UTC(), Mine: true,
		Author: social.Person{ID: a.ExternalID, Username: a.Username, Name: a.Name, Avatar: a.Avatar, URL: a.URL}}, nil
}

// HideComment implements social.CommentHider. Hiding a reply hides the answers
// below it, and only direct replies to a post can be hidden.
func (provider) HideComment(ctx context.Context, a *social.Account, c social.Comment, hidden bool) error {
	if !meta.Granted(a, canManage) {
		return social.ErrUnsupported("Hiding replies")
	}
	if c.ParentID != "" {
		return social.Errf(social.Invalid, "Threads can only hide direct replies to your post.").WithFix("Hide the reply above this one.")
	}
	return api(a).Post(ctx, "/"+c.ID+"/manage_reply", url.Values{"hide": {strconv.FormatBool(hidden)}}, nil)
}

// DeleteComment implements social.CommentDeleter for the account's own
// replies, which are posts like any other.
func (p provider) DeleteComment(ctx context.Context, a *social.Account, c social.Comment) error {
	if !c.Mine {
		return social.Errf(social.Invalid, "Threads only lets you delete your own replies.").WithFix("Hide the reply instead.")
	}
	return p.Delete(ctx, a, c.ID)
}

var postMetrics = map[string]string{"views": social.Views, "likes": social.Likes, "replies": social.Comments}

// PostMetrics implements social.PostAnalyst. Reposts, quotes and shares add up
// to one number.
func (provider) PostMetrics(ctx context.Context, a *social.Account, ids []string) (map[string]social.Metrics, error) {
	if !meta.Granted(a, canInsights) {
		return nil, social.ErrUnsupported("Reading statistics")
	}
	g, out := api(a), map[string]social.Metrics{}
	err := meta.Each(ids, func(id string) error {
		var in meta.Insights
		if err := g.Get(ctx, "/"+id+"/insights", url.Values{"metric": {"views,likes,replies,reposts,quotes,shares"}}, &in); err != nil {
			return err
		}
		m := social.Metrics{}
		in.Into(m, postMetrics)
		for _, name := range []string{"reposts", "quotes", "shares"} {
			one := social.Metrics{}
			in.Into(one, map[string]string{name: social.Shares})
			if n, ok := one[social.Shares]; ok {
				m[social.Shares] += n
			}
		}
		out[id] = m
		return nil
	})
	return out, err
}

// AccountMetrics implements social.AccountAnalyst. The views Threads reports
// for an account are left out: they count visits to the profile, not to posts.
func (provider) AccountMetrics(ctx context.Context, a *social.Account) (social.Metrics, error) {
	if !meta.Granted(a, canInsights) {
		return nil, social.ErrUnsupported("Reading statistics")
	}
	var in meta.Insights
	if err := api(a).Get(ctx, "/"+a.ExternalID+"/threads_insights", url.Values{"metric": {"followers_count"}}, &in); err != nil {
		return nil, err
	}
	out := social.Metrics{}
	in.Into(out, map[string]string{"followers_count": social.Followers})
	return out, nil
}

// RecentPosts implements social.PostLister.
func (provider) RecentPosts(ctx context.Context, a *social.Account, since time.Time, limit int) ([]social.ExternalPost, error) {
	q := url.Values{"fields": {"id,media_type,media_url,thumbnail_url,permalink,text,timestamp"}, "limit": {strconv.Itoa(min(limit, 100))}}
	var out []social.ExternalPost
	err := meta.List(ctx, api(a), "/"+a.ExternalID+"/threads", q, func(p post) bool {
		if p.At.Before(since) || len(out) == limit {
			return false
		}
		if p.Type == "REPOST_FACADE" { // somebody else's post
			return true
		}
		x := social.ExternalPost{ID: string(p.ID), URL: p.Permalink, Text: p.Text, Image: p.Thumbnail, At: p.At.Time}
		if x.Image == "" && p.Type != "VIDEO" {
			x.Image = p.URL
		}
		out = append(out, x)
		return true
	})
	return out, err
}

// Challenge implements social.Webhooker.
func (provider) Challenge(r *http.Request, _ []byte, app map[string]string) (int, []byte, bool) {
	return meta.Challenge(r, app)
}

// Receive implements social.Webhooker. There is no Subscriber, because Threads
// has one subscription for the whole app, made in the Meta dashboard.
func (provider) Receive(r *http.Request, body []byte, app map[string]string) ([]social.InboundEvent, error) {
	if err := meta.Verify(r, body, app); err != nil {
		return nil, err
	}
	var d struct {
		Target meta.ID `json:"target_id"`
		Values struct {
			Field string `json:"field"`
			Value post   `json:"value"`
		} `json:"values"`
	}
	if err := json.Unmarshal(body, &d); err != nil {
		return nil, err
	}
	p := d.Values.Value
	if p.ID == "" {
		return nil, nil
	}
	switch d.Values.Field {
	case "replies":
		c := p.comment(p.Root.Username, string(p.Root.ID))
		return []social.InboundEvent{{AccountExternalID: string(p.Root.Owner), Comment: &c}}, nil
	case "mentions":
		c := p.comment("", string(p.ID))
		c.ParentID, c.Mention = "", true
		return []social.InboundEvent{{AccountExternalID: string(d.Target), Comment: &c}}, nil
	}
	return nil, nil
}
