// Package meta holds what the Instagram, Facebook and Threads adapters share:
// Graph API calls and errors, the container publishing flow, direct messages,
// and webhook signatures.
//
// Docs:
//   - https://developers.facebook.com/docs/graph-api/changelog (v27.0, November 2026)
//   - https://developers.facebook.com/docs/graph-api/guides/error-handling
//   - https://developers.facebook.com/docs/graph-api/overview/rate-limiting
//   - https://developers.facebook.com/docs/graph-api/reference/conversation
//   - https://developers.facebook.com/docs/graph-api/reference/message
//   - https://developers.facebook.com/documentation/instagram-platform/webhooks/setup
package meta

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/medpar/vocero/internal/social"
)

// Version of the Graph API used for Instagram and Facebook.
const Version = "v27.0"

// Console is where Meta developer apps are created.
const Console = "https://developers.facebook.com/apps/"

// API is one Graph host called with one account's token.
type API struct {
	Base   string // host and version, no trailing slash
	Token  string
	Faults Faults // what this network's own error codes mean
}

// Get reads path into out.
func (g API) Get(ctx context.Context, path string, q url.Values, out any) error {
	return g.Call(ctx, social.Request{URL: path, Query: q}, out)
}

// Post sends form to path.
func (g API) Post(ctx context.Context, path string, form url.Values, out any) error {
	return g.Call(ctx, social.Request{URL: path, Form: form}, out)
}

// Delete removes the object at path.
func (g API) Delete(ctx context.Context, path string) error {
	return g.Call(ctx, social.Request{Method: http.MethodDelete, URL: path}, nil)
}

// Call sends r as this account. r.URL may be a path or a full address.
func (g API) Call(ctx context.Context, r social.Request, out any) error {
	if strings.HasPrefix(r.URL, "/") {
		r.URL = g.Base + r.URL
	}
	if r.Header["Authorization"] == "" {
		r.Bearer = g.Token
	}
	_, err := social.Call(ctx, r, out, g.Faults.Read)
	return err
}

// Create posts form to path and returns the id of what it made. Creating
// things nobody asked for twice is worse than failing, so an unanswered call
// is not retried.
func (g API) Create(ctx context.Context, path string, form url.Values) (string, error) {
	var out struct {
		ID ID `json:"id"`
	}
	err := g.Call(ctx, social.Request{URL: path, Form: form, Publishes: true}, &out)
	return string(out.ID), err
}

// FirstComment writes p.FirstComment under the published post. The post is
// live by now, so a refusal is only a warning.
func (g API) FirstComment(ctx context.Context, p *social.Post, out *social.Published, story bool) error {
	if p.FirstComment == "" || p.State["comment"] != "" {
		return nil
	}
	if story {
		out.Warnings = append(out.Warnings, "Stories have no comments, so the first comment was left out.")
		return nil
	}
	var made struct {
		ID ID `json:"id"`
	}
	if err := g.Post(ctx, "/"+out.ID+"/comments", url.Values{"message": {p.FirstComment}}, &made); err != nil {
		out.Warnings = append(out.Warnings, "The first comment was not added. "+err.Error())
		return nil
	}
	return p.Save("comment", string(made.ID))
}

const maxPages = 20

// List walks an edge page by page until each returns false or it ends.
func List[T any](ctx context.Context, g API, path string, q url.Values, each func(T) bool) error {
	for range maxPages {
		var page struct {
			Data   []T `json:"data"`
			Paging struct {
				Cursors struct {
					After string `json:"after"`
				} `json:"cursors"`
				Next string `json:"next"`
			} `json:"paging"`
		}
		if err := g.Get(ctx, path, q, &page); err != nil {
			return err
		}
		for _, x := range page.Data {
			if !each(x) {
				return nil
			}
		}
		// Next carries the access token in its query, so only the cursor is used.
		if page.Paging.Next == "" || page.Paging.Cursors.After == "" {
			return nil
		}
		q.Set("after", page.Paging.Cursors.After)
	}
	return nil
}

// Each calls fn for every id and skips the ones Meta refuses: a deleted post
// must not hide the comments of the others. Errors that would hit every id,
// like a dead token or a rate limit, stop it.
func Each(ids []string, fn func(id string) error) error {
	for _, id := range ids {
		if err := fn(id); err != nil && !Refused(err) {
			return err
		}
	}
	return nil
}

// Granted reports whether the person accepted a permission when connecting.
// Accounts whose permissions are unknown pass.
func Granted(a *social.Account, scope string) bool {
	return len(a.Token.Scopes) == 0 || slices.Contains(a.Token.Scopes, scope)
}

// Renewed returns t with a fresh access token, keeping everything else.
func Renewed(t social.Token, access string, seconds int64) social.Token {
	t.Access, t.ExpiresAt = access, social.Expiry(seconds)
	return t
}

// ID is an object id. Meta sends most as strings and a few as numbers that do
// not fit a float64.
type ID string

// UnmarshalJSON implements json.Unmarshaler.
func (i *ID) UnmarshalJSON(b []byte) error {
	if s := strings.Trim(string(b), `"`); s != "null" {
		*i = ID(s)
	}
	return nil
}

// Time reads the date formats Meta mixes: ISO 8601 with a +0000 offset, and
// Unix seconds or milliseconds.
type Time struct{ time.Time }

// UnmarshalJSON implements json.Unmarshaler. A date it cannot read stays zero,
// so the comment or message it belongs to is not lost.
func (t *Time) UnmarshalJSON(b []byte) error {
	s := strings.Trim(string(b), `"`)
	if n, err := strconv.ParseInt(s, 10, 64); err == nil {
		if n > 1e11 {
			t.Time = time.UnixMilli(n).UTC()
		} else {
			t.Time = time.Unix(n, 0).UTC()
		}
		return nil
	}
	for _, layout := range []string{"2006-01-02T15:04:05-0700", time.RFC3339} {
		if at, err := time.Parse(layout, s); err == nil {
			t.Time = at.UTC()
			return nil
		}
	}
	return nil
}

// Insights is the answer of every insights edge.
type Insights struct {
	Data []struct {
		Name   string `json:"name"`
		Values []struct {
			Value json.RawMessage `json:"value"`
		} `json:"values"`
		Total *struct {
			Value json.RawMessage `json:"value"`
		} `json:"total_value"`
	} `json:"data"`
}

// Into copies the metrics Meta reported to out under Vocero's names. A metric
// with one value per day gives its latest day.
func (in Insights) Into(out social.Metrics, names map[string]string) {
	for _, d := range in.Data {
		var raw json.RawMessage
		switch {
		case d.Total != nil:
			raw = d.Total.Value
		case len(d.Values) > 0:
			raw = d.Values[len(d.Values)-1].Value
		}
		var n int64
		if name := names[d.Name]; name != "" && raw != nil && json.Unmarshal(raw, &n) == nil {
			out[name] = n
		}
	}
}

// Keys returns the metric names of a table as a query value.
func Keys(names map[string]string) string {
	keys := make([]string, 0, len(names))
	for k := range names {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return strings.Join(keys, ",")
}
