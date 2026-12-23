// Package telegram posts to channels and groups through a bot.
//
// Documentation this was written from (Bot API 10.5, November 2026):
//
//	https://core.telegram.org/bots/api
//	https://core.telegram.org/bots/faq (limits)
//	https://core.telegram.org/bots/features#botfather
package telegram

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/medpar/vocero/internal/social"
)

const api = "https://api.telegram.org/bot"

func init() { social.Register(provider{}) }

type provider struct{}

func (provider) Info() social.Info {
	return social.Info{
		ID:   "telegram",
		Name: "Telegram",
		Auth: "credentials",
		Connect: []social.Field{
			{Key: "token", Label: "Bot token", Type: "secret", Required: true, Help: "From @BotFather. It looks like 123456:ABC-DEF"},
			{Key: "chat", Label: "Channel or group", Type: "string", Required: true, Help: "For example @mychannel, a t.me link, or a number such as -1001234567890"},
		},
		App: []social.Field{
			{Key: "webhook_secret", Label: "Webhook secret", Type: "secret", Help: "Any long random text. It proves that comments and messages really come from Telegram"},
		},
		Limits: social.Limits{
			Text: 4096, TextUnit: social.Runes,
			Images: 10, Videos: 10, Documents: 10, MaxMedia: 10, Mixed: true,
			ImageTypes: []string{"image/jpeg", "image/png", "image/webp", "image/gif"},
			ImageBytes: 10 << 20, ImagePixels: 5000, // width + height may not exceed 10000
			MinAspect: 0.05, MaxAspect: 20,
			VideoTypes: []string{"video/mp4"}, VideoBytes: 50 << 20,
			Thread: 20,
		},
		Options: []social.Field{
			{Key: "format", Label: "Formatting", Type: "select", Default: "plain", Values: []social.Choice{
				{Value: "plain", Label: "Plain text"},
				{Value: "html", Label: "HTML"},
			}, Help: "HTML allows b, i, u, s, a, code, pre, blockquote and tg-spoiler"},
			{Key: "buttons", Label: "Buttons", Type: "text", Help: "One per line, for example: Read more | https://example.com. Put || between buttons that share a row"},
			{Key: "link_preview", Label: "Show link preview", Type: "bool", Default: true},
			{Key: "silent", Label: "Send without sound", Type: "bool"},
			{Key: "pin", Label: "Pin the message", Type: "bool"},
			{Key: "protect_content", Label: "Block forwarding and saving", Type: "bool"},
			{Key: "caption_above", Label: "Show the text above the media", Type: "bool"},
			{Key: "spoiler", Label: "Blur the media until tapped", Type: "bool"},
			{Key: "topic_id", Label: "Topic number", Type: "number", Help: "Only for groups with topics. It is the last number in the topic's link"},
			{Key: "poll_question", Label: "Poll question", Type: "string", Max: 300, Help: "Leave empty to ask the text of the post"},
			{Key: "poll_options", Label: "Poll answers", Type: "strings", Max: 12},
			{Key: "poll_multiple", Label: "Allow several answers", Type: "bool"},
			{Key: "poll_hours", Label: "Close the poll after hours", Type: "number", Help: "Up to 730. Leave empty to keep it open"},
		},
		Setup: []string{
			"In Telegram, open @BotFather and send /newbot.",
			"Choose a name and a username for the bot, then copy the token it gives you.",
			"Open your channel or group, go to Administrators and add the bot with permission to post messages.",
			"To get comments, also add the bot as an administrator of the discussion group linked to your channel.",
			"Enter the token and the channel here.",
		},
		SetupURL: "https://t.me/BotFather",
		Notes: []string{
			"Posting is free and needs no approval.",
			"Bots can send files of up to 50 MB and photos of up to 10 MB.",
			"With media, texts over 1024 characters are sent as a separate message, because Telegram captions end there.",
			"Telegram does not tell bots how many people saw or reacted to a post. Only the member count is available.",
			"Comments and messages arrive from the moment you connect. Telegram gives bots no access to older ones.",
			"Use one bot per channel. Telegram sends a bot's private messages to one place only.",
		},
	}
}

// chat is a Telegram chat. The last fields are only there in getChat.
type chat struct {
	ID        int64  `json:"id"`
	Type      string `json:"type"` // private, group, supergroup or channel
	Title     string `json:"title"`
	Username  string `json:"username"`
	FirstName string `json:"first_name"`
	LastName  string `json:"last_name"`
	Linked    int64  `json:"linked_chat_id"`
}

func (c chat) person() social.Person {
	p := social.Person{ID: id(c.ID), Name: strings.TrimSpace(c.Title + c.FirstName + " " + c.LastName), Username: c.Username}
	if c.Username != "" {
		p.URL = "https://t.me/" + c.Username
	}
	return p
}

type user struct {
	ID        int64  `json:"id"`
	IsBot     bool   `json:"is_bot"`
	FirstName string `json:"first_name"`
	LastName  string `json:"last_name"`
	Username  string `json:"username"`
}

func (u user) person() social.Person {
	return chat{ID: u.ID, FirstName: u.FirstName, LastName: u.LastName, Username: u.Username}.person()
}

func id(n int64) string { return strconv.FormatInt(n, 10) }

var (
	privateLink = regexp.MustCompile(`t\.me/c/(\d+)`)
	publicLink  = regexp.MustCompile(`(?:t|telegram)\.me/(?:s/)?([A-Za-z]\w+)`)
	numeric     = regexp.MustCompile(`^-?\d+$`)
)

// chatID accepts @name, name, a t.me link or a number.
func chatID(s string) string {
	s = strings.TrimSpace(s)
	if m := privateLink.FindStringSubmatch(s); m != nil {
		return "-100" + m[1]
	}
	if m := publicLink.FindStringSubmatch(s); m != nil {
		return "@" + m[1]
	}
	if s == "" || numeric.MatchString(s) || strings.HasPrefix(s, "@") {
		return s
	}
	return "@" + s
}

// Login checks the token, the chat and that the bot may post there.
func (provider) Login(ctx context.Context, f map[string]string) ([]social.Account, error) {
	token, target := strings.TrimSpace(f["token"]), chatID(f["chat"])
	if !strings.Contains(token, ":") || strings.ContainsAny(token, "/? ") {
		return nil, social.Errf(social.Invalid, "That is not a bot token.").WithFix("Copy the whole token from @BotFather. It has a colon in the middle.")
	}
	if target == "" {
		return nil, social.Errf(social.Invalid, "Enter the channel or group to post to.")
	}
	var bot user
	if err := call(ctx, token, "getMe", nil, nil, &bot); err != nil {
		return nil, err
	}
	var c chat
	if err := call(ctx, token, "getChat", map[string]any{"chat_id": target}, nil, &c); err != nil {
		return nil, err
	}
	if c.Type == "private" {
		return nil, social.Errf(social.Invalid, "That is a person, not a channel or group.")
	}
	var m struct {
		Status  string `json:"status"`
		CanPost bool   `json:"can_post_messages"`
	}
	if err := call(ctx, token, "getChatMember", map[string]any{"chat_id": c.ID, "user_id": bot.ID}, nil, &m); err != nil {
		return nil, err
	}
	if m.Status == "left" || m.Status == "kicked" || c.Type == "channel" && !m.CanPost {
		return nil, social.Errf(social.Auth, "The bot @%s cannot post in %s yet.", bot.Username, c.Title).
			WithFix("Add it as an administrator with permission to post messages, then connect again.")
	}
	a := social.Account{
		Platform: "telegram", ExternalID: id(c.ID), Username: c.Username, Name: c.Title, URL: c.person().URL,
		Token: social.Token{Access: token},
		Meta:  map[string]string{"type": c.Type, "bot": bot.Username},
	}
	if c.Linked != 0 {
		a.Meta["linked"] = id(c.Linked)
	}
	return []social.Account{a}, nil
}

// AccountMetrics reports members as followers.
func (provider) AccountMetrics(ctx context.Context, a *social.Account) (social.Metrics, error) {
	var n int64
	if err := call(ctx, a.Token.Access, "getChatMemberCount", map[string]any{"chat_id": a.ExternalID}, nil, &n); err != nil {
		return nil, err
	}
	return social.Metrics{social.Followers: n}, nil
}

// call runs a Bot API method. With files the parameters travel as multipart
// fields, where everything that is not a string is JSON.
func call(ctx context.Context, token, method string, in map[string]any, files []social.Part, out any) error {
	r := social.Request{Method: http.MethodPost, URL: api + token + "/" + method, Publishes: strings.HasPrefix(method, "send")}
	switch {
	case len(files) > 0:
		r.Timeout = 10 * time.Minute
		for k, v := range in {
			s, ok := v.(string)
			if !ok {
				b, err := json.Marshal(v)
				if err != nil {
					return err
				}
				s = string(b)
			}
			r.Multipart = append(r.Multipart, social.Part{Name: k, Value: s})
		}
		r.Multipart = append(r.Multipart, files...)
	case in != nil:
		r.JSON = in
	}
	body := struct {
		Result any `json:"result"`
	}{out}
	_, err := social.Call(ctx, r, &body, readError)
	var e *social.Error
	if errors.As(err, &e) && e.Err != nil {
		// The token is part of the address, and Go puts the address in errors.
		text := strings.ReplaceAll(e.Err.Error(), token, "<token>")
		e.Err = errors.New(strings.ReplaceAll(text, url.PathEscape(token), "<token>"))
	}
	return err
}

func readError(r *social.Response, e *social.Error) {
	var b struct {
		Code        int    `json:"error_code"`
		Description string `json:"description"`
		Parameters  struct {
			RetryAfter int64 `json:"retry_after"`
			MigrateTo  int64 `json:"migrate_to_chat_id"`
		} `json:"parameters"`
	}
	if json.Unmarshal(r.Body, &b) != nil || b.Description == "" {
		if r.Status == http.StatusRequestEntityTooLarge {
			e.Message, e.Fix = "The file is too large for a Telegram bot.", "Bots can send files of up to 50 MB."
		}
		return
	}
	e.Code = b.Description
	has := func(words ...string) bool {
		for _, w := range words {
			if strings.Contains(strings.ToLower(b.Description), w) {
				return true
			}
		}
		return false
	}
	switch {
	case r.Status == http.StatusUnauthorized || r.Status == http.StatusNotFound:
		// An address with a malformed token is simply not found.
		e.Kind, e.Message = social.Auth, "Telegram does not accept this bot token."
		e.Fix = "Copy the current token from @BotFather and connect again."
	case r.Status == http.StatusTooManyRequests:
		e.Message = "Telegram asks the bot to slow down."
		e.RetryAfter = max(e.RetryAfter, time.Duration(b.Parameters.RetryAfter)*time.Second)
	case b.Parameters.MigrateTo != 0:
		e.Kind, e.Message = social.Auth, "Telegram turned this group into a supergroup, which has a new number."
		e.Fix = fmt.Sprintf("Connect it again as %d.", b.Parameters.MigrateTo)
	case has("chat not found"):
		e.Kind, e.Message = social.Auth, "Telegram could not find that channel or group."
		e.Fix = "Check the name and make the bot an administrator there."
	case has("blocked by the user", "can't initiate conversation", "user is deactivated"):
		e.Kind, e.Message = social.Invalid, "This person does not accept messages from the bot."
	case has("not enough rights", "need administrator rights", "chat_admin_required", "chat_write_forbidden", "have no rights", "was kicked", "is not a member"):
		e.Kind, e.Message = social.Auth, "The bot may not do this in the channel or group."
		e.Fix = "Make it an administrator with permission to post, edit and pin messages."
	case has("can't parse entities"):
		e.Message = "The HTML formatting is not valid: " + detail(b.Description)
		e.Fix = "Close every tag, and write &lt; for a plain < sign."
	case has("thread not found"):
		e.Message, e.Fix = "That topic does not exist in the group.", "Check the topic number."
	case has("topic_closed"):
		e.Message = "That topic is closed."
	case has("message can't be deleted"):
		e.Message = "Telegram does not let the bot delete this message."
		e.Fix = "Messages older than 48 hours may have to be deleted in Telegram."
	case has("message can't be edited"):
		e.Message = "Telegram does not let the bot edit this message."
	case has("too long"):
		e.Message, e.Fix = "The text is too long for Telegram.", "Messages take 4096 characters, texts under media 1024."
	case has("too big", "too large"):
		e.Message, e.Fix = "The file is too large for a Telegram bot.", "Bots can send files of up to 50 MB and photos of up to 10 MB."
	case has("photo_invalid_dimensions"):
		e.Message = "Telegram does not accept the size or shape of this photo."
	case e.Kind == social.Invalid:
		e.Message = "Telegram refused the request: " + detail(b.Description)
	}
}

func detail(description string) string {
	return strings.TrimRight(strings.TrimPrefix(strings.TrimPrefix(description, "Bad Request: "), "Forbidden: "), ".") + "."
}

func said(err error, words string) bool {
	var e *social.Error
	return errors.As(err, &e) && strings.Contains(e.Code, words)
}
