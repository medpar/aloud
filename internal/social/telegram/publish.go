package telegram

import (
	"context"
	"fmt"
	"html"
	"regexp"
	"strconv"
	"strings"

	"github.com/medpar/vocero/internal/social"
)

const maxCaption = 1024

type sent struct {
	ID int64 `json:"message_id"`
}

// step is one message, or one album, to send.
type step struct {
	method string
	in     map[string]any
	files  []social.Part
}

// Publish sends the post as one message when Telegram allows it, and otherwise
// as a few in a row. The ID lists every message of the post, separated by
// commas, because an album or a long text next to media is more than one.
//
// Telegram has no way to make a repeated send harmless, so everything rests on
// saving each message id as soon as it is known.
func (provider) Publish(ctx context.Context, a *social.Account, p *social.Post) (*social.Published, error) {
	main, err := compose(p.Text, p.Media, p.Options)
	if err != nil {
		return nil, err
	}
	if len(p.Options.Strs("poll_options")) > 0 {
		poll, err := pollStep(p)
		if err != nil {
			return nil, err
		}
		if len(p.Media) == 0 && p.Options.Str("poll_question", "") == "" {
			// The text is the question, so the poll takes over its buttons.
			if keys := main[len(main)-1].in["reply_markup"]; keys != nil {
				poll.in["reply_markup"] = keys
			}
			main = nil
		}
		main = append(main, poll)
	}
	if len(main) == 0 {
		return nil, social.Errf(social.Invalid, "There is nothing to send.")
	}
	topic := int64(p.Options.Num("topic_id", 0))
	var all [][]string
	for i := range len(p.Thread) + 1 {
		steps := main
		if i > 0 {
			if steps, err = compose(p.Thread[i-1].Text, p.Thread[i-1].Media, textOnly(p.Options)); err != nil {
				return nil, err
			}
		}
		var ids []string
		for n, s := range steps {
			key := fmt.Sprintf("m%d.%d", i, n)
			if done := p.State[key]; done != "" {
				ids = append(ids, done)
				continue
			}
			common(s.in, a.ExternalID, topic, p.Options)
			if i > 0 && n == 0 {
				s.in["reply_parameters"] = replyTo(firstID(all[i-1][0]))
			}
			got, err := s.send(ctx, a.Token.Access)
			if err != nil {
				return nil, err
			}
			if err := p.Save(key, got); err != nil {
				return nil, err
			}
			ids = append(ids, got)
		}
		all = append(all, ids)
	}

	out := &social.Published{ID: strings.Join(all[0], ",")}
	out.URL = link(a, firstID(out.ID))
	warn := func(what string, err error) { out.Warnings = append(out.Warnings, what+": "+err.Error()) }
	if p.Options.Bool("pin", false) && p.State["pinned"] == "" {
		in := map[string]any{"chat_id": a.ExternalID, "message_id": firstID(out.ID), "disable_notification": p.Options.Bool("silent", false)}
		if err := call(ctx, a.Token.Access, "pinChatMessage", in, nil, nil); err != nil {
			warn("The post is live, but it could not be pinned", err)
		} else if err := p.Save("pinned", "yes"); err != nil {
			return nil, err
		}
	}
	if p.FirstComment != "" && p.State["comment"] == "" {
		c, err := provider{}.Reply(ctx, a, social.Comment{PostID: out.ID}, p.FirstComment)
		if err != nil {
			warn("The post is live, but the first comment was not added", err)
		} else if err := p.Save("comment", c.ID); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func (s step) send(ctx context.Context, token string) (string, error) {
	if s.method == "sendMediaGroup" {
		var out []sent
		err := call(ctx, token, s.method, s.in, s.files, &out)
		ids := make([]string, len(out))
		for i, m := range out {
			ids[i] = id(m.ID)
		}
		return strings.Join(ids, ","), err
	}
	var out sent
	err := call(ctx, token, s.method, s.in, s.files, &out)
	return id(out.ID), err
}

func common(in map[string]any, chat string, topic int64, o social.Options) {
	in["chat_id"] = chat
	if topic > 0 {
		in["message_thread_id"] = topic
	}
	if o.Bool("silent", false) {
		in["disable_notification"] = true
	}
	if o.Bool("protect_content", false) {
		in["protect_content"] = true
	}
}

// textOnly keeps the options that also make sense for the rest of a thread.
func textOnly(o social.Options) social.Options {
	return social.Options{"format": o["format"], "link_preview": o["link_preview"], "spoiler": o["spoiler"], "caption_above": o["caption_above"]}
}

func replyTo(message int64) map[string]any {
	return map[string]any{"message_id": message, "allow_sending_without_reply": true}
}

// compose turns text and media into messages. The text becomes the caption
// when it fits; a longer one follows the media as its own message. The same
// happens when an album has buttons, which Telegram only allows on single
// messages.
func compose(text string, media []social.Media, o social.Options) ([]step, error) {
	rows, err := buttons(o)
	if err != nil {
		return nil, err
	}
	rich := o.Str("format", "plain") == "html"
	put := func(in map[string]any, key string) {
		in[key] = text
		if rich {
			in["parse_mode"] = "HTML"
		}
	}
	var visual, files []social.Media
	for _, m := range media {
		if m.Kind == social.Document {
			files = append(files, m)
		} else {
			visual = append(visual, m)
		}
	}
	var groups [][]social.Media // photos and videos cannot share an album with documents
	for _, g := range [][]social.Media{visual, files} {
		for len(g) > 0 {
			n := min(len(g), 10)
			groups, g = append(groups, g[:n]), g[n:]
		}
	}
	captioned := text != "" && len(groups) > 0 && visible(text, rich) <= maxCaption && (len(rows) == 0 || len(media) == 1)
	var steps []step
	for i, g := range groups {
		s := album(g, o)
		if i == 0 && captioned {
			target := s.in
			if list, ok := s.in["media"].([]map[string]any); ok {
				target = list[0]
			}
			put(target, "caption")
			if o.Bool("caption_above", false) && g[0].Kind != social.Document {
				target["show_caption_above_media"] = true
			}
		}
		steps = append(steps, s)
	}
	if text != "" && !captioned {
		in := map[string]any{}
		put(in, "text")
		if !o.Bool("link_preview", true) {
			in["link_preview_options"] = map[string]bool{"is_disabled": true}
		}
		steps = append(steps, step{method: "sendMessage", in: in})
	}
	if len(rows) > 0 && len(steps) > 0 {
		last := steps[len(steps)-1]
		if last.method == "sendMediaGroup" {
			return nil, social.Errf(social.Invalid, "Telegram cannot show buttons under an album.").WithFix("Add some text or send one file.")
		}
		last.in["reply_markup"] = map[string]any{"inline_keyboard": rows}
	}
	return steps, nil
}

// visible counts what is left of the text once Telegram has read the tags. It
// counts UTF-16 units, the larger of the two ways to count an emoji.
func visible(text string, rich bool) int {
	if rich {
		text = html.UnescapeString(anyTag.ReplaceAllString(text, ""))
	}
	return social.Count(text, social.UTF16)
}

var anyTag = regexp.MustCompile(`</?[a-zA-Z][^>]*>`)

// album builds the call for one to ten files.
func album(g []social.Media, o social.Options) step {
	spoiler := o.Bool("spoiler", false)
	if len(g) == 1 {
		m := g[0]
		kind, method := "photo", "sendPhoto"
		switch {
		case m.Kind == social.Document:
			kind, method = "document", "sendDocument"
		case m.Kind == social.Video:
			kind, method = "video", "sendVideo"
		case m.Mime == "image/gif": // sent as a photo it would not move
			kind, method = "animation", "sendAnimation"
		}
		s := step{method: method, in: map[string]any{}}
		s.attach(s.in, kind, m, spoiler)
		return s
	}
	s := step{method: "sendMediaGroup"}
	list := make([]map[string]any, len(g))
	for i, m := range g {
		kind := "photo"
		switch m.Kind {
		case social.Document:
			kind = "document"
		case social.Video:
			kind = "video"
		}
		list[i] = map[string]any{"type": kind}
		name := fmt.Sprintf("file%d", i)
		list[i]["media"] = "attach://" + name // a single file needs no reference, its part is the field
		s.attach(list[i], name, m, spoiler)
	}
	s.in = map[string]any{"media": list}
	return s
}

// attach adds a file to the request and describes it in in.
func (s *step) attach(in map[string]any, name string, m social.Media, spoiler bool) {
	filename := m.Name
	if filename == "" {
		filename = "file"
	}
	s.files = append(s.files, social.Part{Name: name, Path: m.Path, Filename: filename, Mime: m.Mime})
	if spoiler && m.Kind != social.Document {
		in["has_spoiler"] = true
	}
	if m.Kind != social.Video {
		return
	}
	in["supports_streaming"] = true
	if m.Width > 0 && m.Height > 0 {
		in["width"], in["height"] = m.Width, m.Height
	}
	if m.Seconds > 0 {
		in["duration"] = int(m.Seconds + 0.5)
	}
	if m.Cover != "" {
		s.files = append(s.files, social.Part{Name: name + "_cover", Path: m.Cover, Filename: "cover.jpg", Mime: "image/jpeg"})
		in["cover"] = "attach://" + name + "_cover"
	}
}

type button struct {
	Text string `json:"text"`
	URL  string `json:"url"`
}

// buttons reads the keyboard: lines of "Text | URL" from the form, or a list
// of {text, url} from the API.
func buttons(o social.Options) ([][]button, error) {
	var rows [][]button
	switch v := o["buttons"].(type) {
	case nil:
		return nil, nil
	case string:
		for _, line := range strings.Split(v, "\n") {
			if strings.TrimSpace(line) == "" {
				continue
			}
			var row []button
			for _, cell := range strings.Split(line, "||") {
				text, link, _ := strings.Cut(cell, "|")
				row = append(row, button{strings.TrimSpace(text), strings.TrimSpace(link)})
			}
			rows = append(rows, row)
		}
	default:
		var list []button
		if o.Decode("buttons", &list) != nil && o.Decode("buttons", &rows) != nil {
			return nil, social.Errf(social.Invalid, "Buttons must be a list of {text, url}.")
		}
		for _, b := range list {
			rows = append(rows, []button{b})
		}
	}
	for _, row := range rows {
		for _, b := range row {
			if b.Text == "" || !strings.HasPrefix(b.URL, "http") && !strings.HasPrefix(b.URL, "tg://") {
				return nil, social.Errf(social.Invalid, "The button %q has no text or no link.", b.Text).WithFix("Write each one as: Text | https://example.com")
			}
		}
	}
	return rows, nil
}

// Check implements social.Checker.
func (provider) Check(_ *social.Account, p *social.Post) error {
	if _, err := compose(p.Text, p.Media, p.Options); err != nil {
		return err
	}
	if len(p.Options.Strs("poll_options")) > 0 {
		_, err := pollStep(p)
		return err
	}
	return nil
}

// pollStep builds the poll. Its question is poll_question or, without one and
// without media, the text of the post.
func pollStep(p *social.Post) (step, error) {
	o := p.Options
	question := o.Str("poll_question", "")
	if question == "" && len(p.Media) == 0 {
		question = p.Text
	}
	if question == "" {
		return step{}, social.Errf(social.Invalid, "The poll needs a question.").WithFix("Fill in \"Poll question\".")
	}
	if social.Count(question, social.Runes) > 300 {
		return step{}, social.Errf(social.Invalid, "A Telegram poll question can have up to 300 characters.").WithFix("Put a short question in \"Poll question\" and keep the long text in the post.")
	}
	var list []map[string]string
	for _, s := range o.Strs("poll_options") {
		list = append(list, map[string]string{"text": s})
	}
	in := map[string]any{"question": question, "options": list}
	if o.Bool("poll_multiple", false) {
		in["allows_multiple_answers"] = true
	}
	if h := o.Num("poll_hours", 0); h > 0 {
		in["open_period"] = min(int(h*3600), 2_628_000)
	}
	return step{method: "sendPoll", in: in}, nil
}

// link is the address of a message. Basic groups have none.
func link(a *social.Account, message int64) string {
	if a.Username != "" {
		return fmt.Sprintf("https://t.me/%s/%d", a.Username, message)
	}
	if n, ok := strings.CutPrefix(a.ExternalID, "-100"); ok {
		return fmt.Sprintf("https://t.me/c/%s/%d", n, message)
	}
	return ""
}

func firstID(ids string) int64 {
	s, _, _ := strings.Cut(ids, ",")
	n, _ := strconv.ParseInt(s, 10, 64)
	return n
}

// Delete removes every message of a post.
func (provider) Delete(ctx context.Context, a *social.Account, postID string) error {
	ids := strings.Split(postID, ",")
	if len(ids) == 1 {
		return deleteMessage(ctx, a, a.ExternalID, firstID(postID))
	}
	list := make([]int64, len(ids))
	for i, s := range ids {
		list[i] = firstID(s)
	}
	return call(ctx, a.Token.Access, "deleteMessages", map[string]any{"chat_id": a.ExternalID, "message_ids": list}, nil, nil)
}

func deleteMessage(ctx context.Context, a *social.Account, chat string, message int64) error {
	err := call(ctx, a.Token.Access, "deleteMessage", map[string]any{"chat_id": chat, "message_id": message}, nil, nil)
	if said(err, "message to delete not found") {
		return nil
	}
	return err
}

// tagged spots text written with Telegram's HTML tags.
var tagged = regexp.MustCompile(`(?i)</(?:b|strong|i|em|u|ins|s|strike|del|a|code|pre|blockquote|span|tg-spoiler)>`)

// Edit changes the text. It sits in the last message when it was sent on its
// own, and in the caption of the first one otherwise. Telegram does not let
// bots read messages, so trying is the only way to find out.
func (provider) Edit(ctx context.Context, a *social.Account, postID, text string) error {
	ids := strings.Split(postID, ",")
	edit := func(method, key, message string) error {
		in := map[string]any{"chat_id": a.ExternalID, "message_id": firstID(message), key: text}
		if tagged.MatchString(text) {
			in["parse_mode"] = "HTML"
		}
		err := call(ctx, a.Token.Access, method, in, nil, nil)
		if said(err, "can't parse entities") {
			delete(in, "parse_mode") // it only looked like HTML
			err = call(ctx, a.Token.Access, method, in, nil, nil)
		}
		if said(err, "message is not modified") {
			return nil
		}
		return err
	}
	err := edit("editMessageText", "text", ids[len(ids)-1])
	if said(err, "no text in the message") {
		return edit("editMessageCaption", "caption", ids[0])
	}
	return err
}
