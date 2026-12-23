package instagram

import (
	"context"
	"net/url"
	"strconv"
	"time"

	"github.com/medpar/vocero/internal/social"
	"github.com/medpar/vocero/internal/social/meta"
)

type media struct {
	ID        string    `json:"id"`
	Caption   string    `json:"caption"`
	Type      string    `json:"media_type"`
	URL       string    `json:"media_url"`
	Thumbnail string    `json:"thumbnail_url"`
	Permalink string    `json:"permalink"`
	At        meta.Time `json:"timestamp"`
	Likes     *int64    `json:"like_count"`
	Comments  *int64    `json:"comments_count"`
}

// RecentPosts implements social.PostLister.
func (provider) RecentPosts(ctx context.Context, a *social.Account, since time.Time, limit int) ([]social.ExternalPost, error) {
	q := url.Values{"fields": {"id,caption,media_type,media_url,thumbnail_url,permalink,timestamp,like_count,comments_count"}, "limit": {strconv.Itoa(min(limit, 100))}}
	var out []social.ExternalPost
	err := meta.List(ctx, api(a), "/"+a.ExternalID+"/media", q, func(m media) bool {
		if m.At.Before(since) || len(out) == limit {
			return false
		}
		p := social.ExternalPost{ID: m.ID, URL: m.Permalink, Text: m.Caption, Image: m.Thumbnail, At: m.At.Time, Stats: social.Metrics{}}
		if p.Image == "" && m.Type != "VIDEO" {
			p.Image = m.URL
		}
		put(p.Stats, social.Likes, m.Likes)
		put(p.Stats, social.Comments, m.Comments)
		out = append(out, p)
		return true
	})
	return out, err
}

func put(m social.Metrics, name string, v *int64) {
	if v != nil {
		m[name] = *v
	}
}

var (
	postMetrics = map[string]string{"views": social.Views, "reach": social.Reach, "likes": social.Likes, "comments": social.Comments,
		"shares": social.Shares, "saved": social.Saves}
	storyMetrics   = map[string]string{"views": social.Views, "reach": social.Reach, "replies": social.Comments, "shares": social.Shares}
	accountMetrics = map[string]string{"views": social.Views, "reach": social.Reach}
)

// PostMetrics implements social.PostAnalyst.
func (provider) PostMetrics(ctx context.Context, a *social.Account, ids []string) (map[string]social.Metrics, error) {
	if !can(a, canInsights) {
		return nil, social.ErrUnsupported("Reading statistics")
	}
	g, out := api(a), map[string]social.Metrics{}
	err := meta.Each(ids, func(id string) error {
		var in meta.Insights
		names := postMetrics
		err := g.Get(ctx, "/"+id+"/insights", url.Values{"metric": {meta.Keys(names)}}, &in)
		if meta.Code(err) == "100" { // a story counts other things than a post
			names = storyMetrics
			err = g.Get(ctx, "/"+id+"/insights", url.Values{"metric": {meta.Keys(names)}}, &in)
		}
		if err != nil {
			return err // includes stories with fewer than five viewers
		}
		out[id] = social.Metrics{}
		in.Into(out[id], names)
		return nil
	})
	return out, err
}

// AccountMetrics implements social.AccountAnalyst. Views and reach are those
// of the last 24 hours Instagram has counted.
func (provider) AccountMetrics(ctx context.Context, a *social.Account) (social.Metrics, error) {
	var p profile
	g, out := api(a), social.Metrics{}
	if err := g.Get(ctx, "/"+a.ExternalID, url.Values{"fields": {"followers_count,follows_count,media_count"}}, &p); err != nil {
		return nil, err
	}
	put(out, social.Followers, p.Followers)
	put(out, social.Following, p.Follows)
	put(out, social.Posts, p.Media)
	if can(a, canInsights) {
		var in meta.Insights
		err := g.Get(ctx, "/"+a.ExternalID+"/insights", url.Values{"metric": {meta.Keys(accountMetrics)}, "period": {"day"}, "metric_type": {"total_value"}}, &in)
		if err != nil && !meta.Refused(err) {
			return nil, err
		}
		in.Into(out, accountMetrics)
	}
	return out, nil
}
