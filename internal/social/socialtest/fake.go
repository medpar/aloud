// Package socialtest has a scripted network for adapter tests.
package socialtest

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/medpar/vocero/internal/social"
)

// Fake is a scripted stand-in for a network's API. Every request the adapter
// makes is routed to it whatever its host, so tests exercise real URLs.
type Fake struct {
	t     testing.TB
	mu    sync.Mutex
	Calls []Recorded
	route map[string]http.HandlerFunc
}

// Recorded is one request an adapter made.
type Recorded struct {
	Method, Host, Path string
	Query              url.Values
	Header             http.Header
	Body               string
}

// NewFake installs a Fake as the transport of social.HTTP until the test ends.
// Adapter tests must not run in parallel.
func NewFake(t testing.TB) *Fake {
	f := &Fake{t: t, route: map[string]http.HandlerFunc{}}
	old := social.HTTP.Transport
	social.HTTP.Transport = f
	t.Cleanup(func() { social.HTTP.Transport = old })
	return f
}

// On answers "METHOD host/path" (no query) with h.
func (f *Fake) On(route string, h http.HandlerFunc) { f.route[route] = h }

// JSON answers a route with a status and a JSON body.
func (f *Fake) JSON(route string, status int, body string) {
	f.On(route, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		fmt.Fprint(w, body)
	})
}

// Count returns how many requests hit a route.
func (f *Fake) Count(route string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, c := range f.Calls {
		if c.Method+" "+c.Host+c.Path == route {
			n++
		}
	}
	return n
}

// Last returns the latest request to a route, failing the test if none came.
func (f *Fake) Last(route string) Recorded {
	f.t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := len(f.Calls) - 1; i >= 0; i-- {
		if c := f.Calls[i]; c.Method+" "+c.Host+c.Path == route {
			return c
		}
	}
	f.t.Fatalf("no request to %s", route)
	return Recorded{}
}

// RoundTrip implements http.RoundTripper.
func (f *Fake) RoundTrip(r *http.Request) (*http.Response, error) {
	var body []byte
	if r.Body != nil {
		body, _ = io.ReadAll(r.Body)
		r.Body.Close()
	}
	key := r.Method + " " + r.URL.Host + r.URL.Path
	f.mu.Lock()
	f.Calls = append(f.Calls, Recorded{r.Method, r.URL.Host, r.URL.Path, r.URL.Query(), r.Header.Clone(), string(body)})
	h := f.route[key]
	f.mu.Unlock()
	if h == nil {
		f.t.Errorf("unexpected request: %s", key)
		return nil, fmt.Errorf("dial tcp: no route for %s", key)
	}
	w := httptest.NewRecorder()
	in := httptest.NewRequest(r.Method, r.URL.String(), nil)
	in.Header = r.Header
	in.Body = io.NopCloser(bytes.NewReader(body))
	h(w, in)
	res := w.Result()
	res.Request = r
	return res, nil
}

// Post builds a Post whose State persists between publishes, like the
// core does, so tests can check that a second attempt resumes.
func Post(text string, media ...social.Media) *social.Post {
	p := &social.Post{ID: "tgt_test", Text: text, Media: media, Options: social.Options{}, State: map[string]string{}}
	p.Save = func(k, v string) error { p.State[k] = v; return nil }
	return p
}

// File writes size bytes to a temporary file and returns it as media.
func File(t testing.TB, kind, mime string, size int) social.Media {
	path := filepath.Join(t.TempDir(), "media")
	if err := os.WriteFile(path, make([]byte, size), 0o600); err != nil {
		t.Fatal(err)
	}
	return social.Media{ID: "med_1", Kind: kind, Path: path, Name: "media", Mime: mime, Size: int64(size),
		Width: 1080, Height: 1080, Seconds: 10, URL: "https://vocero.test/m/med_1"}
}
