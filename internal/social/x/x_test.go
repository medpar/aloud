package x

import (
	"context"
	"encoding/json"
	"io"
	"math"
	"mime"
	"mime/multipart"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/medpar/vocero/internal/social"
	"github.com/medpar/vocero/internal/social/socialtest"
)

const (
	tweets   = "POST api.x.com/2/tweets"
	mentions = "GET api.x.com/2/users/2244994945/mentions"
	timeline = "GET api.x.com/2/users/2244994945/tweets"
)

var ctx = context.Background()

func official() *social.Account {
	return &social.Account{ExternalID: "2244994945", Username: "XDevelopers", Name: "Developers", Token: social.Token{Access: "tok", Refresh: "old"},
		Meta: map[string]string{"via": "api"}, App: map[string]string{"client_id": "cid", "client_secret": "sec"}}
}

// posting answers each new post with the next id, starting at 1001.
func posting(f *socialtest.Fake) {
	next := 1000
	f.On(tweets, func(w http.ResponseWriter, _ *http.Request) {
		next++
		w.WriteHeader(201)
		_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"id": json.Number(itoa(next)).String(), "text": "Hello"}})
	})
}

func itoa(n int) string { b, _ := json.Marshal(n); return string(b) }

func bodies(f *socialtest.Fake, route string) (out []string) {
	for _, c := range f.Calls {
		if c.Method+" "+c.Host+c.Path == route {
			out = append(out, c.Body)
		}
	}
	return
}

func same(t *testing.T, got, want any) {
	t.Helper()
	g, _ := json.Marshal(got)
	w, _ := json.Marshal(want)
	if string(g) != string(w) {
		t.Fatalf("got  %s\nwant %s", g, w)
	}
}

func kind(t *testing.T, err error, want social.Kind) {
	t.Helper()
	if err == nil || social.KindOf(err) != want {
		t.Fatalf("got %v (%s), want kind %s", err, social.KindOf(err), want)
	}
}

func TestText(t *testing.T) {
	f := socialtest.NewFake(t)
	posting(f)
	p := socialtest.Post("Hello")
	p.Options = social.Options{"reply_settings": "following", "made_with_ai": true}
	out, err := provider{}.Publish(ctx, official(), p)
	if err != nil {
		t.Fatal(err)
	}
	same(t, out, social.Published{ID: "1001", URL: "https://x.com/XDevelopers/status/1001"})
	c := f.Last(tweets)
	same(t, c.Body, `{"made_with_ai":true,"reply_settings":"following","text":"Hello"}`)
	if c.Header.Get("Authorization") != "Bearer tok" {
		t.Fatal(c.Header)
	}
}

func TestPoll(t *testing.T) {
	f := socialtest.NewFake(t)
	posting(f)
	p := socialtest.Post("Tea or coffee?")
	p.Options = social.Options{"poll_options": []any{"Tea", "Coffee"}, "poll_minutes": 60.0, "reply_to": "https://x.com/a/status/20?s=20"}
	if _, err := (provider{}).Publish(ctx, official(), p); err != nil {
		t.Fatal(err)
	}
	same(t, f.Last(tweets).Body, `{"poll":{"duration_minutes":60,"options":["Tea","Coffee"]},"reply":{"in_reply_to_tweet_id":"20"},"text":"Tea or coffee?"}`)
	p.Options["poll_options"] = []any{"Tea"}
	_, err := provider{}.Publish(ctx, official(), p)
	kind(t, err, social.Invalid)
}

func TestImage(t *testing.T) {
	f := socialtest.NewFake(t)
	posting(f)
	f.JSON("POST api.x.com/2/media/upload", 200, `{"data":{"id":"1146654567674912769","media_key":"3_1146654567674912769","size":11065,"expires_after_secs":86400}}`)
	f.JSON("POST api.x.com/2/media/metadata", 200, `{"data":{"id":"1146654567674912769","associated_metadata":{"alt_text":{"text":"A cat"}}}}`)
	m := socialtest.File(t, social.Image, "image/jpeg", 100)
	m.Alt = "A cat"
	if _, err := (provider{}).Publish(ctx, official(), socialtest.Post("Look", m)); err != nil {
		t.Fatal(err)
	}
	if b := f.Last("POST api.x.com/2/media/upload").Body; !strings.Contains(b, "tweet_image") {
		t.Fatal(b)
	}
	same(t, f.Last("POST api.x.com/2/media/metadata").Body, `{"id":"1146654567674912769","metadata":{"alt_text":{"text":"A cat"}}}`)
	same(t, f.Last(tweets).Body, `{"media":{"media_ids":["1146654567674912769"]},"text":"Look"}`)
}

func TestVideoInChunks(t *testing.T) {
	mediaPoll = 0
	f := socialtest.NewFake(t)
	posting(f)
	const up = "api.x.com/2/media/upload"
	f.JSON("POST "+up+"/initialize", 200, `{"data":{"id":"77","media_key":"13_77","expires_after_secs":86400}}`)
	size := 0
	f.On("POST "+up+"/77/append", func(w http.ResponseWriter, r *http.Request) {
		_, ps, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
		form, err := multipart.NewReader(r.Body, ps["boundary"]).ReadForm(chunk + 1)
		if err != nil {
			t.Error(err)
			return
		}
		if got, want := form.Value["segment_index"][0], itoa(size/chunk); got != want {
			t.Errorf("segment %s, want %s", got, want)
		}
		size += int(form.File["media"][0].Size)
		io.WriteString(w, `{"data":{"expires_at":1766460000}}`)
	})
	f.JSON("POST "+up+"/77/finalize", 200, `{"data":{"id":"77","media_key":"13_77","processing_info":{"state":"pending","check_after_secs":1}}}`)
	states := []string{"in_progress", "succeeded"}
	f.On("GET "+up, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("command") != "STATUS" || r.URL.Query().Get("media_id") != "77" {
			t.Error(r.URL)
		}
		io.WriteString(w, `{"data":{"id":"77","processing_info":{"state":"`+states[0]+`","check_after_secs":1}}}`)
		states = states[1:]
	})
	const total = 2*chunk + 5
	if _, err := (provider{}).Publish(ctx, official(), socialtest.Post("", socialtest.File(t, social.Video, "video/mp4", total))); err != nil {
		t.Fatal(err)
	}
	if size != total {
		t.Fatalf("sent %d bytes of %d", size, total)
	}
	same(t, f.Last("POST "+up+"/initialize").Body, `{"media_category":"tweet_video","media_type":"video/mp4","total_bytes":8388613}`)
	same(t, f.Last(tweets).Body, `{"media":{"media_ids":["77"]}}`)
}

func TestThreadResumes(t *testing.T) {
	f := socialtest.NewFake(t)
	posting(f)
	good := func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(201)
		io.WriteString(w, `{"data":{"id":"1","text":"one"}}`)
	}
	n := 0
	f.On(tweets, func(w http.ResponseWriter, r *http.Request) {
		if n++; n == 1 {
			good(w, r)
			return
		}
		w.WriteHeader(429)
		io.WriteString(w, `{"title":"Too Many Requests","detail":"Too Many Requests","type":"https://api.x.com/2/problems/too-many-requests","status":429}`)
	})
	p := socialtest.Post("one")
	p.Thread = []social.ThreadItem{{Text: "two"}, {Text: "three"}}
	p.FirstComment = "more"
	_, err := provider{}.Publish(ctx, official(), p)
	kind(t, err, social.RateLimit)

	posting(f)
	out, err := provider{}.Publish(ctx, official(), p)
	if err != nil {
		t.Fatal(err)
	}
	if out.ID != "1" || len(out.Warnings) > 0 {
		t.Fatal(out)
	}
	same(t, bodies(f, tweets), []string{
		`{"text":"one"}`,
		`{"reply":{"in_reply_to_tweet_id":"1"},"text":"two"}`,
		`{"reply":{"in_reply_to_tweet_id":"1"},"text":"two"}`,
		`{"reply":{"in_reply_to_tweet_id":"1001"},"text":"three"}`,
		`{"reply":{"in_reply_to_tweet_id":"1"},"text":"more"}`,
	})
	// Everything is out, so another attempt sends nothing.
	if _, err := (provider{}).Publish(ctx, official(), p); err != nil || f.Count(tweets) != 5 {
		t.Fatal(err, f.Count(tweets))
	}
}

func TestLinkInReply(t *testing.T) {
	f := socialtest.NewFake(t)
	posting(f)
	p := socialtest.Post("Read this https://example.com/a now")
	p.Options = social.Options{"link_in_reply": true}
	p.FirstComment = "The source:"
	if _, err := (provider{}).Publish(ctx, official(), p); err != nil {
		t.Fatal(err)
	}
	same(t, bodies(f, tweets), []string{`{"text":"Read this now"}`, `{"reply":{"in_reply_to_tweet_id":"1001"},"text":"The source:\n\nhttps://example.com/a"}`})
}

func TestReplyFailureIsAWarning(t *testing.T) {
	f := socialtest.NewFake(t)
	n := 0
	f.On(tweets, func(w http.ResponseWriter, _ *http.Request) {
		if n++; n == 1 {
			w.WriteHeader(201)
			io.WriteString(w, `{"data":{"id":"1","text":"one"}}`)
			return
		}
		w.WriteHeader(403)
		io.WriteString(w, `{"title":"Forbidden","detail":"You are not permitted to perform this action.","type":"about:blank","status":403}`)
	})
	p := socialtest.Post("one")
	p.FirstComment = "more"
	out, err := provider{}.Publish(ctx, official(), p)
	if err != nil || len(out.Warnings) != 1 {
		t.Fatal(out, err)
	}
}

func TestCost(t *testing.T) {
	p := socialtest.Post("Read https://example.com")
	p.Thread = []social.ThreadItem{{Text: "two"}, {Text: "three", Media: []social.Media{{Alt: "A cat"}}}}
	usd, why := provider{}.Cost(official(), p)
	if want := 0.2 + 2*0.015 + 0.005; usd < want-1e-9 || usd > want+1e-9 {
		t.Fatal(usd)
	}
	if want := "1 post with a link at $0.20, 2 posts at $0.015, 1 image description at $0.005. Without links it would cost $0.05."; why != want {
		t.Fatal(why)
	}
	if usd, _ := (provider{}).Cost(relayed(), p); usd != 0 {
		t.Fatal(usd)
	}
	for text, want := range map[string]int{"Go to example.com.": 1, "a.com b.com": 2, "end.Next one e.g. this": 0, "me@example.com": 0, "(https://a.b/c)": 1} {
		if got := links(text); len(got) != want {
			t.Errorf("%q: %q", text, got)
		}
	}
}

func TestErrors(t *testing.T) {
	f := socialtest.NewFake(t)
	for _, c := range []struct {
		status int
		body   string
		kind   social.Kind
		says   string
	}{
		{401, `{"title":"Unauthorized","type":"about:blank","status":401,"detail":"Unauthorized"}`, social.Auth, "no longer accepts"},
		{403, `{"title":"Missing scopes","type":"https://api.x.com/2/problems/missing-scopes","status":403,"detail":"x","missing_scopes":["tweet.write"]}`, social.Auth, "every permission"},
		{402, `{"title":"CreditsDepleted","type":"https://api.x.com/2/problems/credits-depleted","detail":"Your enrolled account does not have any credits to fulfill this request.","billing_url":"https://console.x.com"}`, social.Invalid, "no credits"},
		{403, `{"title":"Forbidden","type":"about:blank","status":403,"detail":"You are not allowed to create a Tweet with duplicate content."}`, social.Invalid, "same text"},
		{403, `{"title":"Forbidden","type":"about:blank","status":403,"detail":"This user is not allowed to post a video longer than 20 minutes."}`, social.Invalid, "Trim"},
		{503, `{"title":"Service Unavailable","type":"about:blank","status":503,"detail":"Service Unavailable"}`, social.Uncertain, ""},
	} {
		f.JSON(tweets, c.status, c.body)
		_, err := provider{}.Publish(ctx, official(), socialtest.Post("Hello"))
		kind(t, err, c.kind)
		if !strings.Contains(err.Error(), c.says) {
			t.Errorf("%q does not say %q", err, c.says)
		}
	}
}

func TestOAuth(t *testing.T) {
	f := socialtest.NewFake(t)
	r := social.AuthRequest{App: official().App, Redirect: "https://v.test/connect/callback", State: "st", Verifier: "ver"}
	link, _ := provider{}.AuthURL(ctx, r)
	u, _ := url.Parse(link)
	if q := u.Query(); u.Host != "x.com" || q.Get("state") != "st" || q.Get("code_challenge") != social.Challenge("ver") || !strings.Contains(q.Get("scope"), "offline.access") {
		t.Fatal(link)
	}
	f.JSON("POST api.x.com/2/oauth2/token", 200, `{"token_type":"bearer","expires_in":7200,"access_token":"new","scope":"tweet.read users.read","refresh_token":"next"}`)
	f.JSON("GET api.x.com/2/users/me", 200, `{"data":{"id":"2244994945","name":"Developers","username":"XDevelopers","profile_image_url":"https://pbs.twimg.com/a_normal.jpg","subscription_type":"Premium","public_metrics":{"followers_count":100,"following_count":20,"post_count":7,"listed_count":1}}}`)
	got, err := provider{}.Exchange(ctx, r, url.Values{"code": {"abc"}})
	if err != nil {
		t.Fatal(err)
	}
	c := f.Last("POST api.x.com/2/oauth2/token")
	if form, _ := url.ParseQuery(c.Body); c.Header.Get("Authorization") != "Basic Y2lkOnNlYw==" || form.Get("code_verifier") != "ver" || form.Get("code") != "abc" {
		t.Fatal(c)
	}
	if a := got[0]; a.ExternalID != "2244994945" || a.Username != "XDevelopers" || a.Meta["text_limit"] != "25000" || a.Token.Refresh != "next" || a.Token.ExpiresAt.IsZero() {
		t.Fatalf("%+v", a)
	}

	m, err := provider{}.AccountMetrics(ctx, official())
	if err != nil {
		t.Fatal(err)
	}
	same(t, m, social.Metrics{social.Followers: 100, social.Following: 20, social.Posts: 7})

	if tok, err := (provider{}).Refresh(ctx, official()); err != nil || tok.Access != "new" || tok.Refresh != "next" {
		t.Fatal(tok, err)
	}
	f.JSON("POST api.x.com/2/oauth2/token", 400, `{"error":"invalid_request","error_description":"Value passed for the token was invalid."}`)
	_, err = provider{}.Refresh(ctx, official())
	kind(t, err, social.Auth)
}

func TestDelete(t *testing.T) {
	f := socialtest.NewFake(t)
	f.JSON("DELETE api.x.com/2/tweets/9", 200, `{"data":{"deleted":true}}`)
	if err := (provider{}).Delete(ctx, official(), "9"); err != nil {
		t.Fatal(err)
	}
	if err := (provider{}).DeleteComment(ctx, official(), social.Comment{ID: "9", Mine: true}); err != nil {
		t.Fatal(err)
	}
	kind(t, provider{}.DeleteComment(ctx, official(), social.Comment{ID: "9"}), social.Unsupported)
}

func TestComments(t *testing.T) {
	f := socialtest.NewFake(t)
	posting(f)
	f.On(mentions, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("pagination_token") == "" {
			io.WriteString(w, `{"data":[{"id":"52","text":"@XDevelopers nice","author_id":"5","conversation_id":"50","created_at":"2026-12-20T10:00:00.000Z","public_metrics":{"repost_count":0,"reply_count":0,"like_count":3,"quote_count":0,"bookmark_count":0,"impression_count":9}}],"includes":{"users":[{"id":"5","name":"Ann","username":"ann","profile_image_url":"https://pbs.twimg.com/b.jpg"}]},"meta":{"next_token":"n2","result_count":1}}`)
			return
		}
		io.WriteString(w, `{"data":[{"id":"60","text":"hey @XDevelopers","author_id":"5","conversation_id":"60","created_at":"2026-12-19T10:00:00.000Z"}],"includes":{"users":[{"id":"5","name":"Ann","username":"ann"}]},"meta":{"result_count":1}}`)
	})
	since := time.Date(2026, 12, 19, 0, 0, 0, 0, time.UTC)
	got, err := provider{}.Comments(ctx, official(), social.CommentQuery{PostIDs: []string{"50"}, Since: since})
	if err != nil || len(got) != 2 {
		t.Fatal(got, err)
	}
	if c := got[0]; c.PostID != "50" || c.Mention || c.Likes != 3 || c.Author.Username != "ann" || c.URL != "https://x.com/ann/status/52" {
		t.Fatalf("%+v", c)
	}
	if !got[1].Mention {
		t.Fatalf("%+v", got[1])
	}
	if q := f.Last(mentions).Query; q.Get("start_time") != "2026-12-19T00:00:00Z" {
		t.Fatal(q)
	}

	c, err := provider{}.Reply(ctx, official(), got[0], "Thanks")
	if err != nil || c.ID != "1001" || !c.Mine {
		t.Fatal(c, err)
	}
	same(t, f.Last(tweets).Body, `{"reply":{"in_reply_to_tweet_id":"52"},"text":"Thanks"}`)

	f.JSON("PUT api.x.com/2/tweets/52/hidden", 200, `{"data":{"hidden":true}}`)
	if err := (provider{}).HideComment(ctx, official(), got[0], true); err != nil {
		t.Fatal(err)
	}
	same(t, f.Last("PUT api.x.com/2/tweets/52/hidden").Body, `{"hidden":true}`)
}

func TestMessages(t *testing.T) {
	f := socialtest.NewFake(t)
	page := `{"data":[
		{"id":"3","event_type":"MessageCreate","text":"See you","sender_id":"2244994945","dm_conversation_id":"5-2244994945","created_at":"2026-12-20T12:00:00.000Z"},
		{"id":"2","event_type":"MessageCreate","text":"Hi","sender_id":"5","dm_conversation_id":"5-2244994945","created_at":"2026-12-20T11:00:00.000Z","attachments":{"media_keys":["3_1"]}},
		{"id":"1","event_type":"MessageCreate","text":"Old","sender_id":"5","dm_conversation_id":"5-2244994945","created_at":"2026-12-01T11:00:00.000Z"}],
		"includes":{"users":[{"id":"5","name":"Ann","username":"ann"}],"media":[{"media_key":"3_1","type":"photo","url":"https://pbs.twimg.com/dm.jpg"}]},"meta":{"next_token":"n2","result_count":3}}`
	f.JSON("GET api.x.com/2/dm_events", 200, page)
	since := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
	chats, err := provider{}.Conversations(ctx, official(), since)
	if err != nil || len(chats) != 1 || chats[0].Person.Username != "ann" || chats[0].At.Hour() != 12 {
		t.Fatal(chats, err)
	}
	if n := f.Count("GET api.x.com/2/dm_events"); n != 1 {
		t.Fatalf("%d billed reads", n)
	}
	f.JSON("GET api.x.com/2/dm_conversations/5-2244994945/dm_events", 200, page)
	list, err := provider{}.Messages(ctx, official(), chats[0], since)
	if err != nil || len(list) != 2 || list[0].ID != "2" || list[0].Mine || !list[1].Mine {
		t.Fatal(list, err)
	}
	same(t, list[0].Attachments, []social.Attachment{{Kind: social.Image, URL: "https://pbs.twimg.com/dm.jpg"}})

	const sent = `{"data":{"dm_conversation_id":"5-2244994945","dm_event_id":"4"}}`
	f.JSON("POST api.x.com/2/dm_conversations/5-2244994945/messages", 201, sent)
	f.JSON("POST api.x.com/2/media/upload", 200, `{"data":{"id":"88"}}`)
	m, err := provider{}.Send(ctx, official(), chats[0], "Look", []social.Media{socialtest.File(t, social.Image, "image/png", 10)})
	if err != nil || m.ID != "4" {
		t.Fatal(m, err)
	}
	same(t, f.Last("POST api.x.com/2/dm_conversations/5-2244994945/messages").Body, `{"attachments":[{"media_id":"88"}],"text":"Look"}`)

	f.JSON("POST api.x.com/2/dm_conversations/with/5/messages", 201, sent)
	if _, err := (provider{}).PrivateReply(ctx, official(), social.Comment{Author: social.Person{ID: "5"}}, "Hi"); err != nil {
		t.Fatal(err)
	}
}

// idAt makes an id that X would have given at a moment.
func idAt(at time.Time) string { return itoa(int((at.UnixMilli() - epoch) << 22)) }

func TestPostMetrics(t *testing.T) {
	f := socialtest.NewFake(t)
	a, b, old := idAt(time.Now().Add(-2*time.Hour)), idAt(time.Now().Add(-time.Hour)), idAt(time.Now().AddDate(0, -3, 0))
	tweet := func(id string) string {
		return `{"id":"` + id + `","text":"x","public_metrics":{"repost_count":2,"reply_count":1,"like_count":5,"quote_count":1,"bookmark_count":4,"impression_count":90},"non_public_metrics":{"url_link_clicks":6}}`
	}
	f.On(timeline, func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Query().Get("post.fields"), "non_public_metrics") {
			io.WriteString(w, `{"data":[`+tweet(b)+`],"meta":{"result_count":1}}`)
			return
		}
		io.WriteString(w, `{"data":[{"id":"`+old+`","text":"x","public_metrics":{"retweet_count":1,"like_count":2}}],"meta":{"result_count":1}}`)
	})
	f.JSON("GET api.x.com/2/tweets", 200, `{"data":[`+tweet(a)+`]}`)
	got, err := provider{}.PostMetrics(ctx, official(), []string{a, b, old, "68a1f2c3"})
	if err != nil {
		t.Fatal(err)
	}
	full := social.Metrics{social.Impressions: 90, social.Likes: 5, social.Comments: 1, social.Shares: 3, social.Saves: 4, social.Clicks: 6}
	same(t, got, map[string]social.Metrics{a: full, b: full, old: {social.Shares: 1, social.Likes: 2}})
	if q := f.Last("GET api.x.com/2/tweets").Query.Get("ids"); q != a {
		t.Fatalf("looked up %s, but the timeline already had the rest", q)
	}
}

func TestRecentPosts(t *testing.T) {
	f := socialtest.NewFake(t)
	f.JSON(timeline, 200, `{"data":[{"id":"70","text":"Short…","note_post":{"text":"Short and the rest"},"created_at":"2026-12-20T10:00:00.000Z","attachments":{"media_keys":["13_1"]},"public_metrics":{"like_count":1}}],"includes":{"media":[{"media_key":"13_1","type":"video","preview_image_url":"https://pbs.twimg.com/p.jpg"}]},"meta":{"result_count":1}}`)
	got, err := provider{}.RecentPosts(ctx, official(), time.Time{}, 10)
	if err != nil {
		t.Fatal(err)
	}
	same(t, got, []social.ExternalPost{{ID: "70", URL: "https://x.com/XDevelopers/status/70", Text: "Short and the rest", Image: "https://pbs.twimg.com/p.jpg",
		At: time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC), Stats: social.Metrics{social.Likes: 1}}})
}

func TestEngage(t *testing.T) {
	f := socialtest.NewFake(t)
	for action, route := range map[string]string{
		social.Repost:     "POST api.x.com/2/users/2244994945/retweets",
		social.Unrepost:   "DELETE api.x.com/2/users/2244994945/retweets/20",
		social.Bookmark:   "POST api.x.com/2/users/2244994945/bookmarks",
		social.Unbookmark: "DELETE api.x.com/2/users/2244994945/bookmarks/20",
	} {
		f.JSON(route, 200, `{"data":{}}`)
		if err := (provider{}).Engage(ctx, official(), action, "https://x.com/jack/status/20"); err != nil || f.Count(route) != 1 {
			t.Fatal(action, err)
		}
		if !slices.Contains(provider{}.Actions(), action) {
			t.Fatal(action)
		}
	}
	kind(t, provider{}.Engage(ctx, official(), social.Like, "20"), social.Unsupported)
	kind(t, provider{}.Engage(ctx, official(), social.Repost, "https://x.com/jack"), social.Invalid)
}

// Everything X bills is counted, and what was read twice on a day once.
func TestCharges(t *testing.T) {
	f := socialtest.NewFake(t)
	f.JSON(mentions, 200, `{"data":[{"id":"1","text":"hi","author_id":"7","created_at":"2026-12-01T10:00:00Z"}],"includes":{"users":[{"id":"7","username":"ana"}]}}`)
	posting(f)
	bill := map[string]float64{}
	a := official()
	a.Bill = func(what string, usd float64) { bill[what] = usd }
	total := func() (sum float64) {
		for _, usd := range bill {
			sum += usd
		}
		return math.Round(sum*1000) / 1000
	}
	for range 2 {
		if _, err := (provider{}).Comments(ctx, a, social.CommentQuery{}); err != nil {
			t.Fatal(err)
		}
	}
	if total() != 0.015 { // a post at 0.005 and its author at 0.010
		t.Error(bill)
	}
	clear(bill)
	a.App["owner"] = "@xdevelopers"
	if _, err := (provider{}).Comments(ctx, a, social.CommentQuery{}); err != nil || total() != 0.011 {
		t.Error(bill, err)
	}
	clear(bill)
	for _, text := range []string{"thanks", "see https://example.com"} {
		if _, err := (provider{}).Reply(ctx, a, social.Comment{ID: "1"}, text); err != nil {
			t.Fatal(err)
		}
	}
	if total() != 0.215 {
		t.Error(bill)
	}
}
