package social

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/medpar/vocero/internal/netguard"
)

// UserAgent identifies this program to networks.
const UserAgent = "Vocero/1 (+https://github.com/medpar/vocero)"

// HTTP is shared by every adapter. The transport is replaceable in tests.
var HTTP = &http.Client{
	Timeout: 0, // uploads can be long; every call has a context deadline
	// People type in the server of some networks, so none may point at this
	// machine or its private network.
	Transport: netguard.Transport(&http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		MaxIdleConns:          16,
		MaxIdleConnsPerHost:   2,
		IdleConnTimeout:       30 * time.Second,
		TLSHandshakeTimeout:   15 * time.Second,
		ResponseHeaderTimeout: 120 * time.Second,
		ForceAttemptHTTP2:     true,
	}),
}

const maxResponse = 8 << 20

// Request is one API call. Set at most one of JSON, Form, Multipart and Body.
type Request struct {
	Method string // default GET, or POST when there is a body
	URL    string
	Query  url.Values
	Header map[string]string
	Bearer string

	JSON      any
	Form      url.Values
	Multipart []Part
	Body      io.Reader
	Type      string // content type of Body
	Length    int64  // length of Body, -1 when unknown

	// Publishes marks the call that makes something public. If it fails
	// without an answer, the error is Uncertain and is not retried.
	Publishes bool
	Timeout   time.Duration // default 60s
}

// Part is one field or file of a multipart body. Files are streamed from disk.
type Part struct {
	Name     string
	Value    string // used when Path is empty and Data is nil
	Path     string
	Data     []byte
	Filename string
	Mime     string
}

// Response is what came back.
type Response struct {
	Status int
	Header http.Header
	Body   []byte
}

// ErrorReader lets an adapter turn an error body into a clear Error. It gets
// a prefilled Error and may change any field.
type ErrorReader func(r *Response, e *Error)

type watchKey struct{}

// WatchPublish calls fn right before a call marked Publishes is sent. The core
// records it, so after a crash it knows that a post might have gone out without
// an answer. When fn fails, nothing is sent.
func WatchPublish(ctx context.Context, fn func() error) context.Context {
	return context.WithValue(ctx, watchKey{}, fn)
}

// Call sends r and decodes a JSON answer into out (may be nil). Any status of
// 400 or above becomes an *Error.
func Call(ctx context.Context, r Request, out any, read ErrorReader) (*Response, error) {
	timeout := r.Timeout
	if timeout == 0 {
		timeout = 60 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	req, err := build(ctx, r)
	if err != nil {
		return nil, err
	}
	if r.Publishes {
		if watch, ok := ctx.Value(watchKey{}).(func() error); ok {
			if err := watch(); err != nil {
				e := Errf(Transient, "Vocero could not write to its database, so it did not send the post.").WithFix("Check that the disk is not full.")
				e.Err = err
				return nil, e
			}
		}
	}
	res, err := HTTP.Do(req)
	if err != nil {
		return nil, transportError(err, req.URL.Host, r.Publishes)
	}
	defer res.Body.Close()
	body, err := io.ReadAll(io.LimitReader(res.Body, maxResponse))
	resp := &Response{Status: res.StatusCode, Header: res.Header, Body: body}
	if err != nil {
		return resp, transportError(err, req.URL.Host, r.Publishes)
	}
	if res.StatusCode >= 400 {
		e := statusError(resp, req.URL.Host)
		if r.Publishes && res.StatusCode >= 500 {
			e.Kind = Uncertain
		}
		if read != nil {
			read(resp, e)
		}
		return resp, e
	}
	if out != nil && len(bytes.TrimSpace(body)) > 0 {
		if err := json.Unmarshal(body, out); err != nil {
			e := Errf(Transient, "%s sent an answer Vocero could not read.", req.URL.Host)
			e.Err = err
			if r.Publishes {
				e.Kind = Uncertain
			}
			return resp, e
		}
	}
	return resp, nil
}

func build(ctx context.Context, r Request) (*http.Request, error) {
	u := r.URL
	if len(r.Query) > 0 {
		sep := "?"
		if strings.Contains(u, "?") {
			sep = "&"
		}
		u += sep + r.Query.Encode()
	}
	var body io.Reader
	ctype, length := r.Type, int64(-1)
	switch {
	case r.JSON != nil:
		b, err := json.Marshal(r.JSON)
		if err != nil {
			return nil, err
		}
		body, ctype, length = bytes.NewReader(b), "application/json", int64(len(b))
	case r.Form != nil:
		s := r.Form.Encode()
		body, ctype, length = strings.NewReader(s), "application/x-www-form-urlencoded", int64(len(s))
	case r.Multipart != nil:
		var err error
		if body, ctype, length, err = multipartBody(r.Multipart); err != nil {
			return nil, err
		}
	case r.Body != nil:
		body, length = r.Body, r.Length
	}
	method := r.Method
	if method == "" {
		method = http.MethodGet
		if body != nil {
			method = http.MethodPost
		}
	}
	req, err := http.NewRequestWithContext(ctx, method, u, body)
	if err != nil {
		return nil, err
	}
	if body != nil && length >= 0 {
		req.ContentLength = length
	}
	req.Header.Set("User-Agent", UserAgent)
	req.Header.Set("Accept", "application/json")
	if ctype != "" {
		req.Header.Set("Content-Type", ctype)
	}
	if r.Bearer != "" {
		req.Header.Set("Authorization", "Bearer "+r.Bearer)
	}
	for k, v := range r.Header {
		req.Header.Set(k, v)
	}
	return req, nil
}

// multipartBody streams files, so a 4 GB video never sits in memory.
func multipartBody(parts []Part) (io.Reader, string, int64, error) {
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	var readers []io.Reader
	total := int64(0)
	flush := func() {
		if buf.Len() > 0 {
			b := append([]byte(nil), buf.Bytes()...)
			readers = append(readers, bytes.NewReader(b))
			total += int64(len(b))
			buf.Reset()
		}
	}
	for _, p := range parts {
		if p.Path == "" && p.Data == nil {
			if err := w.WriteField(p.Name, p.Value); err != nil {
				return nil, "", 0, err
			}
			continue
		}
		h := textproto.MIMEHeader{}
		name := strings.NewReplacer(`"`, "", "\r", "", "\n", "").Replace(p.Filename)
		if name == "" {
			name = "file"
		}
		h.Set("Content-Disposition", fmt.Sprintf(`form-data; name="%s"; filename="%s"`, p.Name, name))
		if p.Mime != "" {
			h.Set("Content-Type", p.Mime)
		}
		if _, err := w.CreatePart(h); err != nil {
			return nil, "", 0, err
		}
		if p.Path == "" {
			buf.Write(p.Data)
			continue
		}
		st, err := os.Stat(p.Path)
		if err != nil {
			return nil, "", 0, err
		}
		flush()
		readers = append(readers, &lazyFile{path: p.Path})
		total += st.Size()
	}
	if err := w.Close(); err != nil {
		return nil, "", 0, err
	}
	flush()
	return io.MultiReader(readers...), w.FormDataContentType(), total, nil
}

type lazyFile struct {
	path string
	f    *os.File
}

func (l *lazyFile) Read(p []byte) (int, error) {
	if l.f == nil {
		f, err := os.Open(l.path)
		if err != nil {
			return 0, err
		}
		l.f = f
	}
	n, err := l.f.Read(p)
	if err != nil {
		l.f.Close()
	}
	return n, err
}

// FileRange opens size bytes of a file starting at off, for chunked uploads.
// size below 0 means to the end. The caller closes it.
func FileRange(path string, off, size int64) (io.ReadCloser, int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, 0, err
	}
	st, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, 0, err
	}
	if rest := st.Size() - off; size < 0 || size > rest {
		size = max(rest, 0)
	}
	return struct {
		io.Reader
		io.Closer
	}{io.NewSectionReader(f, off, size), f}, size, nil
}

func transportError(err error, host string, publishes bool) *Error {
	e := &Error{Kind: Transient, Err: err, Message: "Could not reach " + host + "."}
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		e.Message = host + " took too long to answer."
	case errors.Is(err, context.Canceled):
		e.Message = "The request to " + host + " was cancelled."
	}
	refused := strings.Contains(err.Error(), "dial tcp") || strings.Contains(err.Error(), "no such host")
	if publishes && !refused {
		e.Kind = Uncertain
		e.Fix = "The post may be live. Check the account before you retry."
	}
	return e
}

func statusError(r *Response, host string) *Error {
	e := &Error{Status: r.Status, Kind: Invalid, Message: fmt.Sprintf("%s refused the request (HTTP %d).", host, r.Status)}
	switch {
	case r.Status == 401:
		e.Kind = Auth
		e.Fix = "Reconnect the account."
	case r.Status == 429:
		e.Kind = RateLimit
		e.Message = host + " is rate limiting this account."
		e.RetryAfter = RetryAfter(r.Header)
	case r.Status == 408 || r.Status >= 500:
		e.Kind = Transient
		e.Message = fmt.Sprintf("%s had a problem (HTTP %d).", host, r.Status)
	}
	return e
}

// RetryAfter reads a Retry-After header, in seconds or as a date.
func RetryAfter(h http.Header) time.Duration {
	v := h.Get("Retry-After")
	if v == "" {
		return 0
	}
	if n, err := strconv.Atoi(v); err == nil {
		return time.Duration(n) * time.Second
	}
	if t, err := http.ParseTime(v); err == nil {
		return max(time.Until(t), 0)
	}
	return 0
}

// Challenge returns the S256 PKCE challenge of a verifier.
func Challenge(verifier string) string {
	h := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(h[:])
}

// Expiry turns an expires_in value into a time. Zero or less means never.
func Expiry(seconds int64) time.Time {
	if seconds <= 0 {
		return time.Time{}
	}
	return time.Now().Add(time.Duration(seconds) * time.Second).UTC()
}

// Poll calls check every interval until it reports done, fails, or max passes.
func Poll(ctx context.Context, interval, max time.Duration, check func() (done bool, err error)) error {
	deadline := time.Now().Add(max)
	for {
		done, err := check()
		if done || err != nil {
			return err
		}
		if time.Now().After(deadline) {
			return Errf(Transient, "The network is still processing the media after %s.", max)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(interval):
		}
		// Most files are ready at once. For the rest, asking less and less
		// often saves the requests that publishing needs.
		if interval < time.Minute {
			interval = min(interval*3/2, time.Minute)
		}
	}
}
