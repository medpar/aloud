package mastodon

import (
	"context"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/medpar/vocero/internal/social"
)

func (*provider) PostMetrics(ctx context.Context, a *social.Account, ids []string) (map[string]social.Metrics, error) {
	out := map[string]social.Metrics{}
	for len(ids) > 0 {
		n := min(len(ids), 20) // a page of statuses; the docs give no maximum
		var page []status
		err := get(ctx, a, "/api/v1/statuses", url.Values{"id[]": ids[:n]}, &page)
		if gone(err) { // servers before 4.3 only read one at a time
			page = nil
			for _, id := range ids[:n] {
				var s status
				if err = get(ctx, a, "/api/v1/statuses/"+id, nil, &s); err == nil {
					page = append(page, s)
				} else if !gone(err) {
					return nil, err
				}
			}
			err = nil
		}
		if err != nil {
			return nil, err
		}
		for _, s := range page {
			out[s.ID] = s.metrics()
		}
		ids = ids[n:]
	}
	return out, nil
}

func (*provider) AccountMetrics(ctx context.Context, a *social.Account) (social.Metrics, error) {
	me, err := verify(ctx, a)
	if err != nil {
		return nil, err
	}
	m := social.Metrics{}
	for name, n := range map[string]*int64{social.Followers: me.FollowersCount, social.Following: me.FollowingCount, social.Posts: me.StatusesCount} {
		if n != nil {
			m[name] = *n
		}
	}
	return m, nil
}

func (*provider) RecentPosts(ctx context.Context, a *social.Account, since time.Time, limit int) ([]social.ExternalPost, error) {
	var out []social.ExternalPost
	query := url.Values{"exclude_replies": {"true"}, "exclude_reblogs": {"true"}, "limit": {"40"}}
	for {
		var page []status
		res, err := call(ctx, a, social.Request{URL: "/api/v1/accounts/" + a.Meta["id"] + "/statuses", Query: query}, &page)
		if err != nil {
			return nil, err
		}
		for _, s := range page {
			if !s.CreatedAt.After(since) || len(out) >= limit {
				return out, nil
			}
			if s.ReplyTo != "" || s.Visibility == "direct" {
				continue // the rest of a thread, or a private message
			}
			p := social.ExternalPost{ID: s.ID, URL: first(s.URL, s.URI), Text: plain(s.Content), At: s.CreatedAt, Stats: s.metrics()}
			if len(s.Attachments) > 0 {
				p.Image = s.Attachments[0].Preview
			}
			out = append(out, p)
		}
		if query = next(res); query == nil || len(page) == 0 {
			return out, nil
		}
	}
}

func (*provider) Actions() []string {
	return []string{social.Like, social.Unlike, social.Repost, social.Unrepost, social.Bookmark, social.Unbookmark, social.Follow, social.Unfollow}
}

var verbs = map[string]string{
	social.Like: "/favourite", social.Unlike: "/unfavourite", social.Repost: "/reblog", social.Unrepost: "/unreblog",
	social.Bookmark: "/bookmark", social.Unbookmark: "/unbookmark", social.Follow: "/follow", social.Unfollow: "/unfollow",
}

func (*provider) Engage(ctx context.Context, a *social.Account, action, target string) error {
	verb := verbs[action]
	if verb == "" {
		return social.ErrUnsupported("This action")
	}
	if action == social.Follow || action == social.Unfollow {
		id, err := findAccount(ctx, a, target)
		if err != nil {
			return err
		}
		return send(ctx, a, "/api/v1/accounts/"+id+verb, nil)
	}
	id, err := findStatus(ctx, a, target)
	if err != nil {
		return err
	}
	return send(ctx, a, "/api/v1/statuses/"+id+verb, nil)
}

type found struct {
	Accounts []account `json:"accounts"`
	Statuses []status  `json:"statuses"`
}

// search asks the server to fetch something from elsewhere if needed: posts
// and people on other servers have a different id on each.
func search(ctx context.Context, a *social.Account, kind, q string) (found, error) {
	var f found
	err := get(ctx, a, "/api/v2/search", url.Values{"q": {q}, "type": {kind}, "resolve": {"true"}, "limit": {"5"}}, &f)
	return f, err
}

func findStatus(ctx context.Context, a *social.Account, target string) (string, error) {
	target = strings.TrimSpace(target)
	if !strings.Contains(target, "://") {
		if _, err := strconv.ParseUint(target, 10, 64); err != nil {
			return "", social.Errf(social.Invalid, "%q is not a link to a Mastodon post.", target)
		}
		return target, nil
	}
	f, err := search(ctx, a, "statuses", target)
	if err != nil {
		return "", err
	}
	if len(f.Statuses) == 0 {
		return "", social.Errf(social.Invalid, "Your Mastodon server could not find the post %s.", target).WithFix("Check that the link is right and the post is public.")
	}
	return f.Statuses[0].ID, nil
}

func findAccount(ctx context.Context, a *social.Account, target string) (string, error) {
	target = strings.TrimPrefix(strings.TrimSpace(target), "@")
	f, err := search(ctx, a, "accounts", target)
	if err != nil {
		return "", err
	}
	host := "@" + strings.TrimPrefix(a.Meta["server"], "https://")
	for _, p := range f.Accounts { // search is fuzzy; following a lookalike would be wrong
		if strings.EqualFold(p.Acct, strings.TrimSuffix(target, host)) || p.URL == target {
			return p.ID, nil
		}
	}
	return "", social.Errf(social.Invalid, "Your Mastodon server could not find the account %s.", target).WithFix("Use the full name, for example @anna@mastodon.social.")
}
