package facebook

import (
	"context"
	"net/url"
	"strconv"
	"time"

	"github.com/medpar/vocero/internal/social"
	"github.com/medpar/vocero/internal/social/meta"
)

// The impression metrics that used to be here ended in 2025 and 2026. These
// replaced them.
var (
	postMetrics = map[string]string{"post_media_view": social.Views, "post_total_media_view_unique": social.Reach, "post_clicks": social.Clicks}
	pageMetrics = map[string]string{"page_media_view": social.Views, "page_total_media_view_unique": social.Reach}
)

type total struct {
	Summary *struct {
		Count *int64 `json:"total_count"`
	} `json:"summary"`
}

type post struct {
	ID       string    `json:"id"`
	Text     string    `json:"message"`
	At       meta.Time `json:"created_time"`
	Link     string    `json:"permalink_url"`
	Picture  string    `json:"full_picture"`
	Likes    total     `json:"reactions"`
	Comments total     `json:"comments"`
	Shares   *struct {
		Count int64 `json:"count"`
	} `json:"shares"`
}

const counts = "shares,reactions.limit(0).summary(total_count),comments.limit(0).summary(total_count)"

func (p post) stats() social.Metrics {
	m := social.Metrics{}
	if s := p.Likes.Summary; s != nil && s.Count != nil {
		m[social.Likes] = *s.Count
	}
	if s := p.Comments.Summary; s != nil && s.Count != nil {
		m[social.Comments] = *s.Count
	}
	if p.Shares != nil {
		m[social.Shares] = p.Shares.Count
	}
	return m
}

// PostMetrics implements social.PostAnalyst.
func (provider) PostMetrics(ctx context.Context, a *social.Account, ids []string) (map[string]social.Metrics, error) {
	g, out := api(a), map[string]social.Metrics{}
	err := meta.Each(ids, func(id string) error {
		var p post
		if err := g.Get(ctx, "/"+id, url.Values{"fields": {counts}}, &p); err != nil {
			return err
		}
		out[id] = p.stats()
		if !meta.Granted(a, canInsights) {
			return nil
		}
		var in meta.Insights
		err := g.Get(ctx, "/"+id+"/insights", url.Values{"metric": {meta.Keys(postMetrics)}, "period": {"lifetime"}}, &in)
		in.Into(out[id], postMetrics)
		return err
	})
	return out, err
}

// AccountMetrics implements social.AccountAnalyst. Views and reach are those
// of the last day Facebook has counted. Small Pages have none.
func (provider) AccountMetrics(ctx context.Context, a *social.Account) (social.Metrics, error) {
	var page struct {
		Followers *int64 `json:"followers_count"`
	}
	g, out := api(a), social.Metrics{}
	if err := g.Get(ctx, "/"+a.ExternalID, url.Values{"fields": {"followers_count"}}, &page); err != nil {
		return nil, err
	}
	if page.Followers != nil {
		out[social.Followers] = *page.Followers
	}
	if meta.Granted(a, canInsights) {
		var in meta.Insights
		err := g.Get(ctx, "/"+a.ExternalID+"/insights", url.Values{"metric": {meta.Keys(pageMetrics)}, "period": {"day"}}, &in)
		if err != nil && !meta.Refused(err) {
			return nil, err
		}
		in.Into(out, pageMetrics)
	}
	return out, nil
}

// RecentPosts implements social.PostLister.
func (provider) RecentPosts(ctx context.Context, a *social.Account, since time.Time, limit int) ([]social.ExternalPost, error) {
	q := url.Values{"fields": {"id,message,created_time,permalink_url,full_picture," + counts}, "limit": {strconv.Itoa(min(limit, 100))}}
	var out []social.ExternalPost
	err := meta.List(ctx, api(a), "/"+a.ExternalID+"/published_posts", q, func(p post) bool {
		if p.At.Before(since) || len(out) == limit {
			return false
		}
		out = append(out, social.ExternalPost{ID: p.ID, URL: p.Link, Text: p.Text, Image: p.Picture, At: p.At.Time, Stats: p.stats()})
		return true
	})
	return out, err
}
