package bluesky

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/medpar/vocero/internal/social"
	"github.com/medpar/vocero/internal/social/socialtest"
)

const (
	me  = "did:plc:me"
	pds = "pds.example"
	put = "POST pds.example/xrpc/com.atproto.repo.putRecord"
)

func account() *social.Account {
	return &social.Account{
		Platform: "bluesky", ExternalID: me, Username: "anna.example", Name: "Anna",
		Meta:  map[string]string{"pds": "https://" + pds},
		Token: social.Token{Access: "access", Refresh: "refresh", Extra: map[string]string{"password": "aaaa-bbbb"}},
	}
}

func fake(t *testing.T) *socialtest.Fake {
	f := socialtest.NewFake(t)
	old := pages.Transport
	pages.Transport = f
	t.Cleanup(func() { pages.Transport = old })
	return f
}

// stores answers putRecord the way a server does: the same key keeps the same
// address.
func stores(w http.ResponseWriter, r *http.Request) {
	var in struct{ Collection, Rkey string }
	json.NewDecoder(r.Body).Decode(&in)
	fmt.Fprintf(w, `{"uri":"at://%s/%s/%s","cid":"cid-%s","commit":{"cid":"c","rev":"r"},"validationStatus":"valid"}`, me, in.Collection, in.Rkey, in.Rkey)
}

type sent struct {
	Collection, Rkey, SwapRecord string
	Record                       map[string]any
}

func body(t *testing.T, r socialtest.Recorded) sent {
	t.Helper()
	var s sent
	if err := json.Unmarshal([]byte(r.Body), &s); err != nil {
		t.Fatal(err)
	}
	return s
}

func puts(t *testing.T, f *socialtest.Fake) (out []sent) {
	for _, c := range f.Calls {
		if c.Method+" "+c.Host+c.Path == put {
			out = append(out, body(t, c))
		}
	}
	return out
}

func jwt(exp int64, scope string) string {
	return "h." + base64.RawURLEncoding.EncodeToString(fmt.Appendf(nil, `{"scope":%q,"exp":%d}`, scope, exp)) + ".s"
}

func TestLoginFindsServer(t *testing.T) {
	f := fake(t)
	f.JSON("GET public.api.bsky.app/xrpc/com.atproto.identity.resolveHandle", 200, `{"did":"did:plc:me"}`)
	f.JSON("GET plc.directory/did:plc:me", 200, `{"id":"did:plc:me","service":[{"id":"#atproto_pds","type":"AtprotoPersonalDataServer","serviceEndpoint":"https://puffball.us-east.host.bsky.network"}]}`)
	exp := time.Now().Add(2 * time.Hour).Unix()
	f.JSON("POST bsky.social/xrpc/com.atproto.server.createSession", 200, fmt.Sprintf(`{"accessJwt":%q,"refreshJwt":"r1","handle":"anna.bsky.social","did":"did:plc:me",
		"didDoc":{"service":[{"id":"#atproto_pds","type":"AtprotoPersonalDataServer","serviceEndpoint":"https://puffball.us-east.host.bsky.network"}]}}`, jwt(exp, "com.atproto.appPassPrivileged")))
	f.JSON("GET puffball.us-east.host.bsky.network/xrpc/app.bsky.actor.getProfile", 200, `{"did":"did:plc:me","handle":"anna.bsky.social","displayName":"Anna","avatar":"https://cdn/a.jpg"}`)

	got, err := provider{}.Login(context.Background(), map[string]string{"handle": "@anna.bsky.social", "app_password": "aaaa-bbbb"})
	if err != nil {
		t.Fatal(err)
	}
	a := got[0]
	if a.ExternalID != me || a.Name != "Anna" || a.Meta["pds"] != "https://puffball.us-east.host.bsky.network" || a.Token.ExpiresAt.Unix() != exp {
		t.Fatalf("account = %+v", a)
	}
}

func TestLoginErrors(t *testing.T) {
	f := fake(t)
	f.JSON("POST pds.example/xrpc/com.atproto.server.createSession", 401, `{"error":"AuthenticationRequired","message":"Invalid identifier or password"}`)
	_, err := provider{}.Login(context.Background(), map[string]string{"handle": "anna.example", "app_password": "x", "pds": pds})
	if social.KindOf(err) != social.Auth || !strings.Contains(err.Error(), "app password") {
		t.Fatalf("err = %v", err)
	}
	if _, err := (provider{}).Login(context.Background(), map[string]string{"handle": "anna", "app_password": "x"}); social.KindOf(err) != social.Invalid {
		t.Fatalf("err = %v", err)
	}
}

func TestRefresh(t *testing.T) {
	f := fake(t)
	const path = "POST pds.example/xrpc/com.atproto.server.refreshSession"
	f.JSON(path, 200, `{"accessJwt":"a.b.c","refreshJwt":"r2","handle":"anna.example","did":"did:plc:me"}`)
	tok, err := provider{}.Refresh(context.Background(), account())
	if err != nil || tok.Refresh != "r2" || tok.Extra["password"] != "aaaa-bbbb" {
		t.Fatalf("tok = %+v, err = %v", tok, err)
	}
	if h := f.Last(path).Header.Get("Authorization"); h != "Bearer refresh" {
		t.Fatalf("Authorization = %q", h)
	}

	// A lost rotation falls back to the app password.
	f.JSON(path, 400, `{"error":"ExpiredToken","message":"Token has been revoked"}`)
	f.JSON("POST pds.example/xrpc/com.atproto.server.createSession", 200, `{"accessJwt":"a.b.c","refreshJwt":"r3","handle":"anna.example","did":"did:plc:me"}`)
	if tok, err = (provider{}).Refresh(context.Background(), account()); err != nil || tok.Refresh != "r3" {
		t.Fatalf("tok = %+v, err = %v", tok, err)
	}
}

func TestPublishRichText(t *testing.T) {
	f := fake(t)
	f.On(put, stores)
	f.On("GET pds.example/xrpc/com.atproto.identity.resolveHandle", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("handle") != "bob.example" {
			w.WriteHeader(400)
			fmt.Fprint(w, `{"error":"InvalidRequest","message":"Unable to resolve handle"}`)
			return
		}
		fmt.Fprint(w, `{"did":"did:plc:bob"}`)
	})
	f.On("GET site.example/a", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `<html><head><title>Plain</title><meta property="og:title" content="A &amp; B"/><meta name='description' content='About it'><meta property=og:image content="/i.png"></head>`)
	})
	f.On("GET site.example/i.png", func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, "\x89PNG\r\n\x1a\nxxxx") })
	f.JSON("POST pds.example/xrpc/com.atproto.repo.uploadBlob", 200, `{"blob":{"$type":"blob","ref":{"$link":"bafyimg"},"mimeType":"image/png","size":12}}`)

	text := "¡Olé! 👋 @bob.example y @nobody.example: https://site.example/a. #niño, #1"
	p := socialtest.Post(text)
	p.Options["langs"] = "es"
	p.Options["content_warning"] = "nudity"
	p.Options["replies"] = []any{"mentioned", "following"}
	p.Options["allow_quotes"] = false
	out, err := provider{}.Publish(context.Background(), account(), p)
	if err != nil {
		t.Fatal(err)
	}
	all := puts(t, f)
	if len(all) != 3 || all[1].Collection != "app.bsky.feed.threadgate" || all[2].Collection != "app.bsky.feed.postgate" || all[1].Rkey != all[0].Rkey {
		t.Fatalf("puts = %+v", all)
	}
	if out.ID != "at://did:plc:me/app.bsky.feed.post/"+all[0].Rkey || out.URL != "https://bsky.app/profile/anna.example/post/"+all[0].Rkey || len(out.Warnings) > 0 {
		t.Fatalf("out = %+v", out)
	}
	rec := all[0].Record
	want := map[string]string{"@bob.example": "did:plc:bob", "https://site.example/a": "https://site.example/a", "#niño": "niño"}
	list := rec["facets"].([]any)
	if len(list) != len(want) {
		t.Fatalf("facets = %v", list)
	}
	for _, x := range list {
		var fc facet
		b, _ := json.Marshal(x)
		json.Unmarshal(b, &fc)
		piece, feature := text[fc.Index.Start:fc.Index.End], fc.Features[0]
		if v := want[piece]; v == "" || v != feature["did"]+feature["uri"]+feature["tag"] {
			t.Errorf("facet %q = %v", piece, feature)
		}
	}
	b, _ := json.Marshal(rec["embed"])
	for _, s := range []string{`"title":"A \u0026 B"`, `"description":"About it"`, `"uri":"https://site.example/a"`, `"$link":"bafyimg"`} {
		if !strings.Contains(string(b), s) {
			t.Errorf("embed %s lacks %s", b, s)
		}
	}
	if b, _ := json.Marshal(rec["labels"]); string(b) != `{"$type":"com.atproto.label.defs#selfLabels","values":[{"val":"nudity"}]}` {
		t.Errorf("labels = %s", b)
	}
	if b, _ := json.Marshal(all[1].Record["allow"]); string(b) != `[{"$type":"app.bsky.feed.threadgate#mentionRule"},{"$type":"app.bsky.feed.threadgate#followingRule"}]` {
		t.Errorf("allow = %s", b)
	}
}

func TestPublishImages(t *testing.T) {
	f := fake(t)
	f.On(put, stores)
	f.JSON("POST pds.example/xrpc/com.atproto.repo.uploadBlob", 200, `{"blob":{"$type":"blob","ref":{"$link":"bafy1"},"mimeType":"image/jpeg","size":10}}`)
	f.JSON("GET pds.example/xrpc/app.bsky.feed.getPosts", 200, `{"posts":[{"uri":"at://did:plc:bob/app.bsky.feed.post/q","cid":"qcid","author":{"did":"did:plc:bob","handle":"bob.example"},"record":{"text":"hi"},"indexedAt":"2026-12-01T00:00:00Z"}]}`)
	m := socialtest.File(t, social.Image, "image/jpeg", 10)
	m.Alt = "A cat"
	p := socialtest.Post("x", m)
	p.Options["quote"] = "at://did:plc:bob/app.bsky.feed.post/q"
	if _, err := (provider{}).Publish(context.Background(), account(), p); err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(puts(t, f)[0].Record["embed"])
	want := `{"$type":"app.bsky.embed.recordWithMedia","media":{"$type":"app.bsky.embed.images","images":[{"alt":"A cat","aspectRatio":{"height":1080,"width":1080},"image":{"$type":"blob","mimeType":"image/jpeg","ref":{"$link":"bafy1"},"size":10}}]},"record":{"$type":"app.bsky.embed.record","record":{"cid":"qcid","uri":"at://did:plc:bob/app.bsky.feed.post/q"}}}`
	if string(b) != want {
		t.Fatalf("embed = %s", b)
	}

	p = socialtest.Post("x", m, m, m, m, m)
	if _, err := (provider{}).Publish(context.Background(), account(), p); err != nil {
		t.Fatal(err)
	}
	b, _ = json.Marshal(puts(t, f)[1].Record["embed"])
	if !strings.Contains(string(b), `"$type":"app.bsky.embed.gallery","items":[{"$type":"app.bsky.embed.gallery#image"`) {
		t.Fatalf("embed = %s", b)
	}
}

func TestPublishVideo(t *testing.T) {
	f := fake(t)
	f.On(put, stores)
	f.JSON("GET pds.example/xrpc/com.atproto.server.getServiceAuth", 200, `{"token":"svc"}`)
	f.JSON("POST video.bsky.app/xrpc/app.bsky.video.uploadVideo", 200, `{"jobStatus":{"jobId":"j1","did":"did:plc:me","state":"JOB_STATE_CREATED"}}`)
	f.JSON("GET video.bsky.app/xrpc/app.bsky.video.getJobStatus", 200, `{"jobStatus":{"jobId":"j1","did":"did:plc:me","state":"JOB_STATE_COMPLETED","blob":{"$type":"blob","ref":{"$link":"bafyvid"},"mimeType":"video/mp4","size":99}}}`)
	p := socialtest.Post("clip", socialtest.File(t, social.Video, "video/mp4", 50))
	if _, err := (provider{}).Publish(context.Background(), account(), p); err != nil {
		t.Fatal(err)
	}
	auth := f.Last("GET pds.example/xrpc/com.atproto.server.getServiceAuth").Query
	if auth.Get("aud") != "did:web:pds.example" || auth.Get("lxm") != "com.atproto.repo.uploadBlob" {
		t.Errorf("auth = %v", auth)
	}
	up := f.Last("POST video.bsky.app/xrpc/app.bsky.video.uploadVideo")
	if up.Header.Get("Authorization") != "Bearer svc" || len(up.Body) != 50 || up.Query.Get("did") != me {
		t.Errorf("upload = %+v", up)
	}
	if b, _ := json.Marshal(puts(t, f)[0].Record["embed"]); !strings.Contains(string(b), `"$link":"bafyvid"`) || !strings.Contains(string(b), "app.bsky.embed.video") {
		t.Errorf("embed = %s", b)
	}

	// A video Bluesky already knows comes back as a conflict with its job.
	f.JSON("POST video.bsky.app/xrpc/app.bsky.video.uploadVideo", 409, `{"jobId":"j1","did":"did:plc:me","state":"JOB_STATE_COMPLETED","error":"already_exists"}`)
	if _, err := (provider{}).Publish(context.Background(), account(), socialtest.Post("again", p.Media[0])); err != nil {
		t.Fatal(err)
	}
	f.JSON("POST video.bsky.app/xrpc/app.bsky.video.uploadVideo", 400, `{"jobId":"","did":"","state":"","error":"unconfirmed_email","message":"Please confirm your email"}`)
	if _, err := (provider{}).Publish(context.Background(), account(), socialtest.Post("no", p.Media[0])); err == nil || !strings.Contains(err.Error(), "confirm your email") {
		t.Fatalf("err = %v", err)
	}
}

func TestThreadResumes(t *testing.T) {
	f := fake(t)
	n := 0
	f.On(put, func(w http.ResponseWriter, r *http.Request) {
		if n++; n == 2 {
			w.WriteHeader(502)
			fmt.Fprint(w, `{"error":"UpstreamFailure","message":"boom"}`)
			return
		}
		stores(w, r)
	})
	p := socialtest.Post("one")
	p.Thread = []social.ThreadItem{{Text: "two"}, {Text: "three"}}
	p.FirstComment = "extra"
	_, err := provider{}.Publish(context.Background(), account(), p)
	if social.KindOf(err) != social.Transient {
		t.Fatalf("err = %v", err)
	}
	out, err := provider{}.Publish(context.Background(), account(), p)
	if err != nil {
		t.Fatal(err)
	}
	all := puts(t, f)
	if len(all) != 5 {
		t.Fatalf("%d writes, want 5", len(all))
	}
	// The second attempt repeats the failed write byte for byte.
	if a, b := all[1], all[2]; a.Rkey != b.Rkey || fmt.Sprint(a.Record) != fmt.Sprint(b.Record) {
		t.Errorf("retry differs: %+v and %+v", a, b)
	}
	if all[0].Rkey >= all[1].Rkey || all[1].Rkey >= all[3].Rkey {
		t.Error("record keys are not in order")
	}
	reply := all[3].Record["reply"].(map[string]any)
	if reply["root"].(map[string]any)["uri"] != out.ID || !strings.HasSuffix(reply["parent"].(map[string]any)["uri"].(string), all[1].Rkey) {
		t.Errorf("reply = %v", reply)
	}
	comment := all[4].Record["reply"].(map[string]any)
	if comment["parent"].(map[string]any)["uri"] != out.ID {
		t.Errorf("first comment = %v", comment)
	}
}

func TestLostBlobIsUploadedAgain(t *testing.T) {
	f := fake(t)
	f.JSON("POST pds.example/xrpc/com.atproto.repo.uploadBlob", 200, `{"blob":{"$type":"blob","ref":{"$link":"bafy1"},"mimeType":"image/jpeg","size":10}}`)
	f.JSON(put, 400, `{"error":"BlobNotFound","message":"Could not find blob: bafy1"}`)
	p := socialtest.Post("x", socialtest.File(t, social.Image, "image/jpeg", 10))
	if _, err := (provider{}).Publish(context.Background(), account(), p); social.KindOf(err) != social.Transient {
		t.Fatalf("err = %v", err)
	}
	f.On(put, stores)
	if _, err := (provider{}).Publish(context.Background(), account(), p); err != nil {
		t.Fatal(err)
	}
	if n := f.Count("POST pds.example/xrpc/com.atproto.repo.uploadBlob"); n != 2 {
		t.Fatalf("%d uploads", n)
	}
}

func TestPublishAuthError(t *testing.T) {
	f := fake(t)
	f.JSON(put, 400, `{"error":"ExpiredToken","message":"Token has expired"}`)
	_, err := provider{}.Publish(context.Background(), account(), socialtest.Post("x"))
	if social.KindOf(err) != social.Auth {
		t.Fatalf("err = %v", err)
	}
	f.On(put, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("RateLimit-Reset", fmt.Sprint(time.Now().Add(time.Minute).Unix()))
		w.WriteHeader(429)
		fmt.Fprint(w, `{"error":"RateLimitExceeded","message":"Rate Limit Exceeded"}`)
	})
	_, err = provider{}.Publish(context.Background(), account(), socialtest.Post("x"))
	if e := err.(*social.Error); e.Kind != social.RateLimit || e.RetryAfter < 50*time.Second {
		t.Fatalf("err = %+v", e)
	}
}

const aPost = `{"uri":"at://did:plc:me/app.bsky.feed.post/k1","cid":%q,"author":{"did":"did:plc:me","handle":"anna.example"},
	"record":{"$type":"app.bsky.feed.post","text":"old","createdAt":%q},"replyCount":2,"repostCount":3,"likeCount":5,"quoteCount":1,"bookmarkCount":4,
	"embed":{"$type":"app.bsky.embed.images#view","images":[{"thumb":"https://cdn/t.jpg","fullsize":"https://cdn/f.jpg","alt":""}]},
	"indexedAt":"2026-12-20T10:00:00Z","viewer":{"like":"at://did:plc:me/app.bsky.feed.like/l1"}}`

func TestEdit(t *testing.T) {
	f := fake(t)
	editWait, editPause = 20*time.Millisecond, time.Millisecond
	t.Cleanup(func() { editWait, editPause = 15*time.Second, 3*time.Second })
	const posts = "GET pds.example/xrpc/app.bsky.feed.getPosts"
	cid := "old-cid"
	f.On(posts, func(w http.ResponseWriter, _ *http.Request) { fmt.Fprintf(w, `{"posts":[`+aPost+`]}`, cid, now()) })
	f.JSON("GET pds.example/xrpc/com.atproto.repo.getRecord", 200, `{"uri":"at://did:plc:me/app.bsky.feed.post/k1","cid":"old-cid","value":{"$type":"app.bsky.feed.post","text":"old","langs":["en"],"createdAt":"2026-12-20T10:00:00Z"}}`)
	f.On(put, func(w http.ResponseWriter, _ *http.Request) {
		cid = "new-cid"
		fmt.Fprint(w, `{"uri":"at://did:plc:me/app.bsky.feed.post/k1","cid":"new-cid"}`)
	})
	if err := (provider{}).Edit(context.Background(), account(), "at://did:plc:me/app.bsky.feed.post/k1", "new"); err != nil {
		t.Fatal(err)
	}
	if s := puts(t, f); len(s) != 1 || s[0].SwapRecord != "old-cid" || s[0].Record["text"] != "new" || fmt.Sprint(s[0].Record["langs"]) != "[en]" {
		t.Fatalf("puts = %+v", s)
	}

	// Bluesky ignores the change: the original goes back.
	cid = "old-cid"
	f.JSON(put, 200, `{"uri":"at://did:plc:me/app.bsky.feed.post/k1","cid":"ignored"}`)
	err := provider{}.Edit(context.Background(), account(), "at://did:plc:me/app.bsky.feed.post/k1", "new")
	if err == nil || !strings.Contains(err.Error(), "did not accept") {
		t.Fatalf("err = %v", err)
	}
	if s := puts(t, f); len(s) != 3 || s[2].Record["text"] != "old" || s[2].SwapRecord != "ignored" {
		t.Fatalf("puts = %+v", s)
	}

	f.JSON(posts, 200, fmt.Sprintf(`{"posts":[`+aPost+`]}`, "c", "2026-12-20T10:00:00Z"))
	if err := (provider{}).Edit(context.Background(), account(), "at://did:plc:me/app.bsky.feed.post/k1", "new"); social.KindOf(err) != social.Invalid {
		t.Fatalf("err = %v", err)
	}
}

func TestDelete(t *testing.T) {
	f := fake(t)
	const path = "POST pds.example/xrpc/com.atproto.repo.deleteRecord"
	f.JSON(path, 200, `{}`)
	if err := (provider{}).Delete(context.Background(), account(), "at://did:plc:me/app.bsky.feed.post/k1"); err != nil {
		t.Fatal(err)
	}
	if b := f.Last(path).Body; b != `{"collection":"app.bsky.feed.post","repo":"did:plc:me","rkey":"k1"}` {
		t.Fatalf("body = %s", b)
	}
}

func TestCommentsAndReply(t *testing.T) {
	f := fake(t)
	f.JSON("GET pds.example/xrpc/app.bsky.notification.listNotifications", 200, `{"cursor":"next","notifications":[
		{"uri":"at://did:plc:bob/app.bsky.feed.post/r1","cid":"rcid","author":{"did":"did:plc:bob","handle":"bob.example","displayName":"Bob"},"reason":"reply","reasonSubject":"at://did:plc:me/app.bsky.feed.post/k1",
		 "record":{"text":"nice","reply":{"root":{"uri":"at://did:plc:me/app.bsky.feed.post/k1","cid":"kcid"},"parent":{"uri":"at://did:plc:me/app.bsky.feed.post/k1","cid":"kcid"}}},"isRead":false,"indexedAt":"2026-12-20T12:00:00Z"},
		{"uri":"at://did:plc:bob/app.bsky.feed.post/q1","cid":"qcid","author":{"did":"did:plc:bob","handle":"bob.example"},"reason":"quote","reasonSubject":"at://did:plc:me/app.bsky.feed.post/k1","record":{"text":"look"},"isRead":false,"indexedAt":"2026-12-20T11:00:00Z"},
		{"uri":"at://did:plc:bob/app.bsky.feed.post/old","cid":"o","author":{"did":"did:plc:bob","handle":"bob.example"},"reason":"mention","record":{"text":"old"},"isRead":true,"indexedAt":"2026-12-01T11:00:00Z"}]}`)
	since := time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)
	list, err := provider{}.Comments(context.Background(), account(), social.CommentQuery{Since: since})
	if err != nil || len(list) != 2 {
		t.Fatalf("comments = %+v, err = %v", list, err)
	}
	c := list[0]
	if c.PostID != "at://did:plc:me/app.bsky.feed.post/k1" || c.ParentID != "" || c.Mention || c.Author.Name != "Bob" || !list[1].Mention || list[1].PostID != c.PostID {
		t.Fatalf("comments = %+v", list)
	}

	f.JSON("POST pds.example/xrpc/com.atproto.repo.createRecord", 200, `{"uri":"at://did:plc:me/app.bsky.feed.post/mine","cid":"mcid"}`)
	r, err := provider{}.Reply(context.Background(), account(), c, "thanks")
	if err != nil || !r.Mine || r.PostID != c.PostID || r.ParentID != c.ID {
		t.Fatalf("reply = %+v, err = %v", r, err)
	}
	s := body(t, f.Last("POST pds.example/xrpc/com.atproto.repo.createRecord"))
	if b, _ := json.Marshal(s.Record["reply"]); string(b) != `{"parent":{"cid":"rcid","uri":"at://did:plc:bob/app.bsky.feed.post/r1"},"root":{"cid":"kcid","uri":"at://did:plc:me/app.bsky.feed.post/k1"}}` {
		t.Fatalf("reply ref = %s", b)
	}

	// Hiding keeps the reply rules that are already there.
	f.JSON("GET pds.example/xrpc/com.atproto.repo.getRecord", 200, `{"uri":"at://did:plc:me/app.bsky.feed.threadgate/k1","cid":"gcid","value":{"$type":"app.bsky.feed.threadgate","post":"at://did:plc:me/app.bsky.feed.post/k1","allow":[],"hiddenReplies":["at://x/y/z"],"createdAt":"2026-12-20T10:00:00Z"}}`)
	f.On(put, stores)
	if err := (provider{}).HideComment(context.Background(), account(), c, true); err != nil {
		t.Fatal(err)
	}
	g := puts(t, f)[0]
	if g.Rkey != "k1" || g.SwapRecord != "gcid" || fmt.Sprint(g.Record["hiddenReplies"]) != "[at://x/y/z at://did:plc:bob/app.bsky.feed.post/r1]" || g.Record["allow"] == nil {
		t.Fatalf("gate = %+v", g)
	}
	if err := (provider{}).DeleteComment(context.Background(), account(), c); social.KindOf(err) != social.Unsupported {
		t.Fatalf("err = %v", err)
	}
}

func TestMessages(t *testing.T) {
	f := fake(t)
	const base = "pds.example/xrpc/chat.bsky.convo."
	f.JSON("GET "+base+"listConvos", 200, `{"convos":[{"id":"c1","rev":"1","members":[{"did":"did:plc:me","handle":"anna.example"},{"did":"did:plc:bob","handle":"bob.example"}],"muted":false,"unreadCount":1,
		"lastMessage":{"$type":"chat.bsky.convo.defs#messageView","id":"m2","rev":"2","text":"hey","sender":{"did":"did:plc:bob"},"sentAt":"2026-12-20T10:00:00Z"},"kind":{"$type":"chat.bsky.convo.defs#directConvo"}}]}`)
	f.JSON("GET "+base+"getMessages", 200, `{"messages":[{"$type":"chat.bsky.convo.defs#messageView","id":"m2","rev":"2","text":"hey","sender":{"did":"did:plc:bob"},"sentAt":"2026-12-20T10:00:00Z"},
		{"$type":"chat.bsky.convo.defs#deletedMessageView","id":"m1","rev":"1","sender":{"did":"did:plc:bob"},"sentAt":"2026-12-20T09:00:00Z"}],"relatedProfiles":[{"did":"did:plc:bob","handle":"bob.example","displayName":"Bob"}]}`)
	f.JSON("POST "+base+"sendMessage", 200, `{"id":"m3","rev":"3","text":"hello","sender":{"did":"did:plc:me"},"sentAt":"2026-12-20T10:01:00Z"}`)
	f.JSON("GET "+base+"getConvoForMembers", 200, `{"convo":{"id":"c1","rev":"1","members":[],"muted":false,"unreadCount":0}}`)
	ctx := context.Background()
	cs, err := provider{}.Conversations(ctx, account(), time.Time{})
	if err != nil || len(cs) != 1 || cs[0].Person.Username != "bob.example" {
		t.Fatalf("conversations = %+v, err = %v", cs, err)
	}
	if h := f.Last("GET " + base + "listConvos").Header.Get("atproto-proxy"); h != "did:web:api.bsky.chat#bsky_chat" {
		t.Fatalf("proxy header = %q", h)
	}
	ms, err := provider{}.Messages(ctx, account(), cs[0], time.Time{})
	if err != nil || len(ms) != 1 || ms[0].Mine || ms[0].From.Name != "Bob" {
		t.Fatalf("messages = %+v, err = %v", ms, err)
	}
	if m, err := (provider{}).PrivateReply(ctx, account(), social.Comment{Author: social.Person{ID: "did:plc:bob"}}, "hello"); err != nil || m.ID != "m3" || m.ConversationID != "c1" {
		t.Fatalf("message = %+v, err = %v", m, err)
	}

	// Posting still works with such a password, so this is not an auth error.
	f.JSON("GET "+base+"listConvos", 400, `{"error":"InvalidToken","message":"Bad token method"}`)
	if _, err := (provider{}).Conversations(ctx, account(), time.Time{}); social.KindOf(err) != social.Unsupported {
		t.Fatalf("err = %v", err)
	}
}

func TestStats(t *testing.T) {
	f := fake(t)
	view := fmt.Sprintf(aPost, "c1", "2026-12-20T10:00:00Z")
	f.JSON("GET pds.example/xrpc/app.bsky.feed.getPosts", 200, `{"posts":[`+view+`]}`)
	f.JSON("GET pds.example/xrpc/app.bsky.actor.getProfile", 200, `{"did":"did:plc:me","handle":"anna.example","followersCount":10,"followsCount":2,"postsCount":7}`)
	f.JSON("GET pds.example/xrpc/app.bsky.feed.getAuthorFeed", 200, `{"feed":[{"post":`+view+`},{"post":`+view+`,"reason":{"$type":"app.bsky.feed.defs#reasonRepost","by":{},"indexedAt":"2026-12-20T10:00:00Z"}}]}`)
	ctx := context.Background()
	ids := make([]string, 30)
	for i := range ids {
		ids[i] = fmt.Sprintf("at://did:plc:me/app.bsky.feed.post/k%d", i)
	}
	m, err := provider{}.PostMetrics(ctx, account(), ids)
	if err != nil {
		t.Fatal(err)
	}
	got := m["at://did:plc:me/app.bsky.feed.post/k1"]
	if got[social.Likes] != 5 || got[social.Shares] != 4 || got[social.Comments] != 2 || got[social.Saves] != 4 {
		t.Fatalf("metrics = %v", got)
	}
	if _, ok := got[social.Views]; ok {
		t.Error("views were not reported but show up")
	}
	if n := f.Count("GET pds.example/xrpc/app.bsky.feed.getPosts"); n != 2 {
		t.Errorf("%d requests for 30 posts, want 2", n)
	}
	am, err := provider{}.AccountMetrics(ctx, account())
	if err != nil || am[social.Followers] != 10 || am[social.Posts] != 7 {
		t.Fatalf("account = %v, err = %v", am, err)
	}
	ps, err := provider{}.RecentPosts(ctx, account(), time.Time{}, 10)
	if err != nil || len(ps) != 1 || ps[0].Image != "https://cdn/t.jpg" || ps[0].Text != "old" {
		t.Fatalf("posts = %+v, err = %v", ps, err)
	}
}

func TestEngage(t *testing.T) {
	f := fake(t)
	f.JSON("GET pds.example/xrpc/com.atproto.identity.resolveHandle", 200, `{"did":"did:plc:bob"}`)
	f.JSON("GET pds.example/xrpc/app.bsky.feed.getPosts", 200, fmt.Sprintf(`{"posts":[`+aPost+`]}`, "c1", "2026-12-20T10:00:00Z"))
	f.JSON("GET pds.example/xrpc/app.bsky.actor.getProfile", 200, `{"did":"did:plc:bob","handle":"bob.example","viewer":{"following":"at://did:plc:me/app.bsky.graph.follow/f1"}}`)
	const create, remove = "POST pds.example/xrpc/com.atproto.repo.createRecord", "POST pds.example/xrpc/com.atproto.repo.deleteRecord"
	f.JSON(create, 200, `{"uri":"at://did:plc:me/app.bsky.feed.repost/x","cid":"c"}`)
	f.JSON(remove, 200, `{}`)
	ctx := context.Background()
	if err := (provider{}).Engage(ctx, account(), social.Repost, "https://bsky.app/profile/bob.example/post/k1"); err != nil {
		t.Fatal(err)
	}
	if q := f.Last("GET pds.example/xrpc/app.bsky.feed.getPosts").Query["uris"][0]; q != "at://did:plc:bob/app.bsky.feed.post/k1" {
		t.Fatalf("uri = %s", q)
	}
	if s := body(t, f.Last(create)); s.Collection != "app.bsky.feed.repost" || s.Record["subject"].(map[string]any)["cid"] != "c1" {
		t.Fatalf("record = %+v", s)
	}
	if err := (provider{}).Engage(ctx, account(), social.Unlike, "at://did:plc:me/app.bsky.feed.post/k1"); err != nil || !strings.Contains(f.Last(remove).Body, `"rkey":"l1"`) {
		t.Fatalf("err = %v", err)
	}
	if err := (provider{}).Engage(ctx, account(), social.Unfollow, "@bob.example"); err != nil || !strings.Contains(f.Last(remove).Body, `"rkey":"f1"`) {
		t.Fatalf("err = %v", err)
	}
}

// The preview downloader must not reach private services, whatever the name in
// the link resolves to.
func TestPagesOnlyReachPublicHosts(t *testing.T) {
	hit := false
	s := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hit = true }))
	defer s.Close()
	if _, err := pages.Get(s.URL); err == nil || hit || !strings.Contains(err.Error(), "not a public address") {
		t.Fatalf("loopback was reachable: err = %v", err)
	}
	for _, ip := range []string{"127.0.0.1", "10.1.2.3", "192.168.1.1", "169.254.169.254", "100.64.0.1", "::1", "fd00::1", "fe80::1", "::ffff:10.0.0.1", "64:ff9b::a00:1", "0.0.0.0"} {
		if isPublic(netip.MustParseAddr(ip)) {
			t.Errorf("%s counts as public", ip)
		}
	}
	if !isPublic(netip.MustParseAddr("93.184.216.34")) || !isPublic(netip.MustParseAddr("2606:4700::1")) {
		t.Error("a public address was refused")
	}
	for _, raw := range []string{"file:///etc/passwd", "http://site.example:6379/"} {
		if u, _ := url.Parse(raw); checkURL(u) == nil {
			t.Errorf("%s was allowed", raw)
		}
	}
}
