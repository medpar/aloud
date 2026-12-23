package discord

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/medpar/vocero/internal/social"
	"github.com/medpar/vocero/internal/social/socialtest"
)

const base = "discord.com/api/v10"

var ctx = context.Background()

func bot(kind string) *social.Account {
	return &social.Account{Platform: "discord", ExternalID: "10", Name: "#news", Token: social.Token{Access: "b0t"},
		Meta: map[string]string{"via": "bot", "bot": "1", "guild": "5", "type": kind}}
}

func hook() *social.Account {
	return &social.Account{Platform: "discord", ExternalID: "77", Name: "Hook", Token: social.Token{Access: "s3cret"},
		Meta: map[string]string{"via": "webhook", "channel": "10", "guild": "5"}}
}

func msg(id, channel string) string {
	return fmt.Sprintf(`{"id":%q,"channel_id":%q,"type":0,"content":"x","author":{"id":"1","username":"vocero","global_name":null,"avatar":null},"timestamp":"2026-12-20T10:00:00.000000+00:00","edited_timestamp":null,"attachments":[],"embeds":[],"mentions":[],"pinned":false}`, id, channel)
}

func payload(t *testing.T, r socialtest.Recorded) map[string]any {
	t.Helper()
	s := r.Body
	if !strings.HasPrefix(s, "{") {
		_, s, _ = strings.Cut(s, "name=\"payload_json\"\r\n\r\n")
		s, _, _ = strings.Cut(s, "\r\n--")
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(s), &m); err != nil {
		t.Fatalf("%v in %s", err, s)
	}
	return m
}

func TestLoginWebhook(t *testing.T) {
	f := socialtest.NewFake(t)
	f.JSON("GET "+base+"/webhooks/77/s3cret", 200, `{"name":"Hook","type":1,"channel_id":"10","token":"s3cret","avatar":null,"guild_id":"5","id":"77","application_id":null}`)
	got, err := provider{}.Login(ctx, map[string]string{"webhook_url": "https://discord.com/api/webhooks/77/s3cret"})
	if err != nil || got[0].ExternalID != "77" || got[0].Meta["channel"] != "10" || got[0].URL != "https://discord.com/channels/5/10" {
		t.Fatalf("accounts = %+v, err = %v", got, err)
	}
	h := f.Last("GET " + base + "/webhooks/77/s3cret").Header
	if h.Get("Authorization") != "" || !strings.HasPrefix(h.Get("User-Agent"), "DiscordBot (") {
		t.Errorf("headers = %v", h)
	}
	f.JSON("GET "+base+"/webhooks/77/s3cret", 404, `{"message":"Unknown Webhook","code":10015}`)
	if _, err := (provider{}).Login(ctx, map[string]string{"webhook_url": "https://discord.com/api/webhooks/77/s3cret"}); social.KindOf(err) != social.Auth {
		t.Fatalf("err = %v", err)
	}
	if _, err := (provider{}).Login(ctx, map[string]string{"webhook_url": "https://evil.example/api/webhooks/77/s3cret"}); social.KindOf(err) != social.Invalid {
		t.Fatalf("err = %v", err)
	}
}

const guildChannels = `[{"id":"11","type":4,"name":"Group","position":0},{"id":"10","type":0,"name":"news","position":2,"guild_id":"5"},{"id":"12","type":15,"name":"help","position":1,"guild_id":"5"},{"id":"13","type":2,"name":"voice","position":3}]`

func TestLoginBotAndChoices(t *testing.T) {
	f := socialtest.NewFake(t)
	f.JSON("GET "+base+"/users/@me", 200, `{"id":"1","username":"vocero","bot":true}`)
	f.JSON("GET "+base+"/users/@me/guilds", 200, `[{"id":"5","name":"Club","icon":"abc","owner":false,"permissions":"0"}]`)
	f.JSON("GET "+base+"/guilds/5/channels", 200, guildChannels)
	got, err := provider{}.Login(ctx, map[string]string{"bot_token": "Bot b0t"})
	if err != nil || len(got) != 2 || got[0].Name != "#help" || got[1].ExternalID != "10" || got[1].Username != "Club" || got[1].Meta["bot"] != "1" {
		t.Fatalf("accounts = %+v, err = %v", got, err)
	}
	if h := f.Last("GET " + base + "/users/@me").Header.Get("Authorization"); h != "Bot b0t" {
		t.Errorf("Authorization = %q", h)
	}
	f.JSON("GET "+base+"/channels/10", 200, `{"id":"10","type":5,"name":"news","guild_id":"5"}`)
	f.JSON("GET "+base+"/guilds/5", 200, `{"id":"5","name":"Club","icon":null,"approximate_member_count":42}`)
	got, err = provider{}.Login(ctx, map[string]string{"bot_token": "b0t", "channel": "https://discord.com/channels/5/10"})
	if err != nil || len(got) != 1 || got[0].Meta["type"] != "5" {
		t.Fatalf("accounts = %+v, err = %v", got, err)
	}

	list, err := provider{}.Choices(ctx, bot("0"), "channel", "NEW")
	if err != nil || len(list) != 1 || list[0].Value != "10" {
		t.Fatalf("choices = %+v, err = %v", list, err)
	}
	if _, err := (provider{}).Choices(ctx, hook(), "channel", ""); social.KindOf(err) != social.Unsupported {
		t.Fatalf("err = %v", err)
	}
	m, err := provider{}.AccountMetrics(ctx, bot("0"))
	if err != nil || m[social.Followers] != 42 {
		t.Fatalf("metrics = %v, err = %v", m, err)
	}

	f.JSON("GET "+base+"/users/@me/guilds", 200, `[]`)
	if _, err = (provider{}).Login(ctx, map[string]string{"bot_token": "b0t"}); err == nil || !strings.Contains(err.Error(), "oauth2/authorize?client_id=1&scope=bot") {
		t.Fatalf("err = %v", err)
	}
	f.JSON("GET "+base+"/users/@me", 401, `{"message":"401: Unauthorized","code":0}`)
	if _, err = (provider{}).Login(ctx, map[string]string{"bot_token": "b0t"}); social.KindOf(err) != social.Auth {
		t.Fatalf("err = %v", err)
	}
}

func TestPublishText(t *testing.T) {
	f := socialtest.NewFake(t)
	const send = "POST " + base + "/channels/10/messages"
	f.JSON(send, 200, msg("100", "10"))
	f.JSON(send+"/100/crosspost", 200, msg("100", "10"))
	f.On("PUT "+base+"/channels/10/messages/pins/100", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(204) })
	p := socialtest.Post("Hi @everyone")
	p.Options = social.Options{"crosspost": true, "pin": true, "silent": true, "link_preview": false, "embed_title": "Card", "embed_color": "#0000ff", "embeds": `[{"title":"Second"}]`}
	out, err := provider{}.Publish(ctx, bot("5"), p)
	if err != nil || out.ID != "10/100" || out.URL != "https://discord.com/channels/5/10/100" || len(out.Warnings) > 0 {
		t.Fatalf("out = %+v, err = %v", out, err)
	}
	b := payload(t, f.Last(send))
	if fmt.Sprint(b["allowed_mentions"]) != "map[parse:[users]]" {
		t.Errorf("a post may ping everyone by accident: %v", b["allowed_mentions"])
	}
	if b["flags"] != 4100.0 || b["enforce_nonce"] != true || len(b["nonce"].(string)) > 25 || fmt.Sprint(b["embeds"]) != "[map[color:255 title:Card] map[title:Second]]" {
		t.Errorf("body = %v", b)
	}
	p = socialtest.Post("Hi @everyone")
	p.Options["mentions"] = "everyone"
	if _, err := (provider{}).Publish(ctx, bot("0"), p); err != nil {
		t.Fatal(err)
	}
	if b := payload(t, f.Last(send)); fmt.Sprint(b["allowed_mentions"]) != "map[parse:[users roles everyone]]" {
		t.Errorf("allowed_mentions = %v", b["allowed_mentions"])
	}
}

func TestPublishMediaAndPoll(t *testing.T) {
	f := socialtest.NewFake(t)
	const send = "POST " + base + "/channels/10/messages"
	f.JSON(send, 200, msg("100", "10"))
	m := socialtest.File(t, social.Image, "image/png", 12)
	m.Alt = "A cat"
	if _, err := (provider{}).Publish(ctx, bot("0"), socialtest.Post("pic", m)); err != nil {
		t.Fatal(err)
	}
	r := f.Last(send)
	if b := payload(t, r); fmt.Sprint(b["attachments"]) != "[map[description:A cat filename:media id:0]]" {
		t.Errorf("body = %v", b)
	}
	if !strings.Contains(r.Body, `name="files[0]"; filename="media"`) {
		t.Errorf("no file in the body")
	}
	p := socialtest.Post("Tea or coffee?")
	p.Options = social.Options{"poll_options": "Tea, Coffee", "poll_hours": 2.0}
	if _, err := (provider{}).Publish(ctx, bot("0"), p); err != nil {
		t.Fatal(err)
	}
	b := payload(t, f.Last(send))
	if fmt.Sprint(b["poll"]) != "map[allow_multiselect:false answers:[map[poll_media:map[text:Tea]] map[poll_media:map[text:Coffee]]] duration:2 question:map[text:Tea or coffee?]]" || b["content"] != nil {
		t.Errorf("body = %v", b)
	}
	m.Size = 26 << 20
	if _, err := (provider{}).Publish(ctx, bot("0"), socialtest.Post("big", m)); social.KindOf(err) != social.Invalid {
		t.Fatalf("err = %v", err)
	}
}

func TestPublishForum(t *testing.T) {
	f := socialtest.NewFake(t)
	f.JSON("GET "+base+"/channels/10", 200, `{"id":"10","type":15,"name":"help","guild_id":"5","available_tags":[{"id":"900","name":"News"}]}`)
	f.JSON("POST "+base+"/channels/10/threads", 201, `{"id":"200","type":11,"name":"Title","parent_id":"10","guild_id":"5","message":`+msg("200", "200")+`}`)
	f.JSON("POST "+base+"/channels/200/messages", 200, msg("201", "200"))
	p := socialtest.Post("Title\nbody")
	p.Options["tags"] = "news"
	p.Thread = []social.ThreadItem{{Text: "more"}}
	out, err := provider{}.Publish(ctx, bot("15"), p)
	if err != nil || out.ID != "200/200" {
		t.Fatalf("out = %+v, err = %v", out, err)
	}
	b := payload(t, f.Last("POST "+base+"/channels/10/threads"))
	if b["name"] != "Title" || fmt.Sprint(b["applied_tags"]) != "[900]" || b["message"].(map[string]any)["content"] != "Title\nbody" {
		t.Errorf("body = %v", b)
	}
	f.JSON("DELETE "+base+"/channels/200", 200, `{"id":"200"}`)
	if err := (provider{}).Delete(ctx, bot("15"), out.ID); err != nil {
		t.Fatal(err)
	}
}

func TestThreadResumes(t *testing.T) {
	f := socialtest.NewFake(t)
	f.JSON("POST "+base+"/channels/10/messages", 200, msg("100", "10"))
	f.JSON("POST "+base+"/channels/10/messages/100/threads", 201, `{"id":"100","type":11,"name":"one"}`)
	n := 0
	f.On("POST "+base+"/channels/100/messages", func(w http.ResponseWriter, _ *http.Request) {
		if n++; n == 2 {
			w.WriteHeader(429)
			fmt.Fprint(w, `{"message":"You are being rate limited.","retry_after":64.57,"global":false}`)
			return
		}
		fmt.Fprint(w, msg(fmt.Sprint(100+n), "100"))
	})
	p := socialtest.Post("one")
	p.Thread = []social.ThreadItem{{Text: "two"}, {Text: "three"}}
	p.FirstComment = "extra"
	_, err := provider{}.Publish(ctx, bot("0"), p)
	var e *social.Error
	if !errors.As(err, &e) || e.Kind != social.RateLimit || e.RetryAfter < time.Minute {
		t.Fatalf("err = %+v", err)
	}
	out, err := provider{}.Publish(ctx, bot("0"), p)
	if err != nil || out.ID != "10/100" || len(out.Warnings) > 0 {
		t.Fatalf("out = %+v, err = %v", out, err)
	}
	if f.Count("POST "+base+"/channels/10/messages") != 1 || f.Count("POST "+base+"/channels/10/messages/100/threads") != 1 || n != 4 {
		t.Fatalf("calls = %+v", f.Calls)
	}
}

func TestFirstCommentAndLostAnswer(t *testing.T) {
	f := socialtest.NewFake(t)
	const send = "POST " + base + "/channels/10/messages"
	n := 0
	f.On(send, func(w http.ResponseWriter, _ *http.Request) {
		if n++; n == 1 {
			w.WriteHeader(502)
			return
		}
		fmt.Fprint(w, msg(fmt.Sprint(98+n), "10"))
	})
	p := socialtest.Post("one")
	p.FirstComment = "extra"
	out, err := provider{}.Publish(ctx, bot("0"), p)
	if err != nil || out.ID != "10/100" || n != 3 {
		t.Fatalf("out = %+v, err = %v after %d calls", out, err, n)
	}
	if a, b := payload(t, f.Calls[0]), payload(t, f.Calls[1]); a["nonce"] != b["nonce"] || a["nonce"] == nil {
		t.Error("the second try has another nonce")
	}
	if b := payload(t, f.Calls[2]); b["content"] != "extra" || fmt.Sprint(b["message_reference"]) != "map[message_id:100]" {
		t.Errorf("first comment = %v", b)
	}
}

func TestWebhookAccount(t *testing.T) {
	f := socialtest.NewFake(t)
	const path = base + "/webhooks/77/s3cret"
	f.JSON("POST "+path, 200, msg("300", "300"))
	p := socialtest.Post("hello")
	p.Options = social.Options{"title": "Title", "username": "Anna"}
	p.FirstComment = "extra"
	out, err := provider{}.Publish(ctx, hook(), p)
	if err != nil || out.ID != "300/300" || f.Count("POST "+path) != 2 {
		t.Fatalf("out = %+v, err = %v", out, err)
	}
	if b := payload(t, f.Calls[0]); b["thread_name"] != "Title" || b["username"] != "Anna" || b["nonce"] != nil || f.Calls[0].Query.Get("wait") != "true" {
		t.Errorf("body = %v", b)
	}
	if q := f.Calls[1].Query; q.Get("thread_id") != "300" {
		t.Errorf("first comment query = %v", q)
	}

	f.JSON("PATCH "+path+"/messages/100", 200, msg("100", "10"))
	f.On("DELETE "+path+"/messages/300", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(204) })
	if err := (provider{}).Edit(ctx, hook(), "10/100", "new"); err != nil {
		t.Fatal(err)
	}
	if r := f.Last("PATCH " + path + "/messages/100"); r.Body != `{"allowed_mentions":{"parse":["users"]},"content":"new"}` || len(r.Query) != 0 {
		t.Errorf("edit = %+v", r)
	}
	if err := (provider{}).Delete(ctx, hook(), "300/300"); err != nil {
		t.Fatal(err)
	}
	if q := f.Last("DELETE " + path + "/messages/300").Query; q.Get("thread_id") != "300" {
		t.Errorf("delete query = %v", q)
	}
	if _, err := (provider{}).Comments(ctx, hook(), social.CommentQuery{}); social.KindOf(err) != social.Unsupported {
		t.Fatalf("err = %v", err)
	}
}

func TestErrors(t *testing.T) {
	f := socialtest.NewFake(t)
	for _, c := range []struct {
		status     int
		body, want string
		kind       social.Kind
	}{
		{401, `{"message":"401: Unauthorized","code":0}`, "bot token", social.Auth},
		{403, `{"message":"Missing Permissions","code":50013}`, "permission", social.Auth},
		{404, `{"message":"Unknown Channel","code":10003}`, "no longer exists", social.Auth},
		{400, `{"code":50035,"errors":{"content":{"_errors":[{"code":"BASE_TYPE_MAX_LENGTH","message":"Must be 2000 or fewer in length."}]}},"message":"Invalid Form Body"}`, "content: Must be 2000", social.Invalid},
	} {
		f.JSON("POST "+base+"/channels/10/messages", c.status, c.body)
		_, err := provider{}.Publish(ctx, bot("0"), socialtest.Post("x"))
		if social.KindOf(err) != c.kind || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v", c.body, err)
		}
	}
	f.JSON("DELETE "+base+"/channels/10/messages/9", 404, `{"message":"Unknown Message","code":10008}`)
	if err := (provider{}).Delete(ctx, bot("0"), "10/9"); err != nil {
		t.Fatal(err)
	}
}

func TestCommentsAndActions(t *testing.T) {
	f := socialtest.NewFake(t)
	person := func(id, channel, kind, ref, text string) string {
		s := strings.Replace(msg(id, channel), `"author":{"id":"1","username":"vocero"`, `"author":{"id":"8","username":"bob"`, 1)
		s = strings.Replace(s, `"type":0,"content":"x"`, `"type":`+kind+`,"content":"`+text+`"`, 1)
		if ref != "" {
			s = strings.Replace(s, `"pinned":false`, `"pinned":false,"message_reference":{"message_id":"`+ref+`","channel_id":"`+channel+`"}`, 1)
		}
		return s
	}
	f.JSON("GET "+base+"/channels/100/messages", 200, "["+person("104", "100", "0", "", "in thread")+","+msg("101", "100")+"]")
	f.JSON("GET "+base+"/channels/10/messages", 200, "["+person("106", "10", "19", "105", "deeper")+","+person("105", "10", "19", "100", "")+","+person("103", "10", "0", "", "chatter")+"]")
	list, err := provider{}.Comments(ctx, bot("0"), social.CommentQuery{PostIDs: []string{"10/100"}})
	if err != nil || len(list) != 3 {
		t.Fatalf("comments = %+v, err = %v", list, err)
	}
	if c := list[0]; c.ID != "100/104" || c.PostID != "10/100" || c.Author.Username != "bob" {
		t.Errorf("thread = %+v", c)
	}
	if c := list[1]; c.ID != "10/105" || !strings.Contains(c.Text, "Message Content Intent") {
		t.Errorf("reply = %+v", c)
	}
	if c := list[2]; c.PostID != "10/100" || c.ParentID != "10/105" {
		t.Errorf("nested = %+v", c)
	}
	f.JSON("GET "+base+"/channels/100/messages", 404, `{"message":"Unknown Channel","code":10003}`)
	if list, err = (provider{}).Comments(ctx, bot("0"), social.CommentQuery{PostIDs: []string{"10/100"}}); err != nil || len(list) != 2 {
		t.Fatalf("comments = %+v, err = %v", list, err)
	}

	f.JSON("POST "+base+"/channels/10/messages", 200, msg("110", "10"))
	r, err := provider{}.Reply(ctx, bot("0"), list[0], "thanks")
	if err != nil || r.ID != "10/110" || r.ParentID != "10/105" || !r.Mine {
		t.Fatalf("reply = %+v, err = %v", r, err)
	}
	f.On("PUT "+base+"/channels/10/messages/105/reactions/👍/@me", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(204) })
	if err := (provider{}).LikeComment(ctx, bot("0"), list[0], true); err != nil {
		t.Fatal(err)
	}
	f.On("DELETE "+base+"/channels/10/messages/105", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(204) })
	if err := (provider{}).DeleteComment(ctx, bot("0"), list[0]); err != nil {
		t.Fatal(err)
	}
}

func TestPostMetrics(t *testing.T) {
	f := socialtest.NewFake(t)
	f.JSON("GET "+base+"/channels/10/messages/100", 200, strings.Replace(msg("100", "10"), `"pinned":false`, `"pinned":false,"reactions":[{"count":3,"me":false,"emoji":{"id":null,"name":"👍"}},{"count":2,"me":false,"emoji":{"id":null,"name":"🔥"}}],"thread":{"id":"100","message_count":4}`, 1))
	f.JSON("GET "+base+"/channels/10/messages/101", 404, `{"message":"Unknown Message","code":10008}`)
	m, err := provider{}.PostMetrics(ctx, bot("0"), []string{"10/100", "10/101"})
	if err != nil || len(m) != 1 || m["10/100"][social.Likes] != 5 || m["10/100"][social.Comments] != 4 {
		t.Fatalf("metrics = %v, err = %v", m, err)
	}
}
