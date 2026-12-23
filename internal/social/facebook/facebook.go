// Package facebook publishes to Facebook Pages. Personal profiles and groups
// have no publishing API.
//
// Docs:
//   - https://developers.facebook.com/documentation/facebook-login/guides/advanced/manual-flow
//   - https://developers.facebook.com/documentation/facebook-login/guides/access-tokens/get-long-lived
//   - https://developers.facebook.com/documentation/pages-api/posts, comments-mentions, webhooks-for-pages
//   - https://developers.facebook.com/docs/graph-api/reference/page/feed, photos, videos, video_reels, published_posts
//   - https://developers.facebook.com/documentation/video-api/guides/reels-publishing
//   - https://developers.facebook.com/docs/page-stories-api
//   - https://www.facebook.com/business/help/163131210928551 (video limits)
//   - https://developers.facebook.com/docs/graph-api/reference/comment, object/comments, object/likes
//   - https://developers.facebook.com/documentation/business-messaging/messenger-platform/send-messages, conversations
//   - https://developers.facebook.com/documentation/pages-api/platforminsights/page and its deprecated-metrics page
//
// Reviews are missing on purpose: the Recommendation node is deprecated since
// v22.0 (https://developers.facebook.com/docs/graph-api/reference/recommendation).
package facebook

import (
	"context"
	"net/url"
	"slices"
	"strings"

	"github.com/medpar/vocero/internal/social"
	"github.com/medpar/vocero/internal/social/meta"
)

const (
	canComment  = "pages_manage_engagement"
	canRead     = "pages_read_user_content"
	canMessage  = "pages_messaging"
	canInsights = "read_insights"
	canPublish  = "pages_manage_posts"
)

var scopes = []string{"pages_show_list", "business_management", "pages_read_engagement", "pages_manage_metadata",
	canPublish, canRead, canComment, canMessage, canInsights}

var faults = meta.Faults{
	"1363040": {Kind: social.Invalid, Message: "Facebook does not accept the shape of this video.", Fix: "Use a vertical 9:16 video."},
	"1363127": {Kind: social.Invalid, Message: "The resolution of this video is too low for a reel.", Fix: "Use at least 540 x 960 pixels."},
	"1363128": {Kind: social.Invalid, Message: "This video is too short or too long for a reel.", Fix: "Use a video of 3 to 90 seconds."},
	"1363129": {Kind: social.Invalid, Message: "The frame rate of this video does not fit a reel.", Fix: "Export it with 24 to 60 frames per second."},
	"6000":    {Kind: social.Invalid, Message: "Facebook could not read this video.", Fix: "Export it as MP4 with H.264 and AAC."},
	"6001":    {Kind: social.Transient, Message: "The video upload was interrupted."},
	"551":     {Kind: social.Invalid, Message: "This person cannot receive messages from the Page right now."},
	"1545041": {Kind: social.Invalid, Message: "This person cannot receive messages from the Page right now."},
	"2018278": {Kind: social.Invalid, Message: "More than 24 hours passed since this person last wrote, and Facebook allows no answer after that.", Fix: "Answer in Meta Business Suite, or wait until they write again."},
	"2018300": {Kind: social.Invalid, Message: "Another app is handling this conversation.", Fix: "Answer in Meta Business Suite."},
}

type provider struct{}

func init() { social.Register(provider{}) }

// Info implements social.Provider.
func (provider) Info() social.Info {
	return social.Info{
		ID:   "facebook",
		Name: "Facebook",
		Auth: "oauth",
		App: []social.Field{
			{Key: "client_id", Label: "App ID", Type: "string", Required: true},
			{Key: "client_secret", Label: "App secret", Type: "secret", Required: true, Help: "In App settings, Basic."},
			meta.VerifyToken,
		},
		Limits: social.Limits{
			Text: 63206, TextUnit: social.UTF16, Title: 255,
			Images: 10, Videos: 1, MaxMedia: 10,
			ImageTypes: []string{"image/jpeg", "image/png"}, VideoTypes: []string{"video/mp4", "video/quicktime"},
			ImageBytes: 10 << 20, VideoBytes: 10 << 30, MaxVideoSecs: 4 * 60 * 60,
		},
		Options: []social.Field{
			{Key: "type", Label: "Post type", Type: "select", Default: normal, Values: []social.Choice{
				{Value: normal, Label: "Post"}, {Value: reel, Label: "Reel"}, {Value: story, Label: "Story"}}},
			{Key: "link", Label: "Link", Type: "string", Help: "Shown as a preview card under posts without media. The first link in the text is used when this is empty."},
			{Key: "title", Label: "Video title", Type: "string"},
			{Key: "is_ai_generated", Label: "Label as made with AI", Type: "bool", Help: "For reels and video stories."},
		},
		Setup: []string{
			"Open the Meta developer page, click Create app and choose the use case Manage everything on your Page.",
			"Open Use cases, click Customize on that use case and add " + strings.Join(scopes[2:], ", ") + ".",
			"Open Facebook Login for Business, Settings, add this redirect URI and save: {callback}",
			"Copy the App ID and App secret from App settings, Basic into the fields here.",
			"Connect the account and select every Page you want to use.",
			"In App settings, Basic add a privacy policy URL, a data deletion URL and an icon, then open Publish and publish the app. Until then only people with a role in the app see your posts.",
			"Optional, for instant comments and messages: open Webhooks, choose Page, enter {webhook} and the verify token {verify}, subscribe to feed, messages and message_echoes.",
		},
		SetupURL: meta.Console,
		Notes: []string{
			"Free. Only Pages work: Meta has no API for posting to personal profiles or groups.",
			"Pages you manage need no App Review. Without it, Facebook may hide the names and messages of people who have no role in your app.",
			"Posts made while the app is in development mode are only visible to people with a role in the app. Publish the app to make them public.",
			"Facebook allows 30 reels through apps in 24 hours. A reel lasts 3 to 90 seconds and a story video up to 60.",
			"Facebook reports views and reach of a Page with at least 100 followers. It no longer lets apps read reviews.",
			"You can answer a message for 24 hours after the person last wrote, and send one private reply to a comment within 7 days.",
			"Only posts made with this app can be edited here.",
		},
	}
}

func api(a *social.Account) meta.API {
	return meta.API{Base: meta.Graph, Token: a.Token.Access, Faults: faults}
}

// AuthURL implements social.OAuth.
func (provider) AuthURL(_ context.Context, r social.AuthRequest) (string, error) {
	return "https://www.facebook.com/" + meta.Version + "/dialog/oauth?" + url.Values{
		"client_id":     {r.App["client_id"]},
		"redirect_uri":  {r.Redirect},
		"response_type": {"code"},
		"scope":         {strings.Join(scopes, ",")},
		"auth_type":     {"rerequest"}, // asks again for what was declined before
		"state":         {r.State},
	}.Encode(), nil
}

// Exchange implements social.OAuth and returns every Page the person can post
// to. Page tokens made from a long-lived user token do not expire.
func (provider) Exchange(ctx context.Context, r social.AuthRequest, callback url.Values) ([]social.Account, error) {
	if err := meta.Declined("Facebook", callback); err != nil {
		return nil, err
	}
	id, secret := r.App["client_id"], r.App["client_secret"]
	user, err := meta.Exchange(ctx, faults, id, secret, r.Redirect, callback.Get("code"))
	if err != nil {
		return nil, err
	}
	g := meta.API{Base: meta.Graph, Faults: faults}
	var long struct {
		Access string `json:"access_token"`
	}
	if err := g.Get(ctx, "/oauth/access_token", url.Values{"grant_type": {"fb_exchange_token"}, "client_id": {id}, "client_secret": {secret},
		"fb_exchange_token": {user.Access}}, &long); err != nil {
		return nil, err
	}
	g.Token = long.Access
	type page struct {
		ID       string   `json:"id"`
		Name     string   `json:"name"`
		Username string   `json:"username"`
		Link     string   `json:"link"`
		Token    string   `json:"access_token"`
		Tasks    []string `json:"tasks"`
		Picture  struct {
			Data struct {
				URL string `json:"url"`
			} `json:"data"`
		} `json:"picture"`
	}
	var out []social.Account
	q := url.Values{"fields": {"id,name,username,link,access_token,tasks,picture{url}"}, "limit": {"100"}}
	err = meta.List(ctx, g, "/me/accounts", q, func(p page) bool {
		if p.Token != "" && slices.Contains(p.Tasks, "CREATE_CONTENT") {
			out = append(out, social.Account{Platform: "facebook", ExternalID: p.ID, Username: p.Username, Name: p.Name,
				Avatar: p.Picture.Data.URL, URL: p.Link, Token: social.Token{Access: p.Token, Scopes: user.Scopes}})
		}
		return true
	})
	if err != nil {
		return nil, err
	}
	if len(out) == 0 {
		return nil, social.Errf(social.Invalid, "Facebook shared no Page that you can post to.").
			WithFix("Connect again, select your Pages and leave every permission on. You need a role on the Page that can create content.")
	}
	if !meta.Granted(&out[0], canPublish) {
		return nil, social.Errf(social.Auth, "Facebook did not give permission to publish.").
			WithFix("Add " + canPublish + " to the app, then connect again and leave every permission on.")
	}
	return out, nil
}

// Subscribe implements social.Subscriber. The address itself is set once in
// the Meta dashboard; this turns delivery on for the Page.
func (provider) Subscribe(ctx context.Context, a *social.Account, _ string) error {
	fields := []string{"feed"}
	if meta.Granted(a, canMessage) {
		fields = append(fields, "messages", "message_echoes")
	}
	return api(a).Post(ctx, "/"+a.ExternalID+"/subscribed_apps", url.Values{"subscribed_fields": {strings.Join(fields, ",")}}, nil)
}
