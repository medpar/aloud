// Package api serves Vocero over HTTP: the REST API, MCP for AI agents, the
// sign-in endpoints, network webhooks and the web app.
package api

import (
	"cmp"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/medpar/vocero/internal/app"
	"github.com/medpar/vocero/internal/web"
)

const (
	cookieName = "vocero"
	maxJSON    = 4 << 20
)

// Server answers HTTP requests.
type Server struct {
	app *app.App
	ops []*op
	mux *http.ServeMux

	hooks chan struct{}
}

// New builds the server.
func New(a *app.App) *Server {
	s := &Server{app: a, mux: http.NewServeMux(), hooks: make(chan struct{}, 8)}
	s.ops = append(operations(a), s.files()...)
	for _, o := range s.ops {
		if err := o.validate(); err != nil {
			panic(err)
		}
		h := o.raw
		if h == nil {
			h = s.rest(o)
		} else {
			h = s.guard(o, h)
		}
		s.mux.HandleFunc(o.method+" "+o.path, h)
	}
	s.public()
	s.mux.Handle("/mcp", http.HandlerFunc(s.mcp))
	s.mux.HandleFunc("/v1/", func(w http.ResponseWriter, r *http.Request) {
		s.fail(w, r, &app.Error{Status: 404, Code: "not_found", Message: "There is no " + r.Method + " " + r.URL.Path + ".", Fix: "See " + a.URL + "/openapi.json for every endpoint."})
	})
	s.mux.Handle("/", web.Handler())
	return s
}

// Handler returns the server with its protections around it.
func (s *Server) Handler() http.Handler {
	// Browsers may not send changes here from other sites.
	cross := http.NewCrossOriginProtection()
	for _, open := range []string{"/oauth/token", "/oauth/register", "/hooks/", "/a/"} { // these prove who they are in other ways
		cross.AddInsecureBypassPattern(open)
	}
	cross.SetDenyHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.fail(w, r, &app.Error{Status: 403, Code: "cross_origin", Message: "This request comes from another website.", Fix: "If you use a proxy, make it keep the Host header, and set VOCERO_URL to the public address."})
	}))
	next := cross.Handler(s.mux)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "same-origin")
		h.Set("X-Frame-Options", "DENY")
		defer func() {
			if p := recover(); p != nil {
				if p == http.ErrAbortHandler {
					panic(p)
				}
				s.app.Log.Error("a request crashed", "path", r.URL.Path, "panic", p)
				s.fail(w, r, &app.Error{Status: 500, Code: "internal", Message: "Something went wrong in Vocero.", Fix: "The server log has the details."})
			}
		}()
		timed(w, r)
		next.ServeHTTP(w, r)
	})
}

// actor finds out who is asking, by key or by session cookie.
func (s *Server) actor(r *http.Request) *app.Actor {
	if key, isBearer := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer "); isBearer {
		return s.app.ByKey(r.Context(), strings.TrimSpace(key))
	}
	if key := r.Header.Get("X-Api-Key"); key != "" {
		return s.app.ByKey(r.Context(), key)
	}
	if c, err := r.Cookie(cookieName); err == nil {
		return s.app.BySession(r.Context(), c.Value)
	}
	return nil
}

var errSignIn = &app.Error{Status: 401, Code: "unauthorized", Message: "You are not signed in.", Fix: "Send an API key as Authorization: Bearer voc_…"}

func (s *Server) guard(o *op, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		who := s.actor(r)
		if who == nil {
			s.fail(w, r, errSignIn)
			return
		}
		if err := o.allowed(who); err != nil {
			s.fail(w, r, err)
			return
		}
		next(w, r.WithContext(app.As(r.Context(), who)))
	}
}

// rest exposes an operation over HTTP.
func (s *Server) rest(o *op) http.HandlerFunc {
	list := o.inputs()
	return s.guard(o, func(w http.ResponseWriter, r *http.Request) {
		args := map[string]json.RawMessage{}
		if r.Method != http.MethodGet && r.Method != http.MethodDelete {
			body, err := readAll(w, r, maxJSON)
			if err != nil {
				s.fail(w, r, err)
				return
			}
			if len(strings.TrimSpace(string(body))) > 0 {
				if err := json.Unmarshal(body, &args); err != nil {
					s.fail(w, r, readable(err))
					return
				}
			}
			for _, f := range list { // the path decides, not the body
				if f.in != "body" {
					delete(args, f.name)
				}
			}
		}
		for k, v := range r.URL.Query() {
			args[k], _ = json.Marshal(strings.Join(v, ","))
		}
		for _, f := range list {
			if f.in == "path" {
				args[f.name], _ = json.Marshal(r.PathValue(f.name))
			}
		}
		if key := r.Header.Get("Idempotency-Key"); key != "" && o.name == "create_post" && args["idempotencyKey"] == nil {
			args["idempotencyKey"], _ = json.Marshal(key)
		}
		in, err := o.decode(args)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		out, err := o.call(r.Context(), in)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		s.json(w, r, http.StatusOK, out)
	})
}

var gzips = sync.Pool{New: func() any { z, _ := gzip.NewWriterLevel(io.Discard, gzip.BestSpeed); return z }}

func encode(v any) ([]byte, error) {
	var b strings.Builder
	e := json.NewEncoder(&b)
	e.SetEscapeHTML(false)
	err := e.Encode(v)
	return []byte(b.String()), err
}

func (s *Server) json(w http.ResponseWriter, r *http.Request, status int, v any) {
	b, err := encode(v)
	if err != nil {
		s.app.Log.Error("encoding an answer", "err", err)
		http.Error(w, `{"error":{"code":"internal","message":"Something went wrong in Vocero."}}`, http.StatusInternalServerError)
		return
	}
	h := w.Header()
	h.Set("Content-Type", "application/json; charset=utf-8")
	if h.Get("Cache-Control") == "" {
		h.Set("Cache-Control", "no-store")
	}
	if len(b) > 1400 && strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
		h.Set("Content-Encoding", "gzip")
		h.Add("Vary", "Accept-Encoding")
		w.WriteHeader(status)
		z := gzips.Get().(*gzip.Writer)
		defer gzips.Put(z)
		z.Reset(w)
		_, _ = z.Write(b)
		_ = z.Close()
		return
	}
	w.WriteHeader(status)
	_, _ = w.Write(b)
}

func (s *Server) fail(w http.ResponseWriter, r *http.Request, err error) {
	e := s.toError(err)
	s.json(w, r, cmp.Or(e.Status, http.StatusBadRequest), map[string]any{"error": e})
}

// files are the operations that move files or streams instead of JSON.
func (s *Server) files() []*op {
	binary := schema{"required": true, "content": schema{
		"multipart/form-data":      schema{"schema": schema{"type": "object", "properties": schema{"file": schema{"type": "string", "format": "binary"}}}},
		"application/octet-stream": schema{"schema": schema{"type": "string", "format": "binary"}},
	}}
	return []*op{
		{name: "upload_media", method: "POST", path: "/v1/media", group: "Media", level: app.Write, summary: "Upload an image, video or PDF",
			detail: "Send a form with a file field, or the bytes themselves with ?name=photo.jpg.", body: binary, raw: func(w http.ResponseWriter, r *http.Request) {
				m, err := receiveFile(r, s.app.AddMedia)
				if err == nil && r.URL.Query().Get("alt") != "" {
					m, err = s.app.SetAlt(r.Context(), app.MediaInput{ID: m.ID, Alt: r.URL.Query().Get("alt")})
				}
				if err != nil {
					s.fail(w, r, err)
					return
				}
				s.json(w, r, http.StatusOK, m)
			}},
		{name: "media_thumbnail", method: "GET", path: "/v1/media/{id}/thumb", group: "Media", level: app.Read, summary: "Small JPEG of an image", answer: "image/jpeg", raw: func(w http.ResponseWriter, r *http.Request) {
			path, err := s.app.Thumb(r.Context(), r.PathValue("id"))
			if err != nil {
				s.fail(w, r, err)
				return
			}
			w.Header().Set("Cache-Control", "private, max-age=31536000, immutable")
			serveFile(w, r, path, "image/jpeg")
		}},
		{name: "import_posts", method: "POST", path: "/v1/posts/import", group: "Posts", level: app.Write, summary: "Create posts from a CSV file",
			detail: "Columns: text, to, at, media, tags, firstComment, title. Add ?dryRun=true to only check.", body: schema{"required": true, "content": schema{"text/csv": schema{"schema": stringType}}}, raw: func(w http.ResponseWriter, r *http.Request) {
				posts, err := app.ReadCSV(r.Body)
				if err != nil {
					s.fail(w, r, err)
					return
				}
				out, err := s.app.CreatePosts(r.Context(), app.BulkInput{Posts: posts, DryRun: r.URL.Query().Get("dryRun") == "true"})
				if err != nil {
					s.fail(w, r, err)
					return
				}
				s.json(w, r, http.StatusOK, out)
			}},
		{name: "export_stats", method: "GET", path: "/v1/stats/export", group: "Analytics", level: app.Read, summary: "Posts of a period with their metrics, as CSV", answer: "text/csv", raw: func(w http.ResponseWriter, r *http.Request) {
			args := map[string]json.RawMessage{}
			for k, v := range r.URL.Query() {
				args[k], _ = json.Marshal(v[0])
			}
			in, err := s.find("get_stats").decode(args)
			if err != nil {
				s.fail(w, r, err)
				return
			}
			w.Header().Set("Content-Type", "text/csv; charset=utf-8")
			w.Header().Set("Content-Disposition", `attachment; filename="vocero-stats.csv"`)
			if err := s.app.ExportStats(r.Context(), *in.(*app.StatsQuery), w); err != nil {
				w.Header().Del("Content-Disposition")
				s.fail(w, r, err)
			}
		}},
		{name: "watch_changes", method: "GET", path: "/v1/events", group: "Workspace", level: app.Read, summary: "Stream that says what changed",
			detail: "Server-sent events. Each one names what to read again: posts, inbox or accounts.", answer: "text/event-stream", raw: s.stream},
	}
}

func (s *Server) stream(w http.ResponseWriter, r *http.Request) {
	ch, stop := s.app.Changes()
	defer stop()
	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Accel-Buffering", "no")
	rc := http.NewResponseController(w)
	_, _ = io.WriteString(w, ": hello\n\n")
	_ = rc.Flush()
	beat := time.NewTicker(25 * time.Second)
	defer beat.Stop()
	for {
		msg := ": still here\n\n"
		select {
		case <-r.Context().Done():
			return
		case what := <-ch:
			msg = "data: " + what + "\n\n"
		case <-beat.C:
		}
		if _, err := io.WriteString(w, msg); err != nil || rc.Flush() != nil {
			return
		}
	}
}

// receiveFile streams an upload to disk without holding it in memory.
func receiveFile(r *http.Request, add func(context.Context, string, io.Reader) (*app.Media, error)) (*app.Media, error) {
	if !strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/form-data") {
		return add(r.Context(), cmp.Or(r.URL.Query().Get("name"), "upload"), r.Body)
	}
	form, err := r.MultipartReader()
	if err != nil {
		return nil, readable(err)
	}
	for {
		part, err := form.NextPart()
		if errors.Is(err, io.EOF) {
			return nil, &app.Error{Status: 400, Code: "invalid", Field: "file", Message: "The form has no file."}
		}
		if err != nil {
			return nil, &app.Error{Status: 400, Code: "invalid", Field: "file", Message: "The upload was interrupted."}
		}
		if part.FileName() != "" {
			return add(r.Context(), part.FileName(), part)
		}
	}
}

func serveFile(w http.ResponseWriter, r *http.Request, path, mime string) {
	f, err := os.Open(path)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", mime)
	w.Header().Set("Content-Security-Policy", "default-src 'none'; sandbox")
	http.ServeContent(w, r, "", st.ModTime(), f)
}

// clientIP is the address of the browser. Behind a proxy on the same machine
// or network, that is the last address the proxy added. One home or server
// usually has a whole /64 of IPv6 addresses, so those count as one.
func clientIP(r *http.Request) string {
	host := rawIP(r)
	if ip, err := netip.ParseAddr(host); err == nil && ip.Is6() && !ip.Is4In6() {
		if net, err := ip.WithZone("").Prefix(64); err == nil {
			return net.String()
		}
	}
	return host
}

func rawIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	if ip, err := netip.ParseAddr(host); err == nil && (ip.IsPrivate() || ip.IsLoopback()) {
		hops := strings.Split(r.Header.Get("X-Forwarded-For"), ",")
		if last := strings.TrimSpace(hops[len(hops)-1]); last != "" {
			return last
		}
	}
	return host
}

func (s *Server) signIn(w http.ResponseWriter, token string) {
	http.SetCookie(w, &http.Cookie{Name: cookieName, Value: token, Path: "/", MaxAge: 30 * 86400, HttpOnly: true, SameSite: http.SameSiteLaxMode, Secure: strings.HasPrefix(s.app.URL, "https://")})
}

// handle adds an endpoint that takes and returns JSON, outside the documented API.
func (s *Server) handle(route string, fn func(w http.ResponseWriter, r *http.Request) (any, error)) {
	s.mux.HandleFunc(route, func(w http.ResponseWriter, r *http.Request) {
		if who := s.actor(r); who != nil {
			r = r.WithContext(app.As(r.Context(), who))
		} else {
			r = r.WithContext(app.As(r.Context(), &app.Actor{Kind: "guest", ID: "guest", Name: "Guest", Profiles: []string{"none"}}))
		}
		out, err := fn(w, r)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		if out != nil {
			s.json(w, r, http.StatusOK, out)
		}
	})
}

type loginInput struct {
	Email    string `json:"email"`
	Password string `json:"password"`
}

// public are the endpoints that work without an account.
func (s *Server) public() {
	a := s.app
	s.mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		if err := a.DB.R.PingContext(r.Context()); err != nil {
			http.Error(w, "database", http.StatusServiceUnavailable)
			return
		}
		_, _ = io.WriteString(w, "ok\n")
	})

	s.handle("GET /auth/state", func(_ http.ResponseWriter, r *http.Request) (any, error) {
		who := s.actor(r)
		set, _ := a.GetSettings(r.Context())
		return map[string]any{"fresh": a.Fresh(r.Context()), "locked": a.Setup != "", "signedIn": who != nil && who.Kind == "user", "name": set.Name}, nil
	})
	s.handle("POST /auth/signup", func(w http.ResponseWriter, r *http.Request) (any, error) {
		in, err := readBody[app.SignupInput](w, r, maxOpen)
		if err != nil {
			return nil, err
		}
		token, err := a.Signup(r.Context(), in, clientIP(r))
		if err != nil {
			return nil, err
		}
		s.signIn(w, token)
		return ok{true}, nil
	})
	s.handle("POST /auth/login", func(w http.ResponseWriter, r *http.Request) (any, error) {
		in, err := readBody[loginInput](w, r, maxOpen)
		if err != nil {
			return nil, err
		}
		token, err := a.Login(r.Context(), in.Email, in.Password, clientIP(r))
		if err != nil {
			return nil, err
		}
		s.signIn(w, token)
		return ok{true}, nil
	})
	s.handle("POST /auth/logout", func(w http.ResponseWriter, r *http.Request) (any, error) {
		if c, err := r.Cookie(cookieName); err == nil {
			_ = a.Logout(r.Context(), c.Value)
		}
		http.SetCookie(w, &http.Cookie{Name: cookieName, Path: "/", MaxAge: -1, HttpOnly: true})
		return ok{true}, nil
	})
	s.handle("POST /auth/password", func(w http.ResponseWriter, r *http.Request) (any, error) {
		in, err := readBody[app.PasswordInput](w, r, maxOpen)
		if err != nil {
			return nil, err
		}
		if err := a.ChangePassword(r.Context(), in); err != nil {
			return nil, err
		}
		token, err := a.Login(r.Context(), app.Who(r.Context()).Email, in.New, clientIP(r))
		if err == nil {
			s.signIn(w, token)
		}
		return ok{true}, nil
	})

	// Links people open without an account.
	s.handle("GET /public/connect/{token}", func(_ http.ResponseWriter, r *http.Request) (any, error) {
		p, list, err := a.OpenConnectLink(r.Context(), r.PathValue("token"))
		if err != nil {
			return nil, err
		}
		return map[string]any{"profile": p.Name, "platforms": list}, nil
	})
	s.handle("POST /public/connect/{token}/{platform}", func(w http.ResponseWriter, r *http.Request) (any, error) {
		in, err := readBody[app.ConnectInput](w, r, maxOpen)
		if err != nil {
			return nil, err
		}
		in.Platform = r.PathValue("platform")
		return a.ConnectByLink(r.Context(), r.PathValue("token"), in)
	})
	s.handle("GET /public/pick/{state}", func(_ http.ResponseWriter, r *http.Request) (any, error) {
		return a.PendingPick(r.Context(), r.PathValue("state"))
	})
	s.handle("POST /public/pick", func(w http.ResponseWriter, r *http.Request) (any, error) {
		in, err := readBody[app.PickInput](w, r, maxOpen)
		if err != nil {
			return nil, err
		}
		return a.FinishConnect(r.Context(), in)
	})
	s.handle("GET /public/post/{token}", func(_ http.ResponseWriter, r *http.Request) (any, error) {
		return a.OpenShare(r.Context(), r.PathValue("token"))
	})
	s.handle("POST /public/post/{token}", func(w http.ResponseWriter, r *http.Request) (any, error) {
		in, err := readBody[app.SharedDecision](w, r, maxOpen)
		if err != nil {
			return nil, err
		}
		return a.DecideByLink(r.Context(), r.PathValue("token"), in)
	})
	s.handle("GET /public/upload/{token}", func(_ http.ResponseWriter, r *http.Request) (any, error) {
		return a.UploadStatus(r.Context(), r.PathValue("token"))
	})
	upload := func(_ http.ResponseWriter, r *http.Request) (any, error) {
		return receiveFile(r, func(ctx context.Context, name string, f io.Reader) (*app.Media, error) {
			return a.AddByLink(ctx, r.PathValue("token"), name, f)
		})
	}
	s.handle("POST /u/{token}", upload)
	s.handle("PUT /u/{token}", upload)

	s.mux.HandleFunc("GET /connect/callback", s.connected)
	s.mux.HandleFunc("/hooks/{platform}", s.hook)
	s.handle("POST /a/{token}", func(w http.ResponseWriter, r *http.Request) (any, error) {
		id, err := a.WebhookAutomation(r.Context(), r.PathValue("token"))
		if err != nil {
			return nil, err
		}
		in, err := readBody[map[string]any](w, r, maxHook)
		if err != nil {
			return nil, err
		}
		return ok{true}, a.IncomingWebhook(r.Context(), id, in)
	})
	s.mux.HandleFunc("GET /l/{code}", func(w http.ResponseWriter, r *http.Request) {
		agent := strings.ToLower(r.UserAgent())
		person := agent != "" && !strings.Contains(agent, "bot") && !strings.Contains(agent, "crawl") && !strings.Contains(agent, "externalhit") && !strings.Contains(agent, "preview")
		to, err := a.Follow(r.Context(), r.PathValue("code"), person && r.Method == http.MethodGet)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		http.Redirect(w, r, to, http.StatusFound)
	})
	s.mux.HandleFunc("GET /m/{day}/{sig}/{file}", func(w http.ResponseWriter, r *http.Request) {
		path, err := a.OpenMedia(r.PathValue("day"), r.PathValue("sig"), r.PathValue("file"))
		if err != nil {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Cache-Control", "private, max-age=86400")
		serveFile(w, r, path, a.MediaType(r.Context(), r.PathValue("file")))
	})

	// For programs and agents.
	s.mux.HandleFunc("GET /openapi.json", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		s.json(w, r, http.StatusOK, s.OpenAPI())
	})
	s.mux.HandleFunc("GET /llms.txt", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
		_, _ = io.WriteString(w, s.Guide())
	})
	s.mux.HandleFunc("GET /skill.md", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
		_, _ = io.WriteString(w, Skill(a.URL))
	})
	s.oauth()
}

// connected handles the way back from a network's permission page.
func (s *Server) connected(w http.ResponseWriter, r *http.Request) {
	res, link, err := s.app.ConnectCallback(r.Context(), r.URL.Query())
	page := "/accounts"
	if link != "" {
		page = "/c/" + link
	}
	q := url.Values{}
	switch {
	case err != nil:
		e := s.toError(err)
		q.Set("error", strings.TrimSpace(e.Message+" "+e.Fix))
	case res.Pick != nil:
		q.Set("pick", res.Pick.State)
	case len(res.Accounts) > 0:
		q.Set("connected", res.Accounts[0].ID)
	}
	http.Redirect(w, r, page+"?"+q.Encode(), http.StatusSeeOther)
}

// hook receives what networks push to us.
func (s *Server) hook(w http.ResponseWriter, r *http.Request) {
	if !s.app.TakesHooks(r.Context(), r.PathValue("platform")) {
		http.NotFound(w, r)
		return
	}
	// Anyone can call this, so only a few bodies are in memory at once.
	select {
	case s.hooks <- struct{}{}:
		defer func() { <-s.hooks }()
	case <-r.Context().Done():
		return
	}
	body, err := readAll(w, r, maxHook)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	status, answer, err := s.app.Inbound(r, r.PathValue("platform"), body)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if len(answer) > 0 && answer[0] == '{' {
		w.Header().Set("Content-Type", "application/json")
	} else {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	}
	w.WriteHeader(cmp.Or(status, http.StatusOK))
	_, _ = w.Write(answer)
}

// oauth lets programs such as Claude ask a person for access.
func (s *Server) oauth() {
	a := s.app
	open := func(route string, fn http.HandlerFunc) {
		s.mux.HandleFunc(route, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Access-Control-Allow-Origin", "*")
			fn(w, r)
		})
	}
	resource := func(w http.ResponseWriter, r *http.Request) {
		s.json(w, r, http.StatusOK, map[string]any{"resource": a.URL + "/mcp", "resource_name": "Vocero", "authorization_servers": []string{a.URL},
			"scopes_supported": []string{"read", "write"}, "bearer_methods_supported": []string{"header"}})
	}
	open("GET /.well-known/oauth-protected-resource", resource)
	open("GET /.well-known/oauth-protected-resource/mcp", resource)
	open("GET /.well-known/oauth-authorization-server", func(w http.ResponseWriter, r *http.Request) {
		s.json(w, r, http.StatusOK, map[string]any{
			"issuer": a.URL, "authorization_endpoint": a.URL + "/oauth/authorize", "token_endpoint": a.URL + "/oauth/token", "registration_endpoint": a.URL + "/oauth/register",
			"scopes_supported": []string{"read", "write", "full"}, "response_types_supported": []string{"code"}, "grant_types_supported": []string{"authorization_code", "refresh_token"},
			"code_challenge_methods_supported": []string{"S256"}, "token_endpoint_auth_methods_supported": []string{"none"},
			"client_id_metadata_document_supported": true, "authorization_response_iss_parameter_supported": true,
		})
	})
	answer := func(w http.ResponseWriter, r *http.Request, out any, err error) {
		var o *app.OAuthError
		switch {
		case err == nil:
			s.json(w, r, http.StatusOK, out)
		case errors.As(err, &o):
			s.json(w, r, http.StatusBadRequest, o)
		default:
			a.Log.Error("sign-in of an app", "err", err)
			s.json(w, r, http.StatusInternalServerError, &app.OAuthError{Code: "server_error", Description: "Something went wrong in Vocero."})
		}
	}
	open("POST /oauth/register", func(w http.ResponseWriter, r *http.Request) {
		var c app.OAuthClient
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&c); err != nil {
			answer(w, r, nil, &app.OAuthError{Code: "invalid_client_metadata", Description: "Send the client metadata as JSON."})
			return
		}
		out, err := a.RegisterClient(r.Context(), c, clientIP(r))
		if err != nil {
			answer(w, r, nil, err)
			return
		}
		s.json(w, r, http.StatusCreated, map[string]any{"client_id": out.ID, "client_name": out.Name, "redirect_uris": out.Redirects,
			"token_endpoint_auth_method": "none", "grant_types": []string{"authorization_code", "refresh_token"}, "response_types": []string{"code"}})
	})
	open("POST /oauth/token", func(w http.ResponseWriter, r *http.Request) {
		r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
		if err := r.ParseForm(); err != nil {
			answer(w, r, nil, &app.OAuthError{Code: "invalid_request", Description: "Send the parameters as a form."})
			return
		}
		out, err := a.Token(r.Context(), r.PostForm)
		answer(w, r, out, err)
	})
	person := func(r *http.Request) error {
		if app.Who(r.Context()).Kind != "user" {
			return errSignIn
		}
		return nil
	}
	s.handle("GET /oauth/consent", func(_ http.ResponseWriter, r *http.Request) (any, error) {
		if err := person(r); err != nil {
			return nil, err
		}
		return a.CheckConsent(r.Context(), r.URL.Query())
	})
	s.handle("POST /oauth/consent", func(w http.ResponseWriter, r *http.Request) (any, error) {
		if err := person(r); err != nil {
			return nil, err
		}
		in, err := readBody[app.ConsentAnswer](w, r, maxOpen)
		if err != nil {
			return nil, err
		}
		to, err := a.AnswerConsent(r.Context(), in)
		return map[string]string{"url": to}, err
	})
}
