// Package tiktok publishes to TikTok with the Content Posting API and reads
// public videos and profile totals with the Display API.
//
// Docs:
//   - https://developers.tiktok.com/doc/login-kit-web
//   - https://developers.tiktok.com/doc/oauth-get-a-user-access-token
//   - https://developers.tiktok.com/doc/oauth-refresh-a-user-access-token
//   - https://developers.tiktok.com/doc/content-posting-api-reference-query-creator-info
//   - https://developers.tiktok.com/doc/content-posting-api-reference-direct-post
//   - https://developers.tiktok.com/doc/content-posting-api-reference-upload-video
//   - https://developers.tiktok.com/doc/content-posting-api-reference-photo-post
//   - https://developers.tiktok.com/doc/content-posting-api-reference-get-video-status
//   - https://developers.tiktok.com/doc/content-posting-api-media-transfer-guide
//   - https://developers.tiktok.com/doc/content-sharing-guidelines
//   - https://developers.tiktok.com/doc/tiktok-api-v2-video-list
//   - https://developers.tiktok.com/doc/tiktok-api-v2-video-query
//   - https://developers.tiktok.com/doc/tiktok-api-v2-get-user-info
package tiktok

import (
	"context"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/medpar/vocero/internal/social"
)

const (
	id      = "tiktok"
	authURL = "https://www.tiktok.com/v2/auth/authorize/"
	api     = "https://open.tiktokapis.com/v2"

	scopeBasic   = "user.info.basic"
	scopeProfile = "user.info.profile"
	scopeStats   = "user.info.stats"
	scopeList    = "video.list"
	scopePublish = "video.publish"
	scopeUpload  = "video.upload"
)

var allScopes = []string{scopeBasic, scopeProfile, scopeStats, scopeList, scopePublish, scopeUpload}

func init() { social.Register(Provider{}) }

// Provider is the TikTok adapter.
type Provider struct{}

// Info implements social.Provider.
func (Provider) Info() social.Info {
	return social.Info{
		ID: id, Name: "TikTok", Auth: "oauth", Callback: true,
		App: []social.Field{
			{Key: "client_id", Label: "Client key", Type: "string", Required: true},
			{Key: "client_secret", Label: "Client secret", Type: "secret", Required: true},
			{Key: "scopes", Label: "Scopes", Type: "string", Default: strings.Join(allScopes, ","),
				Help: "TikTok refuses to connect when Vocero asks for a scope your app does not have. Remove those here."},
		},
		Limits: social.Limits{
			Text: 2200, TextUnit: social.UTF16, Title: 90,
			Images: 35, Videos: 1, NeedsMedia: true,
			// TikTok asks for photos of at most "1080p". Holding the longest side
			// to 1080 meets every reading of that.
			ImageTypes: []string{"image/jpeg", "image/webp"}, ImageBytes: 20_000_000, ImagePixels: 1080,
			VideoTypes: []string{"video/mp4", "video/quicktime", "video/webm"}, VideoBytes: 4_000_000_000, MaxVideoSecs: 600,
		},
		Options: []social.Field{
			{Key: "mode", Label: "How to post", Type: "select", Default: "direct", Values: []social.Choice{
				{Value: "direct", Label: "Publish directly"},
				{Value: "inbox", Label: "Send to the TikTok app as a draft"},
			}, Help: "A draft arrives in the TikTok inbox, where you add the caption and post it yourself. It works before TikTok audits your app."},
			{Key: "privacy_level", Label: "Who can see it", Type: "choice",
				Help: "Required to publish directly. TikTok asks that you choose this for every post."},
			{Key: "allow_comment", Label: "Allow comments", Type: "bool", Default: false},
			{Key: "allow_duet", Label: "Allow duets", Type: "bool", Default: false, Help: "Videos only."},
			{Key: "allow_stitch", Label: "Allow stitches", Type: "bool", Default: false, Help: "Videos only."},
			{Key: "brand_organic_toggle", Label: "Promotes your own brand", Type: "bool", Default: false,
				Help: "TikTok labels the post \"Promotional content\"."},
			{Key: "brand_content_toggle", Label: "Paid partnership", Type: "bool", Default: false,
				Help: "TikTok labels the post \"Paid partnership\". It cannot be private."},
			{Key: "is_aigc", Label: "Made with AI", Type: "bool", Default: false},
			{Key: "title", Label: "Photo title", Type: "string", Max: 90, Help: "Photo posts only. Videos use the text as their caption."},
			{Key: "auto_add_music", Label: "Add recommended music", Type: "bool", Default: false, Help: "Photo posts only."},
			{Key: "cover_seconds", Label: "Cover frame (seconds)", Type: "number", Help: "Moment of the video to use as the cover. TikTok uses the first frame by default."},
		},
		Setup: []string{
			"Open developers.tiktok.com, log in, and choose Manage apps, then Connect an app.",
			"Add the Login Kit product, turn on Web, and enter this redirect URI: {callback}",
			"Add the Content Posting API product and turn on Direct Post.",
			"Under Scopes, add user.info.profile, user.info.stats, video.list, video.publish and video.upload.",
			"For photo posts, open URL properties and verify the address of this Vocero server.",
			"Create a sandbox and add your TikTok account as a target user to try it, or submit the app for review.",
			"Copy the client key and client secret here.",
		},
		SetupURL: "https://developers.tiktok.com/apps/",
		Notes: []string{
			"Until TikTok audits your app, direct posts are only visible to you, the TikTok account must be private when posting, and at most 5 accounts can post per day.",
			"TikTok's rules say that apps made only for yourself or your team do not pass the audit. Draft mode does not need it: Vocero sends the media and you press Post in the TikTok app.",
			"In draft mode TikTok does not accept a caption for videos, and it holds at most 5 unfinished drafts per 24 hours.",
			"TikTok allows about 15 direct posts per account per day, counted across every app you use.",
			"TikTok downloads photos from your server, so photo posts need a public HTTPS address that you verified in the TikTok developer portal. Videos are uploaded and do not.",
			"By publishing here you agree to TikTok's Music Usage Confirmation, and for paid partnerships to its Branded Content Policy.",
			"TikTok gives apps no access to comments or messages, and no way to delete or edit a post.",
		},
	}
}

// AuthURL implements social.OAuth. TikTok documents PKCE for mobile and
// desktop apps only, so the web flow relies on state and the client secret.
func (Provider) AuthURL(_ context.Context, r social.AuthRequest) (string, error) {
	scopes := strings.ReplaceAll(r.App["scopes"], " ", "")
	if scopes == "" {
		scopes = strings.Join(allScopes, ",")
	}
	return authURL + "?" + url.Values{
		"client_key":    {r.App["client_id"]},
		"scope":         {scopes},
		"response_type": {"code"},
		"redirect_uri":  {r.Redirect},
		"state":         {r.State},
	}.Encode(), nil
}

// Exchange implements social.OAuth.
func (Provider) Exchange(ctx context.Context, r social.AuthRequest, callback url.Values) ([]social.Account, error) {
	if e := callback.Get("error"); e != "" {
		err := social.Errf(social.Auth, "TikTok did not authorize the connection (%s).", e)
		if e == "access_denied" {
			err.Message = "The TikTok permission request was declined."
		} else if d := callback.Get("error_description"); d != "" {
			err.Message = "TikTok did not authorize the connection: " + d
		}
		err.Code = e
		return nil, err
	}
	tok, err := token(ctx, r.App, url.Values{
		"code":         {callback.Get("code")},
		"grant_type":   {"authorization_code"},
		"redirect_uri": {r.Redirect},
	})
	if err != nil {
		return nil, err
	}
	if !slices.Contains(tok.Scopes, scopePublish) && !slices.Contains(tok.Scopes, scopeUpload) {
		return nil, social.Errf(social.Auth, "TikTok connected without permission to post.").
			WithFix("Connect again and leave the posting permission on.")
	}
	a := social.Account{Platform: id, Token: tok, App: r.App}
	// Asking for a field outside the granted scopes fails the whole call.
	fields := "open_id,avatar_url,display_name"
	if slices.Contains(tok.Scopes, scopeProfile) {
		fields += ",username,profile_deep_link"
	}
	u, err := getUser(ctx, &a, fields)
	if err != nil {
		return nil, err
	}
	a.ExternalID, a.Name, a.Username, a.Avatar, a.URL = u.OpenID, u.Name, u.Username, u.Avatar, u.URL
	if a.Username != "" {
		a.URL = "https://www.tiktok.com/@" + a.Username
	}
	a.App = nil // only needed for the calls above
	return []social.Account{a}, nil
}

// Refresh implements social.Refresher. TikTok may rotate the refresh token,
// so the new one always replaces the old.
func (Provider) Refresh(ctx context.Context, a *social.Account) (social.Token, error) {
	return token(ctx, a.App, url.Values{"grant_type": {"refresh_token"}, "refresh_token": {a.Token.Refresh}})
}

func token(ctx context.Context, app map[string]string, form url.Values) (social.Token, error) {
	form.Set("client_key", app["client_id"])
	form.Set("client_secret", app["client_secret"])
	var t struct {
		Access      string `json:"access_token"`
		Refresh     string `json:"refresh_token"`
		ExpiresIn   int64  `json:"expires_in"`
		Scope       string `json:"scope"`
		Error       string `json:"error"`
		Description string `json:"error_description"`
	}
	// OAuth errors can arrive with HTTP 200, so the body decides.
	res, err := social.Call(ctx, social.Request{URL: api + "/oauth/token/", Form: form}, &t, readOAuthError)
	if err != nil {
		return social.Token{}, err
	}
	if t.Error != "" || t.Access == "" {
		e := social.Errf(social.Invalid, "TikTok refused the connection.")
		readOAuthError(res, e)
		return social.Token{}, e
	}
	return social.Token{Access: t.Access, Refresh: t.Refresh, ExpiresAt: social.Expiry(t.ExpiresIn),
		Scopes: strings.Split(t.Scope, ",")}, nil
}

type user struct {
	OpenID    string `json:"open_id"`
	Avatar    string `json:"avatar_url"`
	Name      string `json:"display_name"`
	Username  string `json:"username"`
	URL       string `json:"profile_deep_link"`
	Followers *int64 `json:"follower_count"`
	Following *int64 `json:"following_count"`
	Likes     *int64 `json:"likes_count"`
	Videos    *int64 `json:"video_count"`
}

func getUser(ctx context.Context, a *social.Account, fields string) (user, error) {
	var out struct {
		User user `json:"user"`
	}
	err := call(ctx, a, social.Request{URL: api + "/user/info/", Query: url.Values{"fields": {fields}}}, &out)
	return out.User, err
}

// creator is what TikTok allows this account to do right now. It changes when
// the person edits their settings, so it is read before every direct post.
type creator struct {
	Username       string   `json:"creator_username"`
	Privacy        []string `json:"privacy_level_options"`
	CommentOff     bool     `json:"comment_disabled"`
	DuetOff        bool     `json:"duet_disabled"`
	StitchOff      bool     `json:"stitch_disabled"`
	MaxVideoLength float64  `json:"max_video_post_duration_sec"`
}

func getCreator(ctx context.Context, a *social.Account) (creator, error) {
	var c creator
	err := call(ctx, a, social.Request{Method: "POST", URL: api + "/post/publish/creator_info/query/",
		Header: map[string]string{"Content-Type": "application/json; charset=UTF-8"}}, &c)
	return c, err
}

var privacyLabels = map[string]string{
	"PUBLIC_TO_EVERYONE":    "Everyone",
	"MUTUAL_FOLLOW_FRIENDS": "Friends",
	"FOLLOWER_OF_CREATOR":   "Followers",
	"SELF_ONLY":             "Only me",
}

func privacyLabel(v string) string {
	if l := privacyLabels[v]; l != "" {
		return l
	}
	return v
}

// Choices implements social.Chooser for privacy_level.
func (Provider) Choices(ctx context.Context, a *social.Account, field, _ string) ([]social.Choice, error) {
	if field != "privacy_level" {
		return nil, social.Errf(social.Invalid, "TikTok has no list for %q.", field)
	}
	c, err := getCreator(ctx, a)
	if err != nil {
		return nil, err
	}
	out := make([]social.Choice, 0, len(c.Privacy))
	for _, v := range c.Privacy {
		out = append(out, social.Choice{Value: v, Label: privacyLabel(v)})
	}
	return out, nil
}

type video struct {
	ID          string `json:"id"`
	CreateTime  int64  `json:"create_time"`
	Cover       string `json:"cover_image_url"`
	URL         string `json:"share_url"`
	Description string `json:"video_description"`
	Title       string `json:"title"`
	Likes       *int64 `json:"like_count"`
	Comments    *int64 `json:"comment_count"`
	Shares      *int64 `json:"share_count"`
	Views       *int64 `json:"view_count"`
}

const statFields = "id,like_count,comment_count,share_count,view_count"

func (v video) metrics() social.Metrics {
	return metrics(map[string]*int64{social.Likes: v.Likes, social.Comments: v.Comments, social.Shares: v.Shares, social.Views: v.Views})
}

func metrics(in map[string]*int64) social.Metrics {
	m := social.Metrics{}
	for k, v := range in {
		if v != nil {
			m[k] = *v
		}
	}
	return m
}

// AccountMetrics implements social.AccountAnalyst.
func (Provider) AccountMetrics(ctx context.Context, a *social.Account) (social.Metrics, error) {
	u, err := getUser(ctx, a, "follower_count,following_count,likes_count,video_count")
	if err != nil {
		return nil, err
	}
	return metrics(map[string]*int64{social.Followers: u.Followers, social.Following: u.Following,
		social.Likes: u.Likes, social.Posts: u.Videos}), nil
}

// PostMetrics implements social.PostAnalyst. A post that was still processing
// when it was published is stored under its publish id, so that id is resolved
// first. TikTok reports nothing for posts that are not public.
func (Provider) PostMetrics(ctx context.Context, a *social.Account, ids []string) (map[string]social.Metrics, error) {
	asked := map[string]string{} // video id -> id the caller knows
	var videos []string
	for _, v := range ids {
		real := v
		if !isVideoID(v) {
			st, err := getStatus(ctx, a, v)
			if k := social.KindOf(err); err != nil && k != social.Invalid {
				return nil, err
			}
			if real = st.postID(); real == "" {
				continue
			}
		}
		asked[real] = v
		videos = append(videos, real)
	}
	out := map[string]social.Metrics{}
	for batch := range slices.Chunk(videos, 20) {
		var res struct {
			Videos []video `json:"videos"`
		}
		err := call(ctx, a, social.Request{URL: api + "/video/query/", Query: url.Values{"fields": {statFields}},
			JSON: map[string]any{"filters": map[string]any{"video_ids": batch}}}, &res)
		if err != nil {
			return nil, err
		}
		for _, v := range res.Videos {
			out[asked[v.ID]] = v.metrics()
		}
	}
	return out, nil
}

func isVideoID(s string) bool { return s != "" && strings.Trim(s, "0123456789") == "" }

// RecentPosts implements social.PostLister.
func (Provider) RecentPosts(ctx context.Context, a *social.Account, since time.Time, limit int) ([]social.ExternalPost, error) {
	var out []social.ExternalPost
	body := map[string]any{"max_count": 20}
	for {
		var page struct {
			Videos  []video `json:"videos"`
			Cursor  int64   `json:"cursor"`
			HasMore bool    `json:"has_more"`
		}
		err := call(ctx, a, social.Request{URL: api + "/video/list/", JSON: body,
			Query: url.Values{"fields": {statFields + ",create_time,cover_image_url,share_url,video_description,title"}}}, &page)
		if err != nil {
			return nil, err
		}
		for _, v := range page.Videos {
			at := time.Unix(v.CreateTime, 0).UTC()
			if at.Before(since) || limit > 0 && len(out) == limit {
				return out, nil
			}
			text := v.Description
			if text == "" {
				text = v.Title
			}
			out = append(out, social.ExternalPost{ID: v.ID, URL: v.URL, Text: text, Image: v.Cover, At: at, Stats: v.metrics()})
		}
		if !page.HasMore || len(page.Videos) == 0 {
			return out, nil
		}
		body["cursor"] = page.Cursor
	}
}
