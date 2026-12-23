package meta

import (
	"context"
	"net/url"

	"github.com/medpar/vocero/internal/social"
)

// Graph is the host of Facebook Login and everything it gives access to.
const Graph = "https://graph.facebook.com/" + Version

// Exchange trades the code of a Facebook Login dialog for a token that lives
// as long as Meta allows, and asks what the person granted.
func Exchange(ctx context.Context, faults Faults, id, secret, redirect, code string) (social.Token, error) {
	g := API{Base: Graph, Faults: faults}
	var out struct {
		Access string `json:"access_token"`
	}
	app := url.Values{"client_id": {id}, "client_secret": {secret}, "redirect_uri": {redirect}, "code": {code}}
	if err := g.Get(ctx, "/oauth/access_token", app, &out); err != nil {
		return social.Token{}, err
	}
	// An app proves who it is with its id and secret joined by a bar.
	g.Token = id + "|" + secret
	var info struct {
		Data struct {
			Expires Time     `json:"expires_at"`
			Scopes  []string `json:"scopes"`
		} `json:"data"`
	}
	if err := g.Get(ctx, "/debug_token", url.Values{"input_token": {out.Access}}, &info); err != nil {
		return social.Token{}, err
	}
	t := social.Token{Access: out.Access, Scopes: info.Data.Scopes}
	if info.Data.Expires.Unix() > 0 { // 0 means never
		t.ExpiresAt = info.Data.Expires.Time
	}
	return t, nil
}
