package instagram

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/medpar/vocero/internal/social"
	"github.com/medpar/vocero/internal/social/meta"
	"github.com/medpar/vocero/internal/social/socialtest"
)

const (
	id     = "17841405822304914"
	v      = "graph.instagram.com/v27.0/"
	create = "POST " + v + id + "/media"
	launch = "POST " + v + id + "/media_publish"
	limit  = "GET " + v + id + "/content_publishing_limit"
	ready  = `{"status_code":"FINISHED","status":"Finished: Media has been uploaded and it is ready to be published.","id":"1"}`
)

var ctx = context.Background()

func account() *social.Account {
	return &social.Account{Platform: "instagram", ExternalID: id, Username: "anna", Token: social.Token{Access: "tok"}, Meta: map[string]string{}}
}

func fake(t *testing.T) *socialtest.Fake {
	every := meta.PollEvery
	meta.PollEvery = time.Millisecond
	t.Cleanup(func() { meta.PollEvery = every })
	f := socialtest.NewFake(t)
	f.JSON(limit, 200, `{"data":[{"quota_usage":2,"config":{"quota_total":50,"quota_duration":86400}}]}`)
	f.JSON(create, 200, `{"id":"c1"}`)
	f.JSON("GET "+v+"c1", 200, ready)
	f.JSON(launch, 200, `{"id":"m1"}`)
	f.JSON("GET "+v+"m1", 200, `{"permalink":"https://www.instagram.com/p/abc/","id":"m1"}`)
	return f
}

func form(t *testing.T, r socialtest.Recorded) url.Values {
	t.Helper()
	q, err := url.ParseQuery(r.Body)
	if err != nil {
		t.Fatal(err)
	}
	return q
}

func want(t *testing.T, got url.Values, pairs ...string) {
	t.Helper()
	for i := 0; i < len(pairs); i += 2 {
		if g := got.Get(pairs[i]); g != pairs[i+1] {
			t.Errorf("%s = %q, want %q", pairs[i], g, pairs[i+1])
		}
	}
}

func TestImage(t *testing.T) {
	f := fake(t)
	comments := "POST " + v + "m1/comments"
	f.JSON(comments, 200, `{"id":"k1"}`)
	p := socialtest.Post("Hello #world", socialtest.File(t, social.Image, "image/jpeg", 10))
	p.Media[0].Alt = "A cat"
	p.FirstComment = "First"
	p.Options = social.Options{"collaborators": []any{"@bea"}, "user_tags": []any{"@carl", map[string]any{"username": "dora", "x": 0.1, "y": 0.2}}}
	got, err := provider{}.Publish(ctx, account(), p)
	if err != nil {
		t.Fatal(err)
	}
	if got.ID != "m1" || got.URL != "https://www.instagram.com/p/abc/" || len(got.Warnings) > 0 {
		t.Errorf("got %+v", got)
	}
	want(t, form(t, f.Last(create)), "image_url", p.Media[0].URL, "caption", "Hello #world", "alt_text", "A cat", "media_type", "",
		"collaborators", `["bea"]`, "user_tags", `[{"username":"carl","x":0.3333333333333333,"y":0.5},{"username":"dora","x":0.1,"y":0.2}]`)
	want(t, form(t, f.Last(launch)), "creation_id", "c1")
	want(t, form(t, f.Last(comments)), "message", "First")
	if h := f.Last(launch).Header.Get("Authorization"); h != "Bearer tok" {
		t.Errorf("Authorization = %q", h)
	}
}

func TestReelAndStory(t *testing.T) {
	f := fake(t)
	p := socialtest.Post("Watch", socialtest.File(t, social.Video, "video/mp4", 10))
	p.Media[0].CoverURL = "https://vocero.test/m/cover.jpg"
	p.Options = social.Options{"share_to_feed": false, "trial_reel": "MANUAL", "thumb_offset": 1500.0}
	if _, err := (provider{}).Publish(ctx, account(), p); err != nil {
		t.Fatal(err)
	}
	want(t, form(t, f.Last(create)), "media_type", "REELS", "video_url", p.Media[0].URL, "share_to_feed", "false",
		"cover_url", "https://vocero.test/m/cover.jpg", "thumb_offset", "", "trial_params", `{"graduation_strategy":"MANUAL"}`)

	p = socialtest.Post("Today only", socialtest.File(t, social.Image, "image/jpeg", 10))
	p.Options, p.FirstComment = social.Options{"type": "story"}, "x"
	got, err := provider{}.Publish(ctx, account(), p)
	if err != nil {
		t.Fatal(err)
	}
	want(t, form(t, f.Last(create)), "media_type", "STORIES", "image_url", p.Media[0].URL, "caption", "Today only")
	if len(got.Warnings) != 1 {
		t.Errorf("warnings = %q", got.Warnings)
	}
}

func TestCarouselResumes(t *testing.T) {
	f := fake(t)
	n := 0
	f.On(create, func(w http.ResponseWriter, r *http.Request) {
		if n++; n == 3 { // the parent fails once
			w.WriteHeader(400)
			w.Write([]byte(`{"error":{"message":"Media ID is not available","type":"OAuthException","code":-1,"error_subcode":2207032,"is_transient":true}}`))
			return
		}
		w.Write([]byte(`{"id":"c` + string(rune('0'+n)) + `"}`))
	})
	for _, c := range []string{"c2", "c4"} {
		f.JSON("GET "+v+c, 200, ready)
	}
	p := socialtest.Post("Two", socialtest.File(t, social.Image, "image/jpeg", 10), socialtest.File(t, social.Video, "video/mp4", 10))
	_, err := provider{}.Publish(ctx, account(), p)
	if social.KindOf(err) != social.Transient {
		t.Fatalf("err = %v", err)
	}
	if _, err := (provider{}).Publish(ctx, account(), p); err != nil {
		t.Fatal(err)
	}
	want(t, form(t, f.Last(create)), "media_type", "CAROUSEL", "children", "c1,c2", "caption", "Two")
	if n != 4 || f.Count(launch) != 1 {
		t.Errorf("%d containers, %d publishes", n, f.Count(launch))
	}
	// The post is live: another attempt may not publish again.
	if got, err := (provider{}).Publish(ctx, account(), p); err != nil || got.ID != "m1" || f.Count(launch) != 1 {
		t.Errorf("got %+v, %v", got, err)
	}
}

func TestLostAnswer(t *testing.T) {
	f := fake(t)
	f.JSON(launch, 500, `{"error":{"message":"An unknown error occurred","type":"OAuthException","code":1}}`)
	polls := 0
	f.On("GET "+v+"c1", func(w http.ResponseWriter, _ *http.Request) {
		if polls++; polls == 1 {
			w.Write([]byte(ready))
			return
		}
		w.Write([]byte(`{"status_code":"PUBLISHED","id":"c1"}`))
	})
	f.JSON("GET "+v+id+"/media", 200, `{"data":[{"id":"m0","caption":"Other","timestamp":"`+now()+`"},{"id":"m1","caption":"Hello","timestamp":"`+now()+`"}]}`)
	got, err := provider{}.Publish(ctx, account(), socialtest.Post("Hello", socialtest.File(t, social.Image, "image/jpeg", 10)))
	if err != nil || got.ID != "m1" {
		t.Fatalf("got %+v, %v", got, err)
	}
	if f.Count(launch) != 1 {
		t.Errorf("published %d times", f.Count(launch))
	}
}

func now() string { return time.Now().UTC().Format("2006-01-02T15:04:05-0700") }

func TestRefusals(t *testing.T) {
	f := fake(t)
	photo := func() *social.Post {
		return socialtest.Post("x", socialtest.File(t, social.Image, "image/jpeg", 10))
	}
	f.JSON(create, 400, `{"error":{"message":"Error validating access token: Session has expired","type":"OAuthException","code":190,"error_subcode":463,"fbtrace_id":"A"}}`)
	if _, err := (provider{}).Publish(ctx, account(), photo()); social.KindOf(err) != social.Auth {
		t.Errorf("expired token: %v", err)
	}

	f.JSON(create, 200, `{"id":"c1"}`)
	f.JSON("GET "+v+"c1", 200, `{"status_code":"ERROR","status":"Error: Media upload has failed with error code 2207026","id":"c1"}`)
	p := photo()
	if _, err := (provider{}).Publish(ctx, account(), p); social.KindOf(err) != social.Invalid || !strings.Contains(err.Error(), "video format") {
		t.Errorf("bad media: %v", err)
	}
	if p.State["container"] != "" {
		t.Error("the failed container is still remembered")
	}

	f.JSON(limit, 200, `{"data":[{"quota_usage":50,"config":{"quota_total":50,"quota_duration":86400}}]}`)
	if _, err := (provider{}).Publish(ctx, account(), photo()); social.KindOf(err) != social.RateLimit {
		t.Errorf("quota: %v", err)
	}

	tall := photo()
	tall.Media[0].Height = 1920
	if _, err := (provider{}).Publish(ctx, account(), tall); social.KindOf(err) != social.Invalid {
		t.Errorf("tall feed image: %v", err)
	}
	if n := f.Count(launch); n != 0 {
		t.Errorf("published %d times", n)
	}
}

func TestInstagramLogin(t *testing.T) {
	f := fake(t)
	r := social.AuthRequest{App: map[string]string{"client_id": "ig", "client_secret": "s"}, Redirect: "https://vocero.test/connect/callback", State: "st"}
	link, _ := provider{}.AuthURL(ctx, r)
	u, _ := url.Parse(link)
	if u.Host+u.Path != "www.instagram.com/oauth/authorize" {
		t.Errorf("link = %s", link)
	}
	want(t, u.Query(), "client_id", "ig", "state", "st", "redirect_uri", r.Redirect, "scope", "instagram_business_basic,instagram_business_content_publish,instagram_business_manage_comments,instagram_business_manage_messages,instagram_business_manage_insights")

	f.JSON("POST api.instagram.com/oauth/access_token", 200, `{"data":[{"access_token":"short","user_id":"1020","permissions":"instagram_business_basic,instagram_business_content_publish"}]}`)
	f.JSON("GET graph.instagram.com/access_token", 200, `{"access_token":"long","token_type":"bearer","expires_in":5183944}`)
	f.JSON("GET "+v+"me", 200, `{"data":[{"user_id":"`+id+`","username":"anna","name":"Anna","id":"1020"}]}`)
	list, err := provider{}.Exchange(ctx, r, url.Values{"code": {"abc#_"}})
	if err != nil {
		t.Fatal(err)
	}
	a := list[0]
	if a.ExternalID != id || a.Username != "anna" || a.Token.Access != "long" || a.Token.ExpiresAt.Before(time.Now().AddDate(0, 0, 59)) {
		t.Errorf("account = %+v", a)
	}
	want(t, form(t, f.Last("POST api.instagram.com/oauth/access_token")), "code", "abc", "grant_type", "authorization_code")

	f.JSON("GET graph.instagram.com/refresh_access_token", 200, `{"access_token":"newer","token_type":"bearer","expires_in":5183944}`)
	tok, err := provider{}.Refresh(ctx, &a)
	if err != nil || tok.Access != "newer" || !slices.Equal(tok.Scopes, a.Token.Scopes) {
		t.Errorf("token = %+v, %v", tok, err)
	}

	// Permissions the person left out are reported, not tried.
	if _, err := (provider{}).Conversations(ctx, &a, time.Time{}); social.KindOf(err) != social.Unsupported {
		t.Errorf("messages without permission: %v", err)
	}
	if _, err := (provider{}).Exchange(ctx, r, url.Values{"error": {"access_denied"}, "error_reason": {"user_denied"}}); social.KindOf(err) != social.Auth {
		t.Errorf("declined: %v", err)
	}
}

func TestUnifiedLogin(t *testing.T) {
	f := fake(t)
	const g = "graph.facebook.com/v27.0/"
	r := social.AuthRequest{App: map[string]string{"client_id": "app", "client_secret": "s", "config_id": "77"}, Redirect: "https://vocero.test/connect/callback", State: "st"}
	link, _ := provider{}.AuthURL(ctx, r)
	u, _ := url.Parse(link)
	if u.Host+u.Path != "www.facebook.com/v27.0/dialog/oauth" {
		t.Errorf("link = %s", link)
	}
	want(t, u.Query(), "config_id", "77", "state", "st", "response_type", "code", "scope", "")

	f.JSON("GET "+g+"oauth/access_token", 200, `{"access_token":"sys","token_type":"bearer"}`)
	f.JSON("GET "+g+"debug_token", 200, `{"data":{"app_id":"app","type":"SYSTEM_USER","expires_at":0,"is_valid":true,"scopes":["instagram_basic","instagram_content_publish","instagram_manage_comments"]}}`)
	f.JSON("GET "+g+"me/assigned_instagram_accounts", 200, `{"data":[{"id":"`+id+`","username":"anna"},{"id":"2","username":"bea"}],"paging":{"cursors":{"before":"a","after":"b"}}}`)
	list, err := provider{}.Exchange(ctx, r, url.Values{"code": {"abc"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 2 || list[0].ExternalID != id || !list[0].Token.ExpiresAt.IsZero() {
		t.Fatalf("accounts = %+v", list)
	}
	if h := f.Last("GET " + g + "debug_token").Header.Get("Authorization"); h != "Bearer app|s" {
		t.Errorf("Authorization = %q", h)
	}
	f.JSON("POST "+g+id+"/subscribed_apps", 200, `{"success":true}`)
	if err := (provider{}).Subscribe(ctx, &list[0], "https://vocero.test/hooks/instagram"); err != nil {
		t.Fatal(err)
	}
	want(t, form(t, f.Last("POST "+g+id+"/subscribed_apps")), "subscribed_fields", "comments,messages")
}

func TestComments(t *testing.T) {
	f := fake(t)
	f.JSON("GET "+v+"m1/comments", 200, `{"data":[
		{"id":"k2","text":"New","timestamp":"2026-12-02T10:00:00+0000","like_count":3,"hidden":false,"username":"bea","from":{"id":"9","username":"bea"}},
		{"id":"k1","text":"Old","timestamp":"2026-11-01T10:00:00+0000","username":"carl","from":{"id":"8","username":"carl"},
		 "replies":{"data":[{"id":"r1","text":"Thanks","timestamp":"2026-12-02T11:00:00+0000","username":"anna","from":{"id":"`+id+`","username":"anna"}}]}}]}`)
	f.JSON("GET "+v+"gone/comments", 400, `{"error":{"message":"Unsupported get request.","type":"GraphMethodException","code":100,"error_subcode":33}}`)
	f.JSON("GET "+v+id+"/tags", 200, `{"data":[{"id":"t1","username":"dora","caption":"With @anna","permalink":"https://www.instagram.com/p/t/","timestamp":"2026-12-03T10:00:00+0000"}]}`)
	a := account()
	got, err := provider{}.Comments(ctx, a, social.CommentQuery{PostIDs: []string{"gone", "m1"}, Since: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)})
	if err != nil || len(got) != 3 {
		t.Fatalf("got %+v, %v", got, err)
	}
	if c := got[0]; c.ID != "k2" || c.PostID != "m1" || c.Author.Username != "bea" || c.Likes != 3 || c.Mine {
		t.Errorf("comment = %+v", c)
	}
	if c := got[1]; c.ID != "r1" || c.ParentID != "k1" || !c.Mine {
		t.Errorf("reply = %+v", c)
	}
	if c := got[2]; !c.Mention || c.PostID != "t1" {
		t.Errorf("mention = %+v", c)
	}

	for route, c := range map[string]social.Comment{"k2/replies": got[0], id + "/mentions": got[2], "m1/comments": {PostID: "m1"}} {
		f.JSON("POST "+v+route, 200, `{"id":"new"}`)
		if r, err := (provider{}).Reply(ctx, a, c, "Hi"); err != nil || r.ID != "new" || !r.Mine {
			t.Errorf("%s: %+v, %v", route, r, err)
		}
		want(t, form(t, f.Last("POST "+v+route)), "message", "Hi")
	}
	f.JSON("POST "+v+"k2", 200, `{"success":true}`)
	if err := (provider{}).HideComment(ctx, a, got[0], true); err != nil {
		t.Error(err)
	}
	want(t, form(t, f.Last("POST "+v+"k2")), "hide", "true")
	f.JSON("DELETE "+v+"k2", 200, `{"success":true}`)
	if err := (provider{}).DeleteComment(ctx, a, got[0]); err != nil {
		t.Error(err)
	}
}

func TestMessages(t *testing.T) {
	f, a := fake(t), account()
	list := "GET " + v + id + "/conversations"
	f.JSON(list, 200, `{"data":[{"id":"T1","updated_time":"2026-12-02T10:00:00+0000","messages":{"data":[
		{"id":"M2","created_time":"2026-12-02T10:00:00+0000","from":{"username":"anna","id":"`+id+`"},"to":{"data":[{"username":"bea","id":"9"}]}},
		{"id":"M1","created_time":"2026-12-02T09:00:00+0000","from":{"username":"bea","id":"9"},"to":{"data":[{"username":"anna","id":"`+id+`"}]}}]}}]}`)
	conv, err := provider{}.Conversations(ctx, a, time.Time{})
	if err != nil || len(conv) != 1 {
		t.Fatalf("got %+v, %v", conv, err)
	}
	c := conv[0]
	if c.ID != "9" || c.Person.Username != "bea" || !c.Until.Equal(time.Date(2026, 12, 3, 9, 0, 0, 0, time.UTC)) || c.Extra["thread"] != "T1" {
		t.Errorf("conversation = %+v", c)
	}
	f.JSON("GET "+v+"T1", 200, `{"messages":{"data":[{"id":"M1","created_time":"2026-12-02T09:00:00+0000","from":{"username":"bea","id":"9"},"message":"Hello",
		"attachments":{"data":[{"image_data":{"url":"https://cdn.example/a.jpg"}}]}}]},"id":"T1"}`)
	c.Extra = nil // as if a webhook had created it
	msgs, err := provider{}.Messages(ctx, a, c, time.Time{})
	if err != nil || len(msgs) != 1 || msgs[0].Text != "Hello" || msgs[0].Mine || msgs[0].Attachments[0].Kind != social.Image {
		t.Errorf("messages = %+v, %v", msgs, err)
	}
	if q := f.Last(list).Query.Get("user_id"); q != "9" {
		t.Errorf("user_id = %q", q)
	}

	send := "POST " + v + id + "/messages"
	f.JSON(send, 200, `{"recipient_id":"9","message_id":"M3"}`)
	m, err := provider{}.Send(ctx, a, c, "Hi", []social.Media{socialtest.File(t, social.Image, "image/jpeg", 10)})
	if err != nil || m.ID != "M3" || !m.Mine || f.Count(send) != 2 {
		t.Errorf("sent %+v, %v", m, err)
	}
	if b := f.Last(send).Body; b != `{"message":{"text":"Hi"},"recipient":{"id":"9"}}` {
		t.Errorf("body = %s", b)
	}
	if _, err := (provider{}).PrivateReply(ctx, a, social.Comment{ID: "k1"}, "Psst"); err != nil {
		t.Error(err)
	}
	if b := f.Last(send).Body; b != `{"message":{"text":"Psst"},"recipient":{"comment_id":"k1"}}` {
		t.Errorf("body = %s", b)
	}
	f.JSON(send, 400, `{"error":{"message":"(#10) This message is sent outside of allowed window.","type":"IGApiException","code":10,"error_subcode":2534022}}`)
	if _, err := (provider{}).Send(ctx, a, c, "Late", nil); social.KindOf(err) != social.Invalid || !strings.Contains(err.Error(), "24 hours") {
		t.Errorf("late answer: %v", err)
	}
}

func TestInsights(t *testing.T) {
	f, a := fake(t), account()
	f.JSON("GET "+v+"m1/insights", 200, `{"data":[{"name":"views","period":"lifetime","values":[{"value":40}],"id":"m1/insights/views/lifetime"},{"name":"saved","period":"lifetime","values":[{"value":0}]}]}`)
	f.On("GET "+v+"s1/insights", func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Query().Get("metric"), "saved") {
			w.WriteHeader(400)
			w.Write([]byte(`{"error":{"message":"(#100) Incompatible metrics (saved) with story media","type":"OAuthException","code":100}}`))
			return
		}
		w.Write([]byte(`{"data":[{"name":"replies","period":"lifetime","values":[{"value":2}]}]}`))
	})
	f.JSON("GET "+v+"s2/insights", 400, `{"error":{"message":"(#10) Not enough viewers for the media to show insights","type":"OAuthException","code":10}}`)
	got, err := provider{}.PostMetrics(ctx, a, []string{"m1", "s1", "s2"})
	if err != nil {
		t.Fatal(err)
	}
	if m := got["m1"]; len(m) != 2 || m[social.Views] != 40 {
		t.Errorf("m1 = %v", m)
	}
	if got["s1"][social.Comments] != 2 || got["s2"] != nil {
		t.Errorf("stories = %v", got)
	}

	f.JSON("GET "+v+id, 200, `{"followers_count":120,"media_count":7,"id":"`+id+`"}`)
	f.JSON("GET "+v+id+"/insights", 200, `{"data":[{"name":"reach","period":"day","total_value":{"value":224}}]}`)
	m, err := provider{}.AccountMetrics(ctx, a)
	if err != nil || m[social.Followers] != 120 || m[social.Reach] != 224 {
		t.Errorf("account = %v, %v", m, err)
	}
	if _, known := m[social.Following]; known {
		t.Error("an unreported metric is in the map")
	}
}

func TestRecentPosts(t *testing.T) {
	f := fake(t)
	f.JSON("GET "+v+id+"/media", 200, `{"data":[
		{"id":"m2","caption":"Reel","media_type":"VIDEO","media_url":"https://cdn/v.mp4","thumbnail_url":"https://cdn/t.jpg","permalink":"https://www.instagram.com/reel/2/","timestamp":"2026-12-02T10:00:00+0000","like_count":5},
		{"id":"m1","media_type":"IMAGE","media_url":"https://cdn/i.jpg","timestamp":"2026-01-02T10:00:00+0000"}]}`)
	got, err := provider{}.RecentPosts(ctx, account(), time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), 10)
	if err != nil || len(got) != 1 || got[0].Image != "https://cdn/t.jpg" || got[0].Stats[social.Likes] != 5 {
		t.Errorf("got %+v, %v", got, err)
	}
}

func TestWebhooks(t *testing.T) {
	app := map[string]string{"client_secret": "other", "app_secret": "s", "verify_token": "word"}
	r := httptest.NewRequest("GET", "/hooks/instagram?hub.mode=subscribe&hub.challenge=1158&hub.verify_token=word", nil)
	if code, body, ok := (provider{}).Challenge(r, nil, app); code != 200 || string(body) != "1158" || !ok {
		t.Errorf("challenge = %d %s %v", code, body, ok)
	}
	body := `{"object":"instagram","entry":[
		{"id":"` + id + `","time":1764600000,"field":"comments","value":{"id":"k1","from":{"id":"9","username":"bea"},"text":"Nice","media":{"id":"m1","media_product_type":"FEED"}}},
		{"id":"` + id + `","time":1764600000,"changes":[{"field":"comments","value":{"comment_id":"k2","parent_id":"k1","from":{"id":"9","username":"bea"},"text":"More","media":{"id":"m1"}}}]},
		{"id":"` + id + `","time":1764600000000,"messaging":[
			{"sender":{"id":"9"},"recipient":{"id":"` + id + `"},"timestamp":1764600000000,"message":{"mid":"M1","text":"Hi","attachments":[{"type":"image","payload":{"url":"https://cdn/a.jpg"}}]}},
			{"sender":{"id":"` + id + `"},"recipient":{"id":"9"},"timestamp":1764600000000,"message":{"mid":"M2","text":"Yes","is_echo":true}},
			{"sender":{"id":"9"},"recipient":{"id":"` + id + `"},"timestamp":1764600000000,"read":{"mid":"M2"}}]}]}`
	r = httptest.NewRequest("POST", "/hooks/instagram", nil)
	mac := hmac.New(sha256.New, []byte("s"))
	mac.Write([]byte(body))
	r.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	got, err := provider{}.Receive(r, []byte(body), app)
	if err != nil || len(got) != 4 {
		t.Fatalf("got %+v, %v", got, err)
	}
	if c := got[0].Comment; c.ID != "k1" || c.PostID != "m1" || c.Author.Username != "bea" || c.At.Unix() != 1764600000 {
		t.Errorf("comment = %+v", c)
	}
	if c := got[1].Comment; c.ID != "k2" || c.ParentID != "k1" {
		t.Errorf("reply = %+v", c)
	}
	if m, c := got[2].Message, got[2].Conversation; m.Mine || c.ID != "9" || !c.Until.Equal(m.At.Add(24*time.Hour)) || len(m.Attachments) != 1 {
		t.Errorf("message = %+v in %+v", m, c)
	}
	if m := got[3].Message; !m.Mine || m.ConversationID != "9" {
		t.Errorf("echo = %+v", m)
	}
	if _, err := (provider{}).Receive(r, []byte(body+" "), app); err == nil {
		t.Error("a changed body passed the signature check")
	}
}
