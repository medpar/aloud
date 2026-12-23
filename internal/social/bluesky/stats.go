package bluesky

import (
	"context"
	"net/url"
	"strconv"
	"time"

	"github.com/medpar/vocero/internal/social"
)

func (v postView) metrics() social.Metrics {
	m := social.Metrics{
		social.Likes:    v.LikeCount,
		social.Comments: v.ReplyCount,
		social.Shares:   v.RepostCount + v.QuoteCount,
	}
	if v.BookmarkCount != nil {
		m[social.Saves] = *v.BookmarkCount
	}
	if v.ViewCount != nil {
		m[social.Views] = *v.ViewCount
	}
	return m
}

func (provider) PostMetrics(ctx context.Context, a *social.Account, ids []string) (map[string]social.Metrics, error) {
	posts, err := getPosts(ctx, a, ids)
	if err != nil {
		return nil, err
	}
	out := map[string]social.Metrics{}
	for _, v := range posts {
		out[v.URI] = v.metrics()
	}
	return out, nil
}

func (provider) AccountMetrics(ctx context.Context, a *social.Account) (social.Metrics, error) {
	p, err := profileOf(ctx, a, a.ExternalID)
	if err != nil {
		return nil, err
	}
	m := social.Metrics{}
	for name, n := range map[string]*int64{social.Followers: p.FollowersCount, social.Following: p.FollowsCount, social.Posts: p.PostsCount} {
		if n != nil {
			m[name] = *n
		}
	}
	return m, nil
}

// embedView is whatever a post shows under its text. Only the thumbnails
// matter here.
type embedView struct {
	Images []struct {
		Thumb string `json:"thumb"`
	} `json:"images"`
	Items []struct {
		Thumbnail string `json:"thumbnail"`
	} `json:"items"`
	Thumbnail string `json:"thumbnail"`
	External  struct {
		Thumb string `json:"thumb"`
	} `json:"external"`
	Media *embedView `json:"media"`
}

func (e embedView) thumb() string {
	switch {
	case len(e.Images) > 0:
		return e.Images[0].Thumb
	case len(e.Items) > 0:
		return e.Items[0].Thumbnail
	case e.Thumbnail != "":
		return e.Thumbnail
	case e.Media != nil:
		return e.Media.thumb()
	}
	return e.External.Thumb
}

func (provider) RecentPosts(ctx context.Context, a *social.Account, since time.Time, limit int) ([]social.ExternalPost, error) {
	var out []social.ExternalPost
	query := url.Values{"actor": {a.ExternalID}, "filter": {"posts_no_replies"}, "limit": {strconv.Itoa(min(max(limit, 1), 100))}}
	for {
		var page struct {
			Cursor string `json:"cursor"`
			Feed   []struct {
				Post   postView       `json:"post"`
				Reason map[string]any `json:"reason"` // set on reposts
			} `json:"feed"`
		}
		if err := get(ctx, a, "app.bsky.feed.getAuthorFeed", query, &page); err != nil {
			return nil, err
		}
		for _, f := range page.Feed {
			if f.Reason != nil || f.Post.Author.DID != a.ExternalID {
				continue
			}
			if !f.Post.IndexedAt.After(since) || len(out) >= limit {
				return out, nil
			}
			v := f.Post
			out = append(out, social.ExternalPost{
				ID: v.URI, URL: webURL(a, v.URI), Text: v.Record.Text, Image: v.Embed.thumb(), At: v.IndexedAt, Stats: v.metrics(),
			})
		}
		if page.Cursor == "" || len(page.Feed) == 0 || len(out) >= limit {
			return out, nil
		}
		query.Set("cursor", page.Cursor)
	}
}

func (provider) Actions() []string {
	return []string{social.Like, social.Unlike, social.Repost, social.Unrepost, social.Bookmark, social.Unbookmark, social.Follow, social.Unfollow}
}

// Engage acts on someone else's post or profile. Undoing something that was
// never done succeeds.
func (provider) Engage(ctx context.Context, a *social.Account, action, target string) error {
	if action == social.Follow || action == social.Unfollow {
		return follow(ctx, a, target, action == social.Follow)
	}
	v, err := findPost(ctx, a, target)
	if err != nil {
		return err
	}
	mark := func(kind string) error {
		_, err := createRecord(ctx, a, kind, map[string]any{"$type": kind, "subject": v.ref, "createdAt": now()})
		return err
	}
	undo := func(uri string) error {
		if uri == "" {
			return nil
		}
		return deleteRecord(ctx, a, uri)
	}
	switch action {
	case social.Like:
		if v.Viewer.Like != "" {
			return nil
		}
		return mark("app.bsky.feed.like")
	case social.Unlike:
		return undo(v.Viewer.Like)
	case social.Repost:
		if v.Viewer.Repost != "" {
			return nil
		}
		return mark("app.bsky.feed.repost")
	case social.Unrepost:
		return undo(v.Viewer.Repost)
	case social.Bookmark:
		return post(ctx, a, "app.bsky.bookmark.createBookmark", v.ref, nil)
	case social.Unbookmark:
		return post(ctx, a, "app.bsky.bookmark.deleteBookmark", map[string]string{"uri": v.URI}, nil)
	}
	return social.ErrUnsupported("This action")
}

func follow(ctx context.Context, a *social.Account, target string, on bool) error {
	did, err := actorDID(ctx, a, target)
	if err != nil {
		return err
	}
	p, err := profileOf(ctx, a, did)
	if err != nil {
		return err
	}
	const kind = "app.bsky.graph.follow"
	switch {
	case on && p.Viewer.Following == "":
		_, err = createRecord(ctx, a, kind, map[string]any{"$type": kind, "subject": did, "createdAt": now()})
	case !on && p.Viewer.Following != "":
		err = deleteRecord(ctx, a, p.Viewer.Following)
	}
	return err
}
