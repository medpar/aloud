package tiktok

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/medpar/vocero/internal/social"
)

// TikTok takes chunks of 5 to 64 MB, and a last chunk of up to 128 MB.
const (
	wholeFile = 64_000_000
	chunkSize = 32_000_000
)

// TikTok allows 30 status reads per minute. Variables so tests do not wait.
var (
	pollEvery = 5 * time.Second
	pollMax   = 10 * time.Minute
	pollID    = time.Minute
)

// Keys of social.Post.State.
const (
	statePublish = "publish_id"
	stateUpload  = "upload_url"
	stateSent    = "sent" // bytes TikTok confirmed
)

// Publish implements social.Provider. TikTok answers with a publish id at
// once and makes the post on its own time, so everything after that point can
// be resumed by asking for the status of that id.
func (Provider) Publish(ctx context.Context, a *social.Account, p *social.Post) (*social.Published, error) {
	if len(p.Media) == 0 {
		return nil, social.Errf(social.Invalid, "TikTok posts need a video or photos.")
	}
	inbox := p.Options.Str("mode", "direct") == "inbox"
	isVideo := p.Media[0].Kind == social.Video
	resumed := p.State[statePublish] != ""
	var warnings []string
	if !resumed {
		var err error
		if warnings, err = start(ctx, a, p, inbox, isVideo); err != nil {
			return nil, err
		}
	}
	if isVideo {
		if err := upload(ctx, a, p, inbox, resumed); err != nil {
			return nil, err
		}
	}
	return finish(ctx, a, p, inbox, isVideo, warnings)
}

// start creates the post on TikTok's side. For videos nothing is public until
// the last chunk arrives. Photos are fetched and posted right away.
func start(ctx context.Context, a *social.Account, p *social.Post, inbox, isVideo bool) ([]string, error) {
	info := map[string]any{}
	var warnings []string
	if !inbox {
		var err error
		if info, warnings, err = directInfo(ctx, a, p, isVideo); err != nil {
			return nil, err
		}
	}
	r := social.Request{}
	if isVideo {
		size := p.Media[0].Size
		chunk, count := chunks(size)
		body := map[string]any{"source_info": map[string]any{
			"source": "FILE_UPLOAD", "video_size": size, "chunk_size": chunk, "total_chunk_count": count,
		}}
		r.URL = api + "/post/publish/inbox/video/init/"
		if !inbox {
			r.URL = api + "/post/publish/video/init/"
			info["title"] = p.Text
			info["is_aigc"] = p.Options.Bool("is_aigc", false)
			if s := p.Options.Num("cover_seconds", -1); s >= 0 {
				info["video_cover_timestamp_ms"] = int64(s * 1000)
			}
			body["post_info"] = info
		}
		r.JSON = body
	} else {
		urls := make([]string, len(p.Media))
		for i, m := range p.Media {
			if m.URL == "" {
				return nil, social.Errf(social.Invalid, "TikTok downloads photos from this server, which has no public address.").
					WithFix("Set the public HTTPS address of Vocero, or post a video instead.")
			}
			urls[i] = m.URL
		}
		info["title"] = p.Options.Str("title", "")
		info["description"] = p.Text
		mode := "MEDIA_UPLOAD"
		if !inbox {
			mode = "DIRECT_POST"
			info["auto_add_music"] = p.Options.Bool("auto_add_music", false)
		}
		r.URL = api + "/post/publish/content/init/"
		r.Publishes = !inbox
		r.JSON = map[string]any{
			"media_type": "PHOTO", "post_mode": mode, "post_info": info, "is_aigc": p.Options.Bool("is_aigc", false),
			"source_info": map[string]any{"source": "PULL_FROM_URL", "photo_cover_index": 0, "photo_images": urls},
		}
	}
	var out struct {
		PublishID string `json:"publish_id"`
		UploadURL string `json:"upload_url"`
	}
	if err := call(ctx, a, r, &out); err != nil {
		return nil, err
	}
	// The publish id goes last: it is what marks the step as done.
	if isVideo {
		if err := p.Save(stateSent, "0"); err != nil {
			return nil, err
		}
		if err := p.Save(stateUpload, out.UploadURL); err != nil {
			return nil, err
		}
	}
	return warnings, p.Save(statePublish, out.PublishID)
}

// Check implements social.Checker.
func (Provider) Check(_ *social.Account, p *social.Post) error {
	if p.Options.Str("mode", "direct") == "inbox" {
		return nil
	}
	switch p.Options.Str("privacy_level", "") {
	case "":
		return social.Errf(social.Invalid, "Choose who can see this TikTok post.").WithFix("Set privacy_level, or mode to inbox to finish the post in the TikTok app.")
	case "SELF_ONLY":
		if p.Options.Bool("brand_content_toggle", false) {
			return social.Errf(social.Invalid, "TikTok does not allow a paid partnership to be private.").WithFix("Choose another visibility or turn off \"Paid partnership\".")
		}
	}
	return nil
}

// directInfo builds post_info and applies what the account allows today, as
// TikTok's guidelines ask.
func directInfo(ctx context.Context, a *social.Account, p *social.Post, isVideo bool) (map[string]any, []string, error) {
	c, err := getCreator(ctx, a)
	if err != nil {
		return nil, nil, err
	}
	labels := make([]string, len(c.Privacy))
	for i, v := range c.Privacy {
		labels[i] = privacyLabel(v)
	}
	offers := "This account offers: " + strings.Join(labels, ", ") + "."
	privacy := p.Options.Str("privacy_level", "")
	if privacy == "" {
		return nil, nil, social.Errf(social.Invalid, "Choose who can see this TikTok post.").WithFix(offers)
	}
	if !slices.Contains(c.Privacy, privacy) {
		return nil, nil, social.Errf(social.Invalid, "TikTok does not offer the visibility %q for this account right now.", privacyLabel(privacy)).WithFix(offers)
	}
	paid := p.Options.Bool("brand_content_toggle", false)
	if paid && privacy == "SELF_ONLY" {
		return nil, nil, social.Errf(social.Invalid, "TikTok does not allow a paid partnership to be private.").
			WithFix("Choose another visibility or turn off \"Paid partnership\".")
	}
	if s := p.Media[0].Seconds; isVideo && c.MaxVideoLength > 0 && s > c.MaxVideoLength {
		return nil, nil, social.Errf(social.Invalid, "This video lasts %.0f seconds and TikTok lets this account post up to %.0f.", s, c.MaxVideoLength)
	}
	info := map[string]any{
		"privacy_level":        privacy,
		"brand_content_toggle": paid,
		"brand_organic_toggle": p.Options.Bool("brand_organic_toggle", false),
	}
	var warnings []string
	allow := func(option, field, name string, off bool) {
		wanted := p.Options.Bool(option, false)
		if wanted && off {
			warnings = append(warnings, name+" stay off because they are turned off in this account's TikTok settings.")
		}
		info[field] = !wanted || off
	}
	allow("allow_comment", "disable_comment", "Comments", c.CommentOff)
	if isVideo {
		allow("allow_duet", "disable_duet", "Duets", c.DuetOff)
		allow("allow_stitch", "disable_stitch", "Stitches", c.StitchOff)
	}
	return info, warnings, nil
}

// chunks returns the chunk size and count to announce. What is left after the
// last full chunk travels inside that chunk.
func chunks(size int64) (chunk, count int64) {
	if size <= wholeFile {
		return size, 1
	}
	return chunkSize, size / chunkSize
}

// upload sends the part of the video TikTok does not have yet.
func upload(ctx context.Context, a *social.Account, p *social.Post, inbox, resumed bool) error {
	v := p.Media[0]
	sent, _ := strconv.ParseInt(p.State[stateSent], 10, 64)
	if sent >= v.Size {
		return nil
	}
	if resumed {
		st, err := getStatus(ctx, a, p.State[statePublish])
		if err != nil {
			return err
		}
		if st.Status != "PROCESSING_UPLOAD" {
			return nil // finish decides what it means
		}
		sent = max(sent, st.Uploaded)
	}
	chunk, count := chunks(v.Size)
	for sent < v.Size {
		i := sent / chunk
		off, n := i*chunk, chunk
		last := i >= count-1
		if last {
			off = (count - 1) * chunk
			n = v.Size - off
		}
		if err := put(ctx, p, off, n, last && !inbox); err != nil {
			return err
		}
		sent = off + n
		if err := p.Save(stateSent, strconv.FormatInt(sent, 10)); err != nil {
			return err
		}
	}
	return nil
}

func put(ctx context.Context, p *social.Post, off, n int64, publishes bool) error {
	v := p.Media[0]
	body, n, err := social.FileRange(v.Path, off, n)
	if err != nil {
		return err
	}
	defer body.Close()
	_, err = social.Call(ctx, social.Request{
		Method: "PUT", URL: p.State[stateUpload], Body: body, Length: n, Type: v.Mime,
		Header:    map[string]string{"Content-Range": fmt.Sprintf("bytes %d-%d/%d", off, off+n-1, v.Size)},
		Publishes: publishes, Timeout: 30 * time.Minute,
	}, nil, readUploadError)
	e, ok := err.(*social.Error)
	if !ok {
		return err
	}
	switch e.Kind {
	case social.Uncertain:
		// The status of the publish id settles whether TikTok got the last
		// chunk, so trying again is safe.
		e.Kind, e.Fix = social.Transient, ""
	case social.Transient:
		if e.Code == uploadExpired {
			return forget(p, e)
		}
	}
	return e
}

const uploadExpired = "upload_expired"

func readUploadError(r *social.Response, e *social.Error) {
	switch r.Status {
	case 403, 404: // upload addresses live for an hour
		e.Kind, e.Code, e.Message = social.Transient, uploadExpired, "The TikTok upload took too long and has to start again."
	case 416:
		e.Kind, e.Message = social.Transient, "TikTok lost track of the upload."
	default:
		readError(r, e)
	}
}

// forget drops a publish id that can no longer become a post, so the next
// attempt starts over.
func forget(p *social.Post, e *social.Error) error {
	if err := p.Save(statePublish, ""); err != nil {
		return err
	}
	return e
}

type status struct {
	Status   string        `json:"status"`
	Fail     string        `json:"fail_reason"`
	IDs      []json.Number `json:"publicaly_available_post_id"` // TikTok's spelling
	Uploaded int64         `json:"uploaded_bytes"`
}

func (s status) postID() string {
	if len(s.IDs) == 0 {
		return ""
	}
	return s.IDs[0].String()
}

func getStatus(ctx context.Context, a *social.Account, publishID string) (status, error) {
	var st status
	err := call(ctx, a, social.Request{URL: api + "/post/publish/status/fetch/", JSON: map[string]string{"publish_id": publishID}}, &st)
	return st, err
}

// finish waits until TikTok made the post.
func finish(ctx context.Context, a *social.Account, p *social.Post, inbox, isVideo bool, warnings []string) (*social.Published, error) {
	publishID := p.State[statePublish]
	var st status
	var failed error
	check := func(done func() bool) func() (bool, error) {
		return func() (bool, error) {
			st, failed = getStatus(ctx, a, publishID)
			return done(), failed
		}
	}
	err := social.Poll(ctx, pollEvery, pollMax, check(func() bool { return !strings.HasPrefix(st.Status, "PROCESSING_") }))
	if failed != nil {
		return nil, failed
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	out := &social.Published{ID: publishID, Warnings: warnings}
	if err != nil {
		out.Warnings = append(out.Warnings, "TikTok has the media but is still processing it. Check the TikTok app in a few minutes.")
		return out, nil
	}
	if st.Status == "FAILED" {
		e := social.Errf(social.Invalid, "TikTok could not make the post (%s).", st.Fail)
		explain(apiError{Code: st.Fail}, e)
		return nil, forget(p, e)
	}
	if inbox {
		out.Warnings = append(out.Warnings, "The draft is waiting in the TikTok inbox. Open the notification in the TikTok app to post it.")
		if isVideo && p.Text != "" {
			out.Warnings = append(out.Warnings, "TikTok does not accept a caption for video drafts. Copy the text into the TikTok app.")
		}
	}
	// The real id shows up once moderation passes, usually within a minute,
	// and only for public posts. Without it the publish id still works:
	// PostMetrics resolves it later.
	if !inbox && p.Options.Str("privacy_level", "") == "PUBLIC_TO_EVERYONE" && st.postID() == "" {
		_ = social.Poll(ctx, pollEvery, pollID, check(func() bool { return st.postID() != "" }))
	}
	if v := st.postID(); v != "" {
		out.ID = v
		if kind := "photo"; a.Username != "" {
			if isVideo {
				kind = "video"
			}
			out.URL = "https://www.tiktok.com/@" + a.Username + "/" + kind + "/" + v
		}
	}
	return out, nil
}
