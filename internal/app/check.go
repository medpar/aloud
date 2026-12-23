package app

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/medpar/vocero/internal/social"
)

// Issue is one thing wrong with a post for one account.
type Issue struct {
	Level    string `json:"level" doc:"error stops the post, warning does not."`
	Account  string `json:"accountId,omitempty"`
	Platform string `json:"platform,omitempty"`
	Field    string `json:"field,omitempty"`
	Message  string `json:"message"`
	Fix      string `json:"fix,omitempty"`
}

// content is what one account will publish, after its overrides.
type content struct {
	Text         string
	Media        []string
	Thread       []ThreadPart
	FirstComment string
	Options      social.Options
}

// check compares content with the network's documented limits, so problems
// surface when the post is written and not when it is due.
func (a *App) check(ctx context.Context, x *Account, c content) (issues []Issue) {
	p := social.Get(x.Platform)
	info := p.Info()
	lim := info.Limits
	add := func(level, field, fix, format string, args ...any) {
		issues = append(issues, Issue{Level: level, Account: x.ID, Platform: x.Platform, Field: field, Message: fmt.Sprintf(format, args...), Fix: fix})
	}
	fail := func(field, fix, format string, args ...any) { add("error", field, fix, format, args...) }

	if x.Status == "reconnect" {
		fail("to", "Reconnect it on the Accounts page.", "%s is disconnected. %s", x.label(), x.Problem)
	}
	textMax := lim.Text
	if n := social.Options(toAny(x.meta)).Num("text_limit", 0); n > 0 {
		textMax = int(n)
	}
	size := func(field, what, text string, most int) {
		if n := social.Count(text, lim.TextUnit); most > 0 && n > most {
			fail(field, fmt.Sprintf("Shorten it by %d, or write a shorter version for this account.", n-most), "%s: the %s has %d characters and the limit is %d.", info.Name, what, n, most)
		}
	}
	size("text", "text", c.Text, textMax)
	if t := c.Options.Str("title", ""); lim.Title > 0 && t != "" {
		if n := social.Count(t, lim.TextUnit); n > lim.Title {
			fail("options", "Shorten the title.", "%s: the title has %d characters and the limit is %d.", info.Name, n, lim.Title)
		}
	}
	if c.FirstComment != "" {
		most := lim.FirstComment
		if most == 0 {
			most = textMax
		}
		size("firstComment", "first comment", c.FirstComment, most)
		if _, ok := p.(social.Commenter); !ok && lim.FirstComment == 0 {
			add("warning", "firstComment", "", "%s has no first comment, so it will be left out.", info.Name)
		}
	}
	a.checkMedia(ctx, info, lim, c.Media, "media", fail)
	if len(c.Thread) > 0 {
		if lim.Thread == 0 {
			fail("thread", "Remove the thread for this account, or give it its own text.", "%s does not support threads.", info.Name)
		} else if len(c.Thread)+1 > lim.Thread {
			fail("thread", "Remove some posts.", "%s: a thread can have %d posts and this one has %d.", info.Name, lim.Thread, len(c.Thread)+1)
		}
		follow := lim
		follow.NeedsMedia, follow.NeedsVideo = false, false
		for i, t := range c.Thread {
			size("thread", fmt.Sprintf("post %d of the thread", i+2), t.Text, textMax)
			a.checkMedia(ctx, info, follow, t.Media, "thread", fail)
			if strings.TrimSpace(t.Text) == "" && len(t.Media) == 0 {
				fail("thread", "Write something or remove it.", "Post %d of the thread is empty.", i+2)
			}
		}
	}
	if strings.TrimSpace(c.Text) == "" && len(c.Media) == 0 && !hasAny(c.Options, "poll", "title", "poll_options", "embeds") {
		fail("text", "Write something or add media.", "The post is empty.")
	}
	a.checkOptions(info, c.Options, fail)

	if c2, ok := p.(social.Checker); ok && !slices.ContainsFunc(issues, func(i Issue) bool { return i.Level == "error" }) {
		if err := c2.Check(&social.Account{Platform: x.Platform, Username: x.Username, ExternalID: x.external, Meta: x.meta}, a.draftPost(ctx, c)); err != nil {
			var se *social.Error
			if errors.As(err, &se) {
				fail("options", se.Fix, "%s", se.Message)
			} else {
				fail("options", "", "%s", err.Error())
			}
		}
	}

	if coster, ok := p.(social.Coster); ok {
		usd, why := coster.Cost(&social.Account{Platform: x.Platform, Meta: x.meta}, costPost(c))
		if usd > 0 {
			if why != "" {
				why = " " + why
			}
			add("warning", "cost", "", "%s charges %s for this post.%s", info.Name, social.Dollars(usd), why)
			if most := x.Settings.MonthlyCap; most != nil {
				if spent := a.spent(ctx, x.ID); spent+usd > *most {
					fail("cost", "Raise the cap in the account's settings, or wait for next month.", "%s has spent $%.2f of its $%.2f monthly cap, so this post cannot go out.", x.label(), spent, *most)
				}
			}
		}
	}
	if info.Callback && !a.Public() && len(c.Media) > 0 {
		fail("media", "Set VOCERO_URL to a public HTTPS address.", "%s downloads media from this server, which it cannot reach.", info.Name)
	}
	return issues
}

func (a *App) checkMedia(ctx context.Context, info social.Info, lim social.Limits, ids []string, field string, fail func(field, fix, format string, args ...any)) {
	count := map[string]int{}
	gif := false
	for _, id := range ids {
		m, err := a.GetMedia(ctx, id)
		if err != nil || m.Purged {
			fail(field, "Upload it again.", "The media file %s is not in the library.", id)
			continue
		}
		count[m.Kind]++
		gif = gif || m.Mime == "image/gif"
		aspect := 0.0
		if m.Height > 0 {
			aspect = float64(m.Width) / float64(m.Height)
		}
		switch m.Kind {
		case social.Video:
			switch {
			case len(lim.VideoTypes) > 0 && !slices.Contains(lim.VideoTypes, m.Mime):
				fail(field, "Export the video as MP4.", "%s does not accept %s videos.", info.Name, strings.TrimPrefix(m.Mime, "video/"))
			case lim.VideoBytes > 0 && m.Size > lim.VideoBytes:
				fail(field, "Compress the video.", "%s: %s is %s and the limit is %s.", info.Name, m.Name, bytesText(m.Size), bytesText(lim.VideoBytes))
			case lim.MaxVideoSecs > 0 && m.Seconds > lim.MaxVideoSecs+0.5:
				fail(field, "Trim the video.", "%s: the video lasts %.0f seconds and the limit is %.0f.", info.Name, m.Seconds, lim.MaxVideoSecs)
			case lim.MinVideoSecs > 0 && m.Seconds > 0 && m.Seconds < lim.MinVideoSecs:
				fail(field, "Use a longer video.", "%s: the video lasts %.1f seconds and needs at least %.0f.", info.Name, m.Seconds, lim.MinVideoSecs)
			}
		case social.Document:
			if lim.DocumentBytes > 0 && m.Size > lim.DocumentBytes {
				fail(field, "Compress the document.", "%s: %s is %s and the limit is %s.", info.Name, m.Name, bytesText(m.Size), bytesText(lim.DocumentBytes))
			}
		case social.Image:
			if aspect > 0 && lim.MinAspect > 0 && (aspect < lim.MinAspect-0.01 || aspect > lim.MaxAspect+0.01) {
				fail(field, "Crop the image.", "%s: %s is too %s. Its width divided by its height must be between %.2f and %.2f and is %.2f.", info.Name, m.Name,
					map[bool]string{true: "tall", false: "wide"}[aspect < lim.MinAspect], lim.MinAspect, lim.MaxAspect, aspect)
			}
		}
	}
	over := func(kind string, most int, plural string) {
		if n := count[kind]; n > most {
			if most == 0 {
				fail(field, "Remove it for this account.", "%s does not accept %s.", info.Name, plural)
			} else {
				fail(field, "Remove some files.", "%s accepts %d %s per post and this one has %d.", info.Name, most, plural, n)
			}
		}
	}
	over(social.Image, lim.Images, "images")
	over(social.Video, lim.Videos, "videos")
	over(social.Document, lim.Documents, "documents")
	if lim.MaxMedia > 0 && len(ids) > lim.MaxMedia {
		fail(field, "Remove some files.", "%s accepts %d files per post and this one has %d.", info.Name, lim.MaxMedia, len(ids))
	}
	if !lim.Mixed && count[social.Image] > 0 && count[social.Video] > 0 {
		fail(field, "Use only images or only a video.", "%s cannot mix images and videos in one post.", info.Name)
	}
	if lim.NeedsVideo && count[social.Video] == 0 {
		fail(field, "Add a video.", "%s posts need a video.", info.Name)
	} else if lim.NeedsMedia && len(ids) == 0 {
		fail(field, "Add an image or a video.", "%s posts need an image or a video.", info.Name)
	}
}

func (a *App) checkOptions(info social.Info, o social.Options, fail func(field, fix, format string, args ...any)) {
	known := map[string]social.Field{}
	for _, f := range info.Options {
		known[f.Key] = f
		if f.Required && f.Default == nil && o.Str(f.Key, "") == "" && len(o.Strs(f.Key)) == 0 {
			fix := "Set options." + info.ID + "." + f.Key + "."
			if f.Type == "choice" {
				fix += " Ask for its values with the account's choices."
			}
			fail("options", fix, "%s needs %s.", info.Name, strings.ToLower(f.Label[:1])+f.Label[1:])
		}
	}
	for k, v := range o {
		f, ok := known[k]
		if !ok {
			names := make([]string, 0, len(info.Options))
			for _, f := range info.Options {
				names = append(names, f.Key)
			}
			fail("options", "Use one of: "+strings.Join(names, ", ")+".", "%s has no option called %s.", info.Name, k)
			continue
		}
		if s, isText := v.(string); isText && f.Type == "select" && s != "" && !slices.ContainsFunc(f.Values, func(c social.Choice) bool { return c.Value == s }) {
			vals := make([]string, len(f.Values))
			for i, c := range f.Values {
				vals[i] = c.Value
			}
			fail("options", "Use one of: "+strings.Join(vals, ", ")+".", "%s: %q is not a value of %s.", info.Name, s, k)
		}
	}
}

// draftPost is a post as the adapter would get it, without preparing files.
func (a *App) draftPost(ctx context.Context, c content) *social.Post {
	files := func(ids []string) (out []social.Media) {
		for _, id := range ids {
			if m, err := a.GetMedia(ctx, id); err == nil {
				// The public address is checked apart, so any will do here.
				out = append(out, social.Media{ID: m.ID, Kind: m.Kind, Name: m.Name, Mime: m.Mime, Size: m.Size, Width: m.Width, Height: m.Height, Seconds: m.Seconds, Alt: m.Alt, URL: "https://media.invalid/" + m.ID})
			}
		}
		return
	}
	p := &social.Post{Text: c.Text, Media: files(c.Media), FirstComment: c.FirstComment, Options: c.Options, State: map[string]string{}, Save: func(string, string) error { return nil }}
	for _, t := range c.Thread {
		p.Thread = append(p.Thread, social.ThreadItem{Text: t.Text, Media: files(t.Media)})
	}
	return p
}

func costPost(c content) *social.Post {
	p := &social.Post{Text: c.Text, FirstComment: c.FirstComment, Options: c.Options, State: map[string]string{}}
	p.Media = make([]social.Media, len(c.Media))
	for _, t := range c.Thread {
		p.Thread = append(p.Thread, social.ThreadItem{Text: t.Text, Media: make([]social.Media, len(t.Media))})
	}
	return p
}

func hasAny(o social.Options, keys ...string) bool {
	return slices.ContainsFunc(keys, func(k string) bool { return o[k] != nil && o[k] != "" })
}

func toAny(m map[string]string) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

func bytesText(n int64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.1f GB", float64(n)/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	default:
		return fmt.Sprintf("%d KB", n>>10)
	}
}
