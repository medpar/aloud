package app

import (
	"context"
	"net/url"
	"strings"
	"time"

	"github.com/medpar/vocero/internal/social"
	"github.com/medpar/vocero/internal/store"
)

// ShortLink is a link that counts clicks.
type ShortLink struct {
	Code    string    `json:"code"`
	Short   string    `json:"short"`
	URL     string    `json:"url"`
	PostID  string    `json:"postId,omitempty"`
	Clicks  int       `json:"clicks"`
	Created time.Time `json:"createdAt"`
}

// LinkInput makes a short link.
type LinkInput struct {
	URL  string `json:"url"`
	Post string `json:"postId,omitempty"`
}

// CreateLink returns a short link. The same address for the same post keeps its link.
func (a *App) CreateLink(ctx context.Context, in LinkInput) (*ShortLink, error) {
	u, err := url.Parse(strings.TrimSpace(in.URL))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, bad("url", "%q is not a web address.", in.URL)
	}
	l := &ShortLink{URL: u.String(), PostID: in.Post, Created: a.Now()}
	if a.DB.R.QueryRowContext(ctx, "SELECT code, clicks FROM links WHERE url = ? AND post_id = ?", l.URL, in.Post).Scan(&l.Code, &l.Clicks) != nil {
		l.Code = store.Secret()[:7]
		if _, err := a.DB.W.ExecContext(ctx, "INSERT INTO links (code, url, post_id, created_at) VALUES (?, ?, ?, ?)", l.Code, l.URL, in.Post, a.now()); err != nil {
			return nil, err
		}
	}
	l.Short = a.URL + "/l/" + l.Code
	return l, nil
}

// LinkQuery filters short links.
type LinkQuery struct {
	Post   string `query:"postId"`
	Cursor string `query:"cursor"`
	Limit  int    `query:"limit"`
}

// ListLinks returns short links with their clicks, newest first.
func (a *App) ListLinks(ctx context.Context, q LinkQuery) (*List[ShortLink], error) {
	limit := page(q.Limit, 50)
	where, args := scope(ctx, "(SELECT profile_id FROM posts WHERE id = links.post_id)")
	if q.Post != "" {
		where, args = where+" AND post_id = ?", append(args, q.Post)
	}
	if q.Cursor != "" {
		where, args = where+" AND created_at < CAST(? AS INTEGER)", append(args, q.Cursor)
	}
	rows, err := a.DB.R.QueryContext(ctx, "SELECT code, url, post_id, clicks, created_at FROM links WHERE "+where+" ORDER BY created_at DESC LIMIT ?", append(args, limit+1)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := &List[ShortLink]{Data: []ShortLink{}}
	for rows.Next() {
		var l ShortLink
		var at int64
		if err := rows.Scan(&l.Code, &l.URL, &l.PostID, &l.Clicks, &at); err != nil {
			return nil, err
		}
		l.Short, l.Created = a.URL+"/l/"+l.Code, store.Time(at)
		out.Data = append(out.Data, l)
	}
	if len(out.Data) > limit {
		out.Data = out.Data[:limit]
		out.Next = itoa(store.MS(out.Data[limit-1].Created))
	}
	return out, rows.Err()
}

// Follow counts a click and returns where the link goes.
func (a *App) Follow(ctx context.Context, code string, count bool) (string, error) {
	var to string
	if a.DB.R.QueryRowContext(ctx, "SELECT url FROM links WHERE code = ?", code).Scan(&to) != nil {
		return "", missing("link")
	}
	if count {
		_, _ = a.DB.W.ExecContext(ctx, "UPDATE links SET clicks = clicks + 1 WHERE code = ?", code)
		_, _ = a.DB.W.ExecContext(ctx, "INSERT INTO link_days VALUES (?, ?, 1) ON CONFLICT DO UPDATE SET clicks = clicks + 1", code, a.Now().Format(time.DateOnly))
	}
	return to, nil
}

// shorten replaces the links of a post with ones that count clicks.
func (a *App) shorten(ctx context.Context, p *Post) (err error) {
	swap := func(s string) string {
		return social.URLPattern.ReplaceAllStringFunc(s, func(m string) string {
			if strings.HasPrefix(m, a.URL+"/l/") {
				return m
			}
			link := strings.TrimRight(m, ".,;:!?)")
			l, e := a.CreateLink(ctx, LinkInput{URL: link, Post: p.ID})
			if e != nil {
				err = e
				return m
			}
			return l.Short + m[len(link):]
		})
	}
	p.Text, p.FirstComment = swap(p.Text), swap(p.FirstComment)
	for i := range p.Thread {
		p.Thread[i].Text = swap(p.Thread[i].Text)
	}
	for i := range p.Targets {
		c := p.Targets[i].Custom
		if c == nil {
			continue
		}
		if c.Text != nil {
			s := swap(*c.Text)
			c.Text = &s
		}
		if c.FirstComment != nil {
			s := swap(*c.FirstComment)
			c.FirstComment = &s
		}
		if c.Thread != nil {
			for j := range *c.Thread {
				(*c.Thread)[j].Text = swap((*c.Thread)[j].Text)
			}
		}
	}
	return err
}
