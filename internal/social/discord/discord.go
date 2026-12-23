// Package discord posts to channels and forums, either through a channel
// webhook (nothing to set up, publishing only) or through a bot.
//
// Documentation this was written from (API v10, December 2026):
//
//	https://docs.discord.com/developers/reference (user agent, uploads, errors)
//	https://docs.discord.com/developers/resources/message, /webhook, /channel, /poll, /guild, /user
//	https://docs.discord.com/developers/topics/permissions, /threads, /rate-limits
//	https://docs.discord.com/developers/topics/opcodes-and-status-codes
package discord

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/medpar/vocero/internal/social"
)

const (
	api = "https://discord.com/api/v10"
	cdn = "https://cdn.discordapp.com"
	// Discord blocks programs that do not introduce themselves in this format.
	userAgent = "DiscordBot (https://github.com/medpar/vocero, 1)"

	// What the bot needs: view, send, manage, embed, attach, history, mention
	// everyone, react, create and write in threads, polls, pins.
	permissions = 1<<6 | 1<<10 | 1<<11 | 1<<13 | 1<<14 | 1<<15 | 1<<16 | 1<<17 | 1<<34 | 1<<35 | 1<<38 | 1<<49 | 1<<51
)

// Channel types that take posts.
const (
	textChannel  = 0
	announcement = 5
	forum        = 15
	mediaForum   = 16
)

func init() { social.Register(provider{}) }

type provider struct{}

func (provider) Info() social.Info {
	return social.Info{
		ID:   "discord",
		Name: "Discord",
		Auth: "credentials",
		Connect: []social.Field{
			{Key: "webhook_url", Label: "Webhook URL", Type: "secret", Help: "The quick way. It publishes to one channel, without comments or numbers"},
			{Key: "bot_token", Label: "Bot token", Type: "secret", Help: "The complete way. Use this or a webhook, not both"},
			{Key: "channel", Label: "Channel", Type: "string", Help: "Only with a bot. A link or an ID. Leave it empty to pick from a list"},
		},
		Limits: social.Limits{
			Text: 2000, TextUnit: social.UTF16,
			Images: 10, Videos: 10, Documents: 10, MaxMedia: 10, Mixed: true,
			ImageTypes: []string{"image/jpeg", "image/png", "image/gif", "image/webp"},
			ImageBytes: 10 << 20,
			VideoTypes: []string{"video/mp4", "video/webm", "video/quicktime"}, VideoBytes: 20 << 20,
			Thread: 50,
		},
		Options: []social.Field{
			{Key: "channel", Label: "Channel", Type: "choice", Help: "Leave empty for the connected channel. Needs a bot"},
			{Key: "title", Label: "Forum post title", Type: "string", Max: 100, Help: "For forum channels. The start of the text is used when empty"},
			{Key: "tags", Label: "Forum tags", Type: "strings", Max: 5, Help: "Names of tags that exist in the forum"},
			{Key: "mentions", Label: "Who gets notified", Type: "select", Default: "users", Values: []social.Choice{
				{Value: "users", Label: "People mentioned"},
				{Value: "roles", Label: "People and roles mentioned"},
				{Value: "everyone", Label: "Everyone, when the text says @everyone or @here"},
				{Value: "none", Label: "Nobody"},
			}},
			{Key: "silent", Label: "Send without notification", Type: "bool"},
			{Key: "link_preview", Label: "Show link previews", Type: "bool", Default: true},
			{Key: "crosspost", Label: "Publish to servers that follow the channel", Type: "bool", Help: "For announcement channels. Needs a bot"},
			{Key: "pin", Label: "Pin the message", Type: "bool", Help: "Needs a bot"},
			{Key: "embed_title", Label: "Card title", Type: "string", Max: 256},
			{Key: "embed_description", Label: "Card text", Type: "text", Max: 4096},
			{Key: "embed_url", Label: "Card link", Type: "string"},
			{Key: "embed_image", Label: "Card image link", Type: "string"},
			{Key: "embed_color", Label: "Card color", Type: "string", Help: "For example #5865F2"},
			{Key: "embeds", Label: "Embeds as JSON", Type: "text", Help: "A list of Discord embed objects, for everything the card fields cannot do"},
			{Key: "poll_question", Label: "Poll question", Type: "string", Max: 300, Help: "Leave empty to ask the text of the post"},
			{Key: "poll_options", Label: "Poll answers", Type: "strings", Max: 10, Help: "Up to 10 answers of 55 characters"},
			{Key: "poll_hours", Label: "Poll length in hours", Type: "number", Default: 24, Help: "Up to 768"},
			{Key: "poll_multiple", Label: "Allow several answers", Type: "bool"},
			{Key: "username", Label: "Show as", Type: "string", Max: 80, Help: "Another name for this post. Needs a webhook"},
			{Key: "avatar_url", Label: "Picture link", Type: "string", Help: "Another picture for this post. Needs a webhook"},
		},
		Setup: []string{
			"Quick way: in Discord, open the channel's settings, then Integrations, then Webhooks.",
			"Choose New webhook, then Copy webhook URL, and enter it here.",
			"Complete way: open the developer portal, choose New Application and open its Bot page.",
			"Choose Reset Token and copy the token.",
			"On the same page, turn on Message Content Intent so replies can be read.",
			"Enter the token here. If the bot is not in your server yet, Vocero gives you the link to add it.",
		},
		SetupURL: "https://discord.com/developers/applications",
		Notes: []string{
			"Posting is free and needs no approval.",
			"Files can have up to 20 MB each and 25 MB together.",
			"@everyone, @here and roles notify nobody unless you turn that on for the post.",
			"Webhooks can publish, edit and delete. Replies, reactions and member counts need a bot.",
		},
	}
}

func isBot(a *social.Account) bool { return a.Meta["via"] == "bot" }

var (
	webhookURL  = regexp.MustCompile(`^https://(?:\w+\.)?discord(?:app)?\.com/api/(?:v\d+/)?webhooks/(\d+)/([\w-]+)`)
	channelLink = regexp.MustCompile(`discord(?:app)?\.com/channels/\d+/(\d+)`)
	digits      = regexp.MustCompile(`^\d+$`)
)

// Login connects a webhook, or a bot with one channel. A bot without a channel
// returns every channel it can see, for the user to pick.
func (provider) Login(ctx context.Context, f map[string]string) ([]social.Account, error) {
	hook, token := strings.TrimSpace(f["webhook_url"]), strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(f["bot_token"]), "Bot "))
	switch {
	case hook != "":
		return loginWebhook(ctx, hook)
	case token != "":
		return loginBot(ctx, token, strings.TrimSpace(f["channel"]))
	}
	return nil, social.Errf(social.Invalid, "Enter a webhook URL or a bot token.")
}

func loginWebhook(ctx context.Context, hook string) ([]social.Account, error) {
	m := webhookURL.FindStringSubmatch(hook)
	if m == nil {
		return nil, social.Errf(social.Invalid, "That is not a Discord webhook URL.").WithFix("It starts with https://discord.com/api/webhooks/.")
	}
	a := social.Account{
		Platform: "discord", ExternalID: m[1], Token: social.Token{Access: m[2]},
		Meta: map[string]string{"via": "webhook"},
	}
	var w struct {
		Name    string `json:"name"`
		Avatar  string `json:"avatar"`
		Channel string `json:"channel_id"`
		Guild   string `json:"guild_id"`
	}
	if err := call(ctx, &a, social.Request{URL: hookPath(&a)}, &w); err != nil {
		return nil, err
	}
	a.Name, a.Meta["channel"], a.Meta["guild"] = w.Name, w.Channel, w.Guild
	a.URL = channelURL(w.Guild, w.Channel)
	if w.Avatar != "" {
		a.Avatar = cdn + "/avatars/" + m[1] + "/" + w.Avatar + ".png"
	}
	return []social.Account{a}, nil
}

type channel struct {
	ID       string `json:"id"`
	Type     int    `json:"type"`
	Guild    string `json:"guild_id"`
	Name     string `json:"name"`
	Position int    `json:"position"`
	Parent   string `json:"parent_id"`
	Tags     []struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	} `json:"available_tags"`
}

func (c channel) takesPosts() bool {
	return c.Type == textChannel || c.Type == announcement || c.Type == forum || c.Type == mediaForum
}

func (c channel) isForum() bool { return c.Type == forum || c.Type == mediaForum }

type guild struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Icon    string `json:"icon"`
	Members *int64 `json:"approximate_member_count"`
}

func loginBot(ctx context.Context, token, where string) ([]social.Account, error) {
	base := &social.Account{Token: social.Token{Access: token}, Meta: map[string]string{"via": "bot"}}
	var me struct {
		ID string `json:"id"`
	}
	if err := call(ctx, base, social.Request{URL: "/users/@me"}, &me); err != nil {
		return nil, err
	}
	account := func(g guild, c channel) social.Account {
		a := social.Account{
			Platform: "discord", ExternalID: c.ID, Name: "#" + c.Name, Username: g.Name, URL: channelURL(g.ID, c.ID), Token: base.Token,
			Meta: map[string]string{"via": "bot", "bot": me.ID, "guild": g.ID, "type": strconv.Itoa(c.Type)},
		}
		if g.Icon != "" {
			a.Avatar = cdn + "/icons/" + g.ID + "/" + g.Icon + ".png"
		}
		return a
	}
	if where != "" {
		if m := channelLink.FindStringSubmatch(where); m != nil {
			where = m[1]
		}
		if !digits.MatchString(where) {
			return nil, social.Errf(social.Invalid, "That is not a channel link or ID.").WithFix("Right-click the channel in Discord and choose Copy Link, or leave the field empty.")
		}
		var c channel
		if err := call(ctx, base, social.Request{URL: "/channels/" + where}, &c); err != nil {
			return nil, err
		}
		if !c.takesPosts() {
			return nil, social.Errf(social.Invalid, "Discord does not take posts in this kind of channel.").WithFix("Pick a text, announcement or forum channel.")
		}
		var g guild
		if err := call(ctx, base, social.Request{URL: "/guilds/" + c.Guild}, &g); err != nil {
			return nil, err
		}
		return []social.Account{account(g, c)}, nil
	}
	var guilds []guild
	if err := call(ctx, base, social.Request{URL: "/users/@me/guilds"}, &guilds); err != nil {
		return nil, err
	}
	var out []social.Account
	for _, g := range guilds {
		list, err := channels(ctx, base, g.ID)
		if err != nil {
			return nil, err
		}
		for _, c := range list {
			out = append(out, account(g, c))
		}
	}
	if len(out) == 0 {
		return nil, social.Errf(social.Invalid, "The bot is not in any server with a channel it can see.").
			WithFix(fmt.Sprintf("Open https://discord.com/oauth2/authorize?client_id=%s&scope=bot&permissions=%d, add the bot and connect again.", me.ID, permissions))
	}
	return out, nil
}

func channels(ctx context.Context, a *social.Account, guildID string) ([]channel, error) {
	var all, out []channel
	if err := call(ctx, a, social.Request{URL: "/guilds/" + guildID + "/channels"}, &all); err != nil {
		return nil, err
	}
	for _, c := range all {
		if c.takesPosts() {
			out = append(out, c)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Position < out[j].Position })
	return out, nil
}

// Choices lists the channels of the server.
func (provider) Choices(ctx context.Context, a *social.Account, field, query string) ([]social.Choice, error) {
	if !isBot(a) {
		return nil, social.ErrUnsupported("Choosing a channel").WithFix("A webhook belongs to one channel. Connect a bot to use others.")
	}
	if field != "channel" {
		return nil, nil
	}
	list, err := channels(ctx, a, a.Meta["guild"])
	if err != nil {
		return nil, err
	}
	var out []social.Choice
	for _, c := range list {
		if strings.Contains(strings.ToLower(c.Name), strings.ToLower(strings.TrimPrefix(query, "#"))) {
			out = append(out, social.Choice{Value: c.ID, Label: "#" + c.Name})
		}
	}
	return out, nil
}

// AccountMetrics reports the members of the server as followers.
func (provider) AccountMetrics(ctx context.Context, a *social.Account) (social.Metrics, error) {
	if !isBot(a) {
		return nil, social.ErrUnsupported("The member count")
	}
	var g guild
	if err := call(ctx, a, social.Request{URL: "/guilds/" + a.Meta["guild"], Query: url.Values{"with_counts": {"true"}}}, &g); err != nil {
		return nil, err
	}
	m := social.Metrics{}
	if g.Members != nil {
		m[social.Followers] = *g.Members
	}
	return m, nil
}

func channelURL(guild, channel string) string {
	return "https://discord.com/channels/" + guild + "/" + channel
}

// hookPath is the address of a webhook, which includes its secret.
func hookPath(a *social.Account) string {
	return "/webhooks/" + a.ExternalID + "/" + a.Token.Access
}

func call(ctx context.Context, a *social.Account, r social.Request, out any) error {
	r.URL = api + r.URL
	r.Header = map[string]string{"User-Agent": userAgent}
	if isBot(a) {
		r.Header["Authorization"] = "Bot " + a.Token.Access
	}
	_, err := social.Call(ctx, r, out, readError)
	var e *social.Error
	if errors.As(err, &e) && e.Err != nil {
		// Webhook secrets are part of the address, and Go puts it in errors.
		e.Err = errors.New(strings.ReplaceAll(e.Err.Error(), a.Token.Access, "<token>"))
	}
	return err
}

// Discord's error codes.
const (
	unknownChannel = "10003"
	unknownMessage = "10008"
	threadExists   = "160004"
)

func readError(r *social.Response, e *social.Error) {
	var b struct {
		Code       int     `json:"code"`
		Message    string  `json:"message"`
		RetryAfter float64 `json:"retry_after"`
		Errors     any     `json:"errors"`
	}
	json.Unmarshal(r.Body, &b)
	e.Code = strconv.Itoa(b.Code)
	set := func(k social.Kind, message, fix string) { e.Kind, e.Message, e.Fix = k, message, fix }
	switch b.Code {
	case 10003:
		set(social.Auth, "This Discord channel no longer exists.", "Connect another channel.")
	case 10008:
		set(social.Invalid, "This Discord message no longer exists.", "")
	case 10015, 50027:
		set(social.Auth, "This Discord webhook was deleted.", "Create a new one in the channel's settings and connect it.")
	case 20016, 20028:
		set(social.RateLimit, "Discord asks to slow down in this channel.", "")
	case 30046:
		set(social.RateLimit, "This message was edited too often. Discord allows it again later.", "")
	case 40005:
		set(social.Invalid, "The files are too large for Discord.", "Each can have up to 20 MB, and all together 25 MB.")
	case 40067:
		set(social.Invalid, "This forum asks for at least one tag.", "Add one in the post's Discord options.")
	case 50001:
		set(social.Auth, "The bot cannot see this Discord channel.", "Give the bot access in the channel's permissions.")
	case 50006:
		set(social.Invalid, "Discord does not take empty messages.", "Add text, a file or a card.")
	case 50013:
		set(social.Auth, "The bot lacks a permission in this Discord channel.", "Check its role in the server settings, then try again.")
	case 200000, 200001:
		set(social.Invalid, "The server's AutoMod rules blocked this text.", "Change the text or the AutoMod rule.")
	case 220001:
		set(social.Invalid, "This webhook belongs to a forum, where every post needs a title.", "Fill in \"Forum post title\".")
	case 220003:
		set(social.Invalid, "Only forum channels take a post title.", "Remove \"Forum post title\".")
	default:
		switch {
		case r.Status == http.StatusUnauthorized:
			set(social.Auth, "Discord does not accept this bot token.", "Copy a new one from the developer portal and reconnect.")
		case r.Status == http.StatusTooManyRequests:
			e.Message = "Discord asks to slow down."
		case e.Kind == social.Invalid && b.Message != "":
			e.Message = "Discord refused the request: " + strings.TrimRight(first(firstDetail(b.Errors), b.Message), ".") + "."
		}
	}
	if e.Kind == social.RateLimit {
		e.RetryAfter = max(e.RetryAfter, time.Duration(b.RetryAfter*float64(time.Second)))
	}
}

// firstDetail digs the first sentence out of Discord's nested form errors.
func firstDetail(v any) string {
	m, ok := v.(map[string]any)
	if !ok {
		return ""
	}
	if list, ok := m["_errors"].([]any); ok && len(list) > 0 {
		if x, ok := list[0].(map[string]any); ok {
			s, _ := x["message"].(string)
			return s
		}
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if s := firstDetail(m[k]); s != "" {
			if strings.Contains(s, " (") || digits.MatchString(k) || k == "message" {
				return s
			}
			return k + ": " + s
		}
	}
	return ""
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
