package slack

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/medpar/vocero/internal/social"
)

// Post ids are "channel/timestamp", the pair that names a message in Slack.
// When Slack does not say which message a file ended up in, the id is
// "channel/F..." with the id of the file.
func splitID(id string) (channel, ts string) {
	channel, ts, _ = strings.Cut(id, "/")
	return channel, ts
}

func isFile(ts string) bool { return strings.HasPrefix(ts, "F") }

// Publish sends the message, the rest of a thread as answers to it, and the
// first comment as one more answer.
func (provider) Publish(ctx context.Context, a *social.Account, p *social.Post) (*social.Published, error) {
	if !isBot(a) {
		return publishWebhook(ctx, a, p)
	}
	channel, inside := p.Options.Str("channel", a.Meta["channel"]), ""
	if t := p.Options.Str("thread", ""); t != "" {
		var err error
		if channel, inside, err = messageLink(t); err != nil {
			return nil, err
		}
	}
	id, err := publishItem(ctx, a, p, 0, social.ThreadItem{Text: p.Text, Media: p.Media}, channel, inside)
	if err != nil {
		return nil, err
	}
	out := &social.Published{ID: id}
	channel, ts := splitID(id)
	if isFile(ts) {
		if len(p.Thread) > 0 && inside == "" {
			return nil, social.Errf(social.Transient, "The post is live, but Slack has not said yet where the rest of the thread goes.")
		}
		out.Warnings = append(out.Warnings, "Slack did not say which message shows the files, so its replies cannot be read.")
	} else {
		// Only a link is missing when this fails, and the post is already live.
		var link struct {
			URL string `json:"permalink"`
		}
		if call(ctx, a, "chat.getPermalink", social.Request{Form: url.Values{"channel": {channel}, "message_ts": {ts}}}, &link) == nil {
			out.URL = link.URL
		}
	}
	root := first(inside, ts)
	for i, it := range p.Thread {
		if _, err := publishItem(ctx, a, p, i+1, it, channel, root); err != nil {
			return nil, err
		}
	}
	if p.FirstComment != "" {
		err := error(social.Errf(social.Transient, "Slack did not say which message to answer."))
		if !isFile(root) {
			_, err = publishItem(ctx, a, p, len(p.Thread)+1, social.ThreadItem{Text: p.FirstComment}, channel, root)
		}
		if err != nil {
			out.Warnings = append(out.Warnings, "The post is live, but the first comment failed: "+err.Error())
		}
	}
	return out, nil
}

func publishItem(ctx context.Context, a *social.Account, p *social.Post, i int, it social.ThreadItem, channel, thread string) (string, error) {
	key := fmt.Sprintf("id%d", i)
	if id := p.State[key]; id != "" {
		return id, nil
	}
	o := p.Options
	if i > 0 { // blocks and broadcasting are about the first message
		o = social.Options{"format": o["format"], "unfurl_links": o["unfurl_links"], "unfurl_media": o["unfurl_media"],
			"username": o["username"], "icon_emoji": o["icon_emoji"], "icon_url": o["icon_url"]}
	}
	var id string
	var err error
	if len(it.Media) > 0 {
		id, err = publishFiles(ctx, a, p, i, it, o, channel, thread)
	} else {
		id, err = publishText(ctx, a, it.Text, o, channel, thread)
	}
	if err != nil {
		return "", err
	}
	if _, ts := splitID(id); isFile(ts) {
		return id, nil // not saved, so another attempt asks again
	}
	return id, p.Save(key, id)
}

func publishText(ctx context.Context, a *social.Account, text string, o social.Options, channel, thread string) (string, error) {
	body, err := message(text, o)
	if err != nil {
		return "", err
	}
	body["channel"] = channel
	if thread != "" {
		body["thread_ts"] = thread
		if o.Bool("reply_broadcast", false) {
			body["reply_broadcast"] = true
		}
	}
	var out struct {
		Channel string `json:"channel"`
		TS      string `json:"ts"`
	}
	err = joining(ctx, a, channel, func() error {
		return call(ctx, a, "chat.postMessage", social.Request{JSON: body, Publishes: true}, &out)
	})
	return out.Channel + "/" + out.TS, err
}

// joining runs do and, when the app is not in a public channel yet, joins it
// and tries once more.
func joining(ctx context.Context, a *social.Account, channel string, do func() error) error {
	err := do()
	if hasCode(err, "not_in_channel") && call(ctx, a, "conversations.join", social.Request{Form: url.Values{"channel": {channel}}}, nil) == nil {
		return do()
	}
	return err
}

// message builds the parts of a message that do not depend on where it goes.
func message(text string, o social.Options) (map[string]any, error) {
	body := map[string]any{"unfurl_links": o.Bool("unfurl_links", true), "unfurl_media": o.Bool("unfurl_media", true)}
	for _, k := range []string{"username", "icon_emoji", "icon_url"} {
		if v := o.Str(k, ""); v != "" {
			body[k] = v
		}
	}
	blocks, err := blocks(o)
	if err != nil {
		return nil, err
	}
	format := o.Str("format", "mrkdwn")
	switch {
	case len(blocks) > 0:
		body["blocks"], body["text"] = blocks, escape(text, format != "plain")
	case format == "markdown":
		body["markdown_text"] = text
	case format == "plain":
		body["text"], body["mrkdwn"] = escape(text, false), false
	default:
		body["text"] = escape(text, true)
	}
	return body, nil
}

func blocks(o social.Options) ([]any, error) {
	var list []any
	switch v := o["blocks"].(type) {
	case nil:
	case string:
		if strings.TrimSpace(v) != "" && json.Unmarshal([]byte(v), &list) != nil {
			return nil, social.Errf(social.Invalid, "\"Blocks as JSON\" is not a valid list.")
		}
	default:
		if o.Decode("blocks", &list) != nil {
			return nil, social.Errf(social.Invalid, "Blocks must be a list of Block Kit blocks.")
		}
	}
	return list, nil
}

var (
	slackToken = regexp.MustCompile(`<(?:https?://|mailto:|tel:|@[UW]|#C|!(?:here|channel|everyone|subteam\^|date\^))[^<>]*>`)
	quote      = regexp.MustCompile(`(?m)^&gt;`) // a line that starts with > is a quote
	entity     = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;")
)

// escape protects the three characters Slack gives a meaning. With tokens
// true, links and mentions written the Slack way keep working.
func escape(text string, tokens bool) string {
	if !tokens {
		return entity.Replace(text)
	}
	var b strings.Builder
	at := 0
	for _, m := range slackToken.FindAllStringIndex(text, -1) {
		b.WriteString(entity.Replace(text[at:m[0]]))
		b.WriteString(text[m[0]:m[1]])
		at = m[1]
	}
	b.WriteString(entity.Replace(text[at:]))
	return quote.ReplaceAllString(b.String(), ">")
}

// messageLink reads https://team.slack.com/archives/C123/p1700000000000200.
func messageLink(s string) (channel, ts string, err error) {
	m := archiveLink.FindStringSubmatch(s)
	if m == nil || m[2] == "" {
		return "", "", social.Errf(social.Invalid, "That is not a link to a Slack message.").WithFix("In Slack, open the message's menu and choose Copy link.")
	}
	if u, err := url.Parse(s); err == nil {
		if t := u.Query().Get("thread_ts"); t != "" {
			return m[1], t, nil // the link is to an answer; its thread starts here
		}
	}
	return m[1], m[2] + "." + m[3], nil
}

// waitShared is how long to wait for Slack to say where the files went,
// checked once per pauseShared. Variables so tests need not wait.
var waitShared, pauseShared = 30 * time.Second, 2 * time.Second

// publishFiles uploads every file, then shares them in one message.
func publishFiles(ctx context.Context, a *social.Account, p *social.Post, i int, it social.ThreadItem, o social.Options, channel, thread string) (string, error) {
	shared := fmt.Sprintf("shared%d", i)
	file := p.State[shared]
	if file == "" {
		// Lists travel as JSON inside form fields, the one format every field
		// of this method is documented to take.
		var files []map[string]string
		for n, m := range it.Media {
			key := fmt.Sprintf("file%d.%d", i, n)
			id := p.State[key]
			if id == "" {
				var err error
				if id, err = upload(ctx, a, m); err != nil {
					return "", err
				}
				if err := p.Save(key, id); err != nil {
					return "", err
				}
			}
			files = append(files, map[string]string{"id": id, "title": first(m.Name, "File")})
		}
		form, err := fileMessage(it.Text, o, files)
		if err != nil {
			return "", err
		}
		form.Set("channel_id", channel)
		if thread != "" {
			form.Set("thread_ts", thread)
		}
		err = joining(ctx, a, channel, func() error {
			return call(ctx, a, "files.completeUploadExternal", social.Request{Form: form, Publishes: true}, nil)
		})
		if hasCode(err, "file_not_found") {
			for n := range it.Media { // too old; the next attempt uploads them again
				if err := p.Save(fmt.Sprintf("file%d.%d", i, n), ""); err != nil {
					return "", err
				}
			}
			return "", social.Errf(social.Transient, "Slack dropped the uploaded files before the post was made.")
		}
		if err != nil {
			return "", err
		}
		file = files[0]["id"]
		if err := p.Save(shared, file); err != nil {
			return "", err
		}
	}
	// The answer does not name the message. Slack fills it in on the file a
	// moment later.
	ts := ""
	social.Poll(ctx, pauseShared, waitShared, func() (bool, error) {
		var err error
		ts, err = sharedIn(ctx, a, file, channel)
		return ts != "", err
	})
	return channel + "/" + first(ts, file), nil
}

// fileMessage describes the message around the files. It takes either text or
// blocks, and Markdown only exists as a block there.
func fileMessage(text string, o social.Options, files []map[string]string) (url.Values, error) {
	list, err := blocks(o)
	if err != nil {
		return nil, err
	}
	format := o.Str("format", "mrkdwn")
	if len(list) == 0 && format == "markdown" && text != "" {
		list = []any{map[string]string{"type": "markdown", "text": text}}
	}
	form := url.Values{}
	for _, k := range []string{"username", "icon_emoji", "icon_url"} {
		if v := o.Str(k, ""); v != "" {
			form.Set(k, v)
		}
	}
	for k, v := range map[string]any{"files": files, "blocks": list} {
		b, err := json.Marshal(v)
		if err != nil {
			return nil, err
		}
		if k == "files" || len(list) > 0 {
			form.Set(k, string(b))
		}
	}
	if len(list) == 0 && text != "" {
		form.Set("initial_comment", escape(text, format != "plain"))
	}
	return form, nil
}

func sharedIn(ctx context.Context, a *social.Account, file, channel string) (string, error) {
	type shares map[string][]struct {
		TS string `json:"ts"`
	}
	var out struct {
		File struct {
			Shares struct {
				Public  shares `json:"public"`
				Private shares `json:"private"`
			} `json:"shares"`
		} `json:"file"`
	}
	if err := call(ctx, a, "files.info", social.Request{Form: url.Values{"file": {file}}}, &out); err != nil {
		return "", err
	}
	for _, s := range []shares{out.File.Shares.Public, out.File.Shares.Private} {
		if list := s[channel]; len(list) > 0 {
			return list[0].TS, nil
		}
	}
	return "", nil
}

func upload(ctx context.Context, a *social.Account, m social.Media) (string, error) {
	f, size, err := social.FileRange(m.Path, 0, -1)
	if err != nil {
		return "", err
	}
	defer f.Close()
	form := url.Values{"filename": {first(m.Name, "file")}, "length": {strconv.FormatInt(size, 10)}}
	if m.Alt != "" && m.Kind == social.Image {
		form.Set("alt_txt", social.Truncate(m.Alt, 1000))
	}
	var out struct {
		URL string `json:"upload_url"`
		ID  string `json:"file_id"`
	}
	if err := call(ctx, a, "files.getUploadURLExternal", social.Request{Form: form}, &out); err != nil {
		return "", err
	}
	_, err = social.Call(ctx, social.Request{URL: out.URL, Body: f, Type: "application/octet-stream", Length: size, Timeout: 30 * time.Minute}, nil, nil)
	return out.ID, err
}

// Delete removes the message, or the file when the message is unknown.
func (provider) Delete(ctx context.Context, a *social.Account, postID string) error {
	if !isBot(a) {
		return social.ErrUnsupported("Deleting").WithFix("Slack webhooks can only send. Delete the message in Slack.")
	}
	channel, ts := splitID(postID)
	var err error
	if isFile(ts) {
		err = call(ctx, a, "files.delete", social.Request{Form: url.Values{"file": {ts}}}, nil)
	} else {
		err = call(ctx, a, "chat.delete", social.Request{JSON: map[string]string{"channel": channel, "ts": ts}}, nil)
	}
	if hasCode(err, "message_not_found", "file_not_found", "file_deleted") {
		return nil
	}
	return err
}

// Edit changes the text of a message.
func (provider) Edit(ctx context.Context, a *social.Account, postID, text string) error {
	channel, ts := splitID(postID)
	if !isBot(a) || isFile(ts) {
		return social.ErrUnsupported("Editing")
	}
	// Slack drops the layout of a message that is edited with plain text, and
	// Markdown has a field of its own.
	var page struct {
		Messages []struct {
			TS     string `json:"ts"`
			Blocks []struct {
				Type string `json:"type"`
			} `json:"blocks"`
		} `json:"messages"`
	}
	body := map[string]string{"channel": channel, "ts": ts, "text": escape(text, true)}
	// Without permission to read messages the edit goes ahead as text.
	_ = call(ctx, a, "conversations.replies", social.Request{Form: url.Values{"channel": {channel}, "ts": {ts}, "limit": {"1"}}}, &page)
	for _, m := range page.Messages {
		for _, b := range m.Blocks {
			switch {
			case m.TS != ts || b.Type == "rich_text": // Slack makes these from text
			case b.Type == "markdown":
				body = map[string]string{"channel": channel, "ts": ts, "markdown_text": text}
			default:
				return social.Errf(social.Unsupported, "This message has its own layout, and editing the text would remove it.").WithFix("Delete it and send it again.")
			}
		}
	}
	return call(ctx, a, "chat.update", social.Request{JSON: body}, nil)
}
