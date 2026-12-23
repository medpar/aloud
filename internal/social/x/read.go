package x

import (
	"context"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/medpar/vocero/internal/social"
)

// tweet is a post as X returns it. X is renaming "tweet" to "post" in its API
// and still answers with either spelling.
type tweet struct {
	ID             string                `json:"id"`
	Text           string                `json:"text"`
	Note           struct{ Text string } `json:"note_post"`
	NoteOld        struct{ Text string } `json:"note_tweet"`
	AuthorID       string                `json:"author_id"`
	ConversationID string                `json:"conversation_id"`
	CreatedAt      time.Time             `json:"created_at"`
	Public         map[string]int64      `json:"public_metrics"`
	NonPublic      map[string]int64      `json:"non_public_metrics"`
	Attachments    struct {
		MediaKeys []string `json:"media_keys"`
	} `json:"attachments"`
}

type page struct {
	Data     []tweet
	Includes struct {
		Users []user
		Media []struct {
			Key     string `json:"media_key"`
			Type    string
			URL     string
			Preview string `json:"preview_image_url"`
		}
	}
	Meta struct {
		Next string `json:"next_token"`
	}
}

// text prefers the note, which is where long posts keep what follows the
// first 280 characters.
func (t tweet) text() string {
	for _, s := range []string{t.Note.Text, t.NoteOld.Text} {
		if s != "" {
			return s
		}
	}
	return t.Text
}

func (t tweet) metrics() social.Metrics {
	m := social.Metrics{}
	for from, to := range map[string]string{
		"impression_count": social.Impressions, "like_count": social.Likes, "reply_count": social.Comments, "bookmark_count": social.Saves,
		"repost_count": social.Shares, "retweet_count": social.Shares, "quote_count": social.Shares,
	} {
		if n, ok := t.Public[from]; ok {
			m[to] += n
		}
	}
	if n, ok := t.NonPublic["url_link_clicks"]; ok {
		m[social.Clicks] = n
	}
	return m
}

// Comments reads the mentions timeline, because X puts every reply to the
// account there too. X bills each mention and each author it returns, so this
// asks only for new ones and leaves out the posts and people they answer.
func (provider) Comments(ctx context.Context, a *social.Account, q social.CommentQuery) ([]social.Comment, error) {
	if viaBuffer(a) {
		return nil, needsAPI("Reading comments")
	}
	v := url.Values{
		"max_results": {"100"},
		"post.fields": {"created_at,conversation_id,public_metrics,note_post"},
		"expansions":  {"author_id"},
		"user.fields": {"profile_image_url"},
	}
	pages := 5
	if q.Since.IsZero() {
		pages = 1
		v.Set("max_results", "20")
	} else {
		v.Set("start_time", q.Since.UTC().Format(time.RFC3339))
	}
	var out []social.Comment
	for range pages {
		var p page
		if err := call(ctx, a, social.Request{URL: "/users/" + a.ExternalID + "/mentions", Query: v}, &p); err != nil {
			return nil, err
		}
		for _, u := range p.Includes.Users {
			read(a, "user", u.ID, priceReadUser)
		}
		for _, t := range p.Data {
			read(a, "post", t.ID, readOwn(a))
			if t.AuthorID != a.ExternalID {
				out = append(out, comment(t, p.Includes.Users, q.PostIDs))
			}
		}
		if p.Meta.Next == "" {
			break
		}
		v.Set("pagination_token", p.Meta.Next)
	}
	return out, nil
}

func comment(t tweet, users []user, posts []string) social.Comment {
	c := social.Comment{ID: t.ID, PostID: t.ConversationID, Text: t.text(), At: t.CreatedAt, Likes: int(t.Public["like_count"]),
		Author: person(users, t.AuthorID), Mention: !slices.Contains(posts, t.ConversationID)}
	c.URL = postURL(c.Author.Username, c.ID)
	return c
}

func person(users []user, id string) social.Person {
	for _, u := range users {
		if u.ID == id {
			return u.person()
		}
	}
	return social.Person{ID: id}
}

func (provider) Reply(ctx context.Context, a *social.Account, c social.Comment, text string) (*social.Comment, error) {
	if viaBuffer(a) {
		return nil, needsAPI("Replying")
	}
	target := c.ID
	if target == "" {
		target = c.PostID
	}
	id, err := post(ctx, a, map[string]any{"text": text, "reply": map[string]any{"in_reply_to_tweet_id": target}})
	if err != nil {
		return nil, err
	}
	did(a, "reply", priceOf(text))
	return &social.Comment{ID: id, PostID: c.PostID, ParentID: c.ID, Text: text, At: time.Now().UTC(), Mine: true, URL: postURL(a.Username, id),
		Author: social.Person{ID: a.ExternalID, Name: a.Name, Username: a.Username, Avatar: a.Avatar, URL: a.URL}}, nil
}

func (provider) HideComment(ctx context.Context, a *social.Account, c social.Comment, hidden bool) error {
	if viaBuffer(a) {
		return needsAPI("Hiding a reply")
	}
	err := call(ctx, a, social.Request{Method: "PUT", URL: "/tweets/" + c.ID + "/hidden", JSON: map[string]bool{"hidden": hidden}}, nil)
	if err == nil {
		did(a, "hide", priceManage)
	}
	return err
}

func (x provider) DeleteComment(ctx context.Context, a *social.Account, c social.Comment) error {
	if !c.Mine && !viaBuffer(a) {
		return social.Errf(social.Unsupported, "X only lets an account delete its own replies.").WithFix("Hide the reply instead.")
	}
	return x.Delete(ctx, a, c.ID)
}

const statFields = "created_at,public_metrics"

// epoch is where X's ids start counting milliseconds, 22 bits from the right.
const epoch = 1288834974657

// PostMetrics reads the account's own timeline first, where X charges $0.001
// per post to the owner of the app, and looks up only what that misses at
// $0.005 per post.
func (provider) PostMetrics(ctx context.Context, a *social.Account, ids []string) (map[string]social.Metrics, error) {
	if viaBuffer(a) {
		return bufferMetrics(ctx, a, ids)
	}
	// X answers with link clicks only for posts of the last 30 days, and with
	// an error for the older ones.
	recent, old := []string{}, []string{}
	for _, id := range ids {
		switch n, err := strconv.ParseInt(id, 10, 64); {
		case err != nil: // the id of a post in Buffer, from before the account moved to the official API
		case time.Since(time.UnixMilli(n>>22+epoch)) < 29*24*time.Hour:
			recent = append(recent, id)
		default:
			old = append(old, id)
		}
	}
	out := map[string]social.Metrics{}
	if err := readMetrics(ctx, a, recent, statFields+",non_public_metrics", out); err != nil {
		return nil, err
	}
	return out, readMetrics(ctx, a, old, statFields, out)
}

func readMetrics(ctx context.Context, a *social.Account, ids []string, fields string, out map[string]social.Metrics) error {
	if len(ids) == 0 {
		return nil
	}
	first, last := bounds(ids)
	var p page
	err := call(ctx, a, social.Request{URL: "/users/" + a.ExternalID + "/tweets", Query: url.Values{
		"since_id": {strconv.FormatInt(first-1, 10)}, "until_id": {strconv.FormatInt(last+1, 10)},
		"max_results": {strconv.Itoa(min(max(len(ids), 5), 100))}, "exclude": {"replies,retweets"}, "post.fields": {fields},
	}}, &p)
	if err != nil {
		return err
	}
	add := func(p page, usd float64) {
		for _, t := range p.Data {
			read(a, "post", t.ID, usd)
			if slices.Contains(ids, t.ID) {
				out[t.ID] = t.metrics()
			}
		}
	}
	add(p, readOwn(a))
	var missing []string
	for _, id := range ids {
		if out[id] == nil {
			missing = append(missing, id)
		}
	}
	for batch := range slices.Chunk(missing, 100) {
		var p page
		if err := call(ctx, a, social.Request{URL: "/tweets", Query: url.Values{"ids": {strings.Join(batch, ",")}, "post.fields": {fields}}}, &p); err != nil {
			return err
		}
		add(p, priceReadPost)
	}
	return nil
}

// bounds returns the oldest and newest id.
func bounds(ids []string) (first, last int64) {
	for i, id := range ids {
		n, _ := strconv.ParseInt(id, 10, 64)
		if i == 0 || n < first {
			first = n
		}
		last = max(last, n)
	}
	return
}

func (provider) AccountMetrics(ctx context.Context, a *social.Account) (social.Metrics, error) {
	if viaBuffer(a) {
		return nil, needsAPI("The follower count")
	}
	u, err := me(ctx, a)
	if err != nil {
		return nil, err
	}
	read(a, "user", a.ExternalID, priceReadUser)
	m := social.Metrics{}
	for from, to := range map[string]string{"followers_count": social.Followers, "following_count": social.Following, "post_count": social.Posts, "tweet_count": social.Posts} {
		if n, ok := u.PublicMetrics[from]; ok {
			m[to] = n
		}
	}
	return m, nil
}

func (provider) RecentPosts(ctx context.Context, a *social.Account, since time.Time, limit int) ([]social.ExternalPost, error) {
	if viaBuffer(a) {
		return nil, needsAPI("Reading posts made outside Vocero")
	}
	v := url.Values{
		"max_results": {strconv.Itoa(min(max(limit, 5), 100))}, "exclude": {"replies,retweets"},
		"post.fields": {statFields + ",note_post"}, "expansions": {"attachments.media_keys"}, "media.fields": {"url,preview_image_url"},
	}
	if !since.IsZero() {
		v.Set("start_time", since.UTC().Format(time.RFC3339))
	}
	var out []social.ExternalPost
	for len(out) < limit {
		var p page
		if err := call(ctx, a, social.Request{URL: "/users/" + a.ExternalID + "/tweets", Query: v}, &p); err != nil {
			return nil, err
		}
		for _, t := range p.Data {
			read(a, "post", t.ID, readOwn(a))
			e := social.ExternalPost{ID: t.ID, URL: postURL(a.Username, t.ID), Text: t.text(), At: t.CreatedAt, Stats: t.metrics()}
			for _, m := range p.Includes.Media {
				if e.Image == "" && slices.Contains(t.Attachments.MediaKeys, m.Key) {
					e.Image = m.Preview + m.URL // photos have only the second, videos only the first
				}
			}
			out = append(out, e)
		}
		if p.Meta.Next == "" {
			break
		}
		v.Set("pagination_token", p.Meta.Next)
	}
	return out[:min(len(out), limit)], nil
}
