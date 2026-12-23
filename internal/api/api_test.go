package api

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/png"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/medpar/vocero/internal/app"
	"github.com/medpar/vocero/internal/demo"
	_ "github.com/medpar/vocero/internal/social/all"
	"github.com/medpar/vocero/internal/store"
)

type world struct {
	t      *testing.T
	app    *app.App
	srv    *httptest.Server
	cookie string
}

// start serves the demo workspace, signed in as its owner.
func start(t *testing.T) *world {
	t.Helper()
	demo.Simulate()
	db, err := store.Open(t.TempDir(), "test")
	if err != nil {
		t.Fatal(err)
	}
	w := &world{t: t}
	var h http.Handler
	w.srv = httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) { h.ServeHTTP(rw, r) }))
	w.app = app.New(db, w.srv.URL, slog.New(slog.DiscardHandler))
	h = New(w.app).Handler()
	if err := demo.Fill(t.Context(), w.app); err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { w.app.Run(ctx); close(done) }()
	t.Cleanup(func() { stop(); <-done; w.srv.CloseClientConnections(); w.srv.Close(); db.Close() })
	res := w.do("POST", "/auth/login", "", `{"email":"`+demo.Email+`","password":"`+demo.Password+`"}`)
	w.cookie = strings.SplitN(res.header.Get("Set-Cookie"), ";", 2)[0]
	if w.cookie == "" {
		t.Fatalf("no session: %s", res.body)
	}
	return w
}

type answer struct {
	t      *testing.T
	code   int
	header http.Header
	body   string
}

func (a answer) is(code int) answer {
	a.t.Helper()
	if a.code != code {
		a.t.Fatalf("got %d, want %d: %.600s", a.code, code, a.body)
	}
	return a
}

func (a answer) get(path string) any {
	a.t.Helper()
	var v any
	if err := json.Unmarshal([]byte(a.body), &v); err != nil {
		a.t.Fatalf("not JSON: %.300s", a.body)
	}
	if path == "" {
		return v
	}
	for k := range strings.SplitSeq(path, ".") {
		switch x := v.(type) {
		case map[string]any:
			v = x[k]
		case []any:
			if len(x) == 0 {
				a.t.Fatalf("%s is empty in %.300s", path, a.body)
			}
			v = x[0]
		}
	}
	return v
}

func (a answer) str(path string) string {
	a.t.Helper()
	s, ok := a.get(path).(string)
	if !ok {
		a.t.Fatalf("no text at %s in %.500s", path, a.body)
	}
	return s
}

func (w *world) do(method, path, key, body string, headers ...string) answer {
	w.t.Helper()
	req, err := http.NewRequest(method, w.srv.URL+path, strings.NewReader(body))
	if err != nil {
		w.t.Fatal(err)
	}
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	} else if w.cookie != "" {
		req.Header.Set("Cookie", w.cookie)
	}
	for i := 0; i < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := client.Do(req)
	if err != nil {
		w.t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return answer{w.t, res.StatusCode, res.Header, string(b)}
}

func (w *world) key(input string) string {
	w.t.Helper()
	return w.do("POST", "/v1/keys", "", input).is(200).str("key")
}

func TestEveryReadWorks(t *testing.T) {
	w := start(t)
	ids := map[string]string{}
	for _, list := range []string{"accounts", "posts", "queues", "media", "automations", "inbox", "profiles", "contacts"} {
		path := "0.id"
		if strings.Contains("posts media inbox contacts", list) {
			path = "data.0.id"
		}
		var id string
		for range 40 { // the inbox fills in the background
			a := w.do("GET", "/v1/"+list, "", "").is(200)
			if a.body != "[]\n" && !strings.HasPrefix(a.body, `{"data":[]`) {
				id = a.str(path)
				break
			}
			time.Sleep(50 * time.Millisecond)
		}
		ids["/v1/"+list+"/{id}"] = id
	}
	for _, o := range New(w.app).ops {
		if o.method != "GET" || o.name == "watch_changes" || o.name == "get_connect_choices" || o.name == "get_upload_link" {
			continue
		}
		path := strings.ReplaceAll(o.path, "{field}", "board")
		for k, id := range ids {
			if strings.HasPrefix(path, k) {
				path = strings.ReplaceAll(path, "{id}", id)
			}
		}
		if a := w.do("GET", path, "", ""); a.code != 200 {
			t.Errorf("%s: %d %.200s", path, a.code, a.body)
		}
	}
}

func TestAccess(t *testing.T) {
	w := start(t)
	cookie := w.cookie
	w.cookie = ""
	w.do("GET", "/v1/posts", "", "").is(401)
	w.do("GET", "/v1/posts", "voc_wrong", "").is(401)
	w.cookie = cookie
	reader, writer := w.key(`{"name":"r","access":"read"}`), w.key(`{"name":"w"}`)
	w.do("GET", "/v1/posts", reader, "").is(200)
	w.do("POST", "/v1/posts", reader, `{"text":"x"}`).is(403)
	w.do("POST", "/v1/posts", writer, `{"text":"x","to":"x"}`).is(200)
	w.do("GET", "/v1/keys", writer, "").is(403)
	if a := w.do("GET", "/v1/platforms", writer, "").is(200); strings.Contains(a.body, "verifyToken") {
		t.Error("a normal key can read the verify token")
	}

	// A key limited to one profile sees nothing of the others.
	other := w.do("POST", "/v1/profiles", "", `{"name":"Client"}`).is(200).str("id")
	limited := w.key(`{"name":"l","access":"full","profiles":["` + other + `"]}`)
	if a := w.do("GET", "/v1/accounts", limited, "").is(200); a.body != "[]\n" {
		t.Errorf("a limited key sees other accounts: %s", a.body)
	}
	post := w.do("GET", "/v1/posts", "", "").str("data.0.id")
	w.do("GET", "/v1/posts/"+post, limited, "").is(404)
	w.do("GET", "/v1/webhooks", limited, "").is(403)
	w.do("POST", "/v1/keys", limited, `{"name":"escape"}`).is(403)
	if a := w.do("GET", "/v1/media", limited, "").is(200); !strings.HasPrefix(a.body, `{"data":[]`) {
		t.Errorf("a limited key sees other files: %.200s", a.body)
	}

	// Another website cannot act with the visitor's session.
	w.do("POST", "/v1/posts", "", `{"text":"x"}`, "Origin", "https://evil.example", "Sec-Fetch-Site", "cross-site").is(403)
	// A revoked key stops at once.
	id := ""
	for _, k := range w.do("GET", "/v1/keys", "", "").get("").([]any) {
		if m := k.(map[string]any); m["name"] == "w" {
			id = m["id"].(string)
		}
	}
	w.do("DELETE", "/v1/keys/"+id, "", "").is(200)
	w.do("GET", "/v1/posts", writer, "").is(401)
}

func TestErrorsHelp(t *testing.T) {
	w := start(t)
	a := w.do("POST", "/v1/posts", "", `{"txt":"x"}`).is(400)
	if a.str("error.field") != "txt" || !strings.Contains(a.str("error.fix"), "text") {
		t.Errorf("unknown field: %s", a.body)
	}
	if a := w.do("POST", "/v1/posts", "", `{"text":5}`).is(400); a.str("error.message") != "text must be text, not a number." {
		t.Errorf("wrong type: %s", a.body)
	}
	w.do("POST", "/v1/posts", "", `{`).is(400)
	w.do("GET", "/v1/posts?limit=abc", "", "").is(400)
	w.do("GET", "/v1/nope", "", "").is(404)
	w.do("POST", "/v1/posts", "", `{"text":"late","to":"x","at":"2030-05-02T23:30"}`).is(200)
	for q, n := range map[string]int{"from=2030-05-02&until=2030-05-02": 1, "from=2030-05-03": 0, "from=2030-05-01&until=2030-05-01": 0, "until=2030-05-02T23:00&from=2030-05-02": 0} {
		if got := len(w.do("GET", "/v1/posts?"+q, "", "").is(200).get("data").([]any)); got != n {
			t.Errorf("%s: %d posts, want %d", q, got, n)
		}
	}
	a = w.do("POST", "/v1/posts", "", `{"text":"`+strings.Repeat("a", 300)+`","to":["x","instagram"],"at":"now"}`).is(422)
	if len(a.get("error.issues").([]any)) < 2 {
		t.Errorf("want an issue per network: %s", a.body)
	}
}

func rpc(method, params string) string {
	return `{"jsonrpc":"2.0","id":7,"method":"` + method + `","params":` + params + `}`
}

func TestMCP(t *testing.T) {
	w := start(t)
	key := w.key(`{"name":"agent"}`)
	call := func(body string, h ...string) answer { return w.do("POST", "/mcp", key, body, h...) }

	// Older clients start with a handshake.
	if a := call(rpc("initialize", `{"protocolVersion":"2025-06-18"}`)).is(200); a.str("result.protocolVersion") != "2025-06-18" {
		t.Error(a.body)
	}
	call(`{"jsonrpc":"2.0","method":"notifications/initialized"}`).is(202)
	call(rpc("ping", `{}`)).is(200)
	a := call(rpc("tools/list", `{}`)).is(200)
	if n := len(a.get("result.tools").([]any)); n != 15 {
		t.Errorf("%d tools", n)
	}
	a = call(rpc("tools/call", `{"name":"create_post","arguments":{"text":"From MCP","to":"x","at":"in 2h"}}`)).is(200)
	var p app.Post
	content := a.get("result.content").([]any)[0].(map[string]any)["text"].(string)
	if json.Unmarshal([]byte(content), &p) != nil || p.Status != "scheduled" || p.Author != "agent" || p.AuthorKind != "agent" {
		t.Errorf("created %s", content)
	}
	a = call(rpc("tools/call", `{"name":"create_post","arguments":{"text":"x","to":"nowhere"}}`)).is(200)
	if a.get("result.isError") != true {
		t.Errorf("mistakes must reach the model: %s", a.body)
	}
	a = call(rpc("tools/call", `{"name":"call_operation","arguments":{"name":"duplicate_post","arguments":"{\"id\":\"`+p.ID+`\"}"}}`)).is(200)
	if a.get("result.isError") != nil {
		t.Error(a.body)
	}
	call(rpc("tools/call", `{"name":"call_operation","arguments":{"name":"list_keys"}}`)).is(200)
	if a := call(rpc("tools/call", `{"name":"nope"}`)); a.get("error.code") != float64(-32602) {
		t.Error(a.body)
	}

	// Newer clients send everything with each request.
	meta := `"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28"}`
	h := func(m string) []string { return []string{"MCP-Protocol-Version", "2026-07-28", "Mcp-Method", m} }
	a = call(rpc("server/discover", `{`+meta+`}`), h("server/discover")...).is(200)
	if a.str("result.resultType") != "complete" || a.str("result.supportedVersions.0") != "2026-07-28" {
		t.Error(a.body)
	}
	call(rpc("tools/list", `{`+meta+`}`)).is(400)
	call(rpc("nope", `{`+meta+`}`), h("nope")...).is(404)
	bad := strings.ReplaceAll(meta, "2026-07-28", "2090-01-01")
	call(rpc("tools/list", `{`+bad+`}`), "MCP-Protocol-Version", "2090-01-01", "Mcp-Method", "tools/list").is(400)

	w.cookie = ""
	if a := w.do("POST", "/mcp", "", rpc("ping", `{}`)).is(401); !strings.Contains(a.header.Get("WWW-Authenticate"), "/.well-known/oauth-protected-resource/mcp") {
		t.Error("no hint about where to sign in")
	}
	w.do("GET", "/mcp", key, "").is(405)
}

func TestSignInOfApps(t *testing.T) {
	w := start(t)
	cookie := w.cookie
	w.cookie = ""
	w.do("POST", "/oauth/register", "", `{"redirect_uris":["javascript:alert(1)"]}`).is(400)
	id := w.do("POST", "/oauth/register", "", `{"client_name":"Claude","redirect_uris":["http://localhost:9999/cb"]}`, "Origin", "https://claude.ai", "Sec-Fetch-Site", "cross-site").is(201).str("client_id")
	verifier := strings.Repeat("v", 50)
	sum := sha256.Sum256([]byte(verifier))
	q := url.Values{"client_id": {id}, "redirect_uri": {"http://localhost:1234/cb"}, "response_type": {"code"}, "code_challenge_method": {"S256"},
		"code_challenge": {base64.RawURLEncoding.EncodeToString(sum[:])}, "state": {"s1"}, "scope": {"write"}, "resource": {w.srv.URL + "/mcp"}}
	w.do("GET", "/oauth/consent?"+q.Encode(), "", "").is(401)
	w.cookie = cookie
	if a := w.do("GET", "/oauth/consent?"+q.Encode(), "", "").is(200); a.str("client") != "Claude" || a.str("host") != "localhost:1234" {
		t.Error(a.body)
	}
	evil := url.Values{}
	for k, v := range q {
		evil[k] = v
	}
	evil.Set("redirect_uri", "https://evil.example/cb")
	w.do("GET", "/oauth/consent?"+evil.Encode(), "", "").is(400)

	approve := func() string {
		body, _ := json.Marshal(app.ConsentAnswer{Query: q.Encode(), Approve: true, Access: "write"})
		to, _ := url.Parse(w.do("POST", "/oauth/consent", "", string(body)).is(200).str("url"))
		if to.Query().Get("state") != "s1" || to.Query().Get("iss") != w.srv.URL {
			t.Errorf("sent back to %s", to)
		}
		return to.Query().Get("code")
	}
	form := func(v url.Values) answer {
		return w.do("POST", "/oauth/token", "", v.Encode(), "Content-Type", "application/x-www-form-urlencoded")
	}
	code := approve()
	form(url.Values{"grant_type": {"authorization_code"}, "client_id": {id}, "code": {code}, "code_verifier": {"wrong"}, "redirect_uri": q["redirect_uri"]}).is(400)
	code = approve()
	ask := url.Values{"grant_type": {"authorization_code"}, "client_id": {id}, "code": {code}, "code_verifier": {verifier}, "redirect_uri": q["redirect_uri"]}
	a := form(ask).is(200)
	form(ask).is(400) // a code works once
	access, refresh := a.str("access_token"), a.str("refresh_token")
	w.do("POST", "/mcp", access, rpc("tools/list", `{}`)).is(200)
	renew := url.Values{"grant_type": {"refresh_token"}, "client_id": {id}, "refresh_token": {refresh}}
	fresh := form(renew).is(200).str("access_token")
	form(renew).is(400)
	w.do("POST", "/mcp", access, rpc("tools/list", `{}`)).is(401)
	w.do("POST", "/mcp", fresh, rpc("tools/list", `{}`)).is(200)
}

func picture(t *testing.T) []byte {
	var b bytes.Buffer
	if err := png.Encode(&b, image.NewRGBA(image.Rect(0, 0, 40, 30))); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func TestFiles(t *testing.T) {
	w := start(t)
	var form bytes.Buffer
	m := multipart.NewWriter(&form)
	f, _ := m.CreateFormFile("file", "dot.png")
	_, _ = f.Write(picture(t))
	m.Close()
	a := w.do("POST", "/v1/media?alt=A+dot", "", form.String(), "Content-Type", m.FormDataContentType()).is(200)
	if a.str("alt") != "A dot" || a.get("width") != float64(40) {
		t.Error(a.body)
	}
	id, link := a.str("id"), strings.TrimPrefix(a.str("url"), w.srv.URL)
	if a := w.do("GET", "/v1/media/"+id+"/thumb", "", "").is(200); a.header.Get("Content-Type") != "image/jpeg" {
		t.Error("no thumbnail")
	}
	cookie := w.cookie
	w.cookie = ""
	if a := w.do("GET", link, "", "").is(200); a.header.Get("Content-Type") != "image/png" {
		t.Errorf("type %s", a.header.Get("Content-Type"))
	}
	w.do("GET", link[:len(link)-1]+"x", "", "").is(404)
	w.do("GET", "/v1/media/"+id+"/thumb", "", "").is(401)
	w.cookie = cookie

	// An agent without access to the files hands the user a link.
	up := strings.TrimPrefix(w.do("POST", "/v1/upload-links", "", "").is(200).str("url"), w.srv.URL)
	w.cookie = ""
	w.do("POST", up+"?name=b.png", "", string(picture(t))+"x").is(200)
	w.do("POST", up, "", "not a picture").is(400)
	w.do("POST", "/u/wrong", "", string(picture(t))).is(410)
}

func TestShortLinks(t *testing.T) {
	w := start(t)
	link := strings.TrimPrefix(w.do("POST", "/v1/links", "", `{"url":"https://example.com/page"}`).is(200).str("short"), w.srv.URL)
	if a := w.do("GET", link, "", "", "User-Agent", "Mozilla/5.0").is(302); a.header.Get("Location") != "https://example.com/page" {
		t.Error(a.header)
	}
	w.do("GET", link, "", "", "User-Agent", "facebookexternalhit/1.1").is(302)
	if n := w.do("GET", "/v1/links", "", "").get("data.0.clicks"); n != float64(1) {
		t.Errorf("%v clicks, want 1", n)
	}
}

func TestLiveChanges(t *testing.T) {
	w := start(t)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", w.srv.URL+"/v1/events", nil)
	req.Header.Set("Cookie", w.cookie)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	r := bufio.NewScanner(res.Body)
	r.Scan() // hello
	w.do("POST", "/v1/posts", "", `{"text":"news","to":"x"}`).is(200)
	for r.Scan() {
		if r.Text() == "data: posts" {
			return
		}
	}
	t.Fatal("no news about the new post")
}

func TestDescription(t *testing.T) {
	w := start(t)
	a := w.do("GET", "/openapi.json", "", "").is(200)
	var doc struct {
		Paths      map[string]map[string]any `json:"paths"`
		Components struct {
			Schemas map[string]any `json:"schemas"`
		} `json:"components"`
	}
	if err := json.Unmarshal([]byte(a.body), &doc); err != nil {
		t.Fatal(err)
	}
	for part := range strings.SplitSeq(a.body, `"$ref":"#/components/schemas/`) {
		name := strings.SplitN(part, `"`, 2)[0]
		if !strings.HasPrefix(part, "{") && doc.Components.Schemas[name] == nil {
			t.Errorf("nothing describes %s", name)
		}
	}
	if len(doc.Paths) < 60 {
		t.Errorf("%d paths", len(doc.Paths))
	}
	if g := w.do("GET", "/llms.txt", "", "").is(200); !strings.Contains(g.body, "POST /v1/posts") {
		t.Error("the guide misses the posts endpoint")
	}
	if s := w.do("GET", "/skill.md", "", "").is(200); strings.Contains(s.body, "{{url}}") || !strings.Contains(s.body, w.srv.URL) {
		t.Error("the skill misses the address")
	}
}

func TestSharing(t *testing.T) {
	w := start(t)
	post := w.do("GET", "/v1/posts?status=review", "", "").str("data.0.id")
	link := w.do("POST", "/v1/posts/"+post+"/share", "", `{"canApprove":true}`).is(200).str("url")
	token := link[strings.LastIndex(link, "/")+1:]
	w.cookie = ""
	seen := w.do("GET", "/public/post/"+token, "", "").is(200).str("post.updatedAt")
	w.do("POST", "/public/post/"+token, "", `{"approve":true,"name":"Mia"}`).is(400)
	w.do("POST", "/public/post/"+token, "", `{"approve":true,"name":"Mia","seen":"2026-01-01T00:00:00Z"}`).is(409)
	w.do("POST", "/public/post/"+token, "", `{"approve":true,"name":"Mia","seen":"`+seen+`"}`).is(200)
	w.do("GET", "/public/post/wrong", "", "").is(410)
}
