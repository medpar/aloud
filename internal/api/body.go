package api

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/medpar/vocero/internal/app"
)

var bodyTime = 30 * time.Second // for a whole JSON body

const (
	uploadIdle = time.Minute // between two pieces of a file
	maxOpen    = 64 << 10    // JSON from people who are not signed in
	maxHook    = 1 << 20     // what networks push to us
)

// body makes sure that nobody keeps a connection and its memory by sending
// slowly. The deadline goes away once the body arrived, because it would also
// end requests that take long to answer.
type body struct {
	io.ReadCloser
	rc   *http.ResponseController
	idle time.Duration // for uploads: the deadline moves with every piece
}

func (b *body) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	switch {
	case err != nil:
		if !errors.Is(err, os.ErrDeadlineExceeded) {
			_ = b.rc.SetReadDeadline(time.Time{})
		}
	case b.idle > 0:
		_ = b.rc.SetReadDeadline(time.Now().Add(b.idle))
	}
	return n, err
}

func timed(w http.ResponseWriter, r *http.Request) {
	if r.Body == nil || r.Body == http.NoBody {
		return
	}
	b := &body{ReadCloser: r.Body, rc: http.NewResponseController(w)}
	limit := bodyTime
	if r.URL.Path == "/v1/media" || r.URL.Path == "/v1/posts/import" || strings.HasPrefix(r.URL.Path, "/u/") {
		b.idle, limit = uploadIdle, uploadIdle
	}
	_ = b.rc.SetReadDeadline(time.Now().Add(limit))
	r.Body = b
}

// readAll reads a body of at most max bytes to its end.
func readAll(w http.ResponseWriter, r *http.Request, most int64) ([]byte, error) {
	b, err := io.ReadAll(http.MaxBytesReader(w, r.Body, most))
	var big *http.MaxBytesError
	switch {
	case errors.As(err, &big):
		return nil, &app.Error{Status: 413, Code: "too_large", Message: "The request is too large."}
	case err != nil:
		return nil, &app.Error{Status: 408, Code: "interrupted", Message: "The request did not arrive completely."}
	}
	return b, nil
}

func readBody[T any](w http.ResponseWriter, r *http.Request, most int64) (in T, err error) {
	raw, err := readAll(w, r, most)
	if err != nil {
		return in, err
	}
	d := json.NewDecoder(strings.NewReader(string(raw)))
	d.DisallowUnknownFields()
	if err = d.Decode(&in); err != nil {
		err = readable(err)
	}
	return in, err
}
