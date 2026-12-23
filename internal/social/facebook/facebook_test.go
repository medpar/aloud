package facebook

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"mime"
	"mime/multipart"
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
	page   = "108"
	v      = "graph.facebook.com/v27.0/"
	feed   = "POST " + v + page + "/feed"
	photos = "POST " + v + page + "/photos"
)

var ctx = context.Background()

func account() *social.Account {
	return &social.Account{Platform: "facebook", ExternalID: page, Name: "Bakery", Token: social.Token{Access: "tok"}, Meta: map[string]string{}}
}

func fake(t *testing.T) *socialtest.Fake {
	every, most := meta.PollEvery, meta.PollFor
	meta.PollEvery, meta.PollFor = time.Millisecond, 50*time.Millisecond
	t.Cleanup(func() { meta.PollEvery, meta.PollFor = every, most })
	f := socialtest.NewFake(t)
	f.JSON(feed, 200, `{"id":"108_1"}`)
	f.JSON("GET "+v+"108_1", 200, `{"permalink_url":"https://www.facebook.com/bakery/posts/1","id":"108_1"}`)
	return f
}

// form reads the fields of a request, whichever way they were sent.
func form(t *testing.T, r socialtest.Recorded) url.Values {
	t.Helper()
	kind, params, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if kind != "multipart/form-data" {
		q, err := url.ParseQuery(r.Body)
		if err != nil {
			t.Fatal(err)
		}
		return q
	}
	q := url.Values{}
	mr := multipart.NewReader(strings.NewReader(r.Body), params["boundary"])
	for {
		p, err := mr.NextPart()
		if err == io.EOF {
			return q
		}
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(p)
		q.Set(p.FormName(), string(b))
	}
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
	f.JSON("POST "+v+"108_1/comments", 200, `{"id":"1_2"}`)
	p := socialtest.Post("Fresh bread (https://bakery.example/today).")
	p.FirstComment = "Open until 8"
	got, err := provider{}.Publish(ctx, account(), p)
	if err != nil {
		t.Fatal(err)
	}
	if got.ID != "108_1" || got.URL != "https://www.facebook.com/bakery/posts/1" || len(got.Warnings) > 0 {
		t.Errorf("got %+v", got)
	}
	want(t, form(t, f.Last(feed)), "message", p.Text, "link", "https://bakery.example/today")
	want(t, form(t, f.Last("POST "+v+"108_1/comments")), "message", "Open until 8")
	if h := f.Last(feed).Header.Get("Authorization"); h != "Bearer tok" {
		t.Errorf("Authorization = %q", h)
	}
	// The post is live: another attempt may not publish again.
	if _, err := (provider{}).Publish(ctx, account(), p); err != nil || f.Count(feed) != 1 || f.Count("POST "+v+"108_1/comments") != 1 {
		t.Errorf("published %d times, %v", f.Count(feed), err)
	}

	f.JSON("POST "+v+"108_1/comments", 400, `{"error":{"message":"(#200) Permissions error","type":"OAuthException","code":200}}`)
	p = socialtest.Post("Hi")
	p.FirstComment = "x"
	if got, err := (provider{}).Publish(ctx, account(), p); err != nil || got.ID != "108_1" || len(got.Warnings) != 1 {
		t.Errorf("refused comment: %+v, %v", got, err)
	}
}

func TestPhotosResume(t *testing.T) {
	f := fake(t)
	n := 0
	f.On(photos, func(w http.ResponseWriter, _ *http.Request) {
		if n++; n == 2 {
			w.WriteHeader(500)
			w.Write([]byte(`{"error":{"message":"An unknown error has occurred.","type":"OAuthException","code":1}}`))
			return
		}
		w.Write([]byte(`{"id":"ph` + string(rune('0'+n)) + `"}`))
	})
	p := socialtest.Post("Two", socialtest.File(t, social.Image, "image/jpeg", 10), socialtest.File(t, social.Image, "image/png", 10))
	p.Media[1].Alt = "A loaf"
	if _, err := (provider{}).Publish(ctx, account(), p); social.KindOf(err) != social.Transient {
		t.Fatalf("err = %v", err)
	}
	if _, err := (provider{}).Publish(ctx, account(), p); err != nil {
		t.Fatal(err)
	}
	want(t, form(t, f.Last(photos)), "published", "false", "alt_text_custom", "A loaf")
	want(t, form(t, f.Last(feed)), "message", "Two", "attached_media[0]", `{"media_fbid":"ph1"}`, "attached_media[1]", `{"media_fbid":"ph3"}`)
	if n != 3 || f.Count(feed) != 1 {
		t.Errorf("%d uploads, %d posts", n, f.Count(feed))
	}
}

func TestVideo(t *testing.T) {
	f := fake(t)
	const up = "POST graph-video.facebook.com/v27.0/" + page + "/videos"
	var got string
	n := 0
	f.On(up, func(w http.ResponseWriter, r *http.Request) {
		r.ParseMultipartForm(1 << 20)
		switch r.FormValue("upload_phase") {
		case "start":
			if r.FormValue("file_size") != "10" {
				t.Errorf("file_size = %q", r.FormValue("file_size"))
			}
			w.Write([]byte(`{"upload_session_id":"55","video_id":"77","start_offset":"0","end_offset":"6"}`))
		case "transfer":
			file, _, err := r.FormFile("video_file_chunk")
			if err != nil {
				t.Fatal(err)
			}
			b, _ := io.ReadAll(file)
			if n++; n == 2 { // the connection breaks in the second part
				w.WriteHeader(503)
				return
			}
			got += string(b)
			if n == 1 {
				w.Write([]byte(`{"start_offset":"6","end_offset":"10"}`))
			} else {
				w.Write([]byte(`{"start_offset":"10","end_offset":"10"}`))
			}
		case "finish":
			if r.FormValue("description") != "Watch" || r.FormValue("title") != "Oven" || r.FormValue("upload_session_id") != "55" {
				t.Errorf("finish = %v", r.Form)
			}
			w.Write([]byte(`{"success":true}`))
		}
	})
	f.JSON("GET "+v+"77", 200, `{"status":{"video_status":"ready","processing_phase":{"status":"complete"},"publishing_phase":{"status":"complete","publish_status":"published"}},"id":"77"}`)
	f.JSON("GET "+v+"108_77", 200, `{"permalink_url":"https://www.facebook.com/bakery/videos/77/","id":"108_77"}`)
	p := socialtest.Post("Watch", socialtest.File(t, social.Video, "video/mp4", 10))
	p.Options = social.Options{"title": "Oven"}
	if _, err := (provider{}).Publish(ctx, account(), p); social.KindOf(err) != social.Transient {
		t.Fatalf("err = %v", err)
	}
	out, err := provider{}.Publish(ctx, account(), p)
	if err != nil {
		t.Fatal(err)
	}
	if out.ID != "108_77" || out.URL != "https://www.facebook.com/bakery/videos/77/" {
		t.Errorf("got %+v", out)
	}
	if len(got) != 10 {
		t.Errorf("Facebook got %d bytes", len(got))
	}
	if f.Count(up) != 5 {
		t.Errorf("%d calls, want start, 3 parts and finish", f.Count(up))
	}
}

func TestReel(t *testing.T) {
	f := fake(t)
	const reels, up = "POST " + v + page + "/video_reels", "POST rupload.facebook.com/video-upload/v27.0/77"
	f.On(reels, func(w http.ResponseWriter, r *http.Request) {
		if r.FormValue("upload_phase") == "start" {
			w.Write([]byte(`{"video_id":"77","upload_url":"https://rupload.facebook.com/video-upload/v27.0/77"}`))
			return
		}
		w.Write([]byte(`{"success":true,"post_id":"9"}`))
	})
	f.JSON(up, 200, `{"success":true}`)
	f.JSON("GET "+v+"77", 200, `{"status":{"video_status":"ready"},"id":"77"}`)
	f.JSON("GET "+v+"108_9", 200, `{"permalink_url":"https://www.facebook.com/reel/77/","id":"108_9"}`)
	p := socialtest.Post("Short", socialtest.File(t, social.Video, "video/mp4", 10))
	p.Options = social.Options{"type": "reel"}
	got, err := provider{}.Publish(ctx, account(), p)
	if err != nil || got.ID != "108_9" || got.URL != "https://www.facebook.com/reel/77/" {
		t.Fatalf("got %+v, %v", got, err)
	}
	h := f.Last(up).Header
	if h.Get("Authorization") != "OAuth tok" || h.Get("offset") != "0" || h.Get("file_size") != "10" || len(f.Last(up).Body) != 10 {
		t.Errorf("upload = %v", h)
	}

	// Facebook finds out later that it cannot use the file.
	f.JSON("GET "+v+"77", 200, `{"status":{"video_status":"processing","processing_phase":{"status":"not_started","error":{"message":"Resolution too low. Video must have a minimum resolution of 540p."}}}}`)
	p = socialtest.Post("Short", socialtest.File(t, social.Video, "video/mp4", 10))
	p.Options = social.Options{"type": "reel"}
	if _, err := (provider{}).Publish(ctx, account(), p); social.KindOf(err) != social.Invalid || !strings.Contains(err.Error(), "540p") || p.State["id"] != "" {
		t.Errorf("err = %v, state = %v", err, p.State)
	}

	p.Media[0].Seconds = 120
	if _, err := (provider{}).Publish(ctx, account(), p); social.KindOf(err) != social.Invalid {
		t.Errorf("long reel: %v", err)
	}
}

func TestStory(t *testing.T) {
	f := fake(t)
	f.JSON(photos, 200, `{"id":"ph1"}`)
	f.JSON("POST "+v+page+"/photo_stories", 200, `{"success":true,"post_id":1234}`)
	f.JSON("GET "+v+page+"/stories", 200, `{"data":[{"post_id":"1234","status":"PUBLISHED","creation_time":"123456","media_type":"photo","media_id":"ph1","url":"https://facebook.com/stories/8283"}]}`)
	p := socialtest.Post("", socialtest.File(t, social.Image, "image/jpeg", 10))
	p.Options = social.Options{"type": "story"}
	got, err := provider{}.Publish(ctx, account(), p)
	if err != nil || got.ID != "1234" || got.URL != "https://facebook.com/stories/8283" {
		t.Fatalf("got %+v, %v", got, err)
	}
	want(t, form(t, f.Last("POST "+v+page+"/photo_stories")), "photo_id", "ph1")
}

func TestErrors(t *testing.T) {
	f := fake(t)
	for body, kind := range map[string]social.Kind{
		`{"error":{"message":"Error validating access token","type":"OAuthException","code":190,"error_subcode":460}}`:                                   social.Auth,
		`{"error":{"message":"(#200) The permission(s) pages_manage_posts are not available.","type":"OAuthException","code":200}}`:                      social.Auth,
		`{"error":{"message":"(#32) Page request limit reached","type":"OAuthException","code":32}}`:                                                     social.RateLimit,
		`{"error":{"message":"Duplicate status message","type":"FacebookApiException","code":506,"error_subcode":1455006}}`:                              social.Invalid,
		`{"error":{"message":"(#100) Invalid parameter","type":"OAuthException","code":100,"error_user_msg":"The link is broken","is_transient":false}}`: social.Invalid,
	} {
		f.JSON(feed, 400, body)
		if _, err := (provider{}).Publish(ctx, account(), socialtest.Post("x")); social.KindOf(err) != kind {
			t.Errorf("%s: %v", body, err)
		}
	}
	// Without a clear answer the post may be live, so nobody may retry it.
	f.JSON(feed, 500, `{"error":{"message":"An unknown error has occurred.","type":"OAuthException","code":1}}`)
	if _, err := (provider{}).Publish(ctx, account(), socialtest.Post("x")); social.KindOf(err) != social.Uncertain {
		t.Errorf("no answer: %v", err)
	}
}

func TestLogin(t *testing.T) {
	f := fake(t)
	r := social.AuthRequest{App: map[string]string{"client_id": "app", "client_secret": "s"}, Redirect: "https://vocero.test/connect/callback", State: "st"}
	link, _ := provider{}.AuthURL(ctx, r)
	u, _ := url.Parse(link)
	want(t, u.Query(), "client_id", "app", "state", "st", "redirect_uri", r.Redirect, "response_type", "code")

	token := "GET " + v + "oauth/access_token"
	f.On(token, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("grant_type") == "fb_exchange_token" {
			w.Write([]byte(`{"access_token":"long","token_type":"bearer","expires_in":5183944}`))
			return
		}
		w.Write([]byte(`{"access_token":"short","token_type":"bearer","expires_in":5000}`))
	})
	f.JSON("GET "+v+"debug_token", 200, `{"data":{"app_id":"app","type":"USER","expires_at":1764600000,"is_valid":true,"scopes":["pages_show_list","pages_manage_posts","public_profile"]}}`)
	f.JSON("GET "+v+"me/accounts", 200, `{"data":[
		{"access_token":"page-token","name":"Bakery","id":"108","link":"https://www.facebook.com/bakery","tasks":["ANALYZE","MODERATE","CREATE_CONTENT"],"picture":{"data":{"url":"https://cdn/p.jpg"}}},
		{"access_token":"other","name":"Only stats","id":"109","tasks":["ANALYZE"]}],"paging":{"cursors":{"before":"a","after":"b"}}}`)
	got, err := provider{}.Exchange(ctx, r, url.Values{"code": {"abc"}})
	if err != nil || len(got) != 1 {
		t.Fatalf("got %+v, %v", got, err)
	}
	a := got[0]
	if a.ExternalID != "108" || a.Token.Access != "page-token" || !a.Token.ExpiresAt.IsZero() || a.Avatar != "https://cdn/p.jpg" {
		t.Errorf("account = %+v", a)
	}
	if h := f.Last("GET " + v + "me/accounts").Header.Get("Authorization"); h != "Bearer long" {
		t.Errorf("Authorization = %q", h)
	}
	if _, err := (provider{}).Conversations(ctx, &a, time.Time{}); social.KindOf(err) != social.Unsupported {
		t.Errorf("messages without permission: %v", err)
	}
	f.JSON("POST "+v+"108/subscribed_apps", 200, `{"success":true}`)
	if err := (provider{}).Subscribe(ctx, account(), ""); err != nil {
		t.Error(err)
	}
	want(t, form(t, f.Last("POST "+v+"108/subscribed_apps")), "subscribed_fields", "feed,messages,message_echoes")
	if _, err := (provider{}).Exchange(ctx, r, url.Values{"error": {"access_denied"}, "error_reason": {"user_denied"}}); social.KindOf(err) != social.Auth {
		t.Errorf("declined: %v", err)
	}
}

func TestComments(t *testing.T) {
	f, a := fake(t), account()
	f.JSON("GET "+v+"108_1/comments", 200, `{"data":[
		{"id":"1_3","message":"Thanks!","created_time":"2026-12-02T11:00:00+0000","from":{"name":"Bakery","id":"108"},"parent":{"id":"1_2"}},
		{"id":"1_2","message":"Nice","created_time":"2026-12-02T10:00:00+0000","like_count":2,"is_hidden":false,"permalink_url":"https://www.facebook.com/1?comment_id=2","from":{"name":"Bea","id":"9"}},
		{"id":"1_1","message":"Old","created_time":"2026-11-02T10:00:00+0000"}]}`)
	got, err := provider{}.Comments(ctx, a, social.CommentQuery{PostIDs: []string{"108_1"}, Since: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)})
	if err != nil || len(got) != 2 {
		t.Fatalf("got %+v, %v", got, err)
	}
	if !got[0].Mine || got[0].ParentID != "1_2" || got[1].Author.Name != "Bea" || got[1].Likes != 2 {
		t.Errorf("comments = %+v", got)
	}
	f.JSON("POST "+v+"1_2/comments", 200, `{"id":"1_4"}`)
	if r, err := (provider{}).Reply(ctx, a, got[1], "Hi"); err != nil || r.ID != "1_4" {
		t.Errorf("reply = %+v, %v", r, err)
	}
	f.JSON("POST "+v+"1_2", 200, `{"success":true}`)
	if err := (provider{}).HideComment(ctx, a, got[1], true); err != nil {
		t.Error(err)
	}
	want(t, form(t, f.Last("POST "+v+"1_2")), "is_hidden", "true")
	for _, route := range []string{"POST " + v + "1_2/likes", "DELETE " + v + "1_2/likes", "DELETE " + v + "1_2"} {
		f.JSON(route, 200, `{"success":true}`)
	}
	if err := (provider{}).LikeComment(ctx, a, got[1], true); err != nil {
		t.Error(err)
	}
	if err := (provider{}).LikeComment(ctx, a, got[1], false); err != nil {
		t.Error(err)
	}
	if err := (provider{}).DeleteComment(ctx, a, got[1]); err != nil {
		t.Error(err)
	}
}

func TestEditAndDelete(t *testing.T) {
	f := fake(t)
	f.JSON("POST "+v+"108_1", 200, `{"success":true}`)
	f.JSON("DELETE "+v+"108_1", 200, `{"success":true}`)
	if err := (provider{}).Edit(ctx, account(), "108_1", "New"); err != nil {
		t.Error(err)
	}
	want(t, form(t, f.Last("POST "+v+"108_1")), "message", "New")
	if err := (provider{}).Delete(ctx, account(), "108_1"); err != nil {
		t.Error(err)
	}
}

func TestMessages(t *testing.T) {
	f, a := fake(t), account()
	f.JSON("GET "+v+page+"/conversations", 200, `{"data":[{"id":"t_1","updated_time":"2026-12-02T10:00:00+0000","messages":{"data":[
		{"id":"m_1","created_time":"2026-12-02T10:00:00+0000","from":{"name":"Bea","email":"9@facebook.com","id":"9"},"to":{"data":[{"name":"Bakery","id":"108"}]}}]}}]}`)
	conv, err := provider{}.Conversations(ctx, a, time.Time{})
	if err != nil || len(conv) != 1 || conv[0].ID != "9" || conv[0].Person.Name != "Bea" {
		t.Fatalf("got %+v, %v", conv, err)
	}
	f.JSON("GET "+v+"t_1", 200, `{"messages":{"data":[{"id":"m_1","created_time":"2026-12-02T10:00:00+0000","from":{"name":"Bea","id":"9"},"message":"Open?"}]},"id":"t_1"}`)
	if m, err := (provider{}).Messages(ctx, a, conv[0], time.Time{}); err != nil || len(m) != 1 || m[0].Text != "Open?" {
		t.Errorf("messages = %+v, %v", m, err)
	}
	send := "POST " + v + page + "/messages"
	f.JSON(send, 200, `{"recipient_id":"9","message_id":"m_2"}`)
	if m, err := (provider{}).Send(ctx, a, conv[0], "", []social.Media{socialtest.File(t, social.Image, "image/jpeg", 10)}); err != nil || m.ID != "m_2" {
		t.Errorf("sent %+v, %v", m, err)
	}
	want(t, form(t, f.Last(send)), "recipient", `{"id":"9"}`, "message", `{"attachment":{"payload":{"is_reusable":true},"type":"image"}}`, "messaging_type", "RESPONSE")
	if _, err := (provider{}).Send(ctx, a, conv[0], "Yes", nil); err != nil {
		t.Error(err)
	}
	if b := f.Last(send).Body; b != `{"message":{"text":"Yes"},"messaging_type":"RESPONSE","recipient":{"id":"9"}}` {
		t.Errorf("body = %s", b)
	}
	if _, err := (provider{}).PrivateReply(ctx, a, social.Comment{ID: "1_2"}, "Psst"); err != nil {
		t.Error(err)
	}
	if b := f.Last(send).Body; !strings.Contains(b, `"comment_id":"1_2"`) {
		t.Errorf("body = %s", b)
	}
}

func TestInsights(t *testing.T) {
	f, a := fake(t), account()
	f.JSON("GET "+v+"108_1", 200, `{"shares":{"count":4},"reactions":{"data":[],"summary":{"total_count":12}},"comments":{"data":[],"summary":{"total_count":0}},"id":"108_1"}`)
	f.JSON("GET "+v+"108_1/insights", 200, `{"data":[{"name":"post_media_view","period":"lifetime","values":[{"value":300}]},{"name":"post_clicks","period":"lifetime","values":[{"value":5}]}]}`)
	got, err := provider{}.PostMetrics(ctx, a, []string{"108_1"})
	m := got["108_1"]
	if err != nil || m[social.Likes] != 12 || m[social.Shares] != 4 || m[social.Views] != 300 || m[social.Clicks] != 5 {
		t.Errorf("got %v, %v", got, err)
	}
	if n, known := m[social.Comments]; !known || n != 0 {
		t.Error("a reported zero is missing")
	}
	if _, known := m[social.Reach]; known {
		t.Error("an unreported metric is in the map")
	}
	f.JSON("GET "+v+page, 200, `{"followers_count":80,"id":"108"}`)
	f.JSON("GET "+v+page+"/insights", 400, `{"error":{"message":"(#100) Page has fewer than 100 followers","type":"OAuthException","code":100,"error_subcode":2874008}}`)
	if m, err := (provider{}).AccountMetrics(ctx, a); err != nil || m[social.Followers] != 80 || len(m) != 1 {
		t.Errorf("small Page = %v, %v", m, err)
	}
	f.JSON("GET "+v+page+"/insights", 200, `{"data":[{"name":"page_media_view","period":"day","values":[{"value":10,"end_time":"2026-12-01T08:00:00+0000"},{"value":25,"end_time":"2026-12-02T08:00:00+0000"}]}]}`)
	if m, err := (provider{}).AccountMetrics(ctx, a); err != nil || m[social.Views] != 25 {
		t.Errorf("Page = %v, %v", m, err)
	}
}

func TestRecentPosts(t *testing.T) {
	f := fake(t)
	f.JSON("GET "+v+page+"/published_posts", 200, `{"data":[{"id":"108_5","message":"Hi","created_time":"2026-12-02T10:00:00+0000","permalink_url":"https://www.facebook.com/5","full_picture":"https://cdn/5.jpg","shares":{"count":1}}]}`)
	got, err := provider{}.RecentPosts(ctx, account(), time.Time{}, 5)
	if err != nil || len(got) != 1 || got[0].Image != "https://cdn/5.jpg" || got[0].Stats[social.Shares] != 1 {
		t.Errorf("got %+v, %v", got, err)
	}
}

func TestWebhooks(t *testing.T) {
	app := map[string]string{"client_secret": "s", "verify_token": "word"}
	r := httptest.NewRequest("GET", "/hooks/facebook?hub.mode=subscribe&hub.challenge=1158&hub.verify_token=nope", nil)
	if code, _, ok := (provider{}).Challenge(r, nil, app); code != 403 || !ok {
		t.Errorf("wrong verify token: %d %v", code, ok)
	}
	body := `{"object":"page","entry":[{"id":"108","time":1764600000,"changes":[
		{"field":"feed","value":{"from":{"id":"9","name":"Bea"},"item":"comment","verb":"add","post_id":"108_1","comment_id":"1_2","parent_id":"108_1","created_time":1764600000,"message":"Nice"}},
		{"field":"feed","value":{"from":{"id":"9","name":"Bea"},"item":"comment","verb":"add","post_id":"108_1","comment_id":"1_3","parent_id":"1_2","created_time":1764600000,"message":"More"}},
		{"field":"feed","value":{"item":"reaction","verb":"add","post_id":"108_1"}}]},
		{"id":"108","time":1764600000000,"messaging":[{"sender":{"id":"9"},"recipient":{"id":"108"},"timestamp":1764600000000,"message":{"mid":"m_1","text":"Open?"}}]}]}`
	r = httptest.NewRequest("POST", "/hooks/facebook", nil)
	mac := hmac.New(sha256.New, []byte("s"))
	mac.Write([]byte(body))
	r.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	got, err := provider{}.Receive(r, []byte(body), app)
	if err != nil || len(got) != 3 {
		t.Fatalf("got %+v, %v", got, err)
	}
	if c := got[0].Comment; c.ParentID != "" || c.PostID != "108_1" || c.Text != "Nice" {
		t.Errorf("comment = %+v", c)
	}
	if c := got[1].Comment; c.ParentID != "1_2" {
		t.Errorf("reply = %+v", c)
	}
	if m := got[2].Message; m.ConversationID != "9" || m.Mine {
		t.Errorf("message = %+v", m)
	}
}
