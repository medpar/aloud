package linkedin

import (
	"cmp"
	"context"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/medpar/vocero/internal/social"
)

const (
	shareScopes = "openid profile w_member_social"
	// The Advertising API opens Pages too, without statistics for profiles.
	advertisingScopes = "r_basicprofile w_member_social w_organization_social r_organization_social rw_organization_admin"
	communityScopes   = "r_basicprofile w_member_social w_member_social_feed w_organization_social w_organization_social_feed" +
		" r_organization_social r_organization_social_feed rw_organization_admin r_member_postAnalytics r_member_profileAnalytics"
)

// pages says whether the app may manage Pages.
func pages(app map[string]string) bool {
	return app["product"] == "community" || app["product"] == "advertising"
}

func (provider) AuthURL(_ context.Context, r social.AuthRequest) (string, error) {
	scope := shareScopes
	switch r.App["product"] {
	case "community":
		scope = communityScopes
	case "advertising":
		scope = advertisingScopes
	}
	// LinkedIn has no PKCE for apps that keep a client secret.
	return "https://www.linkedin.com/oauth/v2/authorization?" + url.Values{
		"response_type": {"code"}, "client_id": {r.App["client_id"]}, "redirect_uri": {r.Redirect}, "state": {r.State}, "scope": {scope},
	}.Encode(), nil
}

// Exchange returns the member and, when the app may manage Pages, every Page
// the member administers. They all use the member's token.
func (provider) Exchange(ctx context.Context, r social.AuthRequest, callback url.Values) ([]social.Account, error) {
	token, err := requestToken(ctx, r.App, url.Values{"grant_type": {"authorization_code"}, "code": {callback.Get("code")}, "redirect_uri": {r.Redirect}})
	if err != nil {
		return nil, err
	}
	me := social.Account{Platform: "linkedin", Token: token, Meta: map[string]string{"kind": "person"}}
	if !pages(r.App) {
		var u struct{ Sub, Name, Picture string }
		if _, err := social.Call(ctx, social.Request{URL: host + "/v2/userinfo", Bearer: token.Access}, &u, readError); err != nil {
			return nil, err
		}
		me.ExternalID, me.Name, me.Username, me.Avatar = "urn:li:person:"+u.Sub, u.Name, u.Name, u.Picture
		return []social.Account{me}, nil
	}
	var u member
	_, err = social.Call(ctx, social.Request{URL: host + "/v2/me?projection=(id,localizedFirstName,localizedLastName,vanityName,profilePicture(displayImage~digitalmediaAsset:playableStreams))",
		Bearer: token.Access, Header: map[string]string{"X-Restli-Protocol-Version": "2.0.0"}}, &u, readError)
	if err != nil {
		return nil, err
	}
	me.ExternalID, me.Name, me.Username, me.Avatar = "urn:li:person:"+u.ID, u.name(), cmp.Or(u.VanityName, u.name()), u.picture()
	if u.VanityName != "" {
		me.URL = "https://www.linkedin.com/in/" + u.VanityName
	}
	orgs, err := organizations(ctx, &me)
	return append([]social.Account{me}, orgs...), err
}

type member struct {
	ID         string `json:"id"`
	First      string `json:"localizedFirstName"`
	Last       string `json:"localizedLastName"`
	VanityName string `json:"vanityName"`
	Picture    struct {
		Image struct {
			Elements []struct {
				Identifiers []struct{ Identifier string }
			}
		} `json:"displayImage~"`
	} `json:"profilePicture"`
}

func (m member) name() string { return strings.TrimSpace(m.First + " " + m.Last) }

// picture returns the last size, which is the largest.
func (m member) picture() string {
	sizes := m.Picture.Image.Elements
	if len(sizes) == 0 || len(sizes[len(sizes)-1].Identifiers) == 0 {
		return ""
	}
	return sizes[len(sizes)-1].Identifiers[0].Identifier
}

func organizations(ctx context.Context, me *social.Account) ([]social.Account, error) {
	const size = 100
	var ids []string
	for start := 0; ; start += size {
		var acl struct {
			Elements []struct{ Organization, OrganizationTarget string }
		}
		err := get(ctx, me, "/rest/organizationAcls?q=roleAssignee&role=ADMINISTRATOR&state=APPROVED&count="+strconv.Itoa(size)+"&start="+strconv.Itoa(start), &acl)
		if err != nil {
			return nil, err
		}
		for _, e := range acl.Elements {
			urn := cmp.Or(e.Organization, e.OrganizationTarget)
			if id := urn[strings.LastIndexByte(urn, ':')+1:]; !slices.Contains(ids, id) {
				ids = append(ids, id)
			}
		}
		if len(acl.Elements) < size {
			break
		}
	}
	if len(ids) == 0 {
		return nil, nil
	}
	var found struct {
		Results map[string]struct {
			LocalizedName, VanityName string
			LogoV2                    struct{ Cropped, Original string }
		}
	}
	if err := get(ctx, me, "/rest/organizations?ids="+list(ids), &found); err != nil {
		return nil, err
	}
	var out []social.Account
	var logos []string
	for _, id := range ids {
		o, ok := found.Results[id]
		if !ok {
			continue
		}
		// The logo is an asset, and the images API knows it under the same id.
		logo := cmp.Or(o.LogoV2.Cropped, o.LogoV2.Original)
		if logo != "" {
			logo = "urn:li:image:" + logo[strings.LastIndexByte(logo, ':')+1:]
			logos = append(logos, logo)
		}
		out = append(out, social.Account{Platform: "linkedin", ExternalID: "urn:li:organization:" + id, Username: cmp.Or(o.VanityName, o.LocalizedName), Name: o.LocalizedName,
			Avatar: logo, URL: "https://www.linkedin.com/company/" + cmp.Or(o.VanityName, id), Token: me.Token, Meta: map[string]string{"kind": "organization"}})
	}
	var images struct {
		Results map[string]struct{ DownloadURL string }
	}
	if len(logos) > 0 {
		_ = get(ctx, me, "/rest/images?ids="+list(logos), &images) // a missing logo is not worth failing for
	}
	for i := range out {
		out[i].Avatar = images.Results[out[i].Avatar].DownloadURL
	}
	return out, nil
}

// Refresh renews the token when LinkedIn gave the app a refresh token, which
// it only does for approved partners.
func (provider) Refresh(ctx context.Context, a *social.Account) (social.Token, error) {
	if a.Token.Refresh == "" {
		return social.Token{}, social.Errf(social.Auth, "LinkedIn gave access until %s and this app cannot renew it.", a.Token.ExpiresAt.Format("January 2, 2006")).
			WithFix("Reconnect the account to get 60 more days.")
	}
	return requestToken(ctx, a.App, url.Values{"grant_type": {"refresh_token"}, "refresh_token": {a.Token.Refresh}})
}

func requestToken(ctx context.Context, app map[string]string, form url.Values) (social.Token, error) {
	form.Set("client_id", app["client_id"])
	form.Set("client_secret", app["client_secret"])
	var out struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		ExpiresIn    int64  `json:"expires_in"`
		Scope        string `json:"scope"`
	}
	if _, err := social.Call(ctx, social.Request{URL: "https://www.linkedin.com/oauth/v2/accessToken", Form: form}, &out, readError); err != nil {
		return social.Token{}, err
	}
	// The documentation separates them with spaces. Commas are accepted too,
	// because a scope that is missed here switches statistics off.
	scopes := strings.FieldsFunc(out.Scope, func(r rune) bool { return r == ' ' || r == ',' })
	return social.Token{Access: out.AccessToken, Refresh: out.RefreshToken, ExpiresAt: social.Expiry(out.ExpiresIn), Scopes: scopes}, nil
}
