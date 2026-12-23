package app

import (
	"cmp"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/medpar/vocero/internal/netguard"
	"github.com/medpar/vocero/internal/social"
	"github.com/medpar/vocero/internal/store"
)

// OAuthError follows RFC 6749, so programs understand it.
type OAuthError struct {
	Code        string `json:"error"`
	Description string `json:"error_description"`
}

func (e *OAuthError) Error() string { return e.Description }

func oauthErr(code, text string) error { return &OAuthError{code, text} }

const (
	tokenLife = 24 * time.Hour
	codeLife  = 5 * time.Minute
)

// OAuthClient is a program that asks to use Vocero, such as Claude.
type OAuthClient struct {
	ID        string   `json:"client_id"`
	Name      string   `json:"client_name"`
	Redirects []string `json:"redirect_uris"`
}

func okRedirect(s string) bool {
	u, err := url.Parse(s)
	if err != nil || u.Fragment != "" || u.Scheme == "" {
		return false
	}
	switch u.Scheme {
	case "https":
		return u.Host != ""
	case "http": // only programs on the person's own computer
		h := u.Hostname()
		return h == "localhost" || h == "127.0.0.1" || h == "::1"
	case "javascript", "data", "file", "vbscript", "blob", "about":
		return false
	}
	return strings.Contains(u.Scheme, ".") || u.Host != "" // an app's own scheme, such as cursor://
}

// RegisterClient stores a client that cannot publish its own metadata (RFC 7591).
// Anyone may do this, so there is a limit per address, and of the programs that
// nobody gave access to only the latest are kept.
func (a *App) RegisterClient(ctx context.Context, c OAuthClient, from string) (*OAuthClient, error) {
	if !a.tries.take("register:"+from, 20, a.Now()) {
		return nil, oauthErr("temporarily_unavailable", "Too many apps were registered from this address. Wait 15 minutes.")
	}
	if len(c.Redirects) == 0 || len(c.Redirects) > 20 || slices.ContainsFunc(c.Redirects, func(r string) bool { return len(r) > 1000 || !okRedirect(r) }) {
		return nil, oauthErr("invalid_redirect_uri", "Send redirect_uris that use https, localhost or the app's own scheme.")
	}
	c.ID = store.ID("app")
	c.Name = social.Truncate(cmp.Or(strings.TrimSpace(c.Name), "An app"), 80)
	_, err := a.DB.W.ExecContext(ctx, "INSERT INTO oauth_clients VALUES (?, ?, ?, ?)", c.ID, c.Name, store.JSON(c.Redirects), a.now())
	if err == nil {
		_, err = a.DB.W.ExecContext(ctx, "DELETE FROM oauth_clients WHERE id IN (SELECT id FROM oauth_clients WHERE id NOT IN (SELECT client FROM api_keys) ORDER BY id DESC LIMIT -1 OFFSET 200)")
	}
	return &c, err
}

// client finds a client by id. An id that is a web address points at the
// client's own metadata document.
func (a *App) client(ctx context.Context, id string) (*OAuthClient, error) {
	if !strings.HasPrefix(id, "https://") {
		c := &OAuthClient{ID: id}
		var redirects string
		if a.DB.R.QueryRowContext(ctx, "SELECT name, redirects FROM oauth_clients WHERE id = ?", id).Scan(&c.Name, &redirects) != nil {
			return nil, oauthErr("invalid_client", "This app is not registered. Remove the connection in the app and add it again.")
		}
		store.Into(redirects, &c.Redirects)
		return c, nil
	}
	wrong := oauthErr("invalid_client", "The app's metadata document could not be read.")
	if u, err := url.Parse(id); err != nil || u.Path == "" || u.Path == "/" || u.User != nil || u.Fragment != "" {
		return nil, wrong
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, id, nil)
	if err != nil {
		return nil, wrong
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", social.UserAgent)
	res, err := netguard.Client(false).Do(req)
	if err != nil {
		return nil, wrong
	}
	defer res.Body.Close()
	var c OAuthClient
	if res.StatusCode != 200 || json.NewDecoder(io.LimitReader(res.Body, 64<<10)).Decode(&c) != nil || c.ID != id || len(c.Redirects) == 0 {
		return nil, wrong
	}
	c.Name = social.Truncate(cmp.Or(strings.TrimSpace(c.Name), "An app"), 80)
	return &c, nil
}

// Consent is an authorization request, checked and ready to show to a person.
type Consent struct {
	Client   string `json:"client"`
	Host     string `json:"host" doc:"Where the person is sent back to."`
	Access   string `json:"access" doc:"What the app asked for: read, write or full."`
	redirect string
	state    string
	id       string
	verifier string
}

// CheckConsent validates an authorization request.
func (a *App) CheckConsent(ctx context.Context, q url.Values) (*Consent, error) {
	c, err := a.client(ctx, q.Get("client_id"))
	if err != nil {
		return nil, bad("", "%s", err.Error())
	}
	back := q.Get("redirect_uri")
	if back == "" && len(c.Redirects) == 1 {
		back = c.Redirects[0]
	}
	if !okRedirect(back) || !slices.ContainsFunc(c.Redirects, func(r string) bool { return sameRedirect(r, back) }) {
		return nil, bad("", "%s asked to be sent to an address it did not register, so Vocero stopped the request.", c.Name)
	}
	if q.Get("response_type") != "code" || q.Get("code_challenge") == "" || q.Get("code_challenge_method") != "S256" {
		return nil, bad("", "%s sent a request without PKCE, which Vocero requires.", c.Name)
	}
	if r := q.Get("resource"); r != "" && !strings.HasPrefix(strings.ToLower(r)+"/", strings.ToLower(a.URL)+"/") {
		return nil, bad("", "%s asked for access to a different server.", c.Name)
	}
	u, _ := url.Parse(back)
	out := &Consent{Client: c.Name, Host: cmp.Or(u.Host, u.Scheme), Access: "write", redirect: back, state: q.Get("state"), id: c.ID, verifier: q.Get("code_challenge")}
	asked := strings.Fields(q.Get("scope"))
	if slices.Contains(asked, "full") {
		out.Access = "full"
	} else if slices.Contains(asked, "read") && !slices.Contains(asked, "write") {
		out.Access = "read"
	}
	return out, nil
}

// sameRedirect compares addresses. Programs on this computer may use any port (RFC 8252).
func sameRedirect(known, got string) bool {
	if known == got {
		return true
	}
	k, err1 := url.Parse(known)
	g, err2 := url.Parse(got)
	if err1 != nil || err2 != nil || k.Scheme != "http" || g.Scheme != "http" {
		return false
	}
	return k.Hostname() == g.Hostname() && k.Path == g.Path && k.RawQuery == g.RawQuery
}

// ConsentAnswer is what the person decided.
type ConsentAnswer struct {
	Query    string   `json:"query" doc:"The query of the authorization request."`
	Approve  bool     `json:"approve"`
	Access   string   `json:"access"`
	Review   bool     `json:"review"`
	Profiles []string `json:"profiles,omitempty"`
}

type grant struct {
	Client, Redirect, Challenge, Name, Access, User string
	Review                                          bool
	Profiles                                        []string
}

// AnswerConsent returns where to send the person next.
func (a *App) AnswerConsent(ctx context.Context, in ConsentAnswer) (string, error) {
	q, err := url.ParseQuery(in.Query)
	if err != nil {
		return "", bad("", "This request is not valid.")
	}
	c, err := a.CheckConsent(ctx, q)
	if err != nil {
		return "", err
	}
	back, _ := url.Parse(c.redirect)
	v := back.Query()
	v.Set("iss", a.URL)
	if c.state != "" {
		v.Set("state", c.state)
	}
	if !in.Approve {
		v.Set("error", "access_denied")
		back.RawQuery = v.Encode()
		return back.String(), nil
	}
	k := &Key{Access: cmp.Or(in.Access, c.Access)}
	if err := a.applyKey(ctx, k, KeyInput{Access: &k.Access, Profiles: &in.Profiles}); err != nil {
		return "", err
	}
	code := store.Secret()
	g := grant{Client: c.id, Redirect: c.redirect, Challenge: c.verifier, Name: c.Client, Access: k.Access, User: Who(ctx).User, Review: in.Review, Profiles: in.Profiles}
	if _, err := a.DB.W.ExecContext(ctx, "INSERT INTO oauth_codes VALUES (?, ?, ?)", store.Hash(code), store.JSON(g), a.now()+codeLife.Milliseconds()); err != nil {
		return "", err
	}
	a.note(ctx, "let an app in", c.id, c.Client)
	v.Set("code", code)
	back.RawQuery = v.Encode()
	return back.String(), nil
}

// Tokens is the answer of the token endpoint.
type Tokens struct {
	Access  string `json:"access_token"`
	Type    string `json:"token_type"`
	Expires int    `json:"expires_in"`
	Refresh string `json:"refresh_token"`
	Scope   string `json:"scope"`
}

// Token exchanges a code or a refresh token.
func (a *App) Token(ctx context.Context, f url.Values) (*Tokens, error) {
	out := &Tokens{Access: "voc_" + store.Secret(), Type: "Bearer", Expires: int(tokenLife.Seconds()), Refresh: "vor_" + store.Secret()}
	until := a.now() + tokenLife.Milliseconds()
	switch f.Get("grant_type") {
	case "authorization_code":
		var raw string
		err := a.DB.W.QueryRowContext(ctx, "DELETE FROM oauth_codes WHERE hash = ? AND expires_at > ? RETURNING data", store.Hash(f.Get("code")), a.now()).Scan(&raw)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, oauthErr("invalid_grant", "The code expired or was already used.")
		}
		if err != nil {
			return nil, err
		}
		var g grant
		store.Into(raw, &g)
		sum := sha256.Sum256([]byte(f.Get("code_verifier")))
		if g.Client != f.Get("client_id") || g.Redirect != cmp.Or(f.Get("redirect_uri"), g.Redirect) || base64.RawURLEncoding.EncodeToString(sum[:]) != g.Challenge {
			return nil, oauthErr("invalid_grant", "The code does not match this request.")
		}
		_, err = a.DB.W.ExecContext(ctx, `INSERT INTO api_keys (id, name, hint, hash, access, review, profiles, kind, user_id, client, refresh, expires_at, created_at) VALUES (?, ?, '', ?, ?, ?, ?, 'app', ?, ?, ?, ?, ?)`,
			store.ID("key"), g.Name, store.Hash(out.Access), g.Access, g.Review, store.JSON(g.Profiles), g.User, g.Client, store.Hash(out.Refresh), until, a.now())
		out.Scope = g.Access
		return out, err
	case "refresh_token":
		// Each refresh token works once.
		err := a.DB.W.QueryRowContext(ctx, "UPDATE api_keys SET hash = ?, refresh = ?, expires_at = ? WHERE kind = 'app' AND refresh = ? AND client = ? RETURNING access",
			store.Hash(out.Access), store.Hash(out.Refresh), until, store.Hash(f.Get("refresh_token")), f.Get("client_id")).Scan(&out.Scope)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, oauthErr("invalid_grant", "The connection was revoked. Connect again.")
		}
		return out, err
	}
	return nil, oauthErr("unsupported_grant_type", "Use authorization_code or refresh_token.")
}

// PendingPick returns the accounts a person can choose from after giving permission.
func (a *App) PendingPick(ctx context.Context, state string) (*ConnectPick, error) {
	platform, profile, _, pd, err := a.pending(ctx, state)
	if err != nil {
		return nil, err
	}
	if x := Who(ctx); x.Kind != "guest" && !x.Sees(profile) {
		return nil, missing("connection request")
	}
	out := &ConnectPick{State: state, Platform: platform, Options: []social.Choice{}}
	for _, f := range pd.Found {
		out.Options = append(out.Options, f.choice())
	}
	return out, nil
}

func (f found) choice() social.Choice {
	label := cmp.Or(f.Name, f.Username, f.ExternalID)
	if f.Username != "" && f.Username != label {
		label += " (" + f.Username + ")"
	}
	return social.Choice{Value: f.ExternalID, Label: label}
}

// Settings are the switches of the whole workspace.
type Settings struct {
	Name      string `json:"name" doc:"Name of the workspace."`
	MediaDays int    `json:"mediaDays" doc:"Delete files of published posts after this many days. 0 keeps them."`
}

// SettingsInput changes settings.
type SettingsInput struct {
	Name      *string `json:"name,omitempty"`
	MediaDays *int    `json:"mediaDays,omitempty"`
}

// GetSettings returns the workspace settings.
func (a *App) GetSettings(context.Context) (*Settings, error) {
	var days int
	store.Into(a.Setting("media_days", "0"), &days)
	return &Settings{Name: a.Setting("name", "Vocero"), MediaDays: days}, nil
}

// SaveSettings changes the workspace settings.
func (a *App) SaveSettings(ctx context.Context, in SettingsInput) (*Settings, error) {
	if in.Name != nil {
		if err := a.SetSetting(ctx, "name", social.Truncate(strings.TrimSpace(*in.Name), 60)); err != nil {
			return nil, err
		}
	}
	if in.MediaDays != nil {
		if *in.MediaDays < 0 {
			return nil, bad("mediaDays", "The number of days cannot be negative.")
		}
		if err := a.SetSetting(ctx, "media_days", itoa(int64(*in.MediaDays))); err != nil {
			return nil, err
		}
	}
	return a.GetSettings(ctx)
}

// Overview is what the app shows around every page.
type Overview struct {
	Me       *Actor         `json:"me"`
	Settings *Settings      `json:"settings"`
	Version  string         `json:"version"`
	Posts    map[string]int `json:"posts" doc:"Number of posts by status."`
	Unread   map[string]int `json:"unread" doc:"Conversations with something new, by kind."`
	Broken   int            `json:"accountsToReconnect"`
	Accounts int            `json:"accounts"`
	Public   bool           `json:"public" doc:"Whether networks can reach this server over HTTPS."`
}

// ProfileOnly narrows a request to one profile.
type ProfileOnly struct {
	Profile string `query:"profileId"`
}

// GetOverview says who you are and what needs attention.
func (a *App) GetOverview(ctx context.Context, q ProfileOnly) (*Overview, error) {
	out := &Overview{Me: Who(ctx), Version: a.Version, Public: a.Public()}
	out.Settings, _ = a.GetSettings(ctx)
	var err error
	if out.Posts, err = a.PostCounts(ctx, q.Profile); err != nil {
		return nil, err
	}
	if out.Unread, err = a.Unread(ctx, q.Profile); err != nil {
		return nil, err
	}
	list, err := a.ListAccounts(ctx, AccountQuery{Profile: q.Profile})
	for _, x := range list {
		out.Accounts++
		if x.Status == "reconnect" {
			out.Broken++
		}
	}
	return out, err
}
