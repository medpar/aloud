// Package bluesky connects accounts on Bluesky and any other AT Protocol host
// with a handle and an app password.
//
// Documentation this was written from (December 2026):
//
//	https://docs.bsky.app/docs/api-directory (hosts, proxying)
//	https://docs.bsky.app/docs/about-bluesky-content/posts
//	https://docs.bsky.app/docs/about-bluesky-content/post-richtext
//	https://docs.bsky.app/docs/about-bluesky-content/video
//	https://docs.bsky.app/docs/about-bluesky-content/thread-gates
//	https://docs.bsky.app/docs/rate-limits
//	https://github.com/bluesky-social/bsky/tree/main/lexicons (app.bsky.*, chat.bsky.*)
//	https://github.com/bluesky-social/atproto/tree/main/lexicons (com.atproto.*)
//	https://atproto.com/specs/tid, /specs/did, /specs/handle
package bluesky

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/medpar/vocero/internal/social"
)

const (
	entryway  = "https://bsky.social"             // logs in every account Bluesky hosts
	publicAPI = "https://public.api.bsky.app"     // resolves handles without a login
	plcURL    = "https://plc.directory"           // DID documents
	videoURL  = "https://video.bsky.app"          // video processing
	chatProxy = "did:web:api.bsky.chat#bsky_chat" // where the PDS forwards DM calls

	postType = "app.bsky.feed.post"
)

func init() { social.Register(provider{}) }

type provider struct{}

func (provider) Info() social.Info {
	return social.Info{
		ID:   "bluesky",
		Name: "Bluesky",
		Auth: "credentials",
		Connect: []social.Field{
			{Key: "handle", Label: "Handle", Type: "string", Required: true, Help: "For example anna.bsky.social"},
			{Key: "app_password", Label: "App password", Type: "secret", Required: true, Help: "Not your normal password. It looks like xxxx-xxxx-xxxx-xxxx"},
			{Key: "pds", Label: "Server URL", Type: "string", Help: "Leave empty. Vocero finds your server from your handle"},
		},
		Limits: social.Limits{
			Text: 300, TextUnit: social.Graphemes,
			Images: 10, Videos: 1, MaxMedia: 10,
			ImageTypes: []string{"image/jpeg", "image/png", "image/webp", "image/gif"},
			ImageBytes: 2_000_000, ImagePixels: 4000,
			VideoTypes: []string{"video/mp4"}, VideoBytes: 300_000_000, MaxVideoSecs: 600,
			Thread: 50,
		},
		Options: []social.Field{
			{Key: "langs", Label: "Post languages", Type: "strings", Max: 3, Help: "Language codes such as en or es"},
			{Key: "replies", Label: "Who can reply", Type: "select", Default: "everyone", Values: []social.Choice{
				{Value: "everyone", Label: "Everyone"},
				{Value: "following", Label: "People you follow"},
				{Value: "followers", Label: "Your followers"},
				{Value: "mentioned", Label: "People you mention"},
				{Value: "nobody", Label: "Nobody"},
			}, Help: "The API also accepts a list, for example [\"mentioned\", \"following\"]"},
			{Key: "allow_quotes", Label: "Allow quote posts", Type: "bool", Default: true},
			{Key: "quote", Label: "Quote a post", Type: "string", Help: "Link to a Bluesky post"},
			{Key: "link_card", Label: "Show a preview card for the first link", Type: "bool", Default: true},
			{Key: "content_warning", Label: "Content warning", Type: "select", Values: []social.Choice{
				{Value: "sexual", Label: "Suggestive"},
				{Value: "nudity", Label: "Nudity"},
				{Value: "porn", Label: "Adult content"},
				{Value: "graphic-media", Label: "Graphic media"},
			}},
			{Key: "tags", Label: "Hidden hashtags", Type: "strings", Max: 8, Help: "Help people find the post without showing in the text"},
		},
		Setup: []string{
			"In Bluesky, open Settings, then Privacy and security, then App passwords.",
			"Choose Add app password and give it a name such as Vocero.",
			"Tick \"Allow access to your direct messages\" if you want to read and answer messages here.",
			"Copy the password now, because Bluesky shows it only once.",
			"Enter your handle and that app password here.",
		},
		SetupURL: "https://bsky.app/settings/app-passwords",
		Notes: []string{
			"Posting is free and needs no approval.",
			"Bluesky only accepts video from accounts with a verified email address.",
			"Bluesky allows one text edit per post, within five minutes of publishing. This is still a beta feature.",
		},
	}
}

// Login finds the server that hosts the account and opens a session there.
func (provider) Login(ctx context.Context, f map[string]string) ([]social.Account, error) {
	id := strings.TrimPrefix(strings.TrimSpace(f["handle"]), "@")
	id = strings.TrimSuffix(strings.TrimPrefix(id, "https://bsky.app/profile/"), "/")
	password := strings.TrimSpace(f["app_password"])
	if id == "" || password == "" {
		return nil, social.Errf(social.Invalid, "Enter your Bluesky handle and an app password.")
	}
	host := strings.TrimRight(strings.TrimSpace(f["pds"]), "/")
	if host != "" && !strings.Contains(host, "://") {
		host = "https://" + host
	}
	if host == "" {
		var err error
		if host, err = findHost(ctx, id); err != nil {
			return nil, err
		}
	}
	if !strings.HasPrefix(host, "https://") {
		return nil, social.Errf(social.Invalid, "The server URL must start with https://.")
	}
	s, err := openSession(ctx, host, id, password)
	if err != nil {
		return nil, err
	}
	a := social.Account{
		Platform: "bluesky", ExternalID: s.DID, Username: s.Handle, Name: s.Handle,
		URL:  "https://bsky.app/profile/" + s.Handle,
		Meta: map[string]string{"pds": host},
	}
	if pds := s.DidDoc.pds(); pds != "" {
		a.Meta["pds"] = pds
	}
	a.Token = s.token(password)
	if p, err := profileOf(ctx, &a, s.DID); err == nil {
		a.Avatar = p.Avatar
		if p.DisplayName != "" {
			a.Name = p.DisplayName
		}
	}
	return []social.Account{a}, nil
}

// Refresh rotates both tokens. The refresh token works once, so if an earlier
// answer was lost the app password opens a new session instead.
func (provider) Refresh(ctx context.Context, a *social.Account) (social.Token, error) {
	password := a.Token.Extra["password"]
	var s session
	_, err := social.Call(ctx, social.Request{
		Method: http.MethodPost, URL: xrpc(a, "com.atproto.server.refreshSession"), Bearer: a.Token.Refresh,
	}, &s, readError)
	if err == nil {
		return s.token(password), nil
	}
	if social.KindOf(err) != social.Auth || password == "" {
		return social.Token{}, err
	}
	again, err := openSession(ctx, a.Meta["pds"], a.ExternalID, password)
	if err != nil {
		return social.Token{}, err
	}
	return again.token(password), nil
}

type session struct {
	AccessJwt  string `json:"accessJwt"`
	RefreshJwt string `json:"refreshJwt"`
	Handle     string `json:"handle"`
	DID        string `json:"did"`
	DidDoc     didDoc `json:"didDoc"`
}

func (s session) token(password string) social.Token {
	exp, scope := claims(s.AccessJwt)
	return social.Token{
		Access: s.AccessJwt, Refresh: s.RefreshJwt, ExpiresAt: exp, Scopes: []string{scope},
		Extra: map[string]string{"password": password},
	}
}

func openSession(ctx context.Context, host, id, password string) (session, error) {
	// Bluesky's own servers leave logins to one shared entry point.
	if u, err := url.Parse(host); err == nil && strings.HasSuffix(u.Hostname(), ".host.bsky.network") {
		host = entryway
	}
	var s session
	_, err := social.Call(ctx, social.Request{
		URL:  host + "/xrpc/com.atproto.server.createSession",
		JSON: map[string]string{"identifier": id, "password": password},
	}, &s, readError)
	return s, err
}

// didDoc is the part of a DID document that names the account's server.
type didDoc struct {
	Service []struct {
		ID       string `json:"id"`
		Endpoint any    `json:"serviceEndpoint"`
	} `json:"service"`
}

func (d didDoc) pds() string {
	for _, s := range d.Service {
		if strings.HasSuffix(s.ID, "#atproto_pds") {
			u, _ := s.Endpoint.(string)
			return strings.TrimRight(u, "/")
		}
	}
	return ""
}

// findHost follows handle, then DID, then DID document, which is how every AT
// Protocol account says where it lives. An email address cannot be looked up,
// so it goes to Bluesky's entry point.
func findHost(ctx context.Context, id string) (string, error) {
	if strings.Contains(id, "@") {
		return entryway, nil
	}
	did := id
	if !strings.HasPrefix(id, "did:") {
		if !strings.Contains(id, ".") {
			return "", social.Errf(social.Invalid, "%q is not a full handle.", id).WithFix("Use the whole handle, for example " + id + ".bsky.social.")
		}
		var err error
		if did, err = resolveHandle(ctx, publicAPI, "", id); err != nil {
			if social.KindOf(err) == social.Invalid {
				return "", social.Errf(social.Invalid, "No Bluesky account has the handle %s.", id).WithFix("Check the spelling, including the part after the first dot.")
			}
			return "", err
		}
	}
	doc := plcURL + "/" + did
	if web, ok := strings.CutPrefix(did, "did:web:"); ok {
		host, err := url.PathUnescape(web)
		if err != nil {
			return "", social.Errf(social.Invalid, "%q is not a valid account identifier.", did)
		}
		doc = "https://" + host + "/.well-known/did.json"
	}
	var d didDoc
	if _, err := social.Call(ctx, social.Request{URL: doc}, &d, nil); err != nil {
		return "", err
	}
	if d.pds() == "" {
		return "", social.Errf(social.Invalid, "The account %s does not say which server hosts it.", id).WithFix("Enter the server URL by hand.")
	}
	return d.pds(), nil
}

func resolveHandle(ctx context.Context, host, token, handle string) (string, error) {
	var out struct {
		DID string `json:"did"`
	}
	_, err := social.Call(ctx, social.Request{
		URL: host + "/xrpc/com.atproto.identity.resolveHandle", Bearer: token, Query: url.Values{"handle": {handle}},
	}, &out, readError)
	return out.DID, err
}

// claims reads the expiry and scope of a session token without verifying it:
// the token comes straight from the server that will check it.
func claims(jwt string) (exp time.Time, scope string) {
	parts := strings.Split(jwt, ".")
	if len(parts) != 3 {
		return time.Time{}, ""
	}
	b, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(parts[1], "="))
	if err != nil {
		return time.Time{}, ""
	}
	var c struct {
		Exp   int64  `json:"exp"`
		Scope string `json:"scope"`
	}
	if json.Unmarshal(b, &c) != nil || c.Exp == 0 {
		return time.Time{}, c.Scope
	}
	return time.Unix(c.Exp, 0).UTC(), c.Scope
}

func xrpc(a *social.Account, method string) string { return a.Meta["pds"] + "/xrpc/" + method }

// get and post call the account's server, which forwards app.bsky.* methods to
// Bluesky by itself.
func get(ctx context.Context, a *social.Account, method string, q url.Values, out any) error {
	_, err := social.Call(ctx, social.Request{URL: xrpc(a, method), Query: q, Bearer: a.Token.Access}, out, readError)
	return err
}

func post(ctx context.Context, a *social.Account, method string, in, out any) error {
	_, err := social.Call(ctx, social.Request{URL: xrpc(a, method), JSON: in, Bearer: a.Token.Access}, out, readError)
	return err
}

// readError maps XRPC error names. They come with status 400 even when the
// session is the problem.
func readError(r *social.Response, e *social.Error) {
	var b struct {
		Error   string `json:"error"`
		Message string `json:"message"`
	}
	if json.Unmarshal(r.Body, &b) != nil || b.Error == "" {
		return
	}
	e.Code = b.Error
	const reconnect = "Reconnect the account with a new app password."
	switch b.Error {
	case "AuthenticationRequired":
		e.Kind, e.Message = social.Auth, "Bluesky did not accept the handle or the app password."
		e.Fix = "Create a new app password and try again."
	case "AuthFactorTokenRequired":
		e.Kind, e.Message = social.Auth, "This account asks for an email code when it signs in with its main password."
		e.Fix = "Use an app password instead."
	case "ExpiredToken", "InvalidToken", "AuthMissing":
		e.Kind, e.Message, e.Fix = social.Auth, "The Bluesky session has ended.", reconnect
	case "AccountTakedown", "AccountDeactivated", "AccountSuspended":
		e.Kind, e.Message, e.Fix = social.Auth, "Bluesky says this account is suspended or deactivated.", "Open Bluesky and check the account."
	case "RateLimitExceeded":
		e.Kind, e.Message = social.RateLimit, "Bluesky is rate limiting this account."
		if n, err := strconv.ParseInt(r.Header.Get("RateLimit-Reset"), 10, 64); err == nil && e.RetryAfter == 0 {
			e.RetryAfter = max(time.Until(time.Unix(n, 0)), 0)
		}
	case "BlobNotFound":
		e.Kind, e.Message = social.Transient, "Bluesky dropped the uploaded media before the post was made."
	default:
		if e.Kind == social.Invalid && b.Message != "" {
			e.Message = "Bluesky refused the request: " + strings.TrimRight(b.Message, ".") + "."
		}
	}
}
