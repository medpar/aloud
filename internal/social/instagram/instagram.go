// Package instagram publishes to Instagram professional accounts without a
// Facebook Page.
//
// Meta has two ways to sign in for that. Both reach the same endpoints on
// different hosts, with permissions of different names. Instagram Login is the
// older one: apps that already have it keep it, but new apps can only set up
// Unified Login, which is recognised here by its configuration id.
//
// Docs (https://developers.facebook.com/documentation/instagram-platform/...):
//   - instagram-api-with-instagram-login/business-login, migration-guide
//   - instagram-api-with-unified-login/get-started, authentication, permissions
//   - content-publishing
//   - instagram-graph-api/reference/ig-user/media, ig-user/media_publish,
//     ig-user/content_publishing_limit, ig-container, error-codes
//   - comment-moderation, private-replies
//   - instagram-api-with-instagram-login/messaging-api, conversations-api
//   - reference/instagram-media/insights, api-reference/instagram-user/insights
//   - webhooks/setup, webhooks/examples
//   - app-review
package instagram

import (
	"context"
	"encoding/json"
	"net/url"
	"strings"

	"github.com/medpar/vocero/internal/social"
	"github.com/medpar/vocero/internal/social/meta"
)

const (
	host     = "https://graph.instagram.com"
	base     = host + "/" + meta.Version
	facebook = meta.Graph

	// Permissions, without the prefix that depends on the sign-in.
	canPublish  = "content_publish"
	canComment  = "manage_comments"
	canMessage  = "manage_messages"
	canInsights = "manage_insights"

	unified = "unified" // value of Account.Meta["login"]
)

type provider struct{}

func init() { social.Register(provider{}) }

// Info implements social.Provider.
func (provider) Info() social.Info {
	return social.Info{
		ID:   "instagram",
		Name: "Instagram",
		Auth: "oauth",
		App: []social.Field{
			{Key: "client_id", Label: "App ID", Type: "string", Required: true, Help: "The Meta app ID. For an older app with Instagram Login, the Instagram app ID."},
			{Key: "client_secret", Label: "App secret", Type: "secret", Required: true, Help: "The secret that belongs to that ID."},
			{Key: "config_id", Label: "Configuration ID", Type: "string", Help: "The config_id in the login URL of API setup with Unified login. Leave it empty only for an older app that uses API setup with Instagram login."},
			meta.VerifyToken, meta.AppSecret,
		},
		Limits: social.Limits{
			Text: 2200, TextUnit: social.UTF16,
			Images: 20, Videos: 20, MaxMedia: 20, Mixed: true, NeedsMedia: true,
			ImageTypes: []string{"image/jpeg"}, VideoTypes: []string{"video/mp4", "video/quicktime"},
			ImageBytes: 8 << 20, ImagePixels: 1440, VideoBytes: 300 << 20,
			MinVideoSecs: 3, MaxVideoSecs: 15 * 60,
		},
		Options: []social.Field{
			{Key: "type", Label: "Post type", Type: "select", Help: "Chosen from the media when empty: one video is a reel, anything else a feed post.", Values: []social.Choice{
				{Value: feed, Label: "Feed post"}, {Value: reel, Label: "Reel"}, {Value: story, Label: "Story"}}},
			{Key: "collaborators", Label: "Collaborators", Type: "strings", Max: 3, Help: "Usernames invited as co-authors. Not for stories."},
			{Key: "user_tags", Label: "Tag people", Type: "strings", Max: 20, Help: "Usernames of public accounts. To place a tag, send an object with username, x and y from 0 to 1, and item for the image in a carousel."},
			{Key: "share_to_feed", Label: "Show the reel in the feed", Type: "bool", Default: true},
			{Key: "thumb_offset", Label: "Cover frame (milliseconds)", Type: "number", Help: "The video frame used as cover. Ignored when the video has a cover image."},
			{Key: "audio_name", Label: "Audio name", Type: "string", Help: "Names the original sound of a reel."},
			{Key: "trial_reel", Label: "Trial reel", Type: "select", Help: "Shows the reel to people who do not follow you first.", Values: []social.Choice{
				{Value: "MANUAL", Label: "Yes, I decide when followers see it"}, {Value: "SS_PERFORMANCE", Label: "Yes, share it with followers if it does well"}}},
			{Key: "location_id", Label: "Location ID", Type: "string", Help: "ID of a Facebook Page that has a location. Not for stories."},
			{Key: "is_ai_generated", Label: "Label as made with AI", Type: "bool"},
		},
		Setup: []string{
			"In the Instagram app, switch the account to a professional account (Business or Creator) and turn on Allow access to messages.",
			"Open the Meta developer page, click Create app, choose the use case Manage messaging and content on Instagram, and connect the app to a business portfolio.",
			"In the app, open Use cases, click Customize on that use case and choose API setup with Unified login.",
			"Under Configure your app, click Create new configuration, then Edit permissions: add instagram_manage_insights and remove ads_management and ads_read.",
			"Check in the preview that the access token never expires, then click Use this configuration.",
			"Enter this redirect URL and save: {callback}",
			"Copy the number after config_id= in the login URL into Configuration ID here.",
			"Under Generate access tokens, click Add account for every Instagram account you will connect, and accept the invitation on instagram.com under Settings, Website permissions, Apps and websites, Tester invites.",
			"Copy the App ID and App secret from App settings, Basic into the fields here, then connect the account.",
			"Optional, for instant comments and messages: under Configure webhooks enter {webhook} and the verify token {verify}, subscribe to comments and messages, then publish the app.",
		},
		SetupURL: meta.Console,
		Notes: []string{
			"Free. Accounts you own or manage need no App Review. Connecting accounts of other people needs App Review and business verification.",
			"If API setup with Unified login is missing, connect the app to a business portfolio. Meta wants that portfolio to be a different one from the portfolio that owns the Instagram account.",
			"An older app that already has API setup with Instagram login keeps working: use its Instagram app ID and secret and leave Configuration ID empty.",
			"Instagram downloads the media from this server, so posts need a public HTTPS address.",
			"Instagram limits how many posts an account can publish through the API in 24 hours. Its documentation says 100 in one place and 50 in another, so Vocero asks for the current limit before each post.",
			"The API cannot delete posts or like comments.",
			"You can answer a message for 24 hours after the person last wrote, and send one private reply to a comment within 7 days.",
			"Instant comments need an app with Advanced Access, which means App Review. Without it Vocero checks for comments regularly.",
		},
		Callback: true,
	}
}

func api(a *social.Account) meta.API {
	g := meta.API{Base: base, Token: a.Token.Access, Faults: faults}
	if a.Meta["login"] == unified {
		g.Base = facebook
	}
	return g
}

func permission(a *social.Account, name string) string {
	if a.Meta["login"] == unified {
		return "instagram_" + name
	}
	return "instagram_business_" + name
}

func can(a *social.Account, name string) bool {
	return meta.Granted(a, permission(a, name))
}

// AuthURL implements social.OAuth.
func (provider) AuthURL(_ context.Context, r social.AuthRequest) (string, error) {
	q := url.Values{
		"client_id":     {r.App["client_id"]},
		"redirect_uri":  {r.Redirect},
		"response_type": {"code"},
		"state":         {r.State},
	}
	if id := r.App["config_id"]; id != "" {
		q.Set("config_id", id)
		q.Set("prompt", "login") // offers Instagram next to Facebook
		return "https://www.facebook.com/" + meta.Version + "/dialog/oauth?" + q.Encode(), nil
	}
	old := &social.Account{}
	q.Set("scope", strings.Join([]string{permission(old, "basic"), permission(old, canPublish), permission(old, canComment),
		permission(old, canMessage), permission(old, canInsights)}, ","))
	return "https://www.instagram.com/oauth/authorize?" + q.Encode(), nil
}

// Exchange implements social.OAuth. Unified Login returns every account the
// person shared.
func (provider) Exchange(ctx context.Context, r social.AuthRequest, callback url.Values) ([]social.Account, error) {
	if err := meta.Declined("Instagram", callback); err != nil {
		return nil, err
	}
	login := oldLogin
	if r.App["config_id"] != "" {
		login = unifiedLogin
	}
	list, err := login(ctx, r, strings.TrimSuffix(callback.Get("code"), "#_"))
	if err != nil {
		return nil, err
	}
	for _, a := range list {
		if !can(&a, canPublish) {
			return nil, social.Errf(social.Auth, "Instagram did not give permission to publish.").
				WithFix("Check that the app asks for " + permission(&a, canPublish) + ", then connect again and leave every permission on.")
		}
	}
	return list, nil
}

func unifiedLogin(ctx context.Context, r social.AuthRequest, code string) ([]social.Account, error) {
	id, secret := r.App["client_id"], r.App["client_secret"]
	token, err := meta.Exchange(ctx, faults, id, secret, r.Redirect, code)
	if err != nil {
		return nil, err
	}
	g := meta.API{Base: facebook, Token: token.Access, Faults: faults}
	var out []social.Account
	err = meta.List(ctx, g, "/me/assigned_instagram_accounts", url.Values{"fields": {"id,username,name,profile_picture_url"}}, func(p profile) bool {
		out = append(out, p.account(string(p.ID), token, map[string]string{"login": unified}))
		return true
	})
	if err == nil && len(out) == 0 {
		err = social.Errf(social.Invalid, "No Instagram account was shared.").
			WithFix("Connect again and choose the business portfolio that owns your Instagram professional account.")
	}
	return out, err
}

// permissions reads a list that comes as an array or separated by commas.
type permissions []string

func (p *permissions) UnmarshalJSON(b []byte) error {
	var list []string
	if json.Unmarshal(b, &list) != nil {
		var s string
		if json.Unmarshal(b, &s) != nil {
			return nil
		}
		list = strings.Split(s, ",")
	}
	*p = nil
	for _, s := range list {
		if s = strings.TrimSpace(s); s != "" {
			*p = append(*p, s)
		}
	}
	return nil
}

type grant struct {
	Access      string      `json:"access_token"`
	Permissions permissions `json:"permissions"`
	Expires     int64       `json:"expires_in"`
}

func oldLogin(ctx context.Context, r social.AuthRequest, code string) ([]social.Account, error) {
	g := meta.API{Base: base, Faults: faults}
	// The guide shows this answer wrapped in a data list.
	var short struct {
		grant
		Data []grant `json:"data"`
	}
	if err := g.Post(ctx, "https://api.instagram.com/oauth/access_token", url.Values{
		"client_id":     {r.App["client_id"]},
		"client_secret": {r.App["client_secret"]},
		"grant_type":    {"authorization_code"},
		"redirect_uri":  {r.Redirect},
		"code":          {code},
	}, &short); err != nil {
		return nil, err
	}
	if len(short.Data) > 0 {
		short.grant = short.Data[0]
	}
	var long grant
	if err := g.Get(ctx, host+"/access_token", url.Values{
		"grant_type":    {"ig_exchange_token"},
		"client_secret": {r.App["client_secret"]},
		"access_token":  {short.Access},
	}, &long); err != nil {
		return nil, err
	}
	g.Token = long.Access
	var me struct {
		profile
		Data []profile `json:"data"`
	}
	if err := g.Get(ctx, "/me", url.Values{"fields": {"user_id,username,name,profile_picture_url"}}, &me); err != nil {
		return nil, err
	}
	if len(me.Data) > 0 {
		me.profile = me.Data[0]
	}
	// user_id is what webhooks and paths use. id is private to the app.
	return []social.Account{me.account(string(me.UserID), social.Token{Access: long.Access, ExpiresAt: social.Expiry(long.Expires), Scopes: short.Permissions}, nil)}, nil
}

type profile struct {
	ID        meta.ID `json:"id"`
	UserID    meta.ID `json:"user_id"`
	Username  string  `json:"username"`
	Name      string  `json:"name"`
	Picture   string  `json:"profile_picture_url"`
	Followers *int64  `json:"followers_count"`
	Follows   *int64  `json:"follows_count"`
	Media     *int64  `json:"media_count"`
}

func (p profile) account(id string, token social.Token, extra map[string]string) social.Account {
	return social.Account{Platform: "instagram", ExternalID: id, Username: p.Username, Name: p.Name, Avatar: p.Picture,
		URL: "https://www.instagram.com/" + p.Username + "/", Token: token, Meta: extra}
}

// Refresh implements social.Refresher. An Instagram Login token must be a day
// old and still valid to get another 60 days.
func (provider) Refresh(ctx context.Context, a *social.Account) (social.Token, error) {
	if a.Meta["login"] == unified {
		return social.Token{}, social.Errf(social.Auth, "The connection to Instagram expires and cannot be renewed.").
			WithFix("In the app's Unified Login configuration choose a token that never expires, then reconnect the account.")
	}
	var out grant
	err := api(a).Get(ctx, host+"/refresh_access_token", url.Values{"grant_type": {"ig_refresh_token"}, "access_token": {a.Token.Access}}, &out)
	if err != nil {
		return social.Token{}, err
	}
	return meta.Renewed(a.Token, out.Access, out.Expires), nil
}

// Subscribe implements social.Subscriber. The address itself is set once in
// the Meta dashboard; this turns delivery on for the account.
func (provider) Subscribe(ctx context.Context, a *social.Account, _ string) error {
	return api(a).Post(ctx, "/"+a.ExternalID+"/subscribed_apps", url.Values{"subscribed_fields": {"comments,messages"}}, nil)
}
