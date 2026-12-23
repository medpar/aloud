package slack

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/medpar/vocero/internal/social"
	"github.com/medpar/vocero/internal/social/socialtest"
)

const base = "POST slack.com/api/"

var ctx = context.Background()

func bot() *social.Account {
	return &social.Account{Platform: "slack", ExternalID: "T1/C0000001", Name: "#news", Username: "Team", URL: "https://team.slack.com/archives/C0000001",
		Token: social.Token{Access: "xoxb-1"}, Meta: map[string]string{"via": "bot", "channel": "C0000001", "user": "UBOT", "bot": "BBOT"}}
}

func hook() *social.Account {
	return &social.Account{Platform: "slack", ExternalID: "T1/B1", Token: social.Token{Access: "s3cret"}, Meta: map[string]string{"via": "webhook"}}
}

func object(t *testing.T, r socialtest.Recorded) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(r.Body), &m); err != nil {
		t.Fatalf("%v in %s", err, r.Body)
	}
	return m
}

func form(t *testing.T, r socialtest.Recorded) url.Values {
	t.Helper()
	v, err := url.ParseQuery(r.Body)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// posts answers chat.postMessage with a new timestamp each time.
func posts(f *socialtest.Fake) *int {
	n := 0
	f.On(base+"chat.postMessage", func(w http.ResponseWriter, _ *http.Request) {
		n++
		fmt.Fprintf(w, `{"ok":true,"channel":"C0000001","ts":"1700000000.00000%d","message":{"text":"x","type":"message","subtype":"bot_message","ts":"1700000000.00000%[1]d"}}`, n)
	})
	f.JSON(base+"chat.getPermalink", 200, `{"ok":true,"channel":"C0000001","permalink":"https://team.slack.com/archives/C0000001/p1700000000000001"}`)
	return &n
}

func TestLogin(t *testing.T) {
	f := socialtest.NewFake(t)
	f.JSON(base+"auth.test", 200, `{"ok":true,"url":"https://team.slack.com/","team":"Team","user":"vocero","team_id":"T1","user_id":"UBOT","bot_id":"BBOT","is_enterprise_install":false}`)
	f.On(base+"conversations.list", func(w http.ResponseWriter, r *http.Request) {
		r.ParseForm()
		if r.Form.Get("cursor") == "" {
			fmt.Fprint(w, `{"ok":true,"channels":[{"id":"C0000002","name":"random","is_member":false},{"id":"C0000001","name":"news","is_member":true}],"response_metadata":{"next_cursor":"dGVhbQ=="}}`)
			return
		}
		fmt.Fprint(w, `{"ok":true,"channels":[{"id":"G0000003","name":"secret","is_private":true,"is_member":true}],"response_metadata":{"next_cursor":""}}`)
	})
	got, err := provider{}.Login(ctx, map[string]string{"bot_token": "xoxb-1"})
	if err != nil || len(got) != 3 || got[0].ExternalID != "T1/C0000001" || got[2].Name != "#random" || got[0].URL != "https://team.slack.com/archives/C0000001" {
		t.Fatalf("accounts = %+v, err = %v", got, err)
	}
	if got, err = (provider{}).Login(ctx, map[string]string{"bot_token": "xoxb-1", "channel": "#Secret"}); err != nil || len(got) != 1 || got[0].Meta["channel"] != "G0000003" {
		t.Fatalf("accounts = %+v, err = %v", got, err)
	}
	f.JSON(base+"conversations.info", 200, `{"ok":true,"channel":{"id":"C0000001","name":"news","num_members":23}}`)
	if got, err = (provider{}).Login(ctx, map[string]string{"bot_token": "xoxb-1", "channel": "https://team.slack.com/archives/C0000001"}); err != nil || got[0].Name != "#news" {
		t.Fatalf("accounts = %+v, err = %v", got, err)
	}
	list, err := provider{}.Choices(ctx, bot(), "channel", "ran")
	if err != nil || len(list) != 1 || list[0].Value != "C0000002" {
		t.Fatalf("choices = %+v, err = %v", list, err)
	}
	m, err := provider{}.AccountMetrics(ctx, bot())
	if err != nil || m[social.Followers] != 23 || form(t, f.Last(base+"conversations.info")).Get("include_num_members") != "true" {
		t.Fatalf("metrics = %v, err = %v", m, err)
	}
	f.JSON(base+"auth.test", 200, `{"ok":false,"error":"invalid_auth"}`)
	if _, err = (provider{}).Login(ctx, map[string]string{"bot_token": "xoxb-1"}); social.KindOf(err) != social.Auth {
		t.Fatalf("err = %v", err)
	}
	u, err := url.Parse(provider{}.Info().SetupURL)
	if err != nil || u.Query().Get("manifest_yaml") != Manifest {
		t.Fatalf("the setup link does not carry the manifest: %v", err)
	}
}

func TestPublishText(t *testing.T) {
	f := socialtest.NewFake(t)
	posts(f)
	p := socialtest.Post("> quote\na < b & <https://e.example|site> <@U123>")
	p.Options = social.Options{"unfurl_links": false, "username": "Anna"}
	out, err := provider{}.Publish(ctx, bot(), p)
	if err != nil || out.ID != "C0000001/1700000000.000001" || out.URL != "https://team.slack.com/archives/C0000001/p1700000000000001" || len(out.Warnings) > 0 {
		t.Fatalf("out = %+v, err = %v", out, err)
	}
	b := object(t, f.Last(base+"chat.postMessage"))
	if b["text"] != "> quote\na &lt; b &amp; <https://e.example|site> <@U123>" || b["unfurl_links"] != false || b["unfurl_media"] != true || b["username"] != "Anna" {
		t.Errorf("body = %v", b)
	}
	p = socialtest.Post("**bold**")
	p.Options = social.Options{"format": "markdown", "thread": "https://team.slack.com/archives/C0000009/p1600000000000200", "reply_broadcast": true}
	if _, err := (provider{}).Publish(ctx, bot(), p); err != nil {
		t.Fatal(err)
	}
	if b := object(t, f.Last(base+"chat.postMessage")); b["markdown_text"] != "**bold**" || b["text"] != nil || b["channel"] != "C0000009" || b["thread_ts"] != "1600000000.000200" || b["reply_broadcast"] != true {
		t.Errorf("body = %v", b)
	}
}

func TestPublishFiles(t *testing.T) {
	f := socialtest.NewFake(t)
	waitShared, pauseShared = 20*time.Millisecond, time.Millisecond
	t.Cleanup(func() { waitShared, pauseShared = 30*time.Second, 2*time.Second })
	posts(f)
	n := 0
	f.On(base+"files.getUploadURLExternal", func(w http.ResponseWriter, _ *http.Request) {
		n++
		fmt.Fprintf(w, `{"ok":true,"upload_url":"https://files.slack.com/upload/v1/%d","file_id":"F%[1]d"}`, n)
	})
	f.JSON("POST files.slack.com/upload/v1/1", 200, `OK - 9`)
	f.JSON("POST files.slack.com/upload/v1/2", 200, `OK - 5`)
	f.JSON(base+"files.completeUploadExternal", 200, `{"ok":true,"files":[{"id":"F1","title":"media"},{"id":"F2","title":"media"}]}`)
	f.JSON(base+"files.info", 200, `{"ok":true,"file":{"id":"F1","shares":{"private":{"C0000001":[{"reply_users":[],"reply_count":0,"ts":"1700000000.000009","channel_name":"news"}]}}}}`)
	img, doc := socialtest.File(t, social.Image, "image/png", 9), socialtest.File(t, social.Document, "application/pdf", 5)
	img.Alt = "A cat"
	p := socialtest.Post("look", img, doc)
	p.FirstComment = "extra"
	out, err := provider{}.Publish(ctx, bot(), p)
	if err != nil || out.ID != "C0000001/1700000000.000009" || len(out.Warnings) > 0 {
		t.Fatalf("out = %+v, err = %v", out, err)
	}
	if up := f.Last("POST files.slack.com/upload/v1/1"); len(up.Body) != 9 || up.Header.Get("Authorization") != "" {
		t.Errorf("upload = %+v", up)
	}
	v := form(t, f.Last(base+"files.completeUploadExternal"))
	if v.Get("files") != `[{"id":"F1","title":"media"},{"id":"F2","title":"media"}]` || v.Get("channel_id") != "C0000001" || v.Get("initial_comment") != "look" {
		t.Errorf("form = %v", v)
	}
	if b := object(t, f.Last(base+"chat.postMessage")); b["thread_ts"] != "1700000000.000009" || b["text"] != "extra" {
		t.Errorf("first comment = %v", b)
	}

	// Slack never says where the files went: the post still counts, and a
	// second attempt does not share the files again.
	f.JSON(base+"files.info", 200, `{"ok":true,"file":{"id":"F1","shares":{}}}`)
	p = socialtest.Post("look", img)
	n = 0
	for range 2 {
		if out, err = (provider{}).Publish(ctx, bot(), p); err != nil || out.ID != "C0000001/F1" || len(out.Warnings) != 1 {
			t.Fatalf("out = %+v, err = %v", out, err)
		}
	}
	if n := f.Count(base + "files.completeUploadExternal"); n != 2 { // one of each post
		t.Errorf("files were shared %d times", n)
	}
	f.JSON(base+"files.delete", 200, `{"ok":true}`)
	if err := (provider{}).Delete(ctx, bot(), out.ID); err != nil || form(t, f.Last(base+"files.delete")).Get("file") != "F1" {
		t.Fatalf("err = %v", err)
	}
}

func TestThreadResumes(t *testing.T) {
	f := socialtest.NewFake(t)
	posts(f)
	n := 0
	f.On(base+"chat.postMessage", func(w http.ResponseWriter, _ *http.Request) {
		if n++; n == 2 {
			w.Header().Set("Retry-After", "30")
			w.WriteHeader(429)
			fmt.Fprint(w, `{"ok":false,"error":"ratelimited"}`)
			return
		}
		fmt.Fprintf(w, `{"ok":true,"channel":"C0000001","ts":"1700000000.00000%d"}`, n)
	})
	p := socialtest.Post("one")
	p.Thread = []social.ThreadItem{{Text: "two"}}
	p.FirstComment = "extra"
	_, err := provider{}.Publish(ctx, bot(), p)
	if e, ok := err.(*social.Error); !ok || e.Kind != social.RateLimit || e.RetryAfter != 30*time.Second {
		t.Fatalf("err = %+v", err)
	}
	out, err := provider{}.Publish(ctx, bot(), p)
	if err != nil || out.ID != "C0000001/1700000000.000001" || n != 4 {
		t.Fatalf("out = %+v, err = %v after %d messages", out, err, n)
	}
	if b := object(t, f.Last(base+"chat.postMessage")); b["thread_ts"] != "1700000000.000001" || b["text"] != "extra" {
		t.Errorf("first comment = %v", b)
	}
}

func TestJoinsPublicChannel(t *testing.T) {
	f := socialtest.NewFake(t)
	posts(f)
	joined := false
	f.On(base+"chat.postMessage", func(w http.ResponseWriter, _ *http.Request) {
		if !joined {
			fmt.Fprint(w, `{"ok":false,"error":"not_in_channel"}`)
			return
		}
		fmt.Fprint(w, `{"ok":true,"channel":"C0000001","ts":"1.000001"}`)
	})
	f.On(base+"conversations.join", func(w http.ResponseWriter, _ *http.Request) {
		joined = true
		fmt.Fprint(w, `{"ok":true,"channel":{"id":"C0000001"}}`)
	})
	if _, err := (provider{}).Publish(ctx, bot(), socialtest.Post("x")); err != nil {
		t.Fatal(err)
	}
}

func TestErrors(t *testing.T) {
	f := socialtest.NewFake(t)
	for body, kind := range map[string]social.Kind{
		`{"ok":false,"error":"token_revoked"}`:                                         social.Auth,
		`{"ok":false,"error":"missing_scope","needed":"chat:write","provided":"none"}`: social.Auth,
		`{"ok":false,"error":"channel_not_found"}`:                                     social.Auth,
		`{"ok":false,"error":"msg_too_long"}`:                                          social.Invalid,
		`{"ok":false,"error":"rate_limited"}`:                                          social.RateLimit,
		`{"ok":false,"error":"fatal_error"}`:                                           social.Uncertain,
	} {
		f.JSON(base+"chat.postMessage", 200, body)
		if _, err := (provider{}).Publish(ctx, bot(), socialtest.Post("x")); social.KindOf(err) != kind {
			t.Errorf("%s: %v (%s)", body, err, social.KindOf(err))
		}
	}
}

func TestDeleteAndEdit(t *testing.T) {
	f := socialtest.NewFake(t)
	f.JSON(base+"chat.delete", 200, `{"ok":false,"error":"message_not_found"}`)
	f.JSON(base+"chat.update", 200, `{"ok":true,"channel":"C0000001","ts":"1.000001","text":"new"}`)
	if err := (provider{}).Delete(ctx, bot(), "C0000001/1.000001"); err != nil {
		t.Fatal(err)
	}
	for layout, want := range map[string]string{
		"":          `{"channel":"C0000001","text":"new","ts":"1.000001"}`,
		"rich_text": `{"channel":"C0000001","text":"new","ts":"1.000001"}`,
		"markdown":  `{"channel":"C0000001","markdown_text":"new","ts":"1.000001"}`,
		"section":   "", // editing would remove it
	} {
		blocks := ""
		if layout != "" {
			blocks = `{"type":"` + layout + `"}`
		}
		f.JSON(base+"conversations.replies", 200, `{"ok":true,"messages":[{"ts":"1.000001","blocks":[`+blocks+`]}]}`)
		calls := len(f.Calls)
		err := (provider{}).Edit(ctx, bot(), "C0000001/1.000001", "new")
		if want == "" {
			if social.KindOf(err) != social.Unsupported || len(f.Calls) != calls+1 {
				t.Errorf("%s: err = %v", layout, err)
			}
		} else if b := f.Last(base + "chat.update").Body; err != nil || b != want {
			t.Errorf("%s: body = %s, %v", layout, b, err)
		}
	}
}

func TestCommentsAndActions(t *testing.T) {
	f := socialtest.NewFake(t)
	f.JSON(base+"conversations.replies", 200, `{"ok":true,"messages":[
		{"type":"message","user":"UBOT","text":"post","thread_ts":"1700000000.000001","reply_count":2,"reactions":[{"name":"+1","users":["U1","U2"],"count":2},{"name":"tada","users":["U1"],"count":1}],"ts":"1700000000.000001"},
		{"type":"message","user":"U1","text":"nice &amp; <@U2> <https:\/\/e.example|site>","thread_ts":"1700000000.000001","parent_user_id":"UBOT","ts":"1700000005.000001"},
		{"type":"message","user":"UBOT","bot_id":"BBOT","text":"mine","thread_ts":"1700000000.000001","ts":"1700000006.000001"}],"has_more":false,"response_metadata":{"next_cursor":""}}`)
	f.On(base+"users.info", func(w http.ResponseWriter, r *http.Request) {
		r.ParseForm()
		fmt.Fprintf(w, `{"ok":true,"user":{"id":%q,"name":"n%[2]s","real_name":"Real %[2]s","profile":{"display_name":"","image_72":"https://a/%[2]s.png"}}}`, r.Form.Get("user"), r.Form.Get("user"))
	})
	const post = "C0000001/1700000000.000001"
	list, err := provider{}.Comments(ctx, bot(), social.CommentQuery{PostIDs: []string{post}})
	if err != nil || len(list) != 1 {
		t.Fatalf("comments = %+v, err = %v", list, err)
	}
	c := list[0]
	if c.ID != "C0000001/1700000005.000001" || c.PostID != post || c.Text != "nice & @Real U2 site (https://e.example)" || c.Author.Name != "Real U1" || c.At.Unix() != 1700000005 {
		t.Errorf("comment = %+v", c)
	}
	m, err := provider{}.PostMetrics(ctx, bot(), []string{post})
	if err != nil || m[post][social.Likes] != 3 || m[post][social.Comments] != 2 {
		t.Fatalf("metrics = %v, err = %v", m, err)
	}

	posts(f)
	r, err := provider{}.Reply(ctx, bot(), c, "thanks")
	if err != nil || r.ParentID != c.ID || !r.Mine {
		t.Fatalf("reply = %+v, err = %v", r, err)
	}
	if b := object(t, f.Last(base+"chat.postMessage")); b["thread_ts"] != "1700000000.000001" {
		t.Errorf("body = %v", b)
	}
	f.JSON(base+"reactions.add", 200, `{"ok":false,"error":"already_reacted"}`)
	if err := (provider{}).LikeComment(ctx, bot(), c, true); err != nil {
		t.Fatal(err)
	}
	f.JSON(base+"chat.delete", 200, `{"ok":false,"error":"cant_delete_message"}`)
	if err := (provider{}).DeleteComment(ctx, bot(), c); social.KindOf(err) != social.Invalid {
		t.Fatalf("err = %v", err)
	}
}

func TestWebhook(t *testing.T) {
	f := socialtest.NewFake(t)
	const path = "POST hooks.slack.com/services/T1/B1/s3cret"
	f.JSON(path, 400, `no_text`)
	got, err := provider{}.Login(ctx, map[string]string{"webhook_url": "https://hooks.slack.com/services/T1/B1/s3cret"})
	if err != nil || got[0].ExternalID != "T1/B1" {
		t.Fatalf("accounts = %+v, err = %v", got, err)
	}
	f.JSON(path, 200, `ok`)
	p := socialtest.Post("hello")
	p.Options["format"] = "markdown"
	p.FirstComment = "extra"
	for range 2 { // the second attempt must not send again
		out, err := provider{}.Publish(ctx, hook(), p)
		if err != nil || len(out.Warnings) != 1 {
			t.Fatalf("out = %+v, err = %v", out, err)
		}
	}
	if n := f.Count(path); n != 2 { // one of them is the login
		t.Errorf("%d requests", n)
	}
	if b := object(t, f.Last(path)); b["text"] != "hello" || fmt.Sprint(b["blocks"]) != "[map[text:hello type:markdown]]" {
		t.Errorf("body = %v", b)
	}
	f.JSON(path, 404, `no_service`)
	if _, err := (provider{}).Publish(ctx, hook(), socialtest.Post("x")); social.KindOf(err) != social.Auth {
		t.Fatalf("err = %v", err)
	}
	if _, err := (provider{}).Publish(ctx, hook(), socialtest.Post("x", socialtest.File(t, social.Image, "image/png", 1))); social.KindOf(err) != social.Unsupported {
		t.Fatalf("err = %v", err)
	}
	if err := (provider{}).Delete(ctx, hook(), ""); social.KindOf(err) != social.Unsupported || strings.Contains(err.Error(), "s3cret") {
		t.Fatalf("err = %v", err)
	}
}
