package linkedin

import (
	"cmp"
	"context"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/medpar/vocero/internal/social"
)

type shareStats struct {
	Share, UgcPost       string
	TotalShareStatistics struct {
		ClickCount, CommentCount, ImpressionCount, LikeCount, ShareCount int64
		UniqueImpressionsCount                                           *int64
	}
}

func (s shareStats) metrics() social.Metrics {
	t := s.TotalShareStatistics
	m := social.Metrics{social.Clicks: t.ClickCount, social.Comments: t.CommentCount, social.Impressions: t.ImpressionCount, social.Likes: t.LikeCount, social.Shares: t.ShareCount}
	if t.UniqueImpressionsCount != nil {
		m[social.Reach] = *t.UniqueImpressionsCount
	}
	return m
}

func statistics(ctx context.Context, a *social.Account, more string) ([]shareStats, error) {
	var out struct{ Elements []shareStats }
	err := get(ctx, a, "/rest/organizationalEntityShareStatistics?q=organizationalEntity&organizationalEntity="+enc(a.ExternalID)+more, &out)
	return out.Elements, err
}

func (provider) PostMetrics(ctx context.Context, a *social.Account, ids []string) (map[string]social.Metrics, error) {
	if !isOrg(a) {
		return memberMetrics(ctx, a, ids)
	}
	out := map[string]social.Metrics{}
	kinds := map[string][]string{}
	for _, id := range ids {
		kind := "shares"
		if strings.HasPrefix(id, "urn:li:ugcPost:") {
			kind = "ugcPosts"
		}
		kinds[kind] = append(kinds[kind], id)
	}
	for kind, urns := range kinds {
		for batch := range slices.Chunk(urns, 50) {
			found, err := statistics(ctx, a, "&"+kind+"="+list(batch))
			if err != nil {
				return nil, err
			}
			// LinkedIn leaves out posts nobody saw, and says that means zero.
			for _, id := range batch {
				out[id] = shareStats{}.metrics()
			}
			for _, s := range found {
				out[cmp.Or(s.Share, s.UgcPost)] = s.metrics()
			}
		}
	}
	return out, nil
}

// memberMetrics asks for one number at a time, because LinkedIn has no other
// way. It stops at the daily quota and keeps what it has until then.
func memberMetrics(ctx context.Context, a *social.Account, ids []string) (map[string]social.Metrics, error) {
	if !can(a, "r_member_postAnalytics") {
		return nil, social.ErrUnsupported("Reading statistics").WithFix("It needs an app with the Community Management API.")
	}
	out := map[string]social.Metrics{}
	for _, id := range ids {
		entity := "(share:" + enc(id) + ")"
		if strings.HasPrefix(id, "urn:li:ugcPost:") {
			entity = "(ugc:" + enc(id) + ")"
		}
		m := social.Metrics{}
		for _, x := range []struct{ theirs, ours string }{
			{"IMPRESSION", social.Impressions}, {"REACTION", social.Likes}, {"COMMENT", social.Comments}, {"RESHARE", social.Shares},
			{"MEMBERS_REACHED", social.Reach}, {"POST_SAVE", social.Saves}, {"LINK_CLICKS", social.Clicks},
		} {
			var page struct{ Elements []struct{ Count int64 } }
			err := get(ctx, a, "/rest/memberCreatorPostAnalytics?q=entity&entity="+entity+"&queryType="+x.theirs+"&aggregation=TOTAL", &page)
			if social.KindOf(err) == social.RateLimit && len(out) > 0 {
				return out, nil
			}
			if err != nil {
				return nil, err
			}
			if len(page.Elements) > 0 {
				m[x.ours] = page.Elements[0].Count
			}
		}
		out[id] = m
	}
	return out, nil
}

// AccountMetrics returns the followers and, for a Page, what its posts got in
// the last twelve months, which is as far back as LinkedIn counts.
func (provider) AccountMetrics(ctx context.Context, a *social.Account) (social.Metrics, error) {
	if !isOrg(a) {
		if !can(a, "r_member_profileAnalytics") {
			return nil, social.ErrUnsupported("The follower count").WithFix("It needs an app with the Community Management API.")
		}
		var out struct {
			Elements []struct{ MemberFollowersCount int64 }
		}
		if err := get(ctx, a, "/rest/memberFollowersCount?q=me", &out); err != nil || len(out.Elements) == 0 {
			return nil, err
		}
		return social.Metrics{social.Followers: out.Elements[0].MemberFollowersCount}, nil
	}
	var size struct{ FirstDegreeSize int64 }
	if err := get(ctx, a, "/rest/networkSizes/"+enc(a.ExternalID)+"?edgeType=COMPANY_FOLLOWED_BY_MEMBER", &size); err != nil {
		return nil, err
	}
	totals, err := statistics(ctx, a, "")
	if err != nil {
		return nil, err
	}
	m := social.Metrics{}
	if len(totals) > 0 {
		m = totals[0].metrics()
	}
	m[social.Followers] = size.FirstDegreeSize
	return m, nil
}

func (provider) RecentPosts(ctx context.Context, a *social.Account, since time.Time, limit int) ([]social.ExternalPost, error) {
	if !isOrg(a) {
		return nil, needsPage("Reading posts made outside Vocero")
	}
	var page struct {
		Elements []struct {
			ID, Commentary, LifecycleState string
			PublishedAt                    int64
		}
	}
	_, err := rest(ctx, a, social.Request{URL: "/rest/posts?author=" + enc(a.ExternalID) + "&q=author&count=" + strconv.Itoa(min(max(limit, 1), 100)) + "&sortBy=CREATED",
		Header: map[string]string{"X-RestLi-Method": "FINDER"}}, &page)
	if err != nil {
		return nil, err
	}
	var out []social.ExternalPost
	for _, e := range page.Elements {
		if at := time.UnixMilli(e.PublishedAt).UTC(); e.LifecycleState == "PUBLISHED" && !at.Before(since) {
			out = append(out, social.ExternalPost{ID: e.ID, URL: postURL(e.ID), Text: plain(e.Commentary), At: at})
		}
	}
	return out, nil
}
