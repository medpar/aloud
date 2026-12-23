package threads

import (
	"context"
	"encoding/json"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/medpar/vocero/internal/social"
	"github.com/medpar/vocero/internal/social/meta"
)

const maxText = 500

// length counts text like Threads: an emoji weighs as many characters as it
// has bytes. A few old symbols are emoji on their own, and others become one
// when U+FE0F follows them.
func length(s string) int {
	n := 0
	runes := []rune(s)
	for i, r := range runes {
		if r > 0xffff || r == 0xfe0f || r == 0x200d || unicode.Is(oldEmoji, r) || i+1 < len(runes) && runes[i+1] == 0xfe0f {
			n += utf8.RuneLen(r)
		} else {
			n++
		}
	}
	return n
}

// oldEmoji are the symbols of the first plane that show as emoji by default.
var oldEmoji = &unicode.RangeTable{R16: []unicode.Range16{
	{0x231a, 0x231b, 1}, {0x23e9, 0x23ec, 1}, {0x23f0, 0x23f3, 3}, {0x25fd, 0x25fe, 1}, {0x2614, 0x2615, 1}, {0x2648, 0x2653, 1},
	{0x267f, 0x2693, 0x14}, {0x26a1, 0x26a1, 1}, {0x26aa, 0x26ab, 1}, {0x26bd, 0x26be, 1}, {0x26c4, 0x26c5, 1}, {0x26ce, 0x26d4, 6},
	{0x26ea, 0x26ea, 1}, {0x26f2, 0x26f3, 1}, {0x26f5, 0x26fa, 5}, {0x26fd, 0x2705, 8}, {0x270a, 0x270b, 1}, {0x2728, 0x2728, 1},
	{0x274c, 0x274e, 2}, {0x2753, 0x2755, 1}, {0x2757, 0x2757, 1}, {0x2795, 0x2797, 1}, {0x27b0, 0x27bf, 15}, {0x2b1b, 0x2b1c, 1}, {0x2b50, 0x2b55, 5},
}}

// check finds what Threads would refuse. It looks at the whole thread first,
// because a refusal in the middle would leave half of it public.
func check(p *social.Post) error {
	bad := func(fix, format string, args ...any) error {
		return social.Errf(social.Invalid, format, args...).WithFix(fix)
	}
	items := append([]social.ThreadItem{{Text: p.Text, Media: p.Media}}, p.Thread...)
	if p.FirstComment != "" {
		items = append(items, social.ThreadItem{Text: p.FirstComment})
	}
	for i, it := range items {
		if n := length(it.Text); n > maxText {
			return bad("Shorten it.", "Part %d has %d characters with its emoji counted in full, and Threads allows %d.", i+1, n, maxText)
		}
		if it.Text == "" && len(it.Media) == 0 {
			return bad("Add text or media.", "Part %d of the post is empty.", i+1)
		}
		links := map[string]bool{}
		for _, l := range social.URLPattern.FindAllString(it.Text, -1) {
			links[l] = true
		}
		if l := p.Options.Str("link_attachment", ""); i == 0 && l != "" {
			links[l] = true
		}
		if len(links) > 5 {
			return bad("Remove some links.", "Part %d has %d links and Threads allows 5.", i+1, len(links))
		}
		for _, m := range it.Media {
			if m.URL == "" {
				return bad("Set the public HTTPS address of this server.", "Threads downloads media itself, and this server has no public address.")
			}
		}
	}
	answers := p.Options.Strs("poll")
	if n := len(answers); n > 0 {
		if n < 2 || n > 4 {
			return bad("Give two to four answers.", "The poll has %d answers.", n)
		}
		if len(p.Media) > 0 || p.Text == "" {
			return bad("Write a question and remove the media.", "A Threads poll needs text and cannot have media.")
		}
		for _, a := range answers {
			if social.Count(a, social.Runes) > 25 {
				return bad("Shorten the answer.", "A poll answer can have 25 characters: %q.", a)
			}
		}
	}
	if t := p.Options.Str("topic_tag", ""); strings.ContainsAny(t, ".&") || social.Count(t, social.Runes) > 50 {
		return bad("Use up to 50 characters without dots or ampersands.", "Threads does not accept the topic %q.", t)
	}
	if p.Options.Bool("is_ghost_post", false) && (len(p.Media) > 0 || len(p.Thread) > 0) {
		return bad("Remove the media and the thread.", "A ghost post has only text.")
	}
	if p.Options.Bool("is_ghost_post", false) && p.Options.Bool("enable_reply_approvals", false) {
		return bad("Turn one of them off.", "Threads does not let you approve the replies to a ghost post.")
	}
	return nil
}

// Check implements social.Checker.
func (provider) Check(_ *social.Account, p *social.Post) error { return check(p) }

// Publish implements social.Provider.
func (provider) Publish(ctx context.Context, a *social.Account, p *social.Post) (*social.Published, error) {
	if err := check(p); err != nil {
		return nil, err
	}
	if p.State["id"] == "" && p.State["container"] == "" && p.State["container0"] == "" {
		if err := quota(ctx, a, len(p.Thread)); err != nil {
			return nil, err
		}
	}
	root, err := send(ctx, a, p, "", social.ThreadItem{Text: p.Text, Media: p.Media}, options(p.Options))
	if err != nil {
		return nil, err
	}
	last := root
	for i, it := range p.Thread {
		if last, err = send(ctx, a, p, "part"+strconv.Itoa(i+1)+".", it, url.Values{"reply_to_id": {last}}); err != nil {
			return nil, err
		}
	}
	out := &social.Published{ID: root}
	var m post
	if api(a).Get(ctx, "/"+root, url.Values{"fields": {"permalink"}}, &m) == nil { // live either way
		out.URL = m.Permalink
	}
	if p.FirstComment != "" {
		if _, err := send(ctx, a, p, "comment.", social.ThreadItem{Text: p.FirstComment}, url.Values{"reply_to_id": {root}}); err != nil {
			out.Warnings = append(out.Warnings, "The first comment was not added. "+err.Error())
		}
	}
	return out, nil
}

func options(o social.Options) url.Values {
	q := url.Values{}
	for _, k := range []string{"reply_control", "topic_tag", "link_attachment", "quote_post_id"} {
		if s := o.Str(k, ""); s != "" {
			q.Set(k, s)
		}
	}
	for _, k := range []string{"is_ghost_post", "is_spoiler_media", "enable_reply_approvals", "is_made_with_ai"} {
		if o.Bool(k, false) {
			q.Set(k, "true")
		}
	}
	if answers := o.Strs("poll"); len(answers) > 0 {
		poll := map[string]string{}
		for i, a := range answers {
			poll["option_"+string(rune('a'+i))] = a
		}
		b, _ := json.Marshal(poll)
		q.Set("poll_attachment", string(b))
	}
	return q
}

// send publishes one post and returns its id. prefix keeps the progress of the
// parts of a thread apart.
func send(ctx context.Context, a *social.Account, p *social.Post, prefix string, it social.ThreadItem, q url.Values) (string, error) {
	if id := p.State[prefix+"id"]; id != "" {
		return id, nil
	}
	f := meta.Flow{API: api(a), Create: "/" + a.ExternalID + "/threads", Publish: "/" + a.ExternalID + "/threads_publish",
		Status: "status", Detail: "error_message", Post: p, Prefix: prefix}
	switch len(it.Media) {
	case 0:
		q.Set("media_type", "TEXT")
	case 1:
		q.Del("link_attachment") // only for text posts
		file(q, it.Media[0])
	default:
		q.Del("link_attachment")
		var children []string
		for i, m := range it.Media {
			c := url.Values{"is_carousel_item": {"true"}}
			file(c, m)
			id, err := f.Container(ctx, strconv.Itoa(i), c)
			if err != nil {
				return "", err
			}
			children = append(children, id)
		}
		for _, id := range children {
			if _, err := f.Wait(ctx, id); err != nil {
				return "", err
			}
		}
		q.Set("media_type", "CAROUSEL")
		q.Set("children", strings.Join(children, ","))
	}
	if it.Text != "" {
		q.Set("text", it.Text)
	}
	container, err := f.Container(ctx, "", q)
	if err != nil {
		return "", err
	}
	out, err := f.Run(ctx, container, func() (string, error) {
		// Publishing a container twice does not post twice: Threads answers with
		// the id of the post it already made.
		return f.API.Create(ctx, f.Publish, url.Values{"creation_id": {container}})
	})
	if err != nil {
		return "", err
	}
	if out.ID == "" {
		return "", social.Errf(social.Uncertain, "Threads did not say whether the post was published.").WithFix("Check the account before you retry.")
	}
	return string(out.ID), nil
}

func file(q url.Values, m social.Media) {
	if m.Kind == social.Video {
		q.Set("media_type", "VIDEO")
		q.Set("video_url", m.URL)
	} else {
		q.Set("media_type", "IMAGE")
		q.Set("image_url", m.URL)
	}
	if m.Alt != "" {
		q.Set("alt_text", social.Truncate(m.Alt, 1000))
	}
}

// quota stops before the first upload when the account cannot publish the
// whole post today. A failed lookup stops nothing: publishing gives the better
// error.
func quota(ctx context.Context, a *social.Account, replies int) error {
	type limit struct {
		Total int `json:"quota_total"`
	}
	var out struct {
		Data []struct {
			Posts      int   `json:"quota_usage"`
			PostLimit  limit `json:"config"`
			Replies    int   `json:"reply_quota_usage"`
			ReplyLimit limit `json:"reply_config"`
		} `json:"data"`
	}
	err := api(a).Get(ctx, "/"+a.ExternalID+"/threads_publishing_limit", url.Values{"fields": {"quota_usage,config,reply_quota_usage,reply_config"}}, &out)
	if err != nil || len(out.Data) == 0 {
		return nil
	}
	q := out.Data[0]
	what, most := "", 0
	switch {
	case q.PostLimit.Total > 0 && q.Posts >= q.PostLimit.Total:
		what, most = "posts", q.PostLimit.Total
	case replies > 0 && q.ReplyLimit.Total > 0 && q.Replies+replies > q.ReplyLimit.Total:
		what, most = "replies", q.ReplyLimit.Total
	default:
		return nil
	}
	e := social.Errf(social.RateLimit, "Threads allows %d %s through apps in 24 hours, and this account has not enough left.", most, what)
	e.RetryAfter = time.Hour
	return e
}

// Delete implements social.Deleter.
func (provider) Delete(ctx context.Context, a *social.Account, postID string) error {
	if !meta.Granted(a, canDelete) {
		return social.ErrUnsupported("Deleting posts")
	}
	return api(a).Delete(ctx, "/"+postID)
}
