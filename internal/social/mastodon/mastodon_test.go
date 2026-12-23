package mastodon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/medpar/vocero/internal/social"
	"github.com/medpar/vocero/internal/social/socialtest"
)

const (
	api   = "m.example/api/v1/"
	write = "POST " + api + "statuses"
)

var ctx = context.Background()

func adapter() *provider { return &provider{pending: map[string]registration{}} }

func testAccount() *social.Account {
	return &social.Account{Platform: "mastodon", ExternalID: "1@m.example", Username: "anna@m.example", Name: "Anna",
		Meta: map[string]string{"server": "https://m.example", "id": "1"}, Token: social.Token{Access: "tok"}}
}

// aStatus has the shape of the Status entity in the docs.
func aStatus(id, author, visibility, replyTo, content string) string {
	reply := "null"
	if replyTo != "" {
		reply = `"` + replyTo + `"`
	}
	return fmt.Sprintf(`{"id":%q,"created_at":"2026-12-20T10:00:00.000Z","in_reply_to_id":%s,"sensitive":false,"spoiler_text":"","visibility":%q,"language":"en",
		"uri":"https://m.example/users/x/statuses/%[1]s","url":"https://m.example/@x/%[1]s","replies_count":7,"reblogs_count":3,"favourites_count":5,"quotes_count":1,
		"content":%[4]q,"account":{"id":%[5]q,"username":"u%[5]s","acct":"u%[5]s@far.example","display_name":"User %[5]s","avatar":"https://m.example/a.png","url":"https://far.example/@u%[5]s"},
		"media_attachments":[],"poll":null}`, id, reply, visibility, content, author)
}

func sentBody(t *testing.T, r socialtest.Recorded) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(r.Body), &m); err != nil {
		t.Fatalf("%v in %s", err, r.Body)
	}
	return m
}

const verified = `{"id":"1","username":"anna","acct":"anna","display_name":"Anna","avatar":"https://m.example/a.png","url":"https://m.example/@anna","followers_count":10,"following_count":4,"statuses_count":20}`

func TestLoginWithToken(t *testing.T) {
	f := socialtest.NewFake(t)
	f.JSON("GET "+api+"accounts/verify_credentials", 200, verified)
	f.JSON("GET m.example/api/v2/instance", 200, `{"domain":"m.example","version":"5.0.4","configuration":{"statuses":{"max_characters":1000,"max_media_attachments":4}}}`)
	got, err := adapter().Login(ctx, map[string]string{"server": "@anna@M.example", "access_token": "tok"})
	if err != nil {
		t.Fatal(err)
	}
	if a := got[0]; a.ExternalID != "1@m.example" || a.Username != "anna@m.example" || a.Meta["text_limit"] != "1000" || a.Meta["server"] != "https://m.example" {
		t.Fatalf("account = %+v", a)
	}
	if _, err := adapter().Login(ctx, map[string]string{"server": "m.example"}); !errors.Is(err, social.UseOAuth) {
		t.Fatalf("err = %v", err)
	}
	if _, err := adapter().Login(ctx, map[string]string{"server": "http://localhost"}); social.KindOf(err) != social.Invalid {
		t.Fatalf("err = %v", err)
	}
}

func TestOAuth(t *testing.T) {
	f := socialtest.NewFake(t)
	f.JSON("POST "+api+"apps", 200, `{"id":"5","name":"Vocero","client_id":"cid","client_secret":"sec","redirect_uris":["https://v.example/cb"]}`)
	f.JSON("POST m.example/oauth/token", 200, `{"access_token":"tok","token_type":"Bearer","scope":"read:accounts write:statuses","created_at":1573979017}`)
	f.JSON("GET "+api+"accounts/verify_credentials", 200, verified)
	f.JSON("GET m.example/api/v2/instance", 404, `{"error":"Not Found"}`)
	p := adapter()
	r := social.AuthRequest{Redirect: "https://v.example/cb", State: "st", Verifier: "ver", Params: map[string]string{"server": "m.example"}}
	link, err := p.AuthURL(ctx, r)
	if err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(link)
	if q := u.Query(); u.Host != "m.example" || q.Get("state") != "st" || q.Get("client_id") != "cid" || q.Get("code_challenge") != social.Challenge("ver") || q.Get("scope") != scopes {
		t.Fatalf("link = %s", link)
	}
	got, err := p.Exchange(ctx, r, url.Values{"code": {"c0de"}, "state": {"st"}})
	if err != nil || got[0].Token.Access != "tok" || got[0].Meta["text_limit"] != "" {
		t.Fatalf("accounts = %+v, err = %v", got, err)
	}
	form, _ := url.ParseQuery(f.Last("POST m.example/oauth/token").Body)
	if form.Get("code") != "c0de" || form.Get("client_secret") != "sec" || form.Get("code_verifier") != "ver" {
		t.Fatalf("form = %v", form)
	}
	if _, err := p.Exchange(ctx, r, url.Values{"code": {"c0de"}}); err == nil || !strings.Contains(err.Error(), "Connect the account again") {
		t.Fatalf("a state worked twice: %v", err)
	}
}

func TestPublishText(t *testing.T) {
	f := socialtest.NewFake(t)
	f.JSON(write, 200, aStatus("100", "1", "unlisted", "", "<p>hi</p>"))
	p := socialtest.Post("hi")
	p.Options = social.Options{"visibility": "unlisted", "spoiler_text": "cw", "language": "en", "poll_options": []any{"a", "b"}, "poll_hours": 2.0, "quote_policy": "nobody"}
	out, err := adapter().Publish(ctx, testAccount(), p)
	if err != nil || out.ID != "100" || out.URL != "https://m.example/@x/100" {
		t.Fatalf("out = %+v, err = %v", out, err)
	}
	r := f.Last(write)
	if r.Header.Get("Idempotency-Key") != "tgt_test-0" || r.Header.Get("Authorization") != "Bearer tok" {
		t.Errorf("headers = %v", r.Header)
	}
	want := `{"language":"en","poll":{"expires_in":7200,"hide_totals":false,"multiple":false,"options":["a","b"]},"quote_approval_policy":"nobody","spoiler_text":"cw","status":"hi","visibility":"unlisted"}`
	if r.Body != want {
		t.Errorf("body = %s", r.Body)
	}
}

func TestPublishMedia(t *testing.T) {
	f := socialtest.NewFake(t)
	f.JSON("POST m.example/api/v2/media", 202, `{"id":"m1","type":"video","url":null,"preview_url":null}`)
	f.JSON("GET "+api+"media/m1", 200, `{"id":"m1","type":"video","url":"https://m.example/v.mp4"}`)
	f.JSON(write, 200, aStatus("100", "1", "public", "", ""))
	m := socialtest.File(t, social.Video, "video/mp4", 64)
	m.Alt = "A cat"
	p := socialtest.Post("hi", m)
	if _, err := adapter().Publish(ctx, testAccount(), p); err != nil {
		t.Fatal(err)
	}
	up := f.Last("POST m.example/api/v2/media").Body
	if !strings.Contains(up, "A cat") || !strings.Contains(up, "Content-Type: video/mp4") {
		t.Error("the upload lacks the description or the type")
	}
	if b := sentBody(t, f.Last(write)); fmt.Sprint(b["media_ids"]) != "[m1]" {
		t.Errorf("body = %v", b)
	}

	// An upload the server has dropped since the last attempt is sent again.
	f.JSON("GET "+api+"media/old", 404, `{"error":"Record not found"}`)
	p = socialtest.Post("hi", m)
	p.State["media0.0"] = "old"
	if _, err := adapter().Publish(ctx, testAccount(), p); err != nil || p.State["media0.0"] != "m1" {
		t.Fatalf("state = %v, err = %v", p.State, err)
	}
}

func TestThreadResumes(t *testing.T) {
	f := socialtest.NewFake(t)
	n := 0
	f.On(write, func(w http.ResponseWriter, _ *http.Request) {
		if n++; n == 2 {
			w.WriteHeader(503)
			return
		}
		fmt.Fprint(w, aStatus(fmt.Sprint(100+n), "1", "public", "", ""))
	})
	p := socialtest.Post("one")
	p.Thread = []social.ThreadItem{{Text: "two"}}
	p.FirstComment = "extra"
	if _, err := adapter().Publish(ctx, testAccount(), p); social.KindOf(err) != social.Transient {
		t.Fatalf("err = %v", err)
	}
	out, err := adapter().Publish(ctx, testAccount(), p)
	if err != nil || out.ID != "101" || len(out.Warnings) > 0 {
		t.Fatalf("out = %+v, err = %v", out, err)
	}
	if len(f.Calls) != 4 {
		t.Fatalf("%d calls, want 4", len(f.Calls))
	}
	if a, b := f.Calls[1], f.Calls[2]; a.Body != b.Body || a.Header.Get("Idempotency-Key") != b.Header.Get("Idempotency-Key") {
		t.Error("the retry is not the same request")
	}
	if b := sentBody(t, f.Calls[2]); b["in_reply_to_id"] != "101" {
		t.Errorf("thread = %v", b)
	}
	if b := sentBody(t, f.Calls[3]); b["in_reply_to_id"] != "101" || b["status"] != "extra" {
		t.Errorf("first comment = %v", b)
	}
}

func TestLostAnswerExpires(t *testing.T) {
	socialtest.NewFake(t) // any request fails the test
	p := socialtest.Post("one")
	p.State["lost0"] = time.Now().Add(-2 * time.Hour).UTC().Format(time.RFC3339)
	if _, err := adapter().Publish(ctx, testAccount(), p); social.KindOf(err) != social.Uncertain {
		t.Fatalf("err = %v", err)
	}
}

func TestErrors(t *testing.T) {
	f := socialtest.NewFake(t)
	publish := func() *social.Error {
		_, err := adapter().Publish(ctx, testAccount(), socialtest.Post("x"))
		var e *social.Error
		if !errors.As(err, &e) {
			t.Fatalf("err = %v", err)
		}
		return e
	}
	f.JSON(write, 401, `{"error":"The access token is invalid"}`)
	if e := publish(); e.Kind != social.Auth {
		t.Errorf("%+v", e)
	}
	f.JSON(write, 403, `{"error":"This action is outside the authorized scopes"}`)
	if e := publish(); e.Kind != social.Auth {
		t.Errorf("%+v", e)
	}
	f.JSON(write, 422, `{"error":"Validation failed: Text character limit of 500 exceeded"}`)
	if e := publish(); e.Kind != social.Invalid || !strings.Contains(e.Message, "limit of 500") {
		t.Errorf("%+v", e)
	}
	f.On(write, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("X-RateLimit-Reset", time.Now().Add(2*time.Minute).UTC().Format(time.RFC3339Nano))
		w.WriteHeader(429)
		fmt.Fprint(w, `{"error":"Too many requests"}`)
	})
	if e := publish(); e.Kind != social.RateLimit || e.RetryAfter < time.Minute {
		t.Errorf("%+v", e)
	}
}

func TestDeleteAndEdit(t *testing.T) {
	f := socialtest.NewFake(t)
	f.JSON("DELETE "+api+"statuses/100", 404, `{"error":"Record not found"}`)
	if err := adapter().Delete(ctx, testAccount(), "100"); err != nil {
		t.Fatal(err)
	}
	s := strings.Replace(aStatus("100", "1", "public", "", "<p>old</p>"), `"media_attachments":[]`, `"media_attachments":[{"id":"m1","type":"image","url":"u","preview_url":"p"}]`, 1)
	f.JSON("GET "+api+"statuses/100", 200, s)
	f.JSON("GET "+api+"statuses/100/source", 200, `{"id":"100","text":"old","spoiler_text":"cw"}`)
	f.JSON("PUT "+api+"statuses/100", 200, s)
	if err := adapter().Edit(ctx, testAccount(), "100", "new"); err != nil {
		t.Fatal(err)
	}
	if b := f.Last("PUT " + api + "statuses/100").Body; b != `{"language":"en","media_ids":["m1"],"sensitive":false,"spoiler_text":"cw","status":"new"}` {
		t.Fatalf("body = %s", b)
	}
}

func TestCommentsAndReply(t *testing.T) {
	f := socialtest.NewFake(t)
	note := func(id, kind, s string) string {
		return fmt.Sprintf(`{"id":%q,"type":%q,"created_at":"2026-12-20T10:00:00.000Z","account":{"id":"2"},"status":%s}`, id, kind, s)
	}
	f.JSON("GET "+api+"notifications", 200, "["+strings.Join([]string{
		note("9", "mention", aStatus("201", "2", "public", "100", `<p><span>@<span>anna</span></span> nice &amp; short<br />ok</p>`)),
		note("8", "mention", aStatus("202", "2", "public", "150", "<p>deeper</p>")),
		note("7", "mention", aStatus("203", "2", "public", "", "<p>hello @anna</p>")),
		note("6", "mention", aStatus("204", "2", "direct", "", "<p>secret</p>")),
	}, ",")+"]")
	f.JSON("GET "+api+"statuses/202/context", 200, `{"ancestors":[`+aStatus("100", "1", "public", "", "")+`,`+aStatus("150", "3", "public", "100", "")+`],"descendants":[]}`)
	list, err := adapter().Comments(ctx, testAccount(), social.CommentQuery{PostIDs: []string{"100"}})
	if err != nil || len(list) != 3 {
		t.Fatalf("comments = %+v, err = %v", list, err)
	}
	if c := list[0]; c.PostID != "100" || c.ParentID != "" || c.Mention || c.Text != "@anna nice & short\nok" || c.Author.Username != "u2@far.example" {
		t.Errorf("comment = %+v", c)
	}
	if c := list[1]; c.PostID != "100" || c.ParentID != "150" {
		t.Errorf("nested = %+v", c)
	}
	if c := list[2]; !c.Mention || c.PostID != "203" {
		t.Errorf("mention = %+v", c)
	}

	f.JSON(write, 200, aStatus("300", "1", "public", "201", "<p>@u2 thanks</p>"))
	r, err := adapter().Reply(ctx, testAccount(), list[0], "thanks")
	if err != nil || r.ID != "300" || r.ParentID != "201" || r.PostID != "100" || !r.Mine {
		t.Fatalf("reply = %+v, err = %v", r, err)
	}
	if b := f.Last(write).Body; b != `{"in_reply_to_id":"201","status":"@u2@far.example thanks","visibility":"public"}` {
		t.Fatalf("body = %s", b)
	}

	f.JSON("POST "+api+"statuses/201/favourite", 200, `{}`)
	if err := adapter().LikeComment(ctx, testAccount(), list[0], true); err != nil {
		t.Fatal(err)
	}
	f.JSON("DELETE "+api+"statuses/300", 200, `{}`)
	if err := adapter().DeleteComment(ctx, testAccount(), *r); err != nil {
		t.Fatal(err)
	}
}

func TestMessages(t *testing.T) {
	f := socialtest.NewFake(t)
	last := aStatus("400", "2", "direct", "", `<p><span>@<span>anna</span></span> psst</p>`)
	f.JSON("GET "+api+"conversations", 200, `[{"id":"77","unread":true,"accounts":[{"id":"2","username":"bob","acct":"bob@far.example","display_name":"Bob"}],"last_status":`+last+`}]`)
	f.JSON("GET "+api+"statuses/400", 200, last)
	f.JSON("GET "+api+"statuses/400/context", 200, `{"ancestors":[`+aStatus("399", "1", "public", "", "<p>public</p>")+`],"descendants":[]}`)
	f.JSON(write, 200, aStatus("401", "1", "direct", "400", "<p>@bob hey</p>"))
	cs, err := adapter().Conversations(ctx, testAccount(), time.Time{})
	if err != nil || len(cs) != 1 || cs[0].Person.Name != "Bob" {
		t.Fatalf("conversations = %+v, err = %v", cs, err)
	}
	ms, err := adapter().Messages(ctx, testAccount(), cs[0], time.Time{})
	if err != nil || len(ms) != 1 || ms[0].Text != "psst" || ms[0].Mine {
		t.Fatalf("messages = %+v, err = %v", ms, err)
	}
	m, err := adapter().Send(ctx, testAccount(), cs[0], "hey", nil)
	if err != nil || m.Text != "hey" || !m.Mine {
		t.Fatalf("message = %+v, err = %v", m, err)
	}
	if b := f.Last(write).Body; b != `{"in_reply_to_id":"400","status":"@bob@far.example hey","visibility":"direct"}` {
		t.Fatalf("body = %s", b)
	}
	f.JSON(write, 200, aStatus("400", "1", "direct", "201", "<p>@u2 hey</p>"))
	m, err = adapter().PrivateReply(ctx, testAccount(), social.Comment{ID: "201", Extra: map[string]string{"acct": "u2@far.example"}}, "hey")
	if err != nil || m.ConversationID != "77" {
		t.Fatalf("private reply = %+v, err = %v", m, err)
	}
}

func TestStats(t *testing.T) {
	f := socialtest.NewFake(t)
	f.JSON("GET "+api+"statuses", 200, "["+aStatus("100", "1", "public", "", "")+"]")
	f.JSON("GET "+api+"accounts/verify_credentials", 200, verified)
	page := 0
	f.On("GET "+api+"accounts/1/statuses", func(w http.ResponseWriter, _ *http.Request) {
		if page++; page == 1 {
			w.Header().Set("Link", `<https://m.example/api/v1/accounts/1/statuses?max_id=100>; rel="next", <https://m.example/api/v1/accounts/1/statuses?min_id=100>; rel="prev"`)
			fmt.Fprint(w, "["+aStatus("100", "1", "public", "", "<p>a</p>")+","+aStatus("99", "1", "public", "98", "<p>thread</p>")+"]")
			return
		}
		fmt.Fprint(w, "["+aStatus("90", "1", "public", "", "<p>b</p>")+"]")
	})
	m, err := adapter().PostMetrics(ctx, testAccount(), []string{"100", "101"})
	if err != nil || len(m) != 1 || m["100"][social.Likes] != 5 || m["100"][social.Shares] != 4 || m["100"][social.Comments] != 7 {
		t.Fatalf("metrics = %v, err = %v", m, err)
	}
	am, err := adapter().AccountMetrics(ctx, testAccount())
	if err != nil || am[social.Followers] != 10 {
		t.Fatalf("account = %v, err = %v", am, err)
	}
	ps, err := adapter().RecentPosts(ctx, testAccount(), time.Time{}, 10)
	if err != nil || len(ps) != 2 || ps[1].Text != "b" {
		t.Fatalf("posts = %+v, err = %v", ps, err)
	}
	if q := f.Last("GET " + api + "accounts/1/statuses").Query; q.Get("max_id") != "100" {
		t.Fatalf("query = %v", q)
	}

	// Older servers have no way to read several at once.
	f.JSON("GET "+api+"statuses", 404, `{"error":"Not Found"}`)
	f.JSON("GET "+api+"statuses/100", 200, aStatus("100", "1", "public", "", ""))
	if m, err = adapter().PostMetrics(ctx, testAccount(), []string{"100"}); err != nil || len(m) != 1 {
		t.Fatalf("metrics = %v, err = %v", m, err)
	}
}

func TestEngage(t *testing.T) {
	f := socialtest.NewFake(t)
	f.JSON("GET m.example/api/v2/search", 200, `{"accounts":[{"id":"8","username":"bobby","acct":"bobby@far.example"},{"id":"9","username":"bob","acct":"bob@far.example"}],"statuses":[`+aStatus("500", "9", "public", "", "")+`],"hashtags":[]}`)
	f.JSON("POST "+api+"statuses/500/reblog", 200, `{}`)
	f.JSON("POST "+api+"accounts/9/follow", 200, `{}`)
	if err := adapter().Engage(ctx, testAccount(), social.Repost, "https://far.example/@bob/1"); err != nil {
		t.Fatal(err)
	}
	if err := adapter().Engage(ctx, testAccount(), social.Follow, "@bob@far.example"); err != nil {
		t.Fatal(err)
	}
	if err := adapter().Engage(ctx, testAccount(), social.Follow, "@nobody@far.example"); social.KindOf(err) != social.Invalid {
		t.Fatalf("err = %v", err)
	}
}
