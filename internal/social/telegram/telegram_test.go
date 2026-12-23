package telegram

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/medpar/vocero/internal/social"
	"github.com/medpar/vocero/internal/social/socialtest"
)

const base = "POST api.telegram.org/bot12:ab/"

var ctx = context.Background()

func channel() *social.Account {
	return &social.Account{Platform: "telegram", ExternalID: "-1001", Username: "news", Name: "News", Token: social.Token{Access: "12:ab"},
		Meta: map[string]string{"type": "channel", "bot": "newsbot"}, App: map[string]string{"webhook_secret": "s3cret"}}
}

// sends answers every send method with the next message id.
func sends(f *socialtest.Fake, methods ...string) {
	n := 100
	for _, m := range methods {
		f.On(base+m, func(w http.ResponseWriter, _ *http.Request) {
			n++
			fmt.Fprintf(w, `{"ok":true,"result":{"message_id":%d,"chat":{"id":-1001,"title":"News","username":"news","type":"channel"},"date":1766000000}}`, n)
		})
	}
}

func body(t *testing.T, r socialtest.Recorded) map[string]any {
	t.Helper()
	out := map[string]any{}
	kind, params, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if kind != "multipart/form-data" {
		if err := json.Unmarshal([]byte(r.Body), &out); err != nil {
			t.Fatalf("%v in %s", err, r.Body)
		}
		return out
	}
	mr := multipart.NewReader(strings.NewReader(r.Body), params["boundary"])
	for {
		p, err := mr.NextPart()
		if err != nil {
			return out
		}
		b, _ := io.ReadAll(p)
		if p.FileName() != "" {
			out[p.FormName()] = fmt.Sprintf("file:%s:%d", p.Header.Get("Content-Type"), len(b))
		} else {
			out[p.FormName()] = string(b)
		}
	}
}

func TestLogin(t *testing.T) {
	f := socialtest.NewFake(t)
	f.JSON(base+"getMe", 200, `{"ok":true,"result":{"id":12,"is_bot":true,"first_name":"News bot","username":"newsbot"}}`)
	f.JSON(base+"getChat", 200, `{"ok":true,"result":{"id":-1001,"title":"News","username":"news","type":"channel","linked_chat_id":-1002}}`)
	f.JSON(base+"getChatMember", 200, `{"ok":true,"result":{"user":{"id":12,"is_bot":true,"first_name":"News bot"},"status":"administrator","can_post_messages":true}}`)
	got, err := provider{}.Login(ctx, map[string]string{"token": "12:ab", "chat": "https://t.me/news"})
	if err != nil {
		t.Fatal(err)
	}
	if a := got[0]; a.ExternalID != "-1001" || a.URL != "https://t.me/news" || a.Meta["linked"] != "-1002" || a.Name != "News" {
		t.Fatalf("account = %+v", a)
	}
	if b := body(t, f.Last(base+"getChat")); b["chat_id"] != "@news" {
		t.Fatalf("body = %v", b)
	}
	f.JSON(base+"getChatMember", 200, `{"ok":true,"result":{"user":{"id":12},"status":"administrator","can_post_messages":false}}`)
	if _, err := (provider{}).Login(ctx, map[string]string{"token": "12:ab", "chat": "news"}); err == nil || !strings.Contains(err.Error(), "administrator") {
		t.Fatalf("err = %v", err)
	}
	f.JSON(base+"getMe", 401, `{"ok":false,"error_code":401,"description":"Unauthorized"}`)
	if _, err := (provider{}).Login(ctx, map[string]string{"token": "12:ab", "chat": "news"}); social.KindOf(err) != social.Auth {
		t.Fatalf("err = %v", err)
	}
	for in, want := range map[string]string{"https://t.me/c/123/5": "-100123", "@x": "@x", "-10042": "-10042", "t.me/s/abc": "@abc"} {
		if got := chatID(in); got != want {
			t.Errorf("chatID(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestPublishText(t *testing.T) {
	f := socialtest.NewFake(t)
	sends(f, "sendMessage")
	f.JSON(base+"pinChatMessage", 200, `{"ok":true,"result":true}`)
	p := socialtest.Post("<b>Hi</b>")
	p.Options = social.Options{"format": "html", "silent": true, "link_preview": false, "topic_id": 7.0, "pin": true, "buttons": "Read | https://e.example\nA | https://a.example || B | https://b.example"}
	out, err := provider{}.Publish(ctx, channel(), p)
	if err != nil || out.ID != "101" || out.URL != "https://t.me/news/101" || len(out.Warnings) > 0 {
		t.Fatalf("out = %+v, err = %v", out, err)
	}
	want := `{"chat_id":"-1001","disable_notification":true,"link_preview_options":{"is_disabled":true},"message_thread_id":7,"parse_mode":"HTML","reply_markup":{"inline_keyboard":[[{"text":"Read","url":"https://e.example"}],[{"text":"A","url":"https://a.example"},{"text":"B","url":"https://b.example"}]]},"text":"\u003cb\u003eHi\u003c/b\u003e"}`
	if b := f.Last(base + "sendMessage").Body; b != want {
		t.Errorf("body = %s", b)
	}
	if b := body(t, f.Last(base+"pinChatMessage")); b["message_id"] != 101.0 {
		t.Errorf("pin = %v", b)
	}
}

func TestPublishOneFile(t *testing.T) {
	f := socialtest.NewFake(t)
	sends(f, "sendPhoto", "sendVideo", "sendAnimation", "sendMessage")
	m := socialtest.File(t, social.Video, "video/mp4", 30)
	p := socialtest.Post("clip", m)
	p.Options = social.Options{"caption_above": true, "spoiler": true}
	if _, err := (provider{}).Publish(ctx, channel(), p); err != nil {
		t.Fatal(err)
	}
	b := body(t, f.Last(base+"sendVideo"))
	if b["video"] != "file:video/mp4:30" || b["caption"] != "clip" || b["duration"] != "10" || b["show_caption_above_media"] != "true" || b["has_spoiler"] != "true" || b["chat_id"] != "-1001" {
		t.Errorf("body = %v", b)
	}
	if _, err := (provider{}).Publish(ctx, channel(), socialtest.Post("", socialtest.File(t, social.Image, "image/gif", 9))); err != nil {
		t.Fatal(err)
	}
	if b := body(t, f.Last(base+"sendAnimation")); b["animation"] != "file:image/gif:9" {
		t.Errorf("body = %v", b)
	}

	// Too long for a caption: the photo goes first, the text follows with its buttons.
	p = socialtest.Post(strings.Repeat("x", 1025), socialtest.File(t, social.Image, "image/jpeg", 9))
	p.Options["buttons"] = []any{map[string]any{"text": "Read", "url": "https://e.example"}}
	out, err := provider{}.Publish(ctx, channel(), p)
	if err != nil || out.ID != "103,104" || out.URL != "https://t.me/news/103" {
		t.Fatalf("out = %+v, err = %v", out, err)
	}
	if b := body(t, f.Last(base+"sendPhoto")); b["caption"] != nil || b["reply_markup"] != nil {
		t.Errorf("photo = %v", b)
	}
	if b := body(t, f.Last(base+"sendMessage")); len(b["text"].(string)) != 1025 || b["reply_markup"] == nil {
		t.Errorf("text = %v", b)
	}
}

func TestPublishAlbum(t *testing.T) {
	f := socialtest.NewFake(t)
	f.JSON(base+"sendMediaGroup", 200, `{"ok":true,"result":[{"message_id":5},{"message_id":6}]}`)
	sends(f, "sendDocument")
	img, doc := socialtest.File(t, social.Image, "image/jpeg", 9), socialtest.File(t, social.Document, "application/pdf", 7)
	out, err := provider{}.Publish(ctx, channel(), socialtest.Post("both", img, img, doc))
	if err != nil || out.ID != "5,6,101" {
		t.Fatalf("out = %+v, err = %v", out, err)
	}
	b := body(t, f.Last(base+"sendMediaGroup"))
	if b["media"] != `[{"caption":"both","media":"attach://file0","type":"photo"},{"media":"attach://file1","type":"photo"}]` || b["file1"] != "file:image/jpeg:9" {
		t.Errorf("body = %v", b)
	}
	if b := body(t, f.Last(base+"sendDocument")); b["document"] != "file:application/pdf:7" || b["caption"] != nil {
		t.Errorf("body = %v", b)
	}
	f.JSON(base+"deleteMessages", 200, `{"ok":true,"result":true}`)
	if err := (provider{}).Delete(ctx, channel(), out.ID); err != nil {
		t.Fatal(err)
	}
	if b := f.Last(base + "deleteMessages").Body; b != `{"chat_id":"-1001","message_ids":[5,6,101]}` {
		t.Errorf("body = %s", b)
	}
}

func TestPublishPoll(t *testing.T) {
	f := socialtest.NewFake(t)
	sends(f, "sendPoll", "sendMessage")
	p := socialtest.Post("Tea or coffee?")
	p.Options = social.Options{"poll_options": "Tea, Coffee", "poll_hours": 1.0, "poll_multiple": true}
	if _, err := (provider{}).Publish(ctx, channel(), p); err != nil {
		t.Fatal(err)
	}
	want := `{"allows_multiple_answers":true,"chat_id":"-1001","open_period":3600,"options":[{"text":"Tea"},{"text":"Coffee"}],"question":"Tea or coffee?"}`
	if b := f.Last(base + "sendPoll").Body; b != want || f.Count(base+"sendMessage") != 0 {
		t.Errorf("body = %s", b)
	}
	p = socialtest.Post("Long story")
	p.Options = social.Options{"poll_options": "Tea, Coffee", "poll_question": "Which?"}
	if out, err := (provider{}).Publish(ctx, channel(), p); err != nil || out.ID != "102,103" {
		t.Fatalf("out = %+v, err = %v", out, err)
	}
}

func TestThreadResumes(t *testing.T) {
	f := socialtest.NewFake(t)
	n := 0
	f.On(base+"sendMessage", func(w http.ResponseWriter, _ *http.Request) {
		if n++; n == 2 {
			w.WriteHeader(429)
			fmt.Fprint(w, `{"ok":false,"error_code":429,"description":"Too Many Requests: retry after 14","parameters":{"retry_after":14}}`)
			return
		}
		fmt.Fprintf(w, `{"ok":true,"result":{"message_id":%d}}`, n)
	})
	p := socialtest.Post("one")
	p.Thread = []social.ThreadItem{{Text: "two"}}
	a := channel()
	a.Meta["type"] = "supergroup"
	p.FirstComment = "extra"
	_, err := provider{}.Publish(ctx, a, p)
	var e *social.Error
	if !errors.As(err, &e) || e.Kind != social.RateLimit || e.RetryAfter.Seconds() != 14 {
		t.Fatalf("err = %+v", err)
	}
	out, err := provider{}.Publish(ctx, a, p)
	if err != nil || out.ID != "1" || len(out.Warnings) > 0 || n != 4 {
		t.Fatalf("out = %+v, err = %v after %d calls", out, err, n)
	}
	if b := body(t, f.Calls[2]); b["text"] != "two" || b["reply_parameters"].(map[string]any)["message_id"] != 1.0 {
		t.Errorf("thread = %v", b)
	}
	if b := body(t, f.Calls[3]); b["text"] != "extra" || b["reply_parameters"].(map[string]any)["message_id"] != 1.0 {
		t.Errorf("first comment = %v", b)
	}

	// Channels cannot get a first comment from a bot.
	p = socialtest.Post("one")
	p.FirstComment = "extra"
	if out, err = (provider{}).Publish(ctx, channel(), p); err != nil || len(out.Warnings) != 1 {
		t.Fatalf("out = %+v, err = %v", out, err)
	}
}

func TestErrors(t *testing.T) {
	f := socialtest.NewFake(t)
	for _, c := range []struct {
		status int
		text   string
		kind   social.Kind
	}{
		{401, "Unauthorized", social.Auth},
		{403, "Forbidden: bot was kicked from the channel chat", social.Auth},
		{400, "Bad Request: chat not found", social.Auth},
		{400, "Bad Request: can't parse entities: Unsupported start tag \\\"x\\\" at byte offset 0", social.Invalid},
	} {
		f.JSON(base+"sendMessage", c.status, fmt.Sprintf(`{"ok":false,"error_code":%d,"description":"%s"}`, c.status, c.text))
		if _, err := (provider{}).Publish(ctx, channel(), socialtest.Post("x")); social.KindOf(err) != c.kind {
			t.Errorf("%s: %v", c.text, err)
		}
	}
}

// The bot token is part of every address and must not end up in logs.
func TestTokenStaysOutOfErrors(t *testing.T) {
	old := social.HTTP.Transport
	defer func() { social.HTTP.Transport = old }()
	social.HTTP.Transport = broken{}
	_, err := provider{}.Publish(ctx, channel(), socialtest.Post("x"))
	var e *social.Error
	if !errors.As(err, &e) || e.Kind != social.Uncertain || strings.Contains(fmt.Sprintf("%+v %v", e, e.Err), "12:ab") {
		t.Fatalf("err = %+v", e)
	}
}

type broken struct{}

func (broken) RoundTrip(*http.Request) (*http.Response, error) { return nil, io.ErrUnexpectedEOF }

func TestEdit(t *testing.T) {
	f := socialtest.NewFake(t)
	f.JSON(base+"editMessageText", 400, `{"ok":false,"error_code":400,"description":"Bad Request: there is no text in the message to edit"}`)
	f.JSON(base+"editMessageCaption", 200, `{"ok":true,"result":{"message_id":5}}`)
	if err := (provider{}).Edit(ctx, channel(), "5,6", "<b>new</b>"); err != nil {
		t.Fatal(err)
	}
	if b := body(t, f.Last(base+"editMessageText")); b["message_id"] != 6.0 {
		t.Errorf("text = %v", b)
	}
	if b := body(t, f.Last(base+"editMessageCaption")); b["message_id"] != 5.0 || b["caption"] != "<b>new</b>" || b["parse_mode"] != "HTML" {
		t.Errorf("caption = %v", b)
	}
	f.JSON(base+"editMessageText", 400, `{"ok":false,"error_code":400,"description":"Bad Request: message is not modified: specified new message content and reply markup are exactly the same"}`)
	if err := (provider{}).Edit(ctx, channel(), "5", "same"); err != nil {
		t.Fatal(err)
	}
	f.JSON(base+"deleteMessage", 400, `{"ok":false,"error_code":400,"description":"Bad Request: message can't be deleted"}`)
	if err := (provider{}).Delete(ctx, channel(), "5"); social.KindOf(err) != social.Invalid {
		t.Fatalf("err = %v", err)
	}
}

func TestAccountMetrics(t *testing.T) {
	f := socialtest.NewFake(t)
	f.JSON(base+"getChatMemberCount", 200, `{"ok":true,"result":321}`)
	m, err := provider{}.AccountMetrics(ctx, channel())
	if err != nil || m[social.Followers] != 321 {
		t.Fatalf("metrics = %v, err = %v", m, err)
	}
}

func deliver(t *testing.T, header, update string) ([]social.InboundEvent, error) {
	t.Helper()
	r := httptest.NewRequest("POST", "https://v.example/hooks/telegram?account=-1001", nil)
	r.Header.Set("X-Telegram-Bot-Api-Secret-Token", header)
	return provider{}.Receive(r, []byte(update), channel().App)
}

func TestWebhook(t *testing.T) {
	f := socialtest.NewFake(t)
	f.JSON(base+"setWebhook", 200, `{"ok":true,"result":true,"description":"Webhook was set"}`)
	if err := (provider{}).Subscribe(ctx, channel(), "https://v.example/hooks/telegram"); err != nil {
		t.Fatal(err)
	}
	b := body(t, f.Last(base+"setWebhook"))
	key := b["secret_token"].(string)
	if b["url"] != "https://v.example/hooks/telegram?account=-1001" || len(key) != 64 {
		t.Fatalf("body = %v", b)
	}

	const user = `"from":{"id":7,"is_bot":false,"first_name":"Bob","username":"bob"}`
	const group = `"chat":{"id":-1002,"title":"Chat","type":"supergroup"}`
	const post = `{"message_id":30,"from":{"id":777000,"is_bot":false,"first_name":"Telegram"},"sender_chat":{"id":-1001,"title":"News","type":"channel"},` + group + `,"date":1766000000,"is_automatic_forward":true,
		"forward_origin":{"type":"channel","chat":{"id":-1001,"title":"News","type":"channel"},"message_id":101,"date":1766000000},"text":"post"}`

	if _, err := deliver(t, "wrong", `{"update_id":1}`); social.KindOf(err) != social.Auth {
		t.Fatalf("a forged delivery was accepted: %v", err)
	}
	ev, err := deliver(t, key, `{"update_id":1,"message":{"message_id":3,`+user+`,"chat":{"id":7,"first_name":"Bob","type":"private"},"date":1766000001,"text":"hello"}}`)
	if err != nil || len(ev) != 1 || ev[0].Message.Text != "hello" || ev[0].Conversation.ID != "7" || ev[0].AccountExternalID != "-1001" {
		t.Fatalf("message = %+v, err = %v", ev, err)
	}
	ev, err = deliver(t, key, `{"update_id":2,"message":{"message_id":31,"message_thread_id":30,`+user+`,`+group+`,"date":1766000001,"reply_to_message":`+post+`,"text":"nice"}}`)
	if err != nil || len(ev) != 1 || ev[0].Comment.PostID != "101" || ev[0].Comment.ID != "-1002:31" || ev[0].Comment.Author.Username != "bob" {
		t.Fatalf("comment = %+v, err = %v", ev, err)
	}
	ev, err = deliver(t, key, `{"update_id":3,"message":{"message_id":32,"message_thread_id":30,`+user+`,`+group+`,"date":1766000001,"reply_to_message":{"message_id":31,`+user+`,`+group+`,"date":1766000001,"text":"nice"},"photo":[{"file_id":"x"}]}}`)
	if err != nil || len(ev) != 1 || ev[0].Comment.ParentID != "-1002:31" || ev[0].Comment.Extra["thread"] != "30" || ev[0].Comment.Text != "[Photo]" {
		t.Fatalf("nested = %+v, err = %v", ev, err)
	}
	for _, quiet := range []string{
		`{"update_id":4,"message":` + post + `}`,
		`{"update_id":5,"message":{"message_id":40,` + user + `,` + group + `,"date":1766000001,"text":"chatter"}}`,
		`{"update_id":6,"message":{"message_id":41,` + user + `,` + group + `,"date":1766000001,"new_chat_title":"x"}}`,
	} {
		if ev, err := deliver(t, key, quiet); err != nil || len(ev) != 0 {
			t.Errorf("events = %+v, err = %v for %s", ev, err, quiet)
		}
	}
}

func TestInboxActions(t *testing.T) {
	f := socialtest.NewFake(t)
	sends(f, "sendMessage", "sendPhoto")
	c := social.Comment{ID: "-1002:31", PostID: "101"}
	r, err := provider{}.Reply(ctx, channel(), c, "thanks")
	if err != nil || r.ID != "-1002:101" || r.ParentID != c.ID {
		t.Fatalf("reply = %+v, err = %v", r, err)
	}
	if b := f.Last(base + "sendMessage").Body; b != `{"chat_id":"-1002","reply_parameters":{"message_id":31},"text":"thanks"}` {
		t.Errorf("body = %s", b)
	}
	f.JSON(base+"setMessageReaction", 200, `{"ok":true,"result":true}`)
	if err := (provider{}).LikeComment(ctx, channel(), c, true); err != nil {
		t.Fatal(err)
	}
	if b := f.Last(base + "setMessageReaction").Body; b != `{"chat_id":"-1002","message_id":31,"reaction":[{"emoji":"👍","type":"emoji"}]}` {
		t.Errorf("body = %s", b)
	}
	f.JSON(base+"deleteMessage", 200, `{"ok":true,"result":true}`)
	if err := (provider{}).DeleteComment(ctx, channel(), c); err != nil {
		t.Fatal(err)
	}
	m, err := provider{}.Send(ctx, channel(), social.Conversation{ID: "7"}, "look", []social.Media{socialtest.File(t, social.Image, "image/png", 4)})
	if err != nil || m.ID != "102" || !m.Mine {
		t.Fatalf("message = %+v, err = %v", m, err)
	}
	if b := body(t, f.Last(base+"sendPhoto")); b["chat_id"] != "7" || b["caption"] != "look" {
		t.Errorf("body = %v", b)
	}
	f.JSON(base+"sendMessage", 403, `{"ok":false,"error_code":403,"description":"Forbidden: bot was blocked by the user"}`)
	if _, err := (provider{}).Send(ctx, channel(), social.Conversation{ID: "7"}, "x", nil); social.KindOf(err) != social.Invalid {
		t.Fatalf("err = %v", err)
	}
}
