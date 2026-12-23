package instagram

import (
	"context"
	"encoding/json"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/medpar/vocero/internal/social"
	"github.com/medpar/vocero/internal/social/meta"
)

// Post types.
const (
	feed  = "feed"
	reel  = "reel"
	story = "story"
)

// tag is one tagged person. A plain username works too.
type tag struct {
	Username string   `json:"username"`
	X        *float64 `json:"x,omitempty"`
	Y        *float64 `json:"y,omitempty"`
	Item     int      `json:"item,omitempty"` // image of the carousel, from 1
}

func (t *tag) UnmarshalJSON(b []byte) error {
	if json.Unmarshal(b, &t.Username) == nil {
		return nil
	}
	type plain tag
	return json.Unmarshal(b, (*plain)(t))
}

// draft is a post after checking.
type draft struct {
	*social.Post
	kind string
	tags []tag
}

func check(p *social.Post) (d draft, err error) {
	bad := func(fix, format string, args ...any) (draft, error) {
		return draft{}, social.Errf(social.Invalid, format, args...).WithFix(fix)
	}
	d = draft{Post: p, kind: p.Options.Str("type", feed)}
	if len(p.Media) == 0 {
		return bad("Add an image or a video.", "Instagram posts need an image or a video.")
	}
	for _, m := range p.Media {
		if m.URL == "" {
			return bad("Set the public HTTPS address of this server.", "Instagram downloads media itself, and this server has no public address.")
		}
	}
	first := p.Media[0]
	// Instagram publishes every single video as a reel.
	if len(p.Media) == 1 && first.Kind == social.Video && d.kind == feed {
		d.kind = reel
	}
	switch {
	case d.kind == reel && (len(p.Media) != 1 || first.Kind != social.Video):
		return bad("Use one video, or choose Feed post.", "A reel is one video.")
	case d.kind == story && len(p.Media) != 1:
		return bad("Keep one file, or make one post per story.", "A story has one image or video.")
	case d.kind == story && first.Kind == social.Video && first.Seconds > 60.5:
		return bad("Shorten the video.", "A story video can last 60 seconds and this one lasts %.0f.", first.Seconds)
	case d.kind == story && first.Kind == social.Video && first.Size > 100<<20:
		return bad("Compress the video.", "A story video can have 100 MB and this one has %d.", first.Size>>20)
	case d.kind == feed && first.Kind == social.Image && first.Height > 0:
		// Instagram crops the rest of a carousel to the shape of the first image.
		if ratio := float64(first.Width) / float64(first.Height); ratio < 0.79 || ratio > 1.92 {
			return bad("Crop the image, or post it as a story.", "Feed images must be between 4:5 and 1.91:1. %s is %d x %d.", first.Name, first.Width, first.Height)
		}
	}
	if p.Options["user_tags"] != nil {
		var names string
		if p.Options.Decode("user_tags", &names) == nil {
			for _, n := range p.Options.Strs("user_tags") {
				d.tags = append(d.tags, tag{Username: n})
			}
		} else if p.Options.Decode("user_tags", &d.tags) != nil {
			return bad("Send usernames, or objects with username, x and y.", "Instagram could not read the tagged people.")
		}
	}
	for i := range d.tags {
		d.tags[i].Username = strings.TrimPrefix(strings.TrimSpace(d.tags[i].Username), "@")
	}
	return d, nil
}

// Check implements social.Checker.
func (provider) Check(_ *social.Account, p *social.Post) error {
	_, err := check(p)
	return err
}

// Publish implements social.Provider.
func (provider) Publish(ctx context.Context, a *social.Account, p *social.Post) (*social.Published, error) {
	d, err := check(p)
	if err != nil {
		return nil, err
	}
	g := api(a)
	out := &social.Published{ID: p.State["id"]}
	if out.ID == "" {
		res, err := publish(ctx, a, d)
		if err != nil {
			return nil, err
		}
		out.ID = string(res.ID)
		switch res.Issue {
		case "CAPTION_NOT_ATTACHED":
			out.Warnings = append(out.Warnings, "Instagram published the post without its caption. Add it in the Instagram app.")
		case "USER_TAGGING_FAILURE":
			out.Warnings = append(out.Warnings, "Instagram could not tag the people. They may have turned tags off.")
		}
		if out.ID == "" {
			out.Warnings = append(out.Warnings, "The post is live, but Instagram did not return its link.")
			return out, nil
		}
	}
	// The post is live, so nothing below may fail it.
	var m media
	if g.Get(ctx, "/"+out.ID, url.Values{"fields": {"permalink"}}, &m) == nil {
		out.URL = m.Permalink
	}
	return out, g.FirstComment(ctx, p, out, d.kind == story)
}

func publish(ctx context.Context, a *social.Account, d draft) (meta.Result, error) {
	f := meta.Flow{API: api(a), Create: "/" + a.ExternalID + "/media", Publish: "/" + a.ExternalID + "/media_publish",
		Status: "status_code", Detail: "status", Post: d.Post}
	if d.State["container"] == "" && d.State["container0"] == "" {
		if err := quota(ctx, a); err != nil {
			return meta.Result{}, err
		}
	}
	var children []string
	if len(d.Media) > 1 {
		for i, m := range d.Media {
			q := file(m, "VIDEO")
			q.Set("is_carousel_item", "true")
			d.tag(q, m, i+1)
			id, err := f.Container(ctx, strconv.Itoa(i), q)
			if err != nil {
				return meta.Result{}, err
			}
			children = append(children, id)
		}
		// Uploading first and waiting later lets Instagram work on all at once.
		for _, id := range children {
			if _, err := f.Wait(ctx, id); err != nil {
				return meta.Result{}, err
			}
		}
	}
	id, err := f.Container(ctx, "", d.form(children))
	if err != nil {
		return meta.Result{}, err
	}
	return f.Run(ctx, id, func() (string, error) { return find(ctx, a, d) })
}

// file describes one image or video. kind is the media_type of videos.
func file(m social.Media, kind string) url.Values {
	if m.Kind == social.Video {
		return url.Values{"video_url": {m.URL}, "media_type": {kind}}
	}
	q := url.Values{"image_url": {m.URL}}
	if m.Alt != "" {
		q.Set("alt_text", social.Truncate(m.Alt, 1000))
	}
	return q
}

// form fills the container that gets published.
func (d draft) form(children []string) url.Values {
	o, m := d.Options, d.Media[0]
	var q url.Values
	switch {
	case children != nil:
		q = url.Values{"media_type": {"CAROUSEL"}, "children": {strings.Join(children, ",")}}
	case d.kind == story:
		q = file(m, "STORIES")
		q.Set("media_type", "STORIES")
		q.Del("alt_text")
		d.tag(q, m, 0)
	case d.kind == reel:
		q = file(m, "REELS")
		q.Set("share_to_feed", strconv.FormatBool(o.Bool("share_to_feed", true)))
		if m.CoverURL != "" {
			q.Set("cover_url", m.CoverURL)
		} else if ms := o.Num("thumb_offset", 0); ms > 0 {
			q.Set("thumb_offset", strconv.Itoa(int(ms)))
		}
		if s := o.Str("audio_name", ""); s != "" {
			q.Set("audio_name", s)
		}
		if s := o.Str("trial_reel", ""); s != "" {
			q.Set("trial_params", encode(map[string]string{"graduation_strategy": s}))
		}
		d.tag(q, m, 0)
	default:
		q = file(m, "")
		d.tag(q, m, 0)
	}
	if o.Bool("is_ai_generated", false) {
		q.Set("is_ai_generated", "true")
	}
	if d.kind == story { // a story has no caption, place or co-authors
		return q
	}
	if d.Text != "" {
		q.Set("caption", d.Text)
	}
	if names := o.Strs("collaborators"); len(names) > 0 {
		for i, n := range names {
			names[i] = strings.TrimPrefix(n, "@")
		}
		q.Set("collaborators", encode(names))
	}
	if s := o.Str("location_id", ""); s != "" {
		q.Set("location_id", s)
	}
	return q
}

// tag adds the people tagged in one file. item is its place in a carousel, or
// 0 for a single file.
func (d draft) tag(q url.Values, m social.Media, item int) {
	var tags []tag
	for _, t := range d.tags {
		if item == 0 || max(t.Item, 1) == item {
			t.Item = 0
			tags = append(tags, t)
		}
	}
	for i := range tags {
		t := &tags[i]
		switch {
		case m.Kind == social.Video && d.kind != story:
			t.X, t.Y = nil, nil // videos have no positions
		case d.kind != story && (t.X == nil || t.Y == nil):
			// Images need a position: spread the names over the middle.
			x, y := float64(i+1)/float64(len(tags)+1), 0.5
			t.X, t.Y = &x, &y
		}
	}
	if len(tags) > 0 {
		q.Set("user_tags", encode(tags))
	}
}

func encode(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

// quota stops before the first upload when the account cannot publish today. A
// failed lookup stops nothing: publishing gives the better error.
func quota(ctx context.Context, a *social.Account) error {
	var out struct {
		Data []struct {
			Used   int `json:"quota_usage"`
			Config struct {
				Total int `json:"quota_total"`
			} `json:"config"`
		} `json:"data"`
	}
	err := api(a).Get(ctx, "/"+a.ExternalID+"/content_publishing_limit", url.Values{"fields": {"quota_usage,config"}}, &out)
	if err != nil || len(out.Data) == 0 {
		return nil
	}
	if q := out.Data[0]; q.Config.Total > 0 && q.Used >= q.Config.Total {
		e := social.Errf(social.RateLimit, "Instagram allows %d posts through apps in 24 hours, and this account used them all.", q.Config.Total)
		e.RetryAfter = time.Hour
		return e
	}
	return nil
}

// find looks for a post that went out although its id never arrived.
func find(ctx context.Context, a *social.Account, d draft) (string, error) {
	edge := "/media"
	if d.kind == story {
		edge = "/stories"
	}
	var page struct {
		Data []media `json:"data"`
	}
	if err := api(a).Get(ctx, "/"+a.ExternalID+edge, url.Values{"fields": {"id,caption,timestamp"}, "limit": {"10"}}, &page); err != nil {
		return "", err
	}
	for _, m := range page.Data {
		// The container is less than a day old, and so is its post.
		if time.Since(m.At.Time) < 24*time.Hour && (d.kind == story || strings.TrimSpace(m.Caption) == strings.TrimSpace(d.Text)) {
			return m.ID, nil
		}
	}
	return "", nil
}
