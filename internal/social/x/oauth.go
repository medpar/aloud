package x

import (
	"context"
	"encoding/base64"
	"net/url"
	"strings"

	"github.com/medpar/vocero/internal/social"
)

const scopes = "tweet.read tweet.write tweet.moderate.write users.read media dm.read dm.write bookmark.read bookmark.write offline.access"

func (provider) AuthURL(_ context.Context, r social.AuthRequest) (string, error) {
	return "https://x.com/i/oauth2/authorize?" + url.Values{
		"response_type":         {"code"},
		"client_id":             {r.App["client_id"]},
		"redirect_uri":          {r.Redirect},
		"scope":                 {scopes},
		"state":                 {r.State},
		"code_challenge":        {social.Challenge(r.Verifier)},
		"code_challenge_method": {"S256"},
	}.Encode(), nil
}

func (provider) Exchange(ctx context.Context, r social.AuthRequest, callback url.Values) ([]social.Account, error) {
	token, err := requestToken(ctx, r.App, url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {callback.Get("code")},
		"redirect_uri":  {r.Redirect},
		"code_verifier": {r.Verifier},
	})
	if err != nil {
		return nil, err
	}
	a := social.Account{Platform: "x", Token: token, Meta: map[string]string{"via": "api"}}
	u, err := me(ctx, &a)
	if err != nil {
		return nil, err
	}
	p := u.person()
	a.ExternalID, a.Username, a.Name, a.Avatar, a.URL = p.ID, p.Username, p.Name, p.Avatar, p.URL
	setPlan(&a, u.SubscriptionType)
	return []social.Account{a}, nil
}

// Refresh uses the refresh token, which X replaces on every use.
func (provider) Refresh(ctx context.Context, a *social.Account) (social.Token, error) {
	if viaBuffer(a) {
		return a.Token, nil // Buffer keys do not renew
	}
	if a.Token.Refresh == "" {
		return social.Token{}, social.Errf(social.Auth, "The permission for @%s expired.", a.Username).WithFix("Reconnect the account.")
	}
	return requestToken(ctx, a.App, url.Values{"grant_type": {"refresh_token"}, "refresh_token": {a.Token.Refresh}})
}

func requestToken(ctx context.Context, app map[string]string, form url.Values) (social.Token, error) {
	var out struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		ExpiresIn    int64  `json:"expires_in"`
		Scope        string `json:"scope"`
	}
	basic := base64.StdEncoding.EncodeToString([]byte(app["client_id"] + ":" + app["client_secret"]))
	_, err := social.Call(ctx, social.Request{URL: api + "/oauth2/token", Form: form, Header: map[string]string{"Authorization": "Basic " + basic}}, &out, readError)
	if err != nil {
		return social.Token{}, err
	}
	return social.Token{Access: out.AccessToken, Refresh: out.RefreshToken, ExpiresAt: social.Expiry(out.ExpiresIn), Scopes: strings.Fields(out.Scope)}, nil
}

type user struct {
	ID               string           `json:"id"`
	Name             string           `json:"name"`
	Username         string           `json:"username"`
	ProfileImageURL  string           `json:"profile_image_url"`
	SubscriptionType string           `json:"subscription_type"`
	PublicMetrics    map[string]int64 `json:"public_metrics"`
}

func (u user) person() social.Person {
	p := social.Person{ID: u.ID, Name: u.Name, Username: u.Username, Avatar: u.ProfileImageURL}
	if u.Username != "" {
		p.URL = "https://x.com/" + u.Username
	}
	return p
}

// me costs $0.010, once per UTC day at most.
func me(ctx context.Context, a *social.Account) (user, error) {
	var out struct{ Data user }
	err := call(ctx, a, social.Request{URL: "/users/me", Query: url.Values{"user.fields": {"profile_image_url,public_metrics,subscription_type"}}}, &out)
	return out.Data, err
}
