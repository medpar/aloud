// Package linkedin publishes to LinkedIn profiles and Pages through the
// versioned REST API.
//
// What works depends on the product the developer app has. "Share on LinkedIn"
// is open to everyone and only publishes to the member's own profile. The
// "Community Management API" needs LinkedIn's approval and adds Pages,
// comments and statistics.
//
// Official documentation (version 2026-11), under
// https://learn.microsoft.com/en-us/linkedin/ :
//   - marketing/versioning, marketing/integrations/migrations and
//     marketing/integrations/recent-changes
//   - shared/authentication/authorization-code-flow and
//     shared/authentication/programmatic-refresh-tokens
//   - consumer/integrations/self-serve/share-on-linkedin and
//     consumer/integrations/self-serve/sign-in-with-linkedin-v2
//   - marketing/community-management-app-review, marketing/increasing-access
//     and marketing/restricted-use-cases
//   - shared/integrations/people/profile-api and
//     shared/references/v2/profile/profile-picture
//   - marketing/community-management/shares/ : posts-api, little-text-format,
//     images-api, videos-api, documents-api, multiimage-post-api,
//     poll-post-api, comments-api, reactions-api, social-metadata-api
//   - marketing/community-management/organizations/ : share-statistics,
//     organization-lookup-api, organization-access-control-by-role,
//     organization-social-action-notifications
//   - marketing/community-management/members/ : post-statistics,
//     follower-statistics
package linkedin

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/medpar/vocero/internal/social"
)

// version is the newest API version. LinkedIn keeps each one for a year.
const version = "202611"

const host = "https://api.linkedin.com"

type provider struct{}

func init() { social.Register(provider{}) }

func (provider) Info() social.Info {
	return social.Info{
		ID:   "linkedin",
		Name: "LinkedIn",
		Auth: "oauth",
		App: []social.Field{
			{Key: "client_id", Label: "Client ID", Type: "string", Required: true},
			{Key: "client_secret", Label: "Primary client secret", Type: "secret", Required: true},
			{Key: "product", Label: "Product of the app", Type: "select", Default: "share", Values: []social.Choice{
				{Value: "share", Label: "Share on LinkedIn (your profile, no approval)"},
				{Value: "community", Label: "Community Management API (Pages, comments and statistics)"},
				{Value: "advertising", Label: "Advertising API (Pages, their comments and statistics)"}},
				Help: "Choose one with Pages only when LinkedIn already added it to this app, because LinkedIn rejects the connection otherwise."},
		},
		Limits: social.Limits{
			Text: 3000, TextUnit: social.UTF16, FirstComment: 1250, Title: 399,
			Images: 20, Videos: 1, Documents: 1, DocumentBytes: 100 << 20, MaxMedia: 20,
			ImageTypes:  []string{"image/jpeg", "image/png", "image/gif"},
			ImagePixels: 6000, // LinkedIn allows 36 million pixels in total
			VideoTypes:  []string{"video/mp4"},
			VideoBytes:  500 << 20, MinVideoSecs: 3, MaxVideoSecs: 30 * 60,
		},
		Options: []social.Field{
			{Key: "visibility", Label: "Who can see it", Type: "select", Default: "PUBLIC", Values: []social.Choice{
				{Value: "PUBLIC", Label: "Anyone"}, {Value: "LOGGED_IN", Label: "LinkedIn members"}, {Value: "CONNECTIONS", Label: "Connections only (profiles)"}}},
			{Key: "link", Label: "Link card", Type: "string", Help: "Shows a card for this address under the text. Add one image to use it as the picture of the card."},
			{Key: "title", Label: "Title", Type: "string", Max: 399, Help: "Shown on a document, a video or a link card."},
			{Key: "link_description", Label: "Link description", Type: "string", Max: 4000},
			{Key: "poll_options", Label: "Poll answers", Type: "strings", Max: 4, Help: "Two to four answers of up to 30 characters. A poll cannot have media."},
			{Key: "poll_question", Label: "Poll question", Type: "string", Max: 140, Help: "Leave it empty to use the text of the post."},
			{Key: "poll_length", Label: "Poll length", Type: "select", Default: "THREE_DAYS", Values: []social.Choice{
				{Value: "ONE_DAY", Label: "1 day"}, {Value: "THREE_DAYS", Label: "3 days"}, {Value: "SEVEN_DAYS", Label: "1 week"}, {Value: "FOURTEEN_DAYS", Label: "2 weeks"}}},
			{Key: "no_reshares", Label: "Do not allow reposts", Type: "bool"},
		},
		Setup: []string{
			"Create an app at linkedin.com/developers/apps. It needs a LinkedIn Page, and any Page you manage is fine.",
			"On the Products tab add Share on LinkedIn and Sign In with LinkedIn using OpenID Connect. Both are granted at once.",
			"On the Auth tab add {callback} as an authorized redirect URL.",
			"Copy the client ID and the primary client secret from the Auth tab here.",
			"For Pages, comments and statistics create a second app, request only the Community Management API on it and use that app here.",
			"LinkedIn reviews that request. It asks for a registered business with a verified email, a website and a privacy policy, and a Page admin must verify the app.",
			"If your app already has the Advertising API, it can connect Pages too. Choose it here as the product.",
		},
		SetupURL: "https://www.linkedin.com/developers/apps",
		Every:    8 * time.Hour, Keep: 24 * time.Hour,
		Notes: []string{
			"With Share on LinkedIn you can publish to your own profile. LinkedIn does not let these apps publish to Pages or read comments and statistics, and it may refuse their first comments.",
			"The Community Management API starts in a development tier with 100 requests per member and 500 per app each day, and reading comments and statistics counts too. The full tier needs a second review.",
			"LinkedIn access lasts 60 days. Only apps that LinkedIn approved for refresh tokens renew it, so with other apps you reconnect every two months.",
			"LinkedIn does not add a preview to links in the text. Fill in Link card to show one.",
			"To mention someone write @[Name](urn:li:organization:123), with the name exactly as it is on LinkedIn.",
			"LinkedIn does not let apps read the comments on personal profiles.",
			"LinkedIn's terms allow storing other people's comments for 48 hours and their names for 24 hours.",
		},
	}
}

func isOrg(a *social.Account) bool { return a.Meta["kind"] == "organization" }

// needsPage is the answer for what LinkedIn only offers for Pages.
func needsPage(what string) error {
	return social.ErrUnsupported(what).WithFix("LinkedIn only offers it for Pages, through an app with the Community Management API.")
}

// rest calls the versioned API. path starts at /rest/ and already has its
// query, because LinkedIn's List(...) values must not be encoded twice.
func rest(ctx context.Context, a *social.Account, r social.Request, out any) (*social.Response, error) {
	h := map[string]string{"Linkedin-Version": version, "X-Restli-Protocol-Version": "2.0.0"}
	maps.Copy(h, r.Header)
	r.URL, r.Header, r.Bearer = host+r.URL, h, a.Token.Access
	return social.Call(ctx, r, out, readError)
}

func get(ctx context.Context, a *social.Account, path string, out any) error {
	_, err := rest(ctx, a, social.Request{URL: path}, out)
	return err
}

// enc encodes a URN for a path or a query.
func enc(urn string) string { return url.QueryEscape(urn) }

// list writes a Rest.li list, whose commas stay as they are.
func list(urns []string) string {
	out := make([]string, len(urns))
	for i, u := range urns {
		out[i] = enc(u)
	}
	return "List(" + strings.Join(out, ",") + ")"
}

func readError(r *social.Response, e *social.Error) {
	var p struct {
		Message, Code string
		ErrorCode     string `json:"error"`
		Description   string `json:"error_description"`
	}
	_ = json.Unmarshal(r.Body, &p)
	e.Code = p.Code
	if p.ErrorCode != "" {
		e.Code, p.Message = p.ErrorCode, p.Description
	}
	lower := strings.ToLower(p.Message)
	if r.Status >= 500 {
		return
	}
	if p.Message != "" && r.Status != 429 {
		e.Message = "LinkedIn refused this: " + strings.TrimSuffix(p.Message, ".") + "."
	}
	switch {
	case p.ErrorCode == "invalid_client" || p.ErrorCode == "invalid_client_id":
		e.Kind, e.Message, e.Fix = social.Invalid, "LinkedIn does not recognise the developer app.", "Check the client ID and secret in Settings, under Networks."
	case r.Status == 401, p.ErrorCode == "invalid_grant", p.ErrorCode != "" && strings.Contains(lower, "refresh token"):
		e.Kind, e.Message, e.Fix = social.Auth, "LinkedIn no longer accepts this connection.", "Reconnect the account."
	case r.Status == 403:
		// The token is fine, so reconnecting alone would not help.
		e.Kind, e.Message, e.Fix = social.Unsupported, "LinkedIn does not allow this for the connected app or for your role on the Page.",
			"Check the products of the app in LinkedIn's developer portal and that you are an admin of the Page."
	case r.Status == 404:
		e.Message = "LinkedIn cannot find this. It may have been deleted."
	case r.Status == 426:
		e.Message, e.Fix = "LinkedIn retired the version of its API that this Vocero uses.", "Update Vocero."
	case r.Status == 429:
		e.Message = "LinkedIn is limiting how much this account can do for now."
		if e.RetryAfter == 0 {
			if strings.Contains(lower, "throttled") {
				e.RetryAfter = time.Minute
			} else { // the daily quota, which starts again at midnight UTC
				e.RetryAfter = time.Until(time.Now().UTC().Truncate(24 * time.Hour).Add(24 * time.Hour))
			}
		}
	case strings.Contains(lower, "duplicate"):
		e.Message, e.Fix = "LinkedIn refused this because the account already posted the same text.", "Change the text."
	}
}

func status(err error) int {
	var e *social.Error
	if errors.As(err, &e) {
		return e.Status
	}
	return 0
}

func postURL(urn string) string { return "https://www.linkedin.com/feed/update/" + urn + "/" }

func (provider) Delete(ctx context.Context, a *social.Account, postID string) error {
	_, err := rest(ctx, a, social.Request{Method: http.MethodDelete, URL: "/rest/posts/" + enc(postID), Header: map[string]string{"X-RestLi-Method": "DELETE"}}, nil)
	if status(err) == http.StatusNotFound {
		return nil // already gone
	}
	return err
}

// Edit changes the text. LinkedIn does not let apps change the media.
func (provider) Edit(ctx context.Context, a *social.Account, postID, text string) error {
	_, err := rest(ctx, a, social.Request{URL: "/rest/posts/" + enc(postID), Header: map[string]string{"X-RestLi-Method": "PARTIAL_UPDATE"},
		JSON: map[string]any{"patch": map[string]any{"$set": map[string]string{"commentary": format(text)}}}}, nil)
	return err
}

func can(a *social.Account, scope string) bool { return slices.Contains(a.Token.Scopes, scope) }
