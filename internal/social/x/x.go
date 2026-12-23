// Package x connects X (Twitter) in two ways: through the official pay-per-use
// API with the user's own developer app, or for free through the user's own
// Buffer account. Accounts of the second kind have Meta["via"] = "buffer".
//
// Official documentation (December 2026, OpenAPI 2.175):
//   - https://docs.x.com/fundamentals/authentication/oauth-2-0/authorization-code
//   - https://docs.x.com/x-api/posts/create-post
//   - https://docs.x.com/x-api/media/introduction (sizes, durations, categories)
//   - https://docs.x.com/x-api/media/quickstart/media-upload-chunked
//   - https://docs.x.com/x-api/users/get-mentions and /x-api/users/get-posts
//   - https://docs.x.com/x-api/direct-messages/manage/introduction
//   - https://docs.x.com/xchat/migrate-from-legacy-dms
//   - https://docs.x.com/x-api/getting-started/pricing
//   - https://docs.x.com/changelog (April 20, 2026: likes, follows and quote
//     posts left every self-serve plan, so they are not implemented here)
//   - https://developers.buffer.com (createPost, uploads, limits)
//   - https://support.buffer.com (X: supported posts and limits)
package x

import (
	"context"
	"encoding/json"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/medpar/vocero/internal/social"
)

const api = "https://api.x.com/2"

type provider struct{}

func init() { social.Register(provider{}) }

func (provider) Info() social.Info {
	return social.Info{
		ID:   "x",
		Name: "X",
		Auth: "oauth",
		Connect: []social.Field{
			{Key: "buffer_api_key", Label: "Buffer API key", Type: "secret", Required: true,
				Help: "Posts for free through your own Buffer account. Connect the X account in Buffer first, then create a key at publish.buffer.com/settings/api with access to your account, posts, insights and assets."},
		},
		App: []social.Field{
			{Key: "client_id", Label: "Client ID", Type: "string", Required: true, Help: "The OAuth 2.0 client ID, not the API key."},
			{Key: "client_secret", Label: "Client secret", Type: "secret", Required: true},
			{Key: "owner", Label: "Account that owns the app", Type: "string", Help: "The username you signed in to console.x.com with. Reading its own posts and mentions costs $0.001 instead of $0.005, and Vocero counts it that way."},
		},
		Limits: social.Limits{
			Text: 280, TextUnit: social.XWeighted,
			Images: 20, Videos: 1, MaxMedia: 20,
			ImageTypes: []string{"image/jpeg", "image/png", "image/webp", "image/gif"},
			VideoTypes: []string{"video/mp4", "video/quicktime", "video/webm"},
			ImageBytes: 5 << 20,
			VideoBytes: 512 << 20, MinVideoSecs: 0.5, MaxVideoSecs: 20 * 60,
			Thread: 25, // X has no documented limit; this is what its own composer and Buffer allow
		},
		Options: []social.Field{
			{Key: "reply_settings", Label: "Who can reply", Type: "select", Values: []social.Choice{
				{Value: "", Label: "Everyone"}, {Value: "following", Label: "Accounts you follow"}, {Value: "mentionedUsers", Label: "Only accounts you mention"},
				{Value: "subscribers", Label: "Your subscribers"}, {Value: "verified", Label: "Verified accounts"}}},
			{Key: "poll_options", Label: "Poll answers", Type: "strings", Max: 4, Help: "Two to four answers of up to 25 characters. A poll cannot have media."},
			{Key: "poll_minutes", Label: "Poll length in minutes", Type: "number", Default: 1440, Help: "From 5 minutes to 10080 (7 days)."},
			{Key: "link_in_reply", Label: "Move links to a reply", Type: "bool",
				Help: "Takes the links out of the post and puts them in a reply under it. X charges the reply for its link too, so this does not save money."},
			{Key: "reply_to", Label: "Reply to a post", Type: "string", Help: "The link or id of a post. Pay-per-use apps can only answer posts whose author mentioned or quoted this account."},
			{Key: "community_id", Label: "Community id", Type: "string", Help: "Posts in an X Community this account belongs to. It is the number in the community's link."},
			{Key: "share_with_followers", Label: "Also show a community post to followers", Type: "bool"},
			{Key: "made_with_ai", Label: "Made with AI", Type: "bool", Help: "Discloses that the media was generated with AI."},
			{Key: "paid_partnership", Label: "Paid partnership", Type: "bool", Help: "Discloses that the post is a paid promotion."},
		},
		Setup: []string{
			"Open console.x.com, sign in with X and accept the developer agreement.",
			"Create an app under Apps, then open its user authentication settings.",
			"Choose Read and write and Direct message as permissions, and Web App, Automated App or Bot as the type of app.",
			"Enter {callback} as the callback URL and your site as the website URL.",
			"Copy the OAuth 2.0 client ID and client secret here.",
			"Buy credits under Billing, because X charges for every request.",
		},
		SetupURL: "https://console.x.com",
		Notes: []string{
			"The official API charges $0.015 per post and $0.20 per post that contains a link. A thread pays for each of its posts.",
			"Reading also costs money: $0.001 for each of your own posts and mentions when the account owns the developer app, $0.005 when it does not, and $0.010 for each private message and each person who wrote. X charges for the same thing once per day.",
			"Through Buffer posting is free. Its free plan allows 3 channels and 1,000 API requests per channel every 30 days, and one post uses about three. Comments, private messages, polls and deleting are not available that way.",
			"Buffer's API terms forbid automated queries and services similar to Buffer, so Buffer could close the account you use for this. The official API is the safe choice.",
			"X removed likes, follows and quote posts from pay-per-use apps in April 2026.",
			"Pay-per-use apps can only reply to people who mentioned or quoted the account. Threads and replies to your own posts are not affected.",
			"X accepts one cashtag ($SYMBOL) per post from pay-per-use apps.",
			"From January 1, 2027 X encrypts private chats between accounts that use X Chat, and those messages cannot be read or sent here.",
			"X Premium accounts can write up to 25,000 characters. Reconnect the account after you subscribe or cancel.",
		},
	}
}

// longText is the limit of every X Premium tier.
const longText = "25000"

// setPlan records the longer text limit that comes with X Premium.
func setPlan(a *social.Account, subscription string) {
	if subscription != "" && !strings.EqualFold(subscription, "none") {
		a.Meta["text_limit"] = longText
	}
}

func call(ctx context.Context, a *social.Account, r social.Request, out any) error {
	r.URL, r.Bearer = api+r.URL, a.Token.Access
	_, err := social.Call(ctx, r, out, readError)
	return err
}

// readError understands X's problem documents and its OAuth errors.
func readError(r *social.Response, e *social.Error) {
	var p struct {
		Type, Title, Detail string
		Errors              []struct{ Message, Detail string }
		Error               string `json:"error"`
		Description         string `json:"error_description"`
	}
	if json.Unmarshal(r.Body, &p) != nil {
		return
	}
	e.Code = p.Type[strings.LastIndexByte(p.Type, '/')+1:]
	if p.Error != "" {
		e.Code = p.Error
	}
	detail := p.Detail
	for _, x := range p.Errors {
		if x.Message+x.Detail != "" {
			detail = strings.TrimSpace(x.Message + " " + x.Detail)
			break
		}
	}
	if detail == "" {
		detail = p.Description
	}
	if r.Status >= 500 {
		return
	}
	if detail != "" && r.Status != 429 {
		e.Message = "X refused this: " + strings.TrimSuffix(detail, ".") + "."
	}
	if r.Status == 429 && e.RetryAfter == 0 {
		if at, err := strconv.ParseInt(r.Header.Get("X-Rate-Limit-Reset"), 10, 64); err == nil {
			e.RetryAfter = max(time.Until(time.Unix(at, 0)), 0)
		}
	}
	switch lower := strings.ToLower(detail); {
	case e.Code == "credits-depleted" || r.Status == 402:
		e.Kind, e.Message, e.Fix = social.Invalid, "The X developer account has no credits left.", "Add credits at console.x.com under Billing, then try again."
	case e.Code == "spend-cap-reached":
		e.Kind, e.Message, e.Fix = social.Invalid, "The X developer account reached its spending cap.", "Raise the cap at console.x.com under Billing, then try again."
	case e.Code == "usage-capped":
		e.Kind, e.Message, e.Fix = social.Invalid, "The X developer app used up its monthly quota.", "Wait for next month or raise the limit at console.x.com."
	case e.Code == "missing-scopes", e.Code == "invalid_grant", r.Status == 400 && strings.Contains(lower, "token was invalid"):
		e.Kind, e.Message, e.Fix = social.Auth, "X no longer accepts this connection.", "Reconnect the account and accept every permission."
	case e.Code == "invalid_client", e.Code == "unauthorized_client":
		e.Kind, e.Message, e.Fix = social.Invalid, "X does not recognise the developer app.", "Check the client ID and secret in Settings, under Networks."
	case r.Status == 401:
		e.Message = "X no longer accepts this connection."
	case e.Code == "client-forbidden":
		e.Fix = "Check at console.x.com that the app is active and uses the pay-per-use plan."
	case e.Code == "encryption-required":
		e.Kind, e.Message, e.Fix = social.Unsupported, "This chat is encrypted by X Chat, so it only works in the X app.", ""
	case strings.Contains(lower, "duplicate"):
		e.Message, e.Fix = "X refused this because the account already posted the same text.", "Change the text."
	case strings.Contains(lower, "video longer than"):
		e.Fix = "Trim the video, or subscribe the account to X Premium."
	}
}

func postURL(username, id string) string {
	if username == "" {
		username = "i"
	}
	return "https://x.com/" + username + "/status/" + id
}

var statusID = regexp.MustCompile(`^(\d{1,19})$|/status(?:es)?/(\d{1,19})`)

// idOf accepts a post link or a bare id.
func idOf(target string) (string, error) {
	m := statusID.FindStringSubmatch(strings.TrimSpace(target))
	if m == nil {
		return "", social.Errf(social.Invalid, "%q is not a link to a post on X.", target).WithFix("Copy the link from the post's share menu.")
	}
	return m[1] + m[2], nil
}

func viaBuffer(a *social.Account) bool { return a.Meta["via"] == "buffer" }

// needsAPI is the answer for everything Buffer does not offer.
func needsAPI(what string) error {
	return social.ErrUnsupported(what).WithFix("It needs a connection through the official X API.")
}
