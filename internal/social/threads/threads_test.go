package threads

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/medpar/vocero/internal/social"
	"github.com/medpar/vocero/internal/social/meta"
	"github.com/medpar/vocero/internal/social/socialtest"
)

const (
	id     = "1234567"
	v      = "graph.threads.com/v1.0/"
	create = "POST " + v + id + "/threads"
	launch = "POST " + v + id + "/threads_publish"
	limit  = "GET " + v + id + "/threads_publishing_limit"
)

var ctx = context.Background()

func account() *social.Account {
	return &social.Account{Platform: "threads", ExternalID: id, Username: "anna", Token: social.Token{Access: "tok"}, Meta: map[string]string{}}
}

// fake is a Threads that makes containers c1, c2 and so on, and publishes
// container c1 as post p1.
func fake(t *testing.T) *socialtest.Fake {
	every := meta.PollEvery
	meta.PollEvery = time.Millisecond
	t.Cleanup(func() { meta.PollEvery = every })
	f := socialtest.NewFake(t)
	f.JSON(limit, 200, `{"data":[{"quota_usage":4,"config":{"quota_total":250,"quota_duration":86400},"reply_quota_usage":1,"reply_config":{"quota_total":1000,"quota_duration":86400}}]}`)
	n := 0
	f.On(create, func(w http.ResponseWriter, _ *http.Request) {
		n++
		fmt.Fprintf(w, `{"id":"c%d"}`, n)
	})
	for i := range 9 {
		f.JSON(fmt.Sprintf("GET %sc%d", v, i), 200, fmt.Sprintf(`{"status":"FINISHED","id":"c%d"}`, i))
	}
	f.On(launch, publishes)
	f.JSON("GET "+v+"p1", 200, `{"permalink":"https://www.threads.com/@anna/post/abc","id":"p1"}`)
	return f
}

func publishes(w http.ResponseWriter, r *http.Request) {
	fmt.Fprintf(w, `{"id":"p%s"}`, strings.TrimPrefix(r.FormValue("creation_id"), "c"))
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

func TestText(t *testing.T) {
	f := fake(t)
	p := socialtest.Post("Tea or coffee?")
	p.Options = social.Options{"reply_control": "followers_only", "topic_tag": "Drinks", "poll": []any{"Tea", "Coffee"}}
	got, err := provider{}.Publish(ctx, account(), p)
	if err != nil || got.ID != "p1" || got.URL != "https://www.threads.com/@anna/post/abc" || len(got.Warnings) > 0 {
		t.Fatalf("got %+v, %v", got, err)
	}
	want(t, form(t, f.Last(create)), "media_type", "TEXT", "text", "Tea or coffee?", "reply_control", "followers_only", "topic_tag", "Drinks",
		"poll_attachment", `{"option_a":"Tea","option_b":"Coffee"}`)
	want(t, form(t, f.Last(launch)), "creation_id", "c1")
	if h := f.Last(launch).Header.Get("Authorization"); h != "Bearer tok" {
		t.Errorf("Authorization = %q", h)
	}
}

func TestMedia(t *testing.T) {
	f := fake(t)
	p := socialtest.Post("Clip", socialtest.File(t, social.Video, "video/mp4", 10))
	p.Media[0].Alt = "A river"
	if _, err := (provider{}).Publish(ctx, account(), p); err != nil {
		t.Fatal(err)
	}
	want(t, form(t, f.Last(create)), "media_type", "VIDEO", "video_url", p.Media[0].URL, "alt_text", "A river", "text", "Clip")

	f = fake(t)
	p = socialtest.Post("Both", socialtest.File(t, social.Image, "image/jpeg", 10), socialtest.File(t, social.Video, "video/mp4", 10))
	f.JSON("GET "+v+"p3", 200, `{"id":"p3"}`)
	if got, err := (provider{}).Publish(ctx, account(), p); err != nil || got.ID != "p3" {
		t.Fatalf("got %+v, %v", got, err)
	}
	want(t, form(t, f.Last(create)), "media_type", "CAROUSEL", "children", "c1,c2", "text", "Both")
}

func TestThreadResumes(t *testing.T) {
	f := fake(t)
	broken := true
	f.On(launch, func(w http.ResponseWriter, r *http.Request) {
		if broken && r.FormValue("creation_id") == "c2" {
			broken = false
			w.WriteHeader(400)
			w.Write([]byte(`{"error":{"message":"(#4) Application request limit reached","type":"OAuthException","code":4}}`))
			return
		}
		publishes(w, r)
	})
	p := socialtest.Post("One")
	p.Thread = []social.ThreadItem{{Text: "Two"}, {Text: "Three"}}
	p.FirstComment = "Links"
	if _, err := (provider{}).Publish(ctx, account(), p); social.KindOf(err) != social.RateLimit {
		t.Fatalf("err = %v", err)
	}
	got, err := provider{}.Publish(ctx, account(), p)
	if err != nil || got.ID != "p1" || len(got.Warnings) > 0 {
		t.Fatalf("got %+v, %v", got, err)
	}
	// One container and one post per part, although the second one failed once.
	if f.Count(create) != 4 || f.Count(launch) != 5 {
		t.Errorf("%d containers, %d publishes", f.Count(create), f.Count(launch))
	}
	var parents []string
	for _, c := range f.Calls {
		if c.Method == "POST" && strings.HasSuffix(c.Path, "/threads") {
			parents = append(parents, form(t, c).Get("reply_to_id"))
		}
	}
	if s := strings.Join(parents, ","); s != ",p1,p2,p1" {
		t.Errorf("reply_to_id = %s", s)
	}
}

func TestLostAnswer(t *testing.T) {
	f := fake(t)
	lost := true
	f.On(launch, func(w http.ResponseWriter, r *http.Request) {
		if lost {
			lost = false
			w.WriteHeader(500)
			return
		}
		publishes(w, r)
	})
	polls := 0
	f.On("GET "+v+"c1", func(w http.ResponseWriter, _ *http.Request) {
		if polls++; polls == 1 {
			w.Write([]byte(`{"status":"FINISHED","id":"c1"}`))
			return
		}
		w.Write([]byte(`{"status":"PUBLISHED","id":"c1"}`))
	})
	if got, err := (provider{}).Publish(ctx, account(), socialtest.Post("Hi")); err != nil || got.ID != "p1" {
		t.Errorf("got %+v, %v", got, err)
	}
}

func TestRefusals(t *testing.T) {
	f := fake(t)
	for name, p := range map[string]*social.Post{
		"emoji": socialtest.Post(strings.Repeat("\U0001F600", 130)),
		"heart": socialtest.Post(strings.Repeat("\u2764\ufe0f", 84)),
		"links": socialtest.Post("https://a.example https://b.example https://c.example https://d.example https://e.example https://f.example"),
		"empty": socialtest.Post(""),
	} {
		if _, err := (provider{}).Publish(ctx, account(), p); social.KindOf(err) != social.Invalid {
			t.Errorf("%s: %v", name, err)
		}
	}
	if len(f.Calls) > 0 {
		t.Errorf("%d calls for posts that cannot work", len(f.Calls))
	}
	f.JSON("GET "+v+"c1", 200, `{"status":"ERROR","error_message":"INVALID_DURATION","id":"c1"}`)
	if _, err := (provider{}).Publish(ctx, account(), socialtest.Post("x", socialtest.File(t, social.Video, "video/mp4", 10))); social.KindOf(err) != social.Invalid || !strings.Contains(err.Error(), "too long") {
		t.Errorf("bad video: %v", err)
	}
	f.JSON(create, 400, `{"error":{"message":"Error validating access token: Session has expired","type":"OAuthException","code":190}}`)
	if _, err := (provider{}).Publish(ctx, account(), socialtest.Post("x")); social.KindOf(err) != social.Auth {
		t.Errorf("expired token: %v", err)
	}
	f.JSON(limit, 200, `{"data":[{"quota_usage":250,"config":{"quota_total":250,"quota_duration":86400}}]}`)
	if _, err := (provider{}).Publish(ctx, account(), socialtest.Post("x")); social.KindOf(err) != social.RateLimit {
		t.Errorf("quota: %v", err)
	}
}

func TestLogin(t *testing.T) {
	f := fake(t)
	r := social.AuthRequest{App: map[string]string{"client_id": "app", "client_secret": "s"}, Redirect: "https://vocero.test/connect/callback", State: "st"}
	link, _ := provider{}.AuthURL(ctx, r)
	u, _ := url.Parse(link)
	if u.Host+u.Path != "threads.com/oauth/authorize" {
		t.Errorf("link = %s", link)
	}
	want(t, u.Query(), "client_id", "app", "state", "st", "redirect_uri", r.Redirect, "response_type", "code")

	f.JSON("POST graph.threads.com/oauth/access_token", 200, `{"access_token":"short","token_type":"bearer","user_id":`+id+`}`)
	f.JSON("GET graph.threads.com/access_token", 200, `{"access_token":"long","token_type":"bearer","expires_in":5183944}`)
	f.JSON("GET "+v+"debug_token", 200, `{"data":{"type":"USER","application":"App","expires_at":1752254132,"is_valid":true,"scopes":["threads_basic","threads_content_publish"],"user_id":"`+id+`"}}`)
	f.JSON("GET "+v+"me", 200, `{"id":"`+id+`","username":"anna","name":"Anna","threads_profile_picture_url":"https://cdn/a.jpg"}`)
	got, err := provider{}.Exchange(ctx, r, url.Values{"code": {"abc#_"}})
	if err != nil {
		t.Fatal(err)
	}
	a := got[0]
	if a.ExternalID != id || a.Username != "anna" || a.Token.Access != "long" || a.Token.ExpiresAt.Before(time.Now().AddDate(0, 0, 59)) {
		t.Errorf("account = %+v", a)
	}
	want(t, form(t, f.Last("POST graph.threads.com/oauth/access_token")), "code", "abc")
	if h := f.Last("GET " + v + "debug_token").Header.Get("Authorization"); h != "Bearer TH|app|s" {
		t.Errorf("Authorization = %q", h)
	}
	if err := (provider{}).Delete(ctx, &a, "p1"); social.KindOf(err) != social.Unsupported {
		t.Errorf("delete without permission: %v", err)
	}

	f.JSON("GET graph.threads.com/refresh_access_token", 200, `{"access_token":"newer","token_type":"bearer","expires_in":5183944}`)
	if tok, err := (provider{}).Refresh(ctx, &a); err != nil || tok.Access != "newer" || len(tok.Scopes) != 2 {
		t.Errorf("token = %+v, %v", tok, err)
	}
	f.JSON("POST graph.threads.com/oauth/access_token", 400, `{"error_type":"OAuthException","code":400,"error_message":"Matching code was not found or was already used"}`)
	if _, err := (provider{}).Exchange(ctx, r, url.Values{"code": {"abc"}}); err == nil || !strings.Contains(err.Error(), "already used") {
		t.Errorf("used code: %v", err)
	}
}

func TestReplies(t *testing.T) {
	f, a := fake(t), account()
	f.JSON("GET "+v+"p1/conversation", 200, `{"data":[
		{"id":"r2","text":"Same","username":"carl","permalink":"https://www.threads.com/@carl/post/r2","timestamp":"2026-12-02T11:00:00+0000","replied_to":{"id":"r1"},"root_post":{"id":"p1"},"hide_status":"HIDDEN"},
		{"id":"r1","text":"Nice","username":"bea","timestamp":"2026-12-02T10:00:00+0000","replied_to":{"id":"p1"},"root_post":{"id":"p1"},"hide_status":"NOT_HUSHED"},
		{"id":"r0","text":"Old","username":"bea","timestamp":"2026-11-02T10:00:00+0000","replied_to":{"id":"p1"}}],"paging":{"cursors":{"before":"b","after":"a"}}}`)
	f.JSON("GET "+v+id+"/mentions", 200, `{"data":[{"id":"x1","text":"Hi @anna","username":"dora","timestamp":"2026-12-02T12:00:00+0000"}]}`)
	got, err := provider{}.Comments(ctx, a, social.CommentQuery{PostIDs: []string{"p1"}, Since: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)})
	if err != nil || len(got) != 3 {
		t.Fatalf("got %+v, %v", got, err)
	}
	if c := got[0]; c.ParentID != "r1" || !c.Hidden || c.PostID != "p1" {
		t.Errorf("nested reply = %+v", c)
	}
	if c := got[1]; c.ParentID != "" || c.Hidden || c.Author.Username != "bea" {
		t.Errorf("reply = %+v", c)
	}
	if c := got[2]; !c.Mention || c.PostID != "x1" {
		t.Errorf("mention = %+v", c)
	}
	r, err := provider{}.Reply(ctx, a, got[1], "Thanks")
	if err != nil || r.ID != "p1" || !r.Mine {
		t.Errorf("reply = %+v, %v", r, err)
	}
	want(t, form(t, f.Last(create)), "reply_to_id", "r1", "text", "Thanks", "media_type", "TEXT")

	f.JSON("POST "+v+"r1/manage_reply", 200, `{"success":true}`)
	if err := (provider{}).HideComment(ctx, a, got[1], true); err != nil {
		t.Error(err)
	}
	want(t, form(t, f.Last("POST "+v+"r1/manage_reply")), "hide", "true")
	if err := (provider{}).HideComment(ctx, a, got[0], true); social.KindOf(err) != social.Invalid {
		t.Errorf("hiding a nested reply: %v", err)
	}

	f.JSON("DELETE "+v+"r9", 200, `{"success":true,"deleted_id":"r9"}`)
	if err := (provider{}).DeleteComment(ctx, a, social.Comment{ID: "r9", Mine: true}); err != nil {
		t.Error(err)
	}
	if err := (provider{}).DeleteComment(ctx, a, got[1]); social.KindOf(err) != social.Invalid {
		t.Errorf("deleting somebody's reply: %v", err)
	}
}

func TestInsights(t *testing.T) {
	f, a := fake(t), account()
	f.JSON("GET "+v+"p1/insights", 200, `{"data":[{"name":"views","period":"lifetime","values":[{"value":90}]},{"name":"likes","period":"lifetime","values":[{"value":0}]},
		{"name":"reposts","period":"lifetime","values":[{"value":2}]},{"name":"quotes","period":"lifetime","values":[{"value":1}]}]}`)
	got, err := provider{}.PostMetrics(ctx, a, []string{"p1"})
	m := got["p1"]
	if err != nil || m[social.Views] != 90 || m[social.Shares] != 3 || len(m) != 3 {
		t.Errorf("got %v, %v", got, err)
	}
	f.JSON("GET "+v+id+"/threads_insights", 200, `{"data":[{"name":"followers_count","period":"day","total_value":{"value":321}}]}`)
	if m, err := (provider{}).AccountMetrics(ctx, a); err != nil || m[social.Followers] != 321 {
		t.Errorf("account = %v, %v", m, err)
	}
	f.JSON("GET "+v+id+"/threads", 200, `{"data":[{"id":"p3","media_type":"REPOST_FACADE","timestamp":"2026-12-03T10:00:00+0000"},
		{"id":"p2","media_type":"IMAGE","media_url":"https://cdn/i.jpg","permalink":"https://www.threads.com/@anna/post/2","text":"Hi","timestamp":"2026-12-02T10:00:00+0000"}]}`)
	posts, err := provider{}.RecentPosts(ctx, a, time.Time{}, 5)
	if err != nil || len(posts) != 1 || posts[0].Image != "https://cdn/i.jpg" {
		t.Errorf("posts = %+v, %v", posts, err)
	}
}

func TestWebhooks(t *testing.T) {
	app := map[string]string{"client_secret": "other", "app_secret": "s", "verify_token": "word"}
	receive := func(body string) []social.InboundEvent {
		t.Helper()
		r := httptest.NewRequest("POST", "/hooks/threads", nil)
		mac := hmac.New(sha256.New, []byte("s"))
		mac.Write([]byte(body))
		r.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
		got, err := provider{}.Receive(r, []byte(body), app)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	got := receive(`{"app_id":"123456","topic":"moderate","target_id":"78901","time":1723226877,"subscription_id":"234567","has_uid_field":false,"values":{"value":{
		"id":"8901234","username":"bea","text":"Reply","media_type":"TEXT_POST","permalink":"https:\/\/www.threads.com\/@bea\/post\/Pp","replied_to":{"id":"567890"},
		"root_post":{"id":"123456","owner_id":"` + id + `","username":"anna"},"shortcode":"Pp","timestamp":"2024-08-07T10:33:16+0000"},"field":"replies"}}`)
	if len(got) != 1 || got[0].AccountExternalID != id || got[0].Comment.PostID != "123456" || got[0].Comment.ParentID != "567890" || got[0].Comment.Author.Username != "bea" {
		t.Errorf("reply = %+v", got)
	}
	got = receive(`{"topic":"interaction","target_id":"` + id + `","values":{"value":{"id":"55","username":"dora","text":"Hi @anna","timestamp":"2024-08-07T10:33:16+0000"},"field":"mentions"}}`)
	if len(got) != 1 || got[0].AccountExternalID != id || !got[0].Comment.Mention {
		t.Errorf("mention = %+v", got)
	}
	if got = receive(`{"topic":"moderate","target_id":"1","values":{"value":{"id":"55","timestamp":"2024-08-07T10:33:16+0000"},"field":"delete"}}`); len(got) != 0 {
		t.Errorf("delete = %+v", got)
	}
	r := httptest.NewRequest("GET", "/hooks/threads?hub.mode=subscribe&hub.challenge=7&hub.verify_token=word", nil)
	if code, body, ok := (provider{}).Challenge(r, nil, app); code != 200 || string(body) != "7" || !ok {
		t.Errorf("challenge = %d %s %v", code, body, ok)
	}
}
