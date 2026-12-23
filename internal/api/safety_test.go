package api

import (
	"bytes"
	"fmt"
	"image"
	"image/png"
	"io"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/medpar/vocero/internal/demo"
)

func (a answer) each(fn func(map[string]any)) {
	a.t.Helper()
	list, ok := a.get("").([]any)
	if !ok {
		a.t.Fatalf("not a list: %.300s", a.body)
	}
	for _, v := range list {
		fn(v.(map[string]any))
	}
}

// Whoever has the address of a webhook automation can start it, so keys that
// may not post must not learn it.
func TestAutomationAddressIsForWriters(t *testing.T) {
	w := start(t)
	w.do("POST", "/v1/automations", "", `{"name":"From n8n","trigger":{"type":"webhook"},"steps":[{"type":"post","text":"{text}","to":"x"}]}`).is(200)
	profile := w.do("POST", "/v1/profiles", "", `{"name":"Client"}`).is(200).str("id")
	for _, k := range []string{`{"name":"reader","access":"read"}`, `{"name":"watched","review":true}`} {
		w.do("GET", "/v1/automations", w.key(k), "").is(200).each(func(m map[string]any) {
			if m["url"] != nil {
				t.Errorf("%s sees %s", k, m["url"])
			}
		})
	}
	w.do("GET", "/v1/automations", w.key(`{"name":"limited","profiles":["`+profile+`"]}`), "").is(403)
	seen := false
	w.do("GET", "/v1/automations", w.key(`{"name":"writer"}`), "").is(200).each(func(m map[string]any) { seen = seen || m["url"] != nil })
	if !seen {
		t.Error("nobody sees the address")
	}
}

// A key whose posts need approval cannot give itself a way around it.
func TestApprovalCannotBeLifted(t *testing.T) {
	w := start(t)
	key := w.key(`{"name":"agent","access":"full","review":true}`)
	w.do("POST", "/v1/keys", key, `{"name":"mine"}`).is(403)
	w.do("POST", "/v1/invites", key, `{"role":"admin"}`).is(403)
	w.do("GET", "/v1/keys", key, "").is(200).each(func(m map[string]any) {
		w.do("PATCH", "/v1/keys/"+m["id"].(string), key, `{"review":false}`).is(403)
	})
	a := w.do("POST", "/mcp", key, rpc("tools/call", `{"name":"call_operation","arguments":{"name":"create_key","arguments":{"name":"mine"}}}`)).is(200)
	if strings.Contains(a.body, "voc_") {
		t.Error("made a key through MCP")
	}
}

func plain(size int) string {
	var b bytes.Buffer
	_ = png.Encode(&b, image.NewGray(image.Rect(0, 0, size, size)))
	return b.String()
}

func TestFilesStayInTheirProfile(t *testing.T) {
	w := start(t)
	id := w.do("POST", "/v1/media?name=client-a.png&alt=Secret+launch", "", plain(33), "Content-Type", "image/png").is(200).str("id")
	other := w.do("POST", "/v1/profiles", "", `{"name":"Client B"}`).is(200).str("id")
	key := w.key(`{"name":"b","profiles":["` + other + `"]}`)
	if a := w.do("POST", "/v1/media?name=mine.png", key, plain(33), "Content-Type", "image/png").is(200); a.str("name") != "mine.png" || a.str("id") == id {
		t.Errorf("got the file of another profile: %s", a.body)
	}
	w.do("GET", "/v1/media/"+id+"/thumb", key, "").is(404)
	w.do("PATCH", "/v1/media/"+id, key, `{"alt":"changed"}`).is(404)
	w.do("DELETE", "/v1/media/"+id, key, "").is(404)
	w.do("POST", "/v1/groups", "", `{"name":"Client A launch","accounts":[]}`).is(200)
	if a := w.do("GET", "/v1/groups", key, "").is(200); strings.Contains(a.body, "Client A") {
		t.Error(a.body)
	}
	// What a description says is published, so it is part of what was approved.
	w.do("POST", "/v1/posts", "", `{"text":"approved with a picture","to":"x","at":"in 5h","media":"`+id+`"}`).is(200)
	w.do("PATCH", "/v1/media/"+id, w.key(`{"name":"watched","review":true}`), `{"alt":"changed"}`).is(403)
	w.do("PATCH", "/v1/media/"+id, w.key(`{"name":"trusted"}`), `{"alt":"changed"}`).is(200)
}

func TestInvitesEndWithTheirMaker(t *testing.T) {
	w := start(t)
	owner := w.cookie
	join := func(link, mail string, code int) string {
		w.cookie = ""
		a := w.do("POST", "/auth/signup", "", `{"name":"M","email":"`+mail+`","password":"0123456789ab","invite":"`+link[strings.LastIndex(link, "/")+1:]+`"}`).is(code)
		return strings.SplitN(a.header.Get("Set-Cookie"), ";", 2)[0]
	}
	w.cookie = join(w.do("POST", "/v1/invites", "", `{"role":"admin"}`).is(200).str("url"), "one@x.example", 200)
	spare := w.do("POST", "/v1/invites", "", `{"role":"admin"}`).is(200).str("url")
	w.cookie = owner
	w.do("GET", "/v1/members", "", "").is(200).each(func(m map[string]any) {
		if m["email"] == "one@x.example" {
			w.do("DELETE", "/v1/members/"+m["id"].(string), "", "").is(200)
		}
	})
	join(spare, "two@x.example", 403)
	w.cookie = owner
	link := w.do("POST", "/v1/invites", "", `{"role":"editor"}`).is(200).str("url")
	w.do("GET", "/v1/invites", "", "").is(200).each(func(m map[string]any) { w.do("DELETE", "/v1/invites/"+m["id"].(string), "", "").is(200) })
	join(link, "three@x.example", 403)
}

func TestGuessingPasswords(t *testing.T) {
	w := start(t)
	w.cookie = ""
	login := func(password, from string) int {
		return w.do("POST", "/auth/login", "", `{"email":"`+demo.Email+`","password":"`+password+`"}`, "X-Forwarded-For", from).code
	}
	if c := login(demo.Password, "203.0.113.9"); c != 200 {
		t.Fatal(c)
	}
	var wg sync.WaitGroup
	var mu sync.Mutex
	n := map[int]int{}
	for i := range 40 {
		wg.Go(func() {
			c := login(fmt.Sprint("wrong", i), "198.51.100.7")
			mu.Lock()
			n[c]++
			mu.Unlock()
		})
	}
	wg.Wait()
	if n[401] != 10 || n[429] != 30 {
		t.Error(n)
	}
	for i := range 6 { // from many addresses, until the limit of the email
		wg.Go(func() {
			for range 10 {
				login("wrong", fmt.Sprint("192.0.2.", i))
			}
		})
	}
	wg.Wait()
	if c := login(demo.Password, "192.0.2.99"); c != 429 {
		t.Errorf("a new address got %d", c)
	}
	if c := login(demo.Password, "203.0.113.9"); c != 200 {
		t.Errorf("the owner is locked out: %d", c)
	}
}

// Strangers cannot make the server hold memory or connections for long.
func TestStrangersAreCheap(t *testing.T) {
	w := start(t)
	w.cookie = ""
	w.do("POST", "/hooks/nothing", "", "{}").is(404)
	w.do("POST", "/a/wrong", "", strings.Repeat("x", 2<<20)).is(404)
	w.do("POST", "/auth/signup", "", `{"name":"`+strings.Repeat("x", 100<<10)+`"}`).is(413)
	for i := range 21 {
		a := w.do("POST", "/oauth/register", "", `{"client_name":"x","redirect_uris":["https://x.example/cb"]}`)
		if want := map[bool]int{true: 201, false: 400}[i < 20]; a.code != want {
			t.Fatalf("registration %d: %d", i, a.code)
		}
	}
	defer func(was time.Duration) { bodyTime = was }(bodyTime)
	bodyTime = 200 * time.Millisecond
	c, err := net.Dial("tcp", strings.TrimPrefix(w.srv.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	fmt.Fprint(c, "POST /auth/login HTTP/1.1\r\nHost: x\r\nContent-Length: 1000\r\n\r\n{")
	_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
	if b, err := io.ReadAll(c); err != nil || !strings.HasPrefix(string(b), "HTTP/1.1 408") {
		t.Fatalf("%.80s %v", b, err)
	}
}
