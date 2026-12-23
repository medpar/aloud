// Package slack posts to channels, either as an app with a bot token or
// through an incoming webhook (publishing only).
//
// Documentation this was written from (December 2026):
//
//	https://docs.slack.dev/reference/methods/chat.postMessage (and the other
//	chat.*, conversations.*, files.*, reactions.*, users.info and auth.test pages)
//	https://docs.slack.dev/messaging/working-with-files
//	https://docs.slack.dev/messaging/formatting-message-text
//	https://docs.slack.dev/messaging/sending-messages-using-incoming-webhooks
//	https://docs.slack.dev/app-manifests/configuring-apps-with-app-manifests
//	https://docs.slack.dev/apis/web-api/rate-limits
package slack

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"github.com/medpar/vocero/internal/social"
)

const api = "https://slack.com/api/"

// Manifest describes the Slack app to create, with exactly the permissions
// this package uses.
const Manifest = `display_information:
  name: Vocero
  description: Publishes scheduled posts and brings the replies back
features:
  bot_user:
    display_name: Vocero
    always_online: true
oauth_config:
  scopes:
    bot:
      - chat:write
      - chat:write.public
      - chat:write.customize
      - files:write
      - files:read
      - channels:read
      - channels:join
      - channels:history
      - groups:read
      - groups:history
      - reactions:read
      - reactions:write
      - users:read
settings:
  org_deploy_enabled: false
  socket_mode_enabled: false
  token_rotation_enabled: false
`

func init() { social.Register(provider{}) }

type provider struct{}

func (provider) Info() social.Info {
	return social.Info{
		ID:   "slack",
		Name: "Slack",
		Auth: "credentials",
		Connect: []social.Field{
			{Key: "bot_token", Label: "Bot token", Type: "secret", Help: "The complete way. It starts with xoxb-"},
			{Key: "channel", Label: "Channel", Type: "string", Help: "Only with a bot token. A name such as #news, a link or an ID. Leave it empty to pick from a list"},
			{Key: "webhook_url", Label: "Incoming webhook URL", Type: "secret", Help: "The quick way. It only sends text to one channel. Use this or a bot token, not both"},
		},
		Limits: social.Limits{
			Text: 4000, TextUnit: social.Runes,
			Images: 10, Videos: 10, Documents: 10, MaxMedia: 10, Mixed: true,
			ImageTypes: []string{"image/jpeg", "image/png", "image/gif", "image/webp"},
			VideoTypes: []string{"video/mp4", "video/quicktime", "video/webm"}, VideoBytes: 1 << 30,
			Thread: 50,
		},
		Options: []social.Field{
			{Key: "channel", Label: "Channel", Type: "choice", Help: "Leave empty for the connected channel. Needs a bot token"},
			{Key: "format", Label: "Formatting", Type: "select", Default: "mrkdwn", Values: []social.Choice{
				{Value: "mrkdwn", Label: "Slack style (*bold*, _italic_)"},
				{Value: "markdown", Label: "Markdown (**bold**, _italic_)"},
				{Value: "plain", Label: "Plain text"},
			}},
			{Key: "unfurl_links", Label: "Show link previews", Type: "bool", Default: true},
			{Key: "unfurl_media", Label: "Show media previews", Type: "bool", Default: true},
			{Key: "thread", Label: "Post inside a thread", Type: "string", Help: "Link to the message to answer"},
			{Key: "reply_broadcast", Label: "Also show it in the channel", Type: "bool", Help: "Only when posting inside a thread"},
			{Key: "username", Label: "Show as", Type: "string", Max: 80, Help: "Another name for this post. Webhooks ignore it"},
			{Key: "icon_emoji", Label: "Emoji as picture", Type: "string", Help: "For example :mega:. Webhooks ignore it"},
			{Key: "icon_url", Label: "Picture link", Type: "string"},
			{Key: "blocks", Label: "Blocks as JSON", Type: "text", Help: "A list of Block Kit blocks. The text is then only used in notifications"},
		},
		Setup: []string{
			"Open the link below. It creates the Slack app with the right permissions already filled in.",
			"Pick your workspace, choose Next and then Create.",
			"Choose Install App, then install it in your workspace and allow it.",
			"Open OAuth & Permissions, copy the Bot User OAuth Token and enter it here.",
			"For a private channel, type /invite @Vocero in it first.",
			"Quick way instead: turn on Incoming Webhooks in any Slack app, add one for your channel and enter its URL here.",
		},
		SetupURL: "https://api.slack.com/apps?new_app=1&manifest_yaml=" + url.QueryEscape(Manifest),
		Notes: []string{
			"Posting is free and needs no approval.",
			"An incoming webhook cannot send files, delete, edit or read replies. A bot token can.",
			"Slack does not report how many people saw a message.",
		},
	}
}

func isBot(a *social.Account) bool { return a.Meta["via"] == "bot" }

var (
	webhookURL  = regexp.MustCompile(`^https://hooks\.slack\.com/services/(\w+)/(\w+)/(\w+)$`)
	archiveLink = regexp.MustCompile(`/archives/([A-Z0-9]+)(?:/p(\d{10})(\d{6}))?`)
	channelID   = regexp.MustCompile(`^[CG][A-Z0-9]{6,}$`)
)

type channel struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Private  bool   `json:"is_private"`
	Member   bool   `json:"is_member"`
	Archived bool   `json:"is_archived"`
	Members  *int64 `json:"num_members"`
}

// Login connects an incoming webhook, or an app with one channel. An app
// without a channel returns every channel it can post to, for the user to pick.
func (provider) Login(ctx context.Context, f map[string]string) ([]social.Account, error) {
	token, hook, where := strings.TrimSpace(f["bot_token"]), strings.TrimSpace(f["webhook_url"]), strings.TrimSpace(f["channel"])
	switch {
	case token != "":
	case hook != "":
		return loginWebhook(ctx, hook)
	default:
		return nil, social.Errf(social.Invalid, "Enter a bot token or an incoming webhook URL.")
	}
	if !strings.HasPrefix(token, "xoxb-") && !strings.HasPrefix(token, "xoxp-") {
		return nil, social.Errf(social.Invalid, "That is not a bot token.").WithFix("Copy the Bot User OAuth Token. It starts with xoxb-.")
	}
	base := &social.Account{Token: social.Token{Access: token}, Meta: map[string]string{"via": "bot"}}
	var me struct {
		URL    string `json:"url"`
		Team   string `json:"team"`
		TeamID string `json:"team_id"`
		UserID string `json:"user_id"`
		BotID  string `json:"bot_id"`
	}
	if err := call(ctx, base, "auth.test", social.Request{Method: http.MethodPost}, &me); err != nil {
		return nil, err
	}
	account := func(c channel) social.Account {
		return social.Account{
			Platform: "slack", ExternalID: me.TeamID + "/" + c.ID, Name: "#" + c.Name, Username: me.Team,
			URL: me.URL + "archives/" + c.ID, Token: base.Token,
			Meta: map[string]string{"via": "bot", "channel": c.ID, "user": me.UserID, "bot": me.BotID},
		}
	}
	if m := archiveLink.FindStringSubmatch(where); m != nil {
		where = m[1]
	}
	if channelID.MatchString(where) {
		var out struct {
			Channel channel `json:"channel"`
		}
		if err := call(ctx, base, "conversations.info", social.Request{Form: url.Values{"channel": {where}}}, &out); err != nil {
			return nil, err
		}
		return []social.Account{account(out.Channel)}, nil
	}
	list, err := channels(ctx, base)
	if err != nil {
		return nil, err
	}
	name := strings.ToLower(strings.TrimPrefix(where, "#"))
	var out []social.Account
	for _, c := range list {
		if name == "" || c.Name == name {
			out = append(out, account(c))
		}
	}
	if len(out) == 0 {
		return nil, social.Errf(social.Invalid, "The Slack app sees no channel called %q.", where).WithFix("Check the name. For a private channel, invite the app there first.")
	}
	return out, nil
}

// channels lists where the app can post, the ones it is in first.
func channels(ctx context.Context, a *social.Account) ([]channel, error) {
	var in, rest []channel
	form := url.Values{"types": {"public_channel,private_channel"}, "exclude_archived": {"true"}, "limit": {"200"}}
	for range 50 {
		var page struct {
			Channels []channel `json:"channels"`
			More     cursor    `json:"response_metadata"`
		}
		if err := call(ctx, a, "conversations.list", social.Request{Form: form}, &page); err != nil {
			return nil, err
		}
		for _, c := range page.Channels {
			if c.Member {
				in = append(in, c)
			} else {
				rest = append(rest, c)
			}
		}
		if page.More.Next == "" {
			break
		}
		form.Set("cursor", page.More.Next)
	}
	return append(in, rest...), nil
}

type cursor struct {
	Next string `json:"next_cursor"`
}

func (provider) Choices(ctx context.Context, a *social.Account, field, query string) ([]social.Choice, error) {
	if !isBot(a) {
		return nil, social.ErrUnsupported("Choosing a channel").WithFix("A webhook belongs to one channel. Connect a bot token to use others.")
	}
	if field != "channel" {
		return nil, nil
	}
	list, err := channels(ctx, a)
	if err != nil {
		return nil, err
	}
	var out []social.Choice
	for _, c := range list {
		if strings.Contains(c.Name, strings.ToLower(strings.TrimPrefix(query, "#"))) {
			out = append(out, social.Choice{Value: c.ID, Label: "#" + c.Name})
		}
	}
	return out, nil
}

// AccountMetrics reports the members of the channel as followers.
func (provider) AccountMetrics(ctx context.Context, a *social.Account) (social.Metrics, error) {
	if !isBot(a) {
		return nil, social.ErrUnsupported("The member count")
	}
	var out struct {
		Channel channel `json:"channel"`
	}
	form := url.Values{"channel": {a.Meta["channel"]}, "include_num_members": {"true"}}
	if err := call(ctx, a, "conversations.info", social.Request{Form: form}, &out); err != nil {
		return nil, err
	}
	m := social.Metrics{}
	if out.Channel.Members != nil {
		m[social.Followers] = *out.Channel.Members
	}
	return m, nil
}

// call runs a Web API method. Slack answers almost every failure with status
// 200 and ok:false, so the body decides.
func call(ctx context.Context, a *social.Account, method string, r social.Request, out any) error {
	r.URL, r.Bearer = api+method, a.Token.Access
	res, err := social.Call(ctx, r, nil, readError)
	if err != nil {
		return err
	}
	var b answer
	if err := json.Unmarshal(res.Body, &b); err != nil {
		e := social.Errf(social.Transient, "Slack sent an answer Vocero could not read.")
		if r.Publishes {
			e.Kind = social.Uncertain
		}
		return e
	}
	if !b.OK {
		e := &social.Error{Status: res.Status}
		b.explain(e)
		if e.Kind == social.Transient && r.Publishes {
			// Slack warns that these may have worked in part.
			e.Kind, e.Fix = social.Uncertain, "The post may be live. Check the channel before you retry."
		}
		return e
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(res.Body, out)
}

type answer struct {
	OK       bool   `json:"ok"`
	Error    string `json:"error"`
	Needed   string `json:"needed"`
	Metadata struct {
		Messages []string `json:"messages"`
	} `json:"response_metadata"`
}

// readError only sees real HTTP errors, which are mostly rate limits.
func readError(r *social.Response, e *social.Error) {
	var b answer
	if json.Unmarshal(r.Body, &b) == nil && b.Error != "" {
		kind := e.Kind
		b.explain(e)
		if kind == social.Uncertain || kind == social.RateLimit {
			e.Kind = kind
		}
	} else if r.Status == http.StatusTooManyRequests {
		e.Message = "Slack asks to slow down."
	}
}

func (b answer) explain(e *social.Error) {
	e.Code = b.Error
	set := func(k social.Kind, message, fix string) { e.Kind, e.Message, e.Fix = k, message, fix }
	switch b.Error {
	case "invalid_auth", "not_authed", "account_inactive", "token_revoked", "token_expired", "no_permission":
		set(social.Auth, "Slack no longer accepts this connection.", "Install the app again in Slack, copy the new bot token and reconnect.")
	case "missing_scope":
		set(social.Auth, "The Slack app lacks the permission "+b.Needed+".", "Add it under OAuth & Permissions, reinstall the app and reconnect.")
	case "ratelimited", "rate_limited", "message_limit_exceeded":
		set(social.RateLimit, "Slack asks to slow down.", "")
	case "channel_not_found":
		set(social.Auth, "The Slack app cannot find this channel.", "If it is private, type /invite with the app's name in it.")
	case "not_in_channel":
		set(social.Auth, "The Slack app is not in this channel.", "Type /invite with the app's name in the channel.")
	case "is_archived":
		set(social.Auth, "This Slack channel is archived.", "Unarchive it or connect another one.")
	case "restricted_action", "restricted_action_read_only_channel", "restricted_action_thread_only_channel", "restricted_action_non_threadable_channel", "restricted_action_thread_locked":
		set(social.Invalid, "The workspace's settings do not let the app post here.", "Ask a workspace admin to allow it.")
	case "msg_too_long", "msg_blocks_too_long":
		set(social.Invalid, "The text is too long for Slack.", "")
	case "no_text":
		set(social.Invalid, "Slack does not take empty messages.", "")
	case "invalid_blocks", "invalid_blocks_format":
		set(social.Invalid, "The blocks are not valid.", strings.Join(b.Metadata.Messages, " "))
	case "message_not_found", "thread_not_found":
		set(social.Invalid, "This Slack message no longer exists.", "")
	case "cant_delete_message":
		set(social.Invalid, "Slack only lets the app delete its own messages.", "")
	case "cant_update_message":
		set(social.Invalid, "Slack only lets the app edit its own messages.", "")
	case "edit_window_closed":
		set(social.Invalid, "The workspace no longer allows edits to this message.", "")
	case "file_not_found":
		set(social.Transient, "Slack dropped the uploaded files before the post was made.", "")
	case "file_upload_size_restricted", "storage_limit_reached", "file_uploads_disabled":
		set(social.Invalid, "The workspace does not accept this file.", "Its storage may be full, or an admin limits uploads.")
	case "internal_error", "fatal_error", "service_unavailable", "request_timeout", "team_added_to_org":
		set(social.Transient, "Slack had a problem.", "")
	default:
		set(social.Invalid, "Slack refused the request: "+strings.ReplaceAll(b.Error, "_", " ")+".", "")
	}
}

func hasCode(err error, codes ...string) bool {
	var e *social.Error
	if !errors.As(err, &e) {
		return false
	}
	for _, c := range codes {
		if e.Code == c {
			return true
		}
	}
	return false
}

func first(s ...string) string {
	for _, v := range s {
		if v != "" {
			return v
		}
	}
	return ""
}
