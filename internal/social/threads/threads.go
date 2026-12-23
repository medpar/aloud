// Package threads publishes to Threads.
//
// Docs (https://developers.facebook.com/documentation/threads/...):
//   - get-started/get-access-tokens-and-permissions, get-started/long-lived-tokens
//   - posts, create-posts, create-posts/polls, posts/quote-posts, posts/delete-posts
//   - reference/publishing, reference/user, reference/media-retrieval
//   - retrieve-and-manage-replies, reply-management, threads-mentions
//   - insights, reference/insights
//   - webhooks
//   - troubleshooting, troubleshooting/debug-access-token
package threads

import (
	"context"
	"net/url"
	"slices"
	"strings"

	"github.com/medpar/vocero/internal/social"
	"github.com/medpar/vocero/internal/social/meta"
)

const (
	host = "https://graph.threads.com"
	base = host + "/v1.0"

	canPublish  = "threads_content_publish"
	canDelete   = "threads_delete"
	canRead     = "threads_read_replies"
	canManage   = "threads_manage_replies"
	canMention  = "threads_manage_mentions"
	canInsights = "threads_manage_insights"
)

var scopes = []string{"threads_basic", canPublish, canDelete, canRead, canManage, canMention, canInsights}

const badVideo = "Export the video as MP4 with H.264 and AAC, at most 5 minutes and 1,920 pixels wide."

// faults explains the codes a failed container reports and the ones publishing
// documents.
var faults = meta.Faults{
	"FAILED_DOWNLOADING_VIDEO":         {Kind: social.Invalid, Message: "Threads could not download the video from this server.", Fix: "Check that the public address opens from outside your network, over HTTPS and without a login."},
	"FAILED_PROCESSING_AUDIO":          {Kind: social.Invalid, Message: "Threads could not process the sound of the video.", Fix: badVideo},
	"FAILED_PROCESSING_VIDEO":          {Kind: social.Invalid, Message: "Threads could not process the video.", Fix: badVideo},
	"INVALID_ASPEC_RATIO":              {Kind: social.Invalid, Message: "Threads does not accept the shape of this file.", Fix: "Crop it."},
	"INVALID_BIT_RATE":                 {Kind: social.Invalid, Message: "The bit rate of the video is too high for Threads.", Fix: badVideo},
	"INVALID_DURATION":                 {Kind: social.Invalid, Message: "The video is too long for Threads.", Fix: badVideo},
	"INVALID_FRAME_RATE":               {Kind: social.Invalid, Message: "Threads does not accept the frame rate of the video.", Fix: "Export it with 23 to 60 frames per second."},
	"INVALID_AUDIO_CHANNELS":           {Kind: social.Invalid, Message: "Threads does not accept the sound of the video.", Fix: badVideo},
	"INVALID_AUDIO_CHANNEL_LAYOUT":     {Kind: social.Invalid, Message: "Threads does not accept the sound of the video.", Fix: badVideo},
	"THREADS_API__LINK_LIMIT_EXCEEDED": {Kind: social.Invalid, Message: "A Threads post can have 5 different links.", Fix: "Remove some links."},
}

type provider struct{}

func init() { social.Register(provider{}) }

// Info implements social.Provider.
func (provider) Info() social.Info {
	return social.Info{
		ID:   "threads",
		Name: "Threads",
		Auth: "oauth",
		App: []social.Field{
			{Key: "client_id", Label: "Threads app ID", Type: "string", Required: true, Help: "In the settings of the Threads use case. It is not the Meta app ID at the top of the page."},
			{Key: "client_secret", Label: "Threads app secret", Type: "secret", Required: true, Help: "Next to the Threads app ID."},
			meta.VerifyToken, meta.AppSecret,
		},
		Limits: social.Limits{
			Text: maxText, TextUnit: social.UTF16,
			Images: 20, Videos: 20, MaxMedia: 20, Mixed: true,
			ImageTypes: []string{"image/jpeg", "image/png"}, VideoTypes: []string{"video/mp4", "video/quicktime"},
			ImageBytes: 8 << 20, ImagePixels: 4096, VideoBytes: 1 << 30, MaxVideoSecs: 5 * 60,
			Thread: 100, // no documented limit, but replies share a daily one
		},
		Options: []social.Field{
			{Key: "reply_control", Label: "Who can reply", Type: "select", Values: []social.Choice{
				{Value: "everyone", Label: "Everyone"}, {Value: "accounts_you_follow", Label: "Profiles you follow"}, {Value: "followers_only", Label: "Your followers"},
				{Value: "mentioned_only", Label: "Mentioned only"}, {Value: "parent_post_author_only", Label: "Author of the post you answer"}}},
			{Key: "topic_tag", Label: "Topic", Type: "string", Max: 50, Help: "One topic, without dots or ampersands."},
			{Key: "link_attachment", Label: "Link", Type: "string", Help: "Preview card for posts without media. The first link in the text is used when this is empty. The link of a Threads post quotes that post."},
			{Key: "poll", Label: "Poll answers", Type: "strings", Max: 4, Help: "Two to four answers of up to 25 characters. Only for posts without media."},
			{Key: "quote_post_id", Label: "Quote a post", Type: "string", Help: "ID of the post to quote."},
			{Key: "is_ghost_post", Label: "Ghost post", Type: "bool", Help: "Disappears after 24 hours. Text only."},
			{Key: "is_spoiler_media", Label: "Hide media as a spoiler", Type: "bool"},
			{Key: "enable_reply_approvals", Label: "Approve replies before they show", Type: "bool"},
			{Key: "is_made_with_ai", Label: "Label as made with AI", Type: "bool"},
		},
		Setup: []string{
			"Open the Meta developer page, click Create app and choose the use case Access the Threads API.",
			"Open Use cases, click Customize on that use case and add " + strings.Join(scopes[1:], ", ") + ".",
			"In the settings of the use case add this redirect URI, use it for the deauthorize and data deletion URLs too, and save: {callback}",
			"Copy the Threads app ID and Threads app secret from that page into the fields here.",
			"Click Add or Remove Threads Testers, then Add People, choose Threads Tester and enter the username of every account you will connect.",
			"Accept the invitation on threads.com under Settings, Account, Website permissions, then connect the account.",
			"Optional, for instant replies: in the webhooks of the use case enter {webhook} and the verify token {verify}, subscribe to replies and mentions, publish the app, and enter the Meta app secret here.",
		},
		SetupURL: meta.Console,
		Notes: []string{
			"Free. Accounts added as Threads testers need no App Review. Connecting accounts of other people does.",
			"Threads downloads the media from this server, so posts with media need a public HTTPS address.",
			"An account can publish 250 posts and 1,000 replies through apps in 24 hours, and delete 100.",
			"An emoji uses several of the 500 characters, because Threads counts its bytes.",
			"From March 22, 2027 only public profiles of people over 18 can use the Threads API. Until then a private profile has to be connected again every 90 days.",
			"Without App Review only mentions by testers of your app are visible.",
		},
		Callback: true,
	}
}

func api(a *social.Account) meta.API {
	return meta.API{Base: base, Token: a.Token.Access, Faults: faults}
}

// AuthURL implements social.OAuth.
func (provider) AuthURL(_ context.Context, r social.AuthRequest) (string, error) {
	return "https://threads.com/oauth/authorize?" + url.Values{
		"client_id":     {r.App["client_id"]},
		"redirect_uri":  {r.Redirect},
		"response_type": {"code"},
		"scope":         {strings.Join(scopes, ",")},
		"state":         {r.State},
	}.Encode(), nil
}

type grant struct {
	Access  string `json:"access_token"`
	Expires int64  `json:"expires_in"`
}

// Exchange implements social.OAuth.
func (provider) Exchange(ctx context.Context, r social.AuthRequest, callback url.Values) ([]social.Account, error) {
	if err := meta.Declined("Threads", callback); err != nil {
		return nil, err
	}
	id, secret := r.App["client_id"], r.App["client_secret"]
	g := meta.API{Base: base, Faults: faults}
	var short, long grant
	if err := g.Post(ctx, host+"/oauth/access_token", url.Values{
		"client_id":     {id},
		"client_secret": {secret},
		"grant_type":    {"authorization_code"},
		"redirect_uri":  {r.Redirect},
		"code":          {strings.TrimSuffix(callback.Get("code"), "#_")},
	}, &short); err != nil {
		return nil, err
	}
	if err := g.Get(ctx, host+"/access_token", url.Values{"grant_type": {"th_exchange_token"}, "client_secret": {secret}, "access_token": {short.Access}}, &long); err != nil {
		return nil, err
	}
	g.Token = "TH|" + id + "|" + secret // the app itself
	var info struct {
		Data struct {
			Scopes []string `json:"scopes"`
		} `json:"data"`
	}
	if err := g.Get(ctx, "/debug_token", url.Values{"input_token": {long.Access}}, &info); err != nil {
		return nil, err
	}
	if len(info.Data.Scopes) > 0 && !slices.Contains(info.Data.Scopes, canPublish) {
		return nil, social.Errf(social.Auth, "Threads did not give permission to publish.").
			WithFix("Add " + canPublish + " to the app, then connect again and leave every permission on.")
	}
	g.Token = long.Access
	var me struct {
		ID       meta.ID `json:"id"`
		Username string  `json:"username"`
		Name     string  `json:"name"`
		Picture  string  `json:"threads_profile_picture_url"`
	}
	if err := g.Get(ctx, "/me", url.Values{"fields": {"id,username,name,threads_profile_picture_url"}}, &me); err != nil {
		return nil, err
	}
	return []social.Account{{Platform: "threads", ExternalID: string(me.ID), Username: me.Username, Name: me.Name, Avatar: me.Picture,
		URL:   profile(me.Username),
		Token: social.Token{Access: long.Access, ExpiresAt: social.Expiry(long.Expires), Scopes: info.Data.Scopes}}}, nil
}

func profile(username string) string { return "https://www.threads.com/@" + username }

// Refresh implements social.Refresher. A token must be a day old and still
// valid to get another 60 days.
func (provider) Refresh(ctx context.Context, a *social.Account) (social.Token, error) {
	var out grant
	err := api(a).Get(ctx, host+"/refresh_access_token", url.Values{"grant_type": {"th_refresh_token"}, "access_token": {a.Token.Access}}, &out)
	if err != nil {
		return social.Token{}, err
	}
	return meta.Renewed(a.Token, out.Access, out.Expires), nil
}
