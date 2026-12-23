package telegram

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/medpar/vocero/internal/social"
)

type message struct {
	ID         int64 `json:"message_id"`
	Thread     int64 `json:"message_thread_id"`
	From       *user `json:"from"`
	SenderChat *chat `json:"sender_chat"` // set when someone writes as a channel or as an anonymous admin
	Chat       chat  `json:"chat"`
	Date       int64 `json:"date"`
	Forwarded  bool  `json:"is_automatic_forward"`
	Origin     *struct {
		Type string `json:"type"`
		Chat chat   `json:"chat"`
		ID   int64  `json:"message_id"`
	} `json:"forward_origin"`
	ReplyTo   *message        `json:"reply_to_message"`
	Text      string          `json:"text"`
	Caption   string          `json:"caption"`
	Photo     json.RawMessage `json:"photo"`
	Video     json.RawMessage `json:"video"`
	Animation json.RawMessage `json:"animation"`
	Document  json.RawMessage `json:"document"`
	Voice     json.RawMessage `json:"voice"`
	VideoNote json.RawMessage `json:"video_note"`
	Audio     json.RawMessage `json:"audio"`
	Sticker   *struct {
		Emoji string `json:"emoji"`
	} `json:"sticker"`
}

// words returns the text, or says what was sent instead. Files stay in
// Telegram, because their addresses contain the bot token.
func (m message) words() string {
	switch {
	case m.Text != "":
		return m.Text
	case m.Caption != "":
		return m.Caption
	case m.Sticker != nil:
		return strings.TrimSpace("[Sticker] " + m.Sticker.Emoji)
	case m.Photo != nil:
		return "[Photo]"
	case m.Video != nil, m.VideoNote != nil:
		return "[Video]"
	case m.Animation != nil:
		return "[GIF]"
	case m.Voice != nil:
		return "[Voice message]"
	case m.Audio != nil:
		return "[Audio]"
	case m.Document != nil:
		return "[File]"
	}
	return ""
}

func (m message) author() social.Person {
	if m.SenderChat != nil {
		return m.SenderChat.person()
	}
	if m.From != nil {
		return m.From.person()
	}
	return social.Person{}
}

// secret derives the value Telegram repeats in every delivery. It differs per
// account, so one that leaks does not open the others.
func secret(app map[string]string, account string) string {
	h := hmac.New(sha256.New, []byte(app["webhook_secret"]))
	h.Write([]byte("telegram:" + account))
	return hex.EncodeToString(h.Sum(nil))
}

// Subscribe asks Telegram to push messages to this server.
func (provider) Subscribe(ctx context.Context, a *social.Account, callbackURL string) error {
	if a.App["webhook_secret"] == "" {
		return social.Errf(social.Invalid, "Telegram comments and messages need a webhook secret.").WithFix("Add one in the Telegram app settings.")
	}
	u, err := url.Parse(callbackURL)
	if err != nil {
		return err
	}
	q := u.Query()
	q.Set("account", a.ExternalID)
	u.RawQuery = q.Encode()
	return call(ctx, a.Token.Access, "setWebhook", map[string]any{
		"url": u.String(), "secret_token": secret(a.App, a.ExternalID), "allowed_updates": []string{"message", "edited_message"},
	}, nil, nil)
}

// Challenge does nothing: Telegram has no handshake.
func (provider) Challenge(*http.Request, []byte, map[string]string) (int, []byte, bool) {
	return 0, nil, false
}

// Receive turns updates into comments and private messages.
func (provider) Receive(r *http.Request, body []byte, app map[string]string) ([]social.InboundEvent, error) {
	account := r.URL.Query().Get("account")
	got := r.Header.Get("X-Telegram-Bot-Api-Secret-Token")
	if app["webhook_secret"] == "" || account == "" || !hmac.Equal([]byte(got), []byte(secret(app, account))) {
		return nil, social.Errf(social.Auth, "The request did not come from Telegram.")
	}
	var up struct {
		Message *message `json:"message"`
		Edited  *message `json:"edited_message"`
	}
	if err := json.Unmarshal(body, &up); err != nil {
		return nil, social.Errf(social.Invalid, "Telegram sent something Vocero could not read.")
	}
	m := up.Message
	if m == nil {
		m = up.Edited
	}
	if m == nil || m.words() == "" {
		return nil, nil // someone joined, a title changed
	}
	if m.Chat.Type == "private" {
		return []social.InboundEvent{private(account, m)}, nil
	}
	if c := asComment(account, m); c != nil {
		owner := account
		if m.ReplyTo.Origin != nil && m.ReplyTo.Forwarded {
			owner = id(m.ReplyTo.Origin.Chat.ID)
		}
		return []social.InboundEvent{{AccountExternalID: owner, Comment: c}}, nil
	}
	return nil, nil
}

func private(account string, m *message) social.InboundEvent {
	at := time.Unix(m.Date, 0).UTC()
	who := m.author()
	return social.InboundEvent{
		AccountExternalID: account,
		Conversation:      &social.Conversation{ID: id(m.Chat.ID), Person: who, At: at},
		Message:           &social.Message{ID: id(m.ID), ConversationID: id(m.Chat.ID), Text: m.words(), From: who, At: at},
	}
}

// asComment recognises the three kinds of comment and returns nil for ordinary
// group chat. Comments on a channel are messages in its discussion group that
// answer the copy of the post Telegram put there.
func asComment(account string, m *message) *social.Comment {
	up := m.ReplyTo
	if up == nil || m.Forwarded {
		return nil
	}
	c := &social.Comment{
		ID: commentID(m.Chat.ID, m.ID), Text: m.words(), Author: m.author(), At: time.Unix(m.Date, 0).UTC(),
		Extra: map[string]string{},
	}
	if m.Chat.Username != "" {
		c.URL = "https://t.me/" + m.Chat.Username + "/" + id(m.ID)
	} else if n, ok := strings.CutPrefix(id(m.Chat.ID), "-100"); ok {
		c.URL = "https://t.me/c/" + n + "/" + id(m.ID)
	}
	switch {
	case up.Forwarded && up.Origin != nil && up.Origin.Type == "channel":
		c.PostID = id(up.Origin.ID)
	case id(m.Chat.ID) == account:
		if up.From == nil || !up.From.IsBot {
			return nil // members talking to each other
		}
		c.PostID = id(up.ID)
	case m.Thread != 0:
		// An answer to another comment. Telegram does not say which post the
		// thread is about, only which comment was answered.
		c.ParentID = commentID(m.Chat.ID, up.ID)
		c.Extra["thread"] = id(m.Thread)
	default:
		return nil
	}
	return c
}

// commentID names a message in any chat: comments live in the discussion
// group, not in the channel.
func commentID(chat, message int64) string { return id(chat) + ":" + id(message) }

func splitComment(s string) (chat string, message int64, err error) {
	chat, rest, _ := strings.Cut(s, ":")
	message, bad := strconv.ParseInt(rest, 10, 64)
	if bad != nil {
		return "", 0, social.Errf(social.Invalid, "%q is not a Telegram comment.", s)
	}
	return chat, message, nil
}

// Comments has nothing to read: bots only see messages as they are pushed.
func (provider) Comments(context.Context, *social.Account, social.CommentQuery) ([]social.Comment, error) {
	return nil, nil
}

func (provider) Reply(ctx context.Context, a *social.Account, c social.Comment, text string) (*social.Comment, error) {
	chat, message := a.ExternalID, firstID(c.PostID)
	if c.ID != "" {
		var err error
		if chat, message, err = splitComment(c.ID); err != nil {
			return nil, err
		}
	} else if a.Meta["type"] == "channel" {
		return nil, social.Errf(social.Unsupported, "Telegram does not let bots start the comments of a channel post.").WithFix("Write it in Telegram, or put it in the post.")
	}
	var m sent
	in := map[string]any{"chat_id": chat, "text": text, "reply_parameters": map[string]any{"message_id": message}}
	if err := call(ctx, a.Token.Access, "sendMessage", in, nil, &m); err != nil {
		return nil, err
	}
	return &social.Comment{
		ID: chat + ":" + id(m.ID), PostID: c.PostID, ParentID: c.ID, Text: text, At: time.Now().UTC(), Mine: true,
		Author: social.Person{Name: a.Name, Username: a.Meta["bot"]}, Extra: map[string]string{},
	}, nil
}

// LikeComment reacts with a thumbs up.
func (provider) LikeComment(ctx context.Context, a *social.Account, c social.Comment, like bool) error {
	chat, message, err := splitComment(c.ID)
	if err != nil {
		return err
	}
	reaction := []map[string]string{}
	if like {
		reaction = append(reaction, map[string]string{"type": "emoji", "emoji": "👍"})
	}
	return call(ctx, a.Token.Access, "setMessageReaction", map[string]any{"chat_id": chat, "message_id": message, "reaction": reaction}, nil, nil)
}

func (provider) DeleteComment(ctx context.Context, a *social.Account, c social.Comment) error {
	chat, message, err := splitComment(c.ID)
	if err != nil {
		return err
	}
	return deleteMessage(ctx, a, chat, message)
}

// Conversations and Messages have nothing to read either; see Comments.
func (provider) Conversations(context.Context, *social.Account, time.Time) ([]social.Conversation, error) {
	return nil, nil
}

func (provider) Messages(context.Context, *social.Account, social.Conversation, time.Time) ([]social.Message, error) {
	return nil, nil
}

// Send answers someone who wrote to the bot.
func (provider) Send(ctx context.Context, a *social.Account, c social.Conversation, text string, media []social.Media) (*social.Message, error) {
	steps, err := compose(text, media, nil)
	if err != nil {
		return nil, err
	}
	if len(steps) == 0 {
		return nil, social.Errf(social.Invalid, "There is nothing to send.")
	}
	var ids []string
	for _, s := range steps {
		s.in["chat_id"] = c.ID
		got, err := s.send(ctx, a.Token.Access)
		if err != nil {
			return nil, err
		}
		ids = append(ids, got)
	}
	return &social.Message{
		ID: strings.Join(ids, ","), ConversationID: c.ID, Text: text, Mine: true, At: time.Now().UTC(),
		From: social.Person{Name: a.Name, Username: a.Meta["bot"]},
	}, nil
}
