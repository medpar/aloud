package discord

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/medpar/vocero/internal/social"
)

const (
	hidePreviews = 1 << 2
	noSound      = 1 << 12
	maxRequest   = 25 << 20
)

type message struct {
	ID      string `json:"id"`
	Channel string `json:"channel_id"`
	Type    int    `json:"type"`
	Content string `json:"content"`
	Author  struct {
		ID         string `json:"id"`
		Username   string `json:"username"`
		GlobalName string `json:"global_name"`
		Avatar     string `json:"avatar"`
	} `json:"author"`
	Timestamp   time.Time `json:"timestamp"`
	Attachments []struct {
		Filename string `json:"filename"`
	} `json:"attachments"`
	Stickers []struct {
		Name string `json:"name"`
	} `json:"sticker_items"`
	Reactions []struct {
		Count int64 `json:"count"`
	} `json:"reactions"`
	Reference *struct {
		Message string `json:"message_id"`
	} `json:"message_reference"`
	Thread *struct {
		Count int64 `json:"message_count"`
	} `json:"thread"`
}

// Post ids are "channel/message": every later call needs both, and a forum
// post lives in a channel of its own.
func (m message) id() string { return m.Channel + "/" + m.ID }

func splitID(id string) (channel, message string) {
	channel, message, _ = strings.Cut(id, "/")
	return channel, message
}

// Publish sends the message, or opens a forum post. The rest of a thread goes
// into a Discord thread under it, and the first comment is a reply.
func (provider) Publish(ctx context.Context, a *social.Account, p *social.Post) (*social.Published, error) {
	where, err := target(ctx, a, p)
	if err != nil {
		return nil, err
	}
	id := p.State["id"]
	if id == "" {
		if id, err = publishMain(ctx, a, p, where); err != nil {
			return nil, err
		}
		if err := p.Save("id", id); err != nil {
			return nil, err
		}
	}
	channel, msg := splitID(id)
	out := &social.Published{ID: id, URL: channelURL(a.Meta["guild"], channel) + "/" + msg}
	warn := func(what string, err error) { out.Warnings = append(out.Warnings, what+": "+err.Error()) }
	once := func(key, what, method, path string) {
		if p.State[key] != "" {
			return
		}
		err := call(ctx, a, social.Request{Method: method, URL: path}, nil)
		if err == nil {
			err = p.Save(key, "yes")
		}
		if err != nil {
			warn(what, err)
		}
	}
	if isBot(a) {
		if p.Options.Bool("crosspost", false) && where.Type == announcement {
			once("crossposted", "The post is live, but servers that follow the channel did not get it", http.MethodPost, "/channels/"+channel+"/messages/"+msg+"/crosspost")
		}
		if p.Options.Bool("pin", false) {
			once("pinned", "The post is live, but it could not be pinned", http.MethodPut, "/channels/"+channel+"/messages/pins/"+msg)
		}
	} else if p.Options.Bool("crosspost", false) || p.Options.Bool("pin", false) {
		warn("The post is live, but it was not pinned or passed on", social.Errf(social.Unsupported, "A webhook cannot do that."))
	}

	for i, it := range p.Thread {
		key := fmt.Sprintf("item%d", i)
		if p.State[key] != "" {
			continue
		}
		if i == 0 {
			if channel, err = openThread(ctx, a, p, where, id); err != nil {
				return nil, err
			}
		} else if t := p.State["thread"]; t != "" {
			channel = t
		}
		body := map[string]any{"allowed_mentions": mentions(p.Options), "flags": flags(p.Options), "nonce": nonce(p, key)}
		if err := follow(ctx, a, channel, it, body, p, key); err != nil {
			return nil, err
		}
	}
	if t := p.State["thread"]; t != "" {
		channel = t
	}
	if p.FirstComment != "" && p.State["comment"] == "" {
		body := map[string]any{"allowed_mentions": mentions(p.Options), "nonce": nonce(p, "comment")}
		if isBot(a) && len(p.Thread) == 0 {
			body["message_reference"] = map[string]any{"message_id": msg}
		}
		if err := follow(ctx, a, channel, social.ThreadItem{Text: p.FirstComment}, body, p, "comment"); err != nil {
			warn("The post is live, but the first comment failed", err)
		}
	}
	return out, nil
}

// target is the channel to post to. Webhooks only know their own, and not
// what kind it is.
func target(ctx context.Context, a *social.Account, p *social.Post) (channel, error) {
	if !isBot(a) {
		c := channel{ID: a.Meta["channel"], Type: -1}
		if p.Options.Str("title", "") != "" {
			c.Type = forum
		}
		return c, nil
	}
	want := p.Options.Str("channel", a.ExternalID)
	kind, _ := strconv.Atoi(a.Meta["type"])
	c := channel{ID: want, Type: kind}
	if want == a.ExternalID && (!c.isForum() || len(p.Options.Strs("tags")) == 0) {
		return c, nil
	}
	err := call(ctx, a, social.Request{URL: "/channels/" + want}, &c)
	if err == nil && !c.takesPosts() {
		err = social.Errf(social.Invalid, "Discord does not take posts in the channel #%s.", c.Name)
	}
	return c, err
}

func publishMain(ctx context.Context, a *social.Account, p *social.Post, where channel) (string, error) {
	o := p.Options
	text := p.Text
	body := map[string]any{"allowed_mentions": mentions(o), "flags": flags(o)}
	embeds, err := embeds(o)
	if err != nil {
		return "", err
	}
	if len(embeds) > 0 {
		body["embeds"] = embeds
	}
	if answers := o.Strs("poll_options"); len(answers) > 0 {
		question := o.Str("poll_question", "")
		if question == "" {
			question, text = text, ""
		}
		if n := social.Count(question, social.UTF16); n == 0 || n > 300 {
			return "", social.Errf(social.Invalid, "A Discord poll needs a question of up to 300 characters.").WithFix("Fill in \"Poll question\".")
		}
		if where.isForum() {
			return "", social.Errf(social.Invalid, "Discord does not take a poll in the first message of a forum post.").WithFix("Pick a text channel.")
		}
		list := []any{}
		for _, s := range answers {
			list = append(list, map[string]any{"poll_media": map[string]string{"text": s}})
		}
		body["poll"] = map[string]any{
			"question": map[string]string{"text": question}, "answers": list,
			"duration": min(max(int(o.Num("poll_hours", 24)), 1), 768), "allow_multiselect": o.Bool("poll_multiple", false),
		}
	}
	if text != "" {
		body["content"] = text
	}
	if err := checkSize(p.Media); err != nil {
		return "", err
	}

	title := social.Truncate(first(o.Str("title", ""), firstLine(p.Text), o.Str("embed_title", ""), "New post"), 100)
	if !isBot(a) {
		for _, k := range []string{"username", "avatar_url"} {
			if v := o.Str(k, ""); v != "" {
				body[k] = v
			}
		}
		if where.isForum() {
			body["thread_name"] = title
			if ids := o.Strs("tags"); len(ids) > 0 {
				for _, id := range ids {
					if !digits.MatchString(id) {
						return "", social.Errf(social.Invalid, "A webhook cannot look up the forum tag %q.", id).WithFix("Use the ID of the tag, or connect a bot.")
					}
				}
				body["applied_tags"] = ids
			}
		}
		var m message
		err := send(ctx, a, hookPath(a), url.Values{"wait": {"true"}}, attach(body, body, p.Media), p.Media, &m)
		return m.id(), err
	}
	if where.isForum() {
		tags, err := tagIDs(where, o.Strs("tags"))
		if err != nil {
			return "", err
		}
		post := map[string]any{"name": title, "message": body}
		if len(tags) > 0 {
			post["applied_tags"] = tags
		}
		var t struct {
			ID      string  `json:"id"`
			Message message `json:"message"`
		}
		err = send(ctx, a, "/channels/"+where.ID+"/threads", nil, attach(post, body, p.Media), p.Media, &t)
		return t.ID + "/" + first(t.Message.ID, t.ID), err // the first message has the id of its thread
	}
	body["nonce"], body["enforce_nonce"] = nonce(p, "main"), true
	var m message
	err = send(ctx, a, "/channels/"+where.ID+"/messages", nil, attach(body, body, p.Media), p.Media, &m)
	return m.id(), err
}

// openThread returns the channel where the rest of the thread goes. A webhook
// cannot open a thread under a message, so its posts continue in the channel.
func openThread(ctx context.Context, a *social.Account, p *social.Post, where channel, id string) (string, error) {
	channel, msg := splitID(id)
	if t := p.State["thread"]; t != "" {
		return t, nil
	}
	if !isBot(a) || where.isForum() {
		return channel, nil
	}
	name := social.Truncate(first(p.Options.Str("title", ""), firstLine(p.Text), "Thread"), 100)
	err := call(ctx, a, social.Request{URL: "/channels/" + channel + "/messages/" + msg + "/threads", JSON: map[string]any{"name": name}}, nil)
	if err != nil && !hasCode(err, threadExists) {
		return "", err
	}
	return msg, p.Save("thread", msg) // a thread shares the id of its message
}

// follow sends one more message after the main one and saves its id.
func follow(ctx context.Context, a *social.Account, channel string, it social.ThreadItem, body map[string]any, p *social.Post, key string) error {
	if err := checkSize(it.Media); err != nil {
		return err
	}
	if it.Text != "" {
		body["content"] = it.Text
	}
	path, query := "/channels/"+channel+"/messages", url.Values(nil)
	if isBot(a) {
		body["enforce_nonce"] = true
	} else {
		delete(body, "nonce")
		path, query = hookPath(a), url.Values{"wait": {"true"}}
		if channel != a.Meta["channel"] {
			query.Set("thread_id", channel)
		}
		for _, k := range []string{"username", "avatar_url"} {
			if v := p.Options.Str(k, ""); v != "" {
				body[k] = v
			}
		}
	}
	var m message
	if err := send(ctx, a, path, query, attach(body, body, it.Media), it.Media, &m); err != nil {
		return err
	}
	return p.Save(key, m.id())
}

// send posts body with its files. Discord recognises a repeated nonce for a
// few minutes, so a request that carries one gets a second try right away when
// the answer is lost.
func send(ctx context.Context, a *social.Account, path string, query url.Values, body map[string]any, media []social.Media, out any) error {
	r := social.Request{Method: http.MethodPost, URL: path, Query: query, Publishes: true, JSON: body}
	if len(media) > 0 {
		payload, err := json.Marshal(body)
		if err != nil {
			return err
		}
		r.JSON, r.Timeout = nil, 10*time.Minute
		r.Multipart = []social.Part{{Name: "payload_json", Value: string(payload)}}
		for i, m := range media {
			r.Multipart = append(r.Multipart, social.Part{Name: fmt.Sprintf("files[%d]", i), Path: m.Path, Filename: filename(m, i), Mime: m.Mime})
		}
	}
	err := call(ctx, a, r, out)
	if social.KindOf(err) == social.Uncertain && body["enforce_nonce"] == true && ctx.Err() == nil {
		err = call(ctx, a, r, out)
	}
	return err
}

// attach describes the files in the message part of a request.
func attach(request, message map[string]any, media []social.Media) map[string]any {
	var list []map[string]any
	for i, m := range media {
		f := map[string]any{"id": i, "filename": filename(m, i)}
		if m.Alt != "" {
			f["description"] = social.Truncate(m.Alt, 1024)
		}
		list = append(list, f)
	}
	if len(list) > 0 {
		message["attachments"] = list
	}
	return request
}

func filename(m social.Media, i int) string { return first(m.Name, fmt.Sprintf("file%d", i)) }

func checkSize(media []social.Media) error {
	var total int64
	for _, m := range media {
		total += m.Size
	}
	if total > maxRequest-1<<16 { // room for the text around the files
		return social.Errf(social.Invalid, "These files are larger than the 25 MB Discord takes per message.").WithFix("Use smaller files, or spread them over a thread.")
	}
	return nil
}

func nonce(p *social.Post, key string) string {
	h := sha256.Sum256([]byte(p.ID + "/" + key))
	return hex.EncodeToString(h[:12]) // Discord allows 25 characters
}

func firstLine(s string) string {
	s, _, _ = strings.Cut(strings.TrimSpace(s), "\n")
	return strings.TrimSpace(s)
}

func flags(o social.Options) int {
	n := 0
	if !o.Bool("link_preview", true) {
		n |= hidePreviews
	}
	if o.Bool("silent", false) {
		n |= noSound
	}
	return n
}

// mentions says who a message may notify. Discord's own default is everyone
// the text names, @everyone included, which is too easy to do by accident.
func mentions(o social.Options) map[string]any {
	parse := []string{"users"}
	switch o.Str("mentions", "users") {
	case "none":
		parse = []string{}
	case "roles":
		parse = []string{"users", "roles"}
	case "everyone":
		parse = []string{"users", "roles", "everyone"}
	}
	return map[string]any{"parse": parse}
}

func embeds(o social.Options) ([]any, error) {
	var list []any
	switch v := o["embeds"].(type) {
	case nil:
	case string:
		if strings.TrimSpace(v) != "" && json.Unmarshal([]byte(v), &list) != nil {
			return nil, social.Errf(social.Invalid, "\"Embeds as JSON\" is not a valid list.")
		}
	default:
		if o.Decode("embeds", &list) != nil {
			return nil, social.Errf(social.Invalid, "Embeds must be a list of Discord embed objects.")
		}
	}
	card := map[string]any{}
	for _, k := range []string{"title", "description", "url"} {
		if v := o.Str("embed_"+k, ""); v != "" {
			card[k] = v
		}
	}
	if v := o.Str("embed_image", ""); v != "" {
		card["image"] = map[string]string{"url": v}
	}
	if len(card) == 0 {
		return list, nil
	}
	if v := o.Str("embed_color", ""); v != "" {
		n, err := strconv.ParseUint(strings.TrimPrefix(v, "#"), 16, 24)
		if err != nil {
			return nil, social.Errf(social.Invalid, "%q is not a color.", v).WithFix("Write it like #5865F2.")
		}
		card["color"] = n
	}
	return append([]any{card}, list...), nil
}

func tagIDs(c channel, names []string) ([]string, error) {
	var out []string
	for _, n := range names {
		id := ""
		for _, t := range c.Tags {
			if t.ID == n || strings.EqualFold(t.Name, n) {
				id = t.ID
			}
		}
		if id == "" {
			return nil, social.Errf(social.Invalid, "The forum has no tag called %q.", n)
		}
		out = append(out, id)
	}
	return out, nil
}

// messagePath is where a published message can be changed or deleted.
func messagePath(a *social.Account, postID string) (string, url.Values) {
	channel, msg := splitID(postID)
	if isBot(a) {
		return "/channels/" + channel + "/messages/" + msg, nil
	}
	var q url.Values
	if channel != a.Meta["channel"] {
		q = url.Values{"thread_id": {channel}}
	}
	return hookPath(a) + "/messages/" + msg, q
}

// Delete removes a message. A forum post goes with its whole thread when the
// bot may do that.
func (provider) Delete(ctx context.Context, a *social.Account, postID string) error {
	channel, msg := splitID(postID)
	if isBot(a) && channel == msg {
		err := call(ctx, a, social.Request{Method: http.MethodDelete, URL: "/channels/" + channel}, nil)
		if err == nil || hasCode(err, unknownChannel) {
			return nil
		}
		if !hasCode(err, "50013") {
			return err
		}
	}
	path, q := messagePath(a, postID)
	err := call(ctx, a, social.Request{Method: http.MethodDelete, URL: path, Query: q}, nil)
	if hasCode(err, unknownMessage) {
		return nil
	}
	return err
}

// Edit changes the text and leaves files and cards alone. It never notifies
// roles or everyone, whatever the original did.
func (provider) Edit(ctx context.Context, a *social.Account, postID, text string) error {
	path, q := messagePath(a, postID)
	return call(ctx, a, social.Request{Method: http.MethodPatch, URL: path, Query: q, JSON: map[string]any{"content": text, "allowed_mentions": mentions(nil)}}, nil)
}
