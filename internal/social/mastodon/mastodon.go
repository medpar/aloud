// Package mastodon connects accounts on any Mastodon server, through its
// consent screen or with an access token the user made there.
//
// Documentation this was written from (December 2026, Mastodon 4.5 and 5.0):
//
//	https://docs.joinmastodon.org/methods/apps/, /methods/oauth/, /api/oauth-scopes/
//	https://docs.joinmastodon.org/methods/statuses/, /methods/media/
//	https://docs.joinmastodon.org/methods/notifications/, /methods/conversations/
//	https://docs.joinmastodon.org/methods/accounts/, /methods/search/, /methods/instance/
//	https://docs.joinmastodon.org/api/rate-limits/, /api/guidelines/
package mastodon

import (
	"context"
	"encoding/json"
	"errors"
	"html"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/medpar/vocero/internal/social"
)

func init() { social.Register(&provider{pending: map[string]registration{}}) }

// provider remembers the app it registered for each consent screen that is
// open right now. Mastodon has no central developer console: every program
// registers itself on every server.
type provider struct {
	mu      sync.Mutex
	pending map[string]registration // by OAuth state
}

type registration struct {
	server, id, secret string
	at                 time.Time
}

// scopes is the least that covers what this package does.
const scopes = "read:accounts read:follows read:notifications read:search read:statuses " +
	"write:bookmarks write:favourites write:follows write:media write:statuses"

func (*provider) Info() social.Info {
	return social.Info{
		ID:   "mastodon",
		Name: "Mastodon",
		Auth: "oauth",
		Connect: []social.Field{
			{Key: "server", Label: "Server", Type: "string", Required: true, Help: "For example mastodon.social"},
			{Key: "access_token", Label: "Access token", Type: "secret", Help: "Leave empty to sign in on your server. Fill it in only if you made a token there yourself"},
		},
		Limits: social.Limits{
			Text: 500, TextUnit: social.Mastodon,
			Images: 4, Videos: 1, MaxMedia: 4,
			ImageTypes: []string{"image/jpeg", "image/png", "image/gif", "image/webp"},
			ImageBytes: 16_777_216, ImagePixels: 5760, // the server caps width × height at 5760²
			VideoTypes: []string{"video/mp4", "video/webm", "video/quicktime"}, VideoBytes: 103_809_024,
			Thread: 50,
		},
		Options: []social.Field{
			{Key: "visibility", Label: "Who can see it", Type: "select", Default: "public", Values: []social.Choice{
				{Value: "public", Label: "Everyone"},
				{Value: "unlisted", Label: "Everyone, but not in public timelines"},
				{Value: "private", Label: "Followers only"},
				{Value: "direct", Label: "Only people mentioned"},
			}},
			{Key: "spoiler_text", Label: "Content warning", Type: "string", Help: "Shown first. People click to see the post"},
			{Key: "sensitive", Label: "Hide media behind a warning", Type: "bool"},
			{Key: "language", Label: "Language", Type: "string", Max: 3, Help: "Language code such as en or es"},
			{Key: "quote", Label: "Quote a post", Type: "string", Help: "Link to the post. Needs Mastodon 4.5 or newer"},
			{Key: "quote_policy", Label: "Who can quote it", Type: "select", Values: []social.Choice{
				{Value: "public", Label: "Everyone"},
				{Value: "followers", Label: "Followers"},
				{Value: "nobody", Label: "Nobody"},
			}},
			{Key: "poll_options", Label: "Poll answers", Type: "strings", Max: 4, Help: "Two to four answers of up to 50 characters. A poll cannot have media"},
			{Key: "poll_hours", Label: "Poll length in hours", Type: "number", Default: 24},
			{Key: "poll_multiple", Label: "Allow several answers", Type: "bool"},
			{Key: "poll_hide_totals", Label: "Hide results until the poll ends", Type: "bool"},
		},
		Setup: []string{
			"Enter your server, for example mastodon.social, and choose Connect.",
			"Sign in on your server and choose Authorize.",
			"If the consent screen cannot return here, open Preferences, then Development, then New application on your server instead.",
			"Give it a name, keep read and write ticked, save it, open it and copy \"Your access token\".",
			"Enter that token here together with the server.",
		},
		SetupURL: "https://joinmastodon.org/servers",
		Notes: []string{
			"Posting is free and needs no approval.",
			"Each server sets its own text limit. The usual limit is 500 characters, and links always count as 23.",
			"Mastodon does not report views or impressions.",
		},
	}
}

// Login connects with a token the user made. Without one, the server address
// is all the consent screen needs.
func (*provider) Login(ctx context.Context, f map[string]string) ([]social.Account, error) {
	server, err := serverURL(f["server"])
	if err != nil {
		return nil, err
	}
	token := strings.TrimSpace(f["access_token"])
	if token == "" {
		return nil, social.UseOAuth
	}
	return connect(ctx, server, social.Token{Access: token})
}

// serverURL accepts "mastodon.social", a link to it, or "@anna@mastodon.social".
func serverURL(s string) (string, error) {
	s = strings.TrimSpace(s)
	if i := strings.LastIndex(s, "@"); i > 0 && !strings.Contains(s, "://") {
		s = s[i+1:]
	}
	if !strings.Contains(s, "://") {
		s = "https://" + s
	}
	u, err := url.Parse(s)
	if err != nil || u.Scheme != "https" || !strings.Contains(u.Hostname(), ".") {
		return "", social.Errf(social.Invalid, "That is not a Mastodon server.").WithFix("Enter an address such as mastodon.social.")
	}
	return "https://" + strings.ToLower(u.Host), nil
}

func (p *provider) AuthURL(ctx context.Context, r social.AuthRequest) (string, error) {
	server, err := serverURL(r.Params["server"])
	if err != nil {
		return "", err
	}
	var app struct {
		ID     string `json:"client_id"`
		Secret string `json:"client_secret"`
	}
	_, err = social.Call(ctx, social.Request{URL: server + "/api/v1/apps", Form: url.Values{
		"client_name": {"Vocero"}, "redirect_uris": {r.Redirect}, "scopes": {scopes},
	}}, &app, readError)
	if err != nil {
		return "", err
	}
	if app.ID == "" {
		return "", social.Errf(social.Invalid, "%s does not look like a Mastodon server.", server)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for k, v := range p.pending {
		if time.Since(v.at) > time.Hour {
			delete(p.pending, k)
		}
	}
	p.pending[r.State] = registration{server, app.ID, app.Secret, time.Now()}
	return server + "/oauth/authorize?" + url.Values{
		"response_type": {"code"}, "client_id": {app.ID}, "redirect_uri": {r.Redirect}, "scope": {scopes}, "state": {r.State},
		"code_challenge": {social.Challenge(r.Verifier)}, "code_challenge_method": {"S256"},
	}.Encode(), nil
}

func (p *provider) Exchange(ctx context.Context, r social.AuthRequest, callback url.Values) ([]social.Account, error) {
	if e := callback.Get("error"); e != "" {
		if e == "access_denied" {
			return nil, social.Errf(social.Invalid, "You did not authorize Vocero on your server.").WithFix("Connect again and choose Authorize.")
		}
		return nil, social.Errf(social.Invalid, "Your server refused the sign in: %s.", strings.TrimRight(first(callback.Get("error_description"), e), "."))
	}
	state := first(r.State, callback.Get("state"))
	p.mu.Lock()
	app, ok := p.pending[state]
	delete(p.pending, state)
	p.mu.Unlock()
	if !ok {
		return nil, social.Errf(social.Invalid, "This sign in took too long or Vocero restarted in between.").WithFix("Connect the account again.")
	}
	var t struct {
		Access string `json:"access_token"`
		Scope  string `json:"scope"`
	}
	_, err := social.Call(ctx, social.Request{URL: app.server + "/oauth/token", Form: url.Values{
		"grant_type": {"authorization_code"}, "code": {callback.Get("code")}, "redirect_uri": {r.Redirect},
		"client_id": {app.id}, "client_secret": {app.secret}, "code_verifier": {r.Verifier},
	}}, &t, readError)
	if err != nil {
		return nil, err
	}
	return connect(ctx, app.server, social.Token{Access: t.Access, Scopes: strings.Fields(t.Scope)})
}

// connect reads who the token belongs to and what the server allows.
func connect(ctx context.Context, server string, t social.Token) ([]social.Account, error) {
	a := social.Account{Platform: "mastodon", Token: t, Meta: map[string]string{"server": server}}
	me, err := verify(ctx, &a)
	if err != nil {
		return nil, err
	}
	host := strings.TrimPrefix(server, "https://")
	a.ExternalID, a.Meta["id"] = me.ID+"@"+host, me.ID // ids repeat across servers
	a.Username, a.Name = me.Acct+"@"+host, first(me.DisplayName, me.Username)
	a.Avatar, a.URL = me.Avatar, me.URL
	var in struct {
		Configuration struct {
			Statuses struct {
				MaxCharacters int `json:"max_characters"`
			} `json:"statuses"`
		} `json:"configuration"`
	}
	// Servers older than 4.0 do not have this; the usual limit applies there.
	if err := get(ctx, &a, "/api/v2/instance", nil, &in); err == nil && in.Configuration.Statuses.MaxCharacters > 0 {
		a.Meta["text_limit"] = strconv.Itoa(in.Configuration.Statuses.MaxCharacters)
	}
	return []social.Account{a}, nil
}

type account struct {
	ID             string `json:"id"`
	Username       string `json:"username"`
	Acct           string `json:"acct"` // with the server, unless it is this one
	DisplayName    string `json:"display_name"`
	Avatar         string `json:"avatar"`
	URL            string `json:"url"`
	FollowersCount *int64 `json:"followers_count"`
	FollowingCount *int64 `json:"following_count"`
	StatusesCount  *int64 `json:"statuses_count"`
}

func (a account) person() social.Person {
	return social.Person{ID: a.ID, Name: first(a.DisplayName, a.Username), Username: a.Acct, Avatar: a.Avatar, URL: a.URL}
}

type status struct {
	ID          string    `json:"id"`
	CreatedAt   time.Time `json:"created_at"`
	ReplyTo     string    `json:"in_reply_to_id"`
	Visibility  string    `json:"visibility"`
	Sensitive   bool      `json:"sensitive"`
	Language    string    `json:"language"`
	URL         string    `json:"url"`
	URI         string    `json:"uri"`
	Content     string    `json:"content"` // HTML
	Account     account   `json:"account"`
	Replies     int64     `json:"replies_count"`
	Reblogs     int64     `json:"reblogs_count"`
	Favourites  int64     `json:"favourites_count"`
	Quotes      int64     `json:"quotes_count"`
	Attachments []struct {
		ID      string `json:"id"`
		Type    string `json:"type"`
		URL     string `json:"url"`
		Preview string `json:"preview_url"`
	} `json:"media_attachments"`
	Poll *struct {
		ExpiresAt time.Time `json:"expires_at"`
		Expired   bool      `json:"expired"`
		Multiple  bool      `json:"multiple"`
		Options   []struct {
			Title string `json:"title"`
		} `json:"options"`
	} `json:"poll"`
}

func (s status) metrics() social.Metrics {
	return social.Metrics{social.Likes: s.Favourites, social.Comments: s.Replies, social.Shares: s.Reblogs + s.Quotes}
}

func verify(ctx context.Context, a *social.Account) (account, error) {
	var me account
	err := get(ctx, a, "/api/v1/accounts/verify_credentials", nil, &me)
	return me, err
}

func call(ctx context.Context, a *social.Account, r social.Request, out any) (*social.Response, error) {
	r.URL, r.Bearer = a.Meta["server"]+r.URL, a.Token.Access
	return social.Call(ctx, r, out, readError)
}

func get(ctx context.Context, a *social.Account, path string, q url.Values, out any) error {
	_, err := call(ctx, a, social.Request{URL: path, Query: q}, out)
	return err
}

func send(ctx context.Context, a *social.Account, path string, out any) error {
	_, err := call(ctx, a, social.Request{Method: http.MethodPost, URL: path}, out)
	return err
}

// next returns the query of the next page. Ids used for paging are not always
// the ids in the answer, so the Link header is the only reliable source.
func next(r *social.Response) url.Values {
	for _, l := range strings.Split(r.Header.Get("Link"), ",") {
		target, rest, ok := strings.Cut(strings.TrimSpace(l), ">")
		if !ok || !strings.Contains(rest, `rel="next"`) {
			continue
		}
		if u, err := url.Parse(strings.TrimPrefix(target, "<")); err == nil {
			return u.Query()
		}
	}
	return nil
}

var (
	breaks = regexp.MustCompile(`(?i)<br\s*/?>`)
	paras  = regexp.MustCompile(`(?i)</p>\s*<p[^>]*>`)
	tags   = regexp.MustCompile(`<[^>]*>`)
)

// plain turns the HTML of a post back into text.
func plain(s string) string {
	s = paras.ReplaceAllString(breaks.ReplaceAllString(s, "\n"), "\n\n")
	return strings.TrimSpace(html.UnescapeString(tags.ReplaceAllString(s, "")))
}

func first(s ...string) string {
	for _, v := range s {
		if v != "" {
			return v
		}
	}
	return ""
}

func gone(err error) bool {
	var e *social.Error
	return errors.As(err, &e) && e.Status == http.StatusNotFound
}

func readError(r *social.Response, e *social.Error) {
	var b struct {
		Error       string `json:"error"`
		Description string `json:"error_description"`
	}
	json.Unmarshal(r.Body, &b)
	why := strings.TrimRight(first(b.Description, b.Error), ".")
	switch r.Status {
	case http.StatusUnauthorized:
		e.Message = "Your Mastodon server no longer accepts this connection."
		e.Fix = "Reconnect the account."
	case http.StatusForbidden:
		e.Message = "Your Mastodon server refused this: " + first(why, "not allowed") + "."
		// A missing scope or a locked account blocks everything until the
		// person acts; anything else is about this one request.
		low := strings.ToLower(why)
		if strings.Contains(low, "scope") {
			e.Kind, e.Fix = social.Auth, "Reconnect the account. If you use your own access token, make one with read and write."
		} else if strings.Contains(low, "your login") {
			e.Kind, e.Fix = social.Auth, "Sign in on your server to see what it needs."
		}
	case http.StatusNotFound:
		e.Message = "Your Mastodon server could not find that. It may have been deleted."
	case http.StatusTooManyRequests:
		e.Message = "Your Mastodon server is rate limiting this account."
		if t, err := time.Parse(time.RFC3339, r.Header.Get("X-RateLimit-Reset")); err == nil && e.RetryAfter == 0 {
			e.RetryAfter = max(time.Until(t), 0)
		}
	default:
		if e.Kind == social.Invalid && why != "" {
			e.Message = "Your Mastodon server refused this: " + why + "."
		}
	}
}
