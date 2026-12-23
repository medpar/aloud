package x

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/medpar/vocero/internal/social"
	"github.com/medpar/vocero/internal/social/socialtest"
)

func relayed() *social.Account {
	return &social.Account{ExternalID: "2244994945", Username: "XDevelopers", Token: social.Token{Access: "key"},
		Meta: map[string]string{"via": "buffer", "channel": "ch1", "organization": "org1"}}
}

// relay answers GraphQL operations by a word in their query, in order, and
// repeats the last answer.
func relay(f *socialtest.Fake, answers map[string][]string) {
	f.On("POST api.buffer.com", func(w http.ResponseWriter, r *http.Request) {
		var q struct{ Query string }
		_ = json.NewDecoder(r.Body).Decode(&q)
		for word, list := range answers {
			if strings.Contains(q.Query, word) {
				if len(list) > 1 {
					answers[word] = list[1:]
				}
				io.WriteString(w, list[0])
				return
			}
		}
		w.WriteHeader(500)
	})
}

func created(t *testing.T, f *socialtest.Fake) (list []map[string]any) {
	for _, b := range bodies(f, "POST api.buffer.com") {
		var q struct {
			Query     string
			Variables struct{ Input map[string]any }
		}
		if err := json.Unmarshal([]byte(b), &q); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(q.Query, "createPost") {
			list = append(list, q.Variables.Input)
		}
	}
	return
}

const (
	sending = `{"data":{"createPost":{"post":{"id":"bp1","status":"sending","externalLink":null,"error":null}}}}`
	sent    = `{"data":{"post":{"id":"bp1","status":"sent","externalLink":"https://x.com/XDevelopers/status/1001","error":null}}}`
)

func TestBufferLogin(t *testing.T) {
	f := socialtest.NewFake(t)
	relay(f, map[string][]string{
		"organizations": {`{"data":{"account":{"organizations":[{"id":"org1"}]}}}`},
		"channels": {`{"data":{"channels":[
			{"id":"ch1","name":"XDevelopers","displayName":"Developers","service":"twitter","serviceId":"2244994945","avatar":"https://a/b.jpg","externalLink":"https://x.com/XDevelopers","isDisconnected":false,"isLocked":false,"metadata":{"subscriptionType":"Premium"}},
			{"id":"ch2","name":"old","displayName":null,"service":"twitter","serviceId":"9","avatar":"","externalLink":null,"isDisconnected":true,"isLocked":false,"metadata":{"subscriptionType":null}},
			{"id":"ch3","name":"dev","displayName":null,"service":"linkedin","serviceId":"8","avatar":"","externalLink":null,"isDisconnected":false,"isLocked":false,"metadata":{}}]}}`},
	})
	got, err := provider{}.Login(ctx, map[string]string{"buffer_api_key": " key "})
	if err != nil || len(got) != 1 {
		t.Fatal(got, err)
	}
	a := got[0]
	same(t, a.Meta, map[string]string{"via": "buffer", "channel": "ch1", "organization": "org1", "text_limit": "25000"})
	if a.ExternalID != "2244994945" || a.Token.Access != "key" || a.Name != "Developers" {
		t.Fatalf("%+v", a)
	}
	if _, err := (provider{}).Login(ctx, map[string]string{}); err != social.UseOAuth {
		t.Fatal(err)
	}
	relay(f, map[string][]string{"organizations": {`{"data":null,"errors":[{"message":"Not authorized","extensions":{"code":"UNAUTHORIZED"}}]}`}})
	_, err = provider{}.Login(ctx, map[string]string{"buffer_api_key": "bad"})
	kind(t, err, social.Auth)
}

func TestBufferThreadWithMedia(t *testing.T) {
	bufferPoll = 0
	f := socialtest.NewFake(t)
	f.JSON("POST uploads.buffer.com/uploads", 201, `{"id":"as1","type":"image","mimeType":"image/jpeg","size":100,"status":"ready"}`)
	relay(f, map[string][]string{"createPost": {sending}, "query($id": {`{"data":{"post":{"id":"bp1","status":"sending","externalLink":null,"error":null}}}`, sent}})
	m := socialtest.File(t, social.Image, "image/jpeg", 100)
	m.Alt = "A cat"
	p := socialtest.Post("one", m)
	p.Thread = []social.ThreadItem{{Text: "two"}}
	p.FirstComment = "more"
	out, err := provider{}.Publish(ctx, relayed(), p)
	if err != nil {
		t.Fatal(err)
	}
	same(t, out, social.Published{ID: "1001", URL: "https://x.com/XDevelopers/status/1001"})
	up := f.Last("POST uploads.buffer.com/uploads")
	if up.Header.Get("Tus-Resumable") != "1.0.0" || up.Header.Get("Upload-Length") != "100" || up.Header.Get("Upload-Metadata") != "filename bWVkaWEuanBn,organizationId b3JnMQ==" || len(up.Body) != 100 {
		t.Fatal(up.Header)
	}
	asset := []any{map[string]any{"image": map[string]any{"id": "as1", "metadata": map[string]any{"altText": "A cat"}}}}
	same(t, created(t, f), []map[string]any{{
		"channelId": "ch1", "schedulingType": "automatic", "mode": "shareNow", "text": "one", "assets": asset,
		"metadata": map[string]any{"twitter": map[string]any{"thread": []any{
			map[string]any{"text": "one", "assets": asset}, map[string]any{"text": "two", "assets": []any{}}, map[string]any{"text": "more", "assets": []any{}},
		}}},
	}})
}

func TestBufferResumes(t *testing.T) {
	bufferPoll = 0
	f := socialtest.NewFake(t)
	relay(f, map[string][]string{"createPost": {sending}, "query($id": {
		`{"data":null,"errors":[{"message":"Something went wrong","extensions":{"code":"UNEXPECTED"}}]}`, sent}})
	p := socialtest.Post("one")
	_, err := provider{}.Publish(ctx, relayed(), p)
	kind(t, err, social.Transient)
	out, err := provider{}.Publish(ctx, relayed(), p)
	if err != nil || out.ID != "1001" {
		t.Fatal(out, err)
	}
	if n := len(created(t, f)); n != 1 {
		t.Fatalf("created %d posts", n)
	}
}

func TestBufferFailures(t *testing.T) {
	bufferPoll = 0
	f := socialtest.NewFake(t)
	relay(f, map[string][]string{"createPost": {`{"data":{"createPost":{"message":"Text is too long"}}}`}})
	_, err := provider{}.Publish(ctx, relayed(), socialtest.Post("one"))
	kind(t, err, social.Invalid)

	relay(f, map[string][]string{"createPost": {sending, sending}, "query($id": {
		`{"data":{"post":{"id":"bp1","status":"error","externalLink":null,"error":{"message":"X says this is a duplicate."}}}}`, sent}})
	p := socialtest.Post("one")
	_, err = provider{}.Publish(ctx, relayed(), p)
	kind(t, err, social.Invalid)
	if out, err := (provider{}).Publish(ctx, relayed(), p); err != nil || out.ID != "1001" {
		t.Fatal(out, err)
	}

	// A lost answer to createPost may still mean a live post.
	relay(f, map[string][]string{"createPost": {`{"data":null,"errors":[{"message":"Timeout","extensions":{"code":"UNEXPECTED"}}]}`}})
	_, err = provider{}.Publish(ctx, relayed(), socialtest.Post("one"))
	kind(t, err, social.Uncertain)

	f.On("POST api.buffer.com", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Retry-After", "753")
		w.WriteHeader(429)
		io.WriteString(w, `{"errors":[{"message":"Too many requests from this client. Please try again later.","extensions":{"code":"RATE_LIMIT_EXCEEDED","window":"15m"}}]}`)
	})
	_, err = provider{}.Publish(ctx, relayed(), socialtest.Post("one"))
	kind(t, err, social.RateLimit)
	if e := err.(*social.Error); e.RetryAfter.Seconds() != 753 {
		t.Fatal(e.RetryAfter)
	}
}

func TestBufferLargeUpload(t *testing.T) {
	f := socialtest.NewFake(t)
	f.On("POST uploads.buffer.com/uploads", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Location", "/uploads/u1")
		w.WriteHeader(201)
	})
	const total = bufferPart + 3
	got := 0
	f.On("PATCH uploads.buffer.com/uploads/u1", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Upload-Offset") != itoa(got) {
			t.Error(r.Header)
		}
		n, _ := io.Copy(io.Discard, r.Body)
		if got += int(n); got < total {
			w.WriteHeader(204)
			return
		}
		io.WriteString(w, `{"id":"as9","type":"video","status":"ready"}`)
	})
	id, err := uploadBuffer(ctx, relayed(), socialtest.File(t, social.Video, "video/mp4", total))
	if err != nil || id != "as9" || got != total {
		t.Fatal(id, got, err)
	}
}

func TestBufferMetrics(t *testing.T) {
	f := socialtest.NewFake(t)
	relay(f, map[string][]string{"posts(": {`{"data":{"posts":{"edges":[
		{"node":{"id":"bp1","externalLink":"https://x.com/XDevelopers/status/1001","metrics":[{"type":"reactions","value":5},{"type":"comments","value":0},{"type":"reposts","value":2},{"type":"impressions","value":0}]}},
		{"node":{"id":"bp2","externalLink":"https://x.com/XDevelopers/status/1002","metrics":null}}],"pageInfo":{"hasNextPage":false,"endCursor":"c"}}}}`}})
	got, err := provider{}.PostMetrics(ctx, relayed(), []string{"1001", "1002"})
	if err != nil {
		t.Fatal(err)
	}
	same(t, got, map[string]social.Metrics{"1001": {social.Likes: 5, social.Comments: 0, social.Shares: 2}})
}

func TestBufferLacks(t *testing.T) {
	socialtest.NewFake(t) // any request fails the test
	x, a := provider{}, relayed()
	_, comments := x.Comments(ctx, a, social.CommentQuery{})
	_, reply := x.Reply(ctx, a, social.Comment{}, "x")
	_, chats := x.Conversations(ctx, a, a.Token.ExpiresAt)
	_, send := x.Send(ctx, a, social.Conversation{}, "x", nil)
	_, totals := x.AccountMetrics(ctx, a)
	p := socialtest.Post("Tea?")
	p.Options = social.Options{"poll_options": []any{"Yes", "No"}}
	_, poll := x.Publish(ctx, a, p)
	for _, err := range []error{comments, reply, chats, send, totals, poll, x.Delete(ctx, a, "1"), x.DeleteComment(ctx, a, social.Comment{}), x.HideComment(ctx, a, social.Comment{}, true), x.Engage(ctx, a, social.Repost, "1")} {
		kind(t, err, social.Unsupported)
	}
}
