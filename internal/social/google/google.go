// Package google holds what the YouTube and Google Business Profile adapters
// share: the consent screen, token refresh and Google's error format.
//
// Docs:
//   - https://developers.google.com/identity/protocols/oauth2/web-server
//   - https://developers.google.com/identity/protocols/oauth2#expiration
//   - https://support.google.com/cloud/answer/15549945 (audience and publishing status)
package google

import (
	"context"
	"encoding/json"
	"net/url"
	"strings"

	"github.com/medpar/vocero/internal/social"
)

const (
	authURL  = "https://accounts.google.com/o/oauth2/v2/auth"
	tokenURL = "https://oauth2.googleapis.com/token"
)

// Console is where the developer app is created.
const Console = "https://console.cloud.google.com/auth/clients"

// App lists the settings of a Google OAuth client.
var App = []social.Field{
	{Key: "client_id", Label: "Client ID", Type: "string", Required: true, Help: "Ends in .apps.googleusercontent.com."},
	{Key: "client_secret", Label: "Client secret", Type: "secret", Required: true},
}

// TokenNote explains why accounts disconnect after a week.
const TokenNote = "While the audience of your Google app is External and its publishing status is Testing, Google ends every connection after 7 days. Choose the Personal audience if you only connect your own Google account, or publish the app."

// AuthURL builds the consent screen address.
func AuthURL(r social.AuthRequest, scope string) string {
	q := url.Values{
		"client_id":             {r.App["client_id"]},
		"redirect_uri":          {r.Redirect},
		"response_type":         {"code"},
		"scope":                 {scope},
		"state":                 {r.State},
		"code_challenge":        {social.Challenge(r.Verifier)},
		"code_challenge_method": {"S256"},
		// Google only sends a refresh token on the first consent, unless the
		// screen is forced. The account list lets people connect a second one.
		"access_type": {"offline"},
		"prompt":      {"select_account consent"},
	}
	return authURL + "?" + q.Encode()
}

type tokenReply struct {
	Access    string `json:"access_token"`
	Refresh   string `json:"refresh_token"`
	ExpiresIn int64  `json:"expires_in"`
	Scope     string `json:"scope"`
}

func (t tokenReply) token() social.Token {
	return social.Token{Access: t.Access, Refresh: t.Refresh, ExpiresAt: social.Expiry(t.ExpiresIn), Scopes: strings.Fields(t.Scope)}
}

// Exchange trades the callback for a token and checks that scope was granted:
// Google lets people untick permissions.
func Exchange(ctx context.Context, r social.AuthRequest, callback url.Values, scope string) (social.Token, error) {
	if e := callback.Get("error"); e != "" {
		err := social.Errf(social.Auth, "Google did not authorize the connection (%s).", e)
		if e == "access_denied" {
			err.Message = "The Google permission request was declined."
		}
		err.Code = e
		return social.Token{}, err
	}
	var t tokenReply
	_, err := social.Call(ctx, social.Request{URL: tokenURL, Form: url.Values{
		"client_id":     {r.App["client_id"]},
		"client_secret": {r.App["client_secret"]},
		"code":          {callback.Get("code")},
		"code_verifier": {r.Verifier},
		"grant_type":    {"authorization_code"},
		"redirect_uri":  {r.Redirect},
	}}, &t, ReadError)
	if err != nil {
		return social.Token{}, err
	}
	tok := t.token()
	for _, s := range tok.Scopes {
		if s == scope {
			return tok, nil
		}
	}
	return social.Token{}, social.Errf(social.Auth, "Google connected without the permission Vocero needs.").
		WithFix("Connect again and tick every box on Google's permission screen.")
}

// Refresh renews an access token. Google keeps the refresh token the same.
func Refresh(ctx context.Context, a *social.Account) (social.Token, error) {
	var t tokenReply
	_, err := social.Call(ctx, social.Request{URL: tokenURL, Form: url.Values{
		"client_id":     {a.App["client_id"]},
		"client_secret": {a.App["client_secret"]},
		"refresh_token": {a.Token.Refresh},
		"grant_type":    {"refresh_token"},
	}}, &t, ReadError)
	if err != nil {
		return social.Token{}, err
	}
	tok := t.token()
	if tok.Refresh == "" {
		tok.Refresh = a.Token.Refresh
	}
	if len(tok.Scopes) == 0 {
		tok.Scopes = a.Token.Scopes
	}
	tok.Extra = a.Token.Extra
	return tok, nil
}

type apiError struct {
	Message string `json:"message"`
	Status  string `json:"status"`
	Errors  []struct {
		Reason string `json:"reason"`
	} `json:"errors"`
	Details []struct {
		Reason   string            `json:"reason"`
		Metadata map[string]string `json:"metadata"`
	} `json:"details"`
}

// ReadError understands both of Google's error bodies: the OAuth one
// ({"error":"invalid_grant"}) and the API one ({"error":{"code":403,...}}).
// It leaves the most specific reason in e.Code.
func ReadError(r *social.Response, e *social.Error) {
	var body struct {
		Error       json.RawMessage `json:"error"`
		Description string          `json:"error_description"`
	}
	if json.Unmarshal(r.Body, &body) != nil || len(body.Error) == 0 {
		return
	}
	if json.Unmarshal(body.Error, &e.Code) == nil {
		readOAuth(e, body.Description)
		return
	}
	var api apiError
	if json.Unmarshal(body.Error, &api) != nil {
		return
	}
	meta := map[string]string{}
	e.Code = api.Status
	for _, d := range api.Details {
		if d.Reason != "" {
			e.Code, meta = d.Reason, d.Metadata
			break
		}
	}
	if len(api.Errors) > 0 && api.Errors[0].Reason != "" {
		e.Code = api.Errors[0].Reason
	}
	if api.Message != "" && r.Status < 500 {
		e.Message = "Google refused the request: " + api.Message
	}
	switch e.Code {
	case "authError", "authorizationRequired", "UNAUTHENTICATED", "ACCESS_TOKEN_EXPIRED":
		e.Kind, e.Message, e.Fix = social.Auth, "The connection to Google has expired.", "Reconnect the account."
	case "insufficientPermissions", "ACCESS_TOKEN_SCOPE_INSUFFICIENT":
		e.Kind, e.Message = social.Auth, "Google did not grant a permission Vocero needs."
		e.Fix = "Reconnect the account and tick every box on Google's permission screen."
	case "accessNotConfigured", "SERVICE_DISABLED":
		e.Kind, e.Message = social.Invalid, "An API that Vocero needs is not enabled in your Google Cloud project."
		e.Fix = "Enable it in the Google Cloud console and try again after a few minutes."
		if u := meta["activationUrl"]; u != "" {
			e.Fix = "Enable it at " + u + " and try again after a few minutes."
		}
	case "quotaExceeded", "dailyLimitExceeded", "rateLimitExceeded", "userRateLimitExceeded", "RATE_LIMIT_EXCEEDED", "RESOURCE_EXHAUSTED":
		e.Kind, e.Message = social.RateLimit, "The request quota of your Google Cloud project is used up for now."
		if meta["quota_limit_value"] == "0" {
			e.Kind, e.Message = social.Invalid, "Google has not given your Cloud project access to this API yet (its quota is 0)."
		}
	}
}

func readOAuth(e *social.Error, description string) {
	e.Message = "Google refused the connection (" + e.Code + ")."
	if description != "" {
		e.Message = "Google refused the connection: " + strings.TrimSuffix(description, ".") + "."
	}
	switch e.Code {
	case "invalid_grant":
		e.Kind, e.Message, e.Fix = social.Auth, "The connection to Google has ended.", "Reconnect the account."
	case "invalid_client", "unauthorized_client", "deleted_client":
		e.Kind, e.Message = social.Invalid, "Google does not accept the client ID and secret."
		e.Fix = "Check both in the network's app settings."
	case "redirect_uri_mismatch":
		e.Kind, e.Fix = social.Invalid, "Add the redirect URL shown in the setup steps to your Google OAuth client."
	}
}
