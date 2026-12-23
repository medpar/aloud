package facebook

import (
	"bytes"
	"cmp"
	"context"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/medpar/vocero/internal/social"
	"github.com/medpar/vocero/internal/social/meta"
)

// Post types.
const (
	normal = "post"
	reel   = "reel"
	story  = "story"
)

// Facebook receives video files on hosts of their own.
const uploads = "https://graph-video.facebook.com/" + meta.Version

func check(p *social.Post) (kind string, err error) {
	bad := func(fix, format string, args ...any) (string, error) {
		return "", social.Errf(social.Invalid, format, args...).WithFix(fix)
	}
	kind = p.Options.Str("type", normal)
	if kind == normal {
		if len(p.Media) == 0 && p.Text == "" && p.Options.Str("link", "") == "" {
			return bad("Add text, a link or media.", "The post is empty.")
		}
		return kind, nil
	}
	if len(p.Media) != 1 {
		return bad("Keep one file.", "A Facebook %s has exactly one file.", kind)
	}
	m := p.Media[0]
	switch {
	case kind == reel && m.Kind != social.Video:
		return bad("Use a video, or choose Post.", "A reel is a video.")
	case kind == reel && m.Seconds > 0 && (m.Seconds < 3 || m.Seconds > 90.5):
		return bad("Trim the video, or choose Post.", "A reel lasts 3 to 90 seconds and this video %.0f.", m.Seconds)
	case kind == story && m.Kind == social.Video && m.Seconds > 60.5:
		return bad("Trim the video.", "A story video can last 60 seconds and this one lasts %.0f.", m.Seconds)
	}
	return kind, nil
}

type job struct {
	meta.API
	*social.Post
	page string
}

// Check implements social.Checker.
func (provider) Check(_ *social.Account, p *social.Post) error {
	_, err := check(p)
	return err
}

// Publish implements social.Provider.
func (provider) Publish(ctx context.Context, a *social.Account, p *social.Post) (*social.Published, error) {
	kind, err := check(p)
	if err != nil {
		return nil, err
	}
	j := job{api(a), p, a.ExternalID}
	if p.State["id"] == "" {
		switch {
		case len(p.Media) > 0 && p.Media[0].Kind == social.Video && kind == normal:
			err = j.video(ctx)
		case len(p.Media) > 0 && p.Media[0].Kind == social.Video:
			err = j.short(ctx, kind)
		case kind == story:
			err = j.photoStory(ctx)
		default:
			err = j.post(ctx)
		}
		if err != nil {
			return nil, err
		}
	}
	out := &social.Published{ID: p.State["id"]}
	// Videos become public only after Facebook has processed them, and that is
	// also when it finds out what is wrong with them.
	if video := p.State["video"]; video != "" {
		switch err := j.processed(ctx, video); {
		case social.KindOf(err) == social.Invalid:
			return nil, err
		case err != nil:
			out.Warnings = append(out.Warnings, "Facebook is still processing the video. It appears on the Page when that is done.")
		}
	}
	j.address(ctx, out, kind)
	return out, j.API.FirstComment(ctx, p, out, kind == story)
}

// address finds the link of a post, and the id of a video's post: Facebook
// answers uploads with the id of the video only. The video names its post. If
// it does not, the post is named after the Page and the video.
func (j job) address(ctx context.Context, out *social.Published, kind string) {
	if kind == story {
		var list struct {
			Data []struct {
				ID  meta.ID `json:"post_id"`
				URL string  `json:"url"`
			} `json:"data"`
		}
		_ = j.Get(ctx, "/"+j.page+"/stories", nil, &list) // without it there is just no link
		for _, s := range list.Data {
			if string(s.ID) == out.ID {
				out.URL = s.URL
			}
		}
		return
	}
	out.URL = "https://www.facebook.com/" + out.ID
	id := out.ID
	if !strings.Contains(id, "_") {
		var video struct {
			Post meta.ID `json:"post_id"`
		}
		if id == j.Post.State["video"] {
			_ = j.Get(ctx, "/"+id, url.Values{"fields": {"post_id"}}, &video)
		}
		if id = cmp.Or(string(video.Post), id); !strings.Contains(id, "_") {
			id = j.page + "_" + id
		}
	}
	var post struct {
		Link string `json:"permalink_url"`
	}
	if j.Get(ctx, "/"+id, url.Values{"fields": {"permalink_url"}}, &post) == nil && post.Link != "" {
		out.ID, out.URL = id, post.Link
	}
}

// forget drops uploads that cannot be used any more, so that a retry sends the
// files again.
func (j job) forget() error {
	keys := []string{"session", "start", "end", "upload", "uploaded", "video", "id"}
	for i := range j.Media {
		keys = append(keys, "photo"+strconv.Itoa(i))
	}
	for _, k := range keys {
		if j.State[k] != "" {
			if err := j.Save(k, ""); err != nil {
				return err
			}
		}
	}
	return nil
}

func (j job) post(ctx context.Context) error {
	q := url.Values{}
	if j.Text != "" {
		q.Set("message", j.Text)
	}
	for i, m := range j.Media {
		id, err := j.photo(ctx, "photo"+strconv.Itoa(i), m)
		if err != nil {
			return err
		}
		q.Set("attached_media["+strconv.Itoa(i)+"]", `{"media_fbid":"`+id+`"}`)
	}
	if len(j.Media) == 0 {
		link := j.Options.Str("link", "")
		if link == "" {
			link = strings.TrimRight(social.URLPattern.FindString(j.Text), ".,;:!?)")
		}
		if link != "" {
			q.Set("link", link)
		}
	}
	id, err := j.Create(ctx, "/"+j.page+"/feed", q)
	if social.KindOf(err) == social.Invalid && len(j.Media) > 0 {
		// Unpublished photos live 24 hours.
		if err := j.forget(); err != nil {
			return err
		}
	}
	if err != nil {
		return err
	}
	return j.Save("id", id)
}

// photo uploads an image without publishing it.
func (j job) photo(ctx context.Context, key string, m social.Media) (string, error) {
	if id := j.State[key]; id != "" {
		return id, nil
	}
	parts := []social.Part{{Name: "published", Value: "false"}}
	if m.Alt != "" {
		parts = append(parts, social.Part{Name: "alt_text_custom", Value: m.Alt})
	}
	parts = append(parts, social.Part{Name: "source", Path: m.Path, Filename: m.Name, Mime: m.Mime})
	var out struct {
		ID string `json:"id"`
	}
	if err := j.Call(ctx, social.Request{URL: "/" + j.page + "/photos", Multipart: parts, Timeout: 5 * time.Minute}, &out); err != nil {
		return "", err
	}
	return out.ID, j.Save(key, out.ID)
}

func (j job) photoStory(ctx context.Context) error {
	id, err := j.photo(ctx, "photo0", j.Media[0])
	if err != nil {
		return err
	}
	return j.finish(ctx, social.Request{URL: "/" + j.page + "/photo_stories", Form: url.Values{"photo_id": {id}}}, "")
}

// finish publishes an upload. fallback is the id to keep when Facebook answers
// without the one of the post.
func (j job) finish(ctx context.Context, r social.Request, fallback string) error {
	r.Publishes = true
	var out struct {
		Post meta.ID `json:"post_id"`
	}
	if err := j.Call(ctx, r, &out); err != nil {
		if social.KindOf(err) == social.Invalid {
			if err := j.forget(); err != nil {
				return err
			}
		}
		return err
	}
	id := string(out.Post)
	if id == "" {
		id = fallback
	}
	return j.Save("id", id)
}

// video uploads a normal video in the chunks Facebook asks for.
func (j job) video(ctx context.Context) error {
	m := j.Media[0]
	type step struct {
		Session meta.ID `json:"upload_session_id"`
		Video   meta.ID `json:"video_id"`
		Start   meta.ID `json:"start_offset"`
		End     meta.ID `json:"end_offset"`
	}
	next := step{Session: meta.ID(j.State["session"]), Start: meta.ID(j.State["start"]), End: meta.ID(j.State["end"])}
	path := uploads + "/" + j.page + "/videos"
	if next.Session == "" {
		if err := j.API.Post(ctx, path, url.Values{"upload_phase": {"start"}, "file_size": {strconv.FormatInt(m.Size, 10)}}, &next); err != nil {
			return err
		}
		if err := j.saveAll("video", string(next.Video), "start", string(next.Start), "end", string(next.End), "session", string(next.Session)); err != nil {
			return err
		}
	}
	for next.Start != next.End {
		from, _ := strconv.ParseInt(string(next.Start), 10, 64)
		to, _ := strconv.ParseInt(string(next.End), 10, 64)
		r, err := chunk(m, from, to-from, map[string]string{"upload_phase": "transfer", "upload_session_id": string(next.Session), "start_offset": string(next.Start)})
		if err != nil {
			return err
		}
		r.URL = path
		var got step
		if err := j.Call(ctx, r, &got); err != nil {
			if social.KindOf(err) == social.Invalid { // the session is gone
				if err := j.forget(); err != nil {
					return err
				}
			}
			return err
		}
		if got.Start == next.Start {
			return social.Errf(social.Transient, "Facebook did not take the next part of the video.")
		}
		next.Start, next.End = got.Start, got.End
		if err := j.saveAll("start", string(next.Start), "end", string(next.End)); err != nil {
			return err
		}
	}
	parts := []social.Part{
		{Name: "upload_phase", Value: "finish"}, {Name: "upload_session_id", Value: string(next.Session)},
		{Name: "description", Value: j.Text}, {Name: "title", Value: j.Options.Str("title", "")}, {Name: "published", Value: "true"},
	}
	if m.Cover != "" {
		parts = append(parts, social.Part{Name: "thumb", Path: m.Cover, Filename: "cover.jpg", Mime: "image/jpeg"})
	}
	return j.finish(ctx, social.Request{URL: path, Multipart: parts, Timeout: 5 * time.Minute}, j.State["video"])
}

func (j job) saveAll(pairs ...string) error {
	for i := 0; i < len(pairs); i += 2 {
		if err := j.Save(pairs[i], pairs[i+1]); err != nil {
			return err
		}
	}
	return nil
}

// chunk builds a form with a piece of the video, streamed from disk.
func chunk(m social.Media, off, size int64, fields map[string]string) (social.Request, error) {
	var form bytes.Buffer
	w := multipart.NewWriter(&form)
	for k, v := range fields {
		w.WriteField(k, v)
	}
	if _, err := w.CreateFormFile("video_file_chunk", "video"); err != nil {
		return social.Request{}, err
	}
	file, n, err := social.FileRange(m.Path, off, size)
	if err != nil {
		return social.Request{}, err
	}
	head := form.Len()
	w.Close() // writes the closing line, which goes after the file
	tail := form.Bytes()[head:]
	body := io.MultiReader(bytes.NewReader(form.Bytes()[:head]), file, bytes.NewReader(tail))
	return social.Request{Method: http.MethodPost, Body: struct {
		io.Reader
		io.Closer
	}{body, file}, Length: int64(form.Len()) + n, Type: w.FormDataContentType(), Timeout: 10 * time.Minute}, nil
}

// short publishes a reel or a video story, which share an upload of their own.
func (j job) short(ctx context.Context, kind string) error {
	path := "/" + j.page + "/video_reels"
	if kind == story {
		path = "/" + j.page + "/video_stories"
	}
	m, video := j.Media[0], j.State["video"]
	fresh := video == ""
	if fresh {
		var out struct {
			Video meta.ID `json:"video_id"`
			URL   string  `json:"upload_url"`
		}
		if err := j.API.Post(ctx, path, url.Values{"upload_phase": {"start"}}, &out); err != nil {
			return err
		}
		video = string(out.Video)
		if err := j.saveAll("upload", out.URL, "video", video); err != nil {
			return err
		}
	}
	if j.State["uploaded"] == "" {
		var off int64
		if !fresh { // continue where the last attempt stopped
			s, err := j.status(ctx, video)
			if err != nil {
				return err
			}
			if s.Video == "expired" || s.Video == "upload_failed" {
				if err := j.forget(); err != nil {
					return err
				}
				return social.Errf(social.Transient, "Facebook dropped the video upload. It will be sent again.")
			}
			off = s.Uploading.Bytes
		}
		if off < m.Size {
			file, n, err := social.FileRange(m.Path, off, m.Size-off)
			if err != nil {
				return err
			}
			if err := j.Call(ctx, social.Request{Method: http.MethodPost, URL: j.State["upload"], Body: file, Length: n, Type: "application/octet-stream", Timeout: time.Hour,
				Header: map[string]string{"Authorization": "OAuth " + j.Token, "offset": strconv.FormatInt(off, 10), "file_size": strconv.FormatInt(m.Size, 10)}}, nil); err != nil {
				return err
			}
		}
		if err := j.Save("uploaded", "1"); err != nil {
			return err
		}
	}
	q := url.Values{"upload_phase": {"finish"}, "video_id": {video}}
	if j.Options.Bool("is_ai_generated", false) {
		q.Set("is_ai_generated", "true")
	}
	if kind == reel {
		q.Set("video_state", "PUBLISHED")
		q.Set("description", j.Text)
		if t := j.Options.Str("title", ""); t != "" {
			q.Set("title", t)
		}
	}
	return j.finish(ctx, social.Request{URL: path, Form: q}, video)
}

type phase struct {
	Status  string `json:"status"`
	Publish string `json:"publish_status"`
	Bytes   int64  `json:"bytes_transfered"` // Facebook spells it like this
	Error   struct {
		Message string `json:"message"`
	} `json:"error"`
}

type status struct {
	Video      string `json:"video_status"`
	Uploading  phase  `json:"uploading_phase"`
	Processing phase  `json:"processing_phase"`
	Publishing phase  `json:"publishing_phase"`
}

func (j job) status(ctx context.Context, video string) (status, error) {
	var out struct {
		Status status `json:"status"`
	}
	err := j.Get(ctx, "/"+video, url.Values{"fields": {"status"}}, &out)
	return out.Status, err
}

// processed waits until a published video is ready. An Invalid error means
// that Facebook rejected the file, so nothing was published.
func (j job) processed(ctx context.Context, video string) error {
	return social.Poll(ctx, meta.PollEvery, meta.PollFor, func() (bool, error) {
		s, err := j.status(ctx, video)
		if err != nil {
			return false, social.Errf(social.Transient, "%v", err)
		}
		why := s.Processing.Error.Message + s.Publishing.Error.Message
		if s.Video == "error" || why != "" {
			if err := j.forget(); err != nil {
				return false, err
			}
			if why == "" {
				why = "It gave no reason."
			}
			return false, social.Errf(social.Invalid, "Facebook could not process the video. %s", why).WithFix("Export it as MP4 with H.264 and AAC, then retry.")
		}
		return s.Video == "ready" || s.Publishing.Publish == "published" && strings.HasPrefix(s.Publishing.Status, "complete"), nil
	})
}
