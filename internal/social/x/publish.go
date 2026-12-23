package x

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/medpar/vocero/internal/social"
)

func (provider) Publish(ctx context.Context, a *social.Account, p *social.Post) (*social.Published, error) {
	if viaBuffer(a) {
		return publishBuffer(ctx, a, p)
	}
	text, replies := split(p)
	first, err := mainBody(p, text)
	if err != nil {
		return nil, err
	}
	out := &social.Published{}
	steps := []string{"post"}
	bodies := []map[string]any{first}
	media := [][]social.Media{p.Media}
	for i, t := range p.Thread {
		body := map[string]any{}
		if t.Text != "" {
			body["text"] = t.Text
		}
		steps, bodies, media = append(steps, fmt.Sprintf("thread.%d", i+1)), append(bodies, body), append(media, t.Media)
	}
	// Every upload comes first, so a bad file cannot leave half a thread online.
	for i, step := range steps {
		if len(media[i]) == 0 || p.State[step] != "" {
			continue
		}
		ids, err := uploadAll(ctx, a, p, fmt.Sprintf("media.%d.", i), media[i], out)
		if err != nil {
			return nil, err
		}
		bodies[i]["media"] = map[string]any{"media_ids": ids}
	}
	last := ""
	for i, step := range steps {
		if i > 0 {
			bodies[i]["reply"] = map[string]any{"in_reply_to_tweet_id": last}
		}
		if last, err = create(ctx, a, p, step, bodies[i]); err != nil {
			return nil, err
		}
		if i == 0 {
			out.ID, out.URL = last, postURL(a.Username, last)
		}
	}
	for i, t := range replies {
		r := map[string]any{"text": t, "reply": map[string]any{"in_reply_to_tweet_id": out.ID}}
		if _, err := create(ctx, a, p, fmt.Sprintf("reply.%d", i), r); err != nil {
			out.Warnings = append(out.Warnings, "The post is live, but the reply under it failed. "+err.Error())
		}
	}
	return out, nil
}

// Check implements social.Checker.
func (provider) Check(a *social.Account, p *social.Post) error {
	if viaBuffer(a) {
		return nil
	}
	text, _ := split(p)
	_, err := mainBody(p, text)
	return err
}

// mainBody builds the first post without its media.
func mainBody(p *social.Post, text string) (map[string]any, error) {
	o := p.Options
	body := map[string]any{}
	if text != "" {
		body["text"] = text
	}
	for _, k := range []string{"share_with_followers", "made_with_ai", "paid_partnership"} {
		if o.Bool(k, false) {
			body[k] = true
		}
	}
	for _, k := range []string{"reply_settings", "community_id"} {
		if v := o.Str(k, ""); v != "" {
			body[k] = v
		}
	}
	if to := o.Str("reply_to", ""); to != "" {
		id, err := idOf(to)
		if err != nil {
			return nil, err
		}
		body["reply"] = map[string]any{"in_reply_to_tweet_id": id}
	}
	if answers := o.Strs("poll_options"); len(answers) > 0 {
		minutes := int(o.Num("poll_minutes", 1440))
		switch {
		case len(p.Media) > 0:
			return nil, social.Errf(social.Invalid, "A poll on X cannot have images or videos.").WithFix("Remove the media or the poll.")
		case len(answers) < 2 || len(answers) > 4:
			return nil, social.Errf(social.Invalid, "A poll on X needs two to four answers and this one has %d.", len(answers))
		case minutes < 5 || minutes > 10080:
			return nil, social.Errf(social.Invalid, "A poll on X lasts from 5 minutes to 7 days.")
		}
		for _, s := range answers {
			if n := social.Count(s, social.XWeighted); n > 25 {
				return nil, social.Errf(social.Invalid, "The poll answer %q has %d characters and the limit is 25.", s, n)
			}
		}
		body["poll"] = map[string]any{"options": answers, "duration_minutes": minutes}
	}
	return body, nil
}

// create makes one post, unless an earlier attempt already did.
//
// It does not send X's optional Idempotency-Key: X ignores it for apps that do
// not have the feature, while Go resends requests that carry it when a
// connection drops, which could then post twice.
func create(ctx context.Context, a *social.Account, p *social.Post, step string, body map[string]any) (string, error) {
	if id := p.State[step]; id != "" {
		return id, nil
	}
	id, err := post(ctx, a, body)
	if err != nil {
		return "", err
	}
	return id, p.Save(step, id)
}

func post(ctx context.Context, a *social.Account, body map[string]any) (string, error) {
	var out struct{ Data struct{ ID string } }
	if err := call(ctx, a, social.Request{URL: "/tweets", JSON: body, Publishes: true}, &out); err != nil {
		return "", err
	}
	if out.Data.ID == "" {
		return "", social.Errf(social.Uncertain, "X accepted the post but did not say which one it is.").WithFix("Check the account before you try again.")
	}
	return out.Data.ID, nil
}

// still is true for media X takes in one request and does not process.
func still(m social.Media) bool { return m.Kind == social.Image && m.Mime != "image/gif" }

func uploadAll(ctx context.Context, a *social.Account, p *social.Post, prefix string, media []social.Media, out *social.Published) ([]string, error) {
	ids := make([]string, len(media))
	for i, m := range media {
		if !still(m) && len(media) > 1 {
			return nil, social.Errf(social.Invalid, "A post on X can have images, or one video, or one GIF.").WithFix("Keep only one kind of media.")
		}
		key := prefix + strconv.Itoa(i)
		id := uploaded(p.State[key])
		if id == "" {
			var err error
			if id, err = upload(ctx, a, m, "tweet_"); err != nil {
				return nil, err
			}
			if m.Alt != "" && m.Kind == social.Image {
				if err := describe(ctx, a, id, m.Alt); err != nil {
					out.Warnings = append(out.Warnings, "X did not save the description of "+m.Name+". "+err.Error())
				}
			}
			if err := p.Save(key, stamp(id)); err != nil {
				return nil, err
			}
		}
		if err := wait(ctx, a, m, id); err != nil {
			if social.KindOf(err) == social.Invalid {
				_ = p.Save(key, "") // X could not use this file, so a retry sends it again
			}
			return nil, err
		}
		ids[i] = id
	}
	return ids, nil
}

// stamp adds the time to a media id, because X forgets media after 24 hours
// and Buffer after a week.
func stamp(id string) string { return id + "@" + strconv.FormatInt(time.Now().Unix(), 10) }

// uploaded returns the id in a stamp, unless it is too old to use.
func uploaded(saved string) string {
	id, at, _ := strings.Cut(saved, "@")
	n, _ := strconv.ParseInt(at, 10, 64)
	if time.Since(time.Unix(n, 0)) > 23*time.Hour {
		return ""
	}
	return id
}

const chunk = 4 << 20

// upload sends one file and returns its media id. use is "tweet_" or "dm_",
// the first half of X's media categories.
func upload(ctx context.Context, a *social.Account, m social.Media, use string) (string, error) {
	var out struct{ Data struct{ ID string } }
	if still(m) {
		err := call(ctx, a, social.Request{URL: "/media/upload", Timeout: 3 * time.Minute, Multipart: []social.Part{
			{Name: "media_category", Value: use + "image"},
			{Name: "media", Path: m.Path, Filename: m.Name, Mime: m.Mime},
		}}, &out)
		return out.Data.ID, err
	}
	category := use + "video"
	if m.Mime == "image/gif" {
		category = use + "gif"
		if m.Size > 15<<20 {
			return "", social.Errf(social.Invalid, "%s is larger than the 15 MB X allows for a GIF.", m.Name).WithFix("Use a smaller GIF, or upload it as a video.")
		}
	}
	err := call(ctx, a, social.Request{URL: "/media/upload/initialize", JSON: map[string]any{
		"media_type": m.Mime, "total_bytes": m.Size, "media_category": category,
	}}, &out)
	if err != nil {
		return "", err
	}
	id := out.Data.ID
	for i := int64(0); i*chunk < m.Size; i++ {
		if err := appendChunk(ctx, a, m, id, i); err != nil {
			return "", err
		}
	}
	return id, call(ctx, a, social.Request{Method: http.MethodPost, URL: "/media/upload/" + id + "/finalize", Timeout: 3 * time.Minute}, nil)
}

func appendChunk(ctx context.Context, a *social.Account, m social.Media, id string, n int64) error {
	f, size, err := social.FileRange(m.Path, n*chunk, chunk)
	if err != nil {
		return err
	}
	defer f.Close()
	// Written by hand because the shared multipart helper sends whole files.
	var head bytes.Buffer
	w := multipart.NewWriter(&head)
	_ = w.WriteField("segment_index", strconv.FormatInt(n, 10))
	_, _ = w.CreateFormFile("media", "chunk")
	tail := "\r\n--" + w.Boundary() + "--\r\n"
	length := int64(head.Len()) + size + int64(len(tail))
	return call(ctx, a, social.Request{
		URL: "/media/upload/" + id + "/append", Timeout: 5 * time.Minute,
		Body: io.MultiReader(&head, f, strings.NewReader(tail)), Type: w.FormDataContentType(), Length: length,
	}, nil)
}

// mediaPoll is the wait between two looks at a video X is processing.
var mediaPoll = 5 * time.Second

// wait blocks until X has processed a video or GIF.
func wait(ctx context.Context, a *social.Account, m social.Media, id string) error {
	if still(m) {
		return nil
	}
	return social.Poll(ctx, mediaPoll, 20*time.Minute, func() (bool, error) {
		var out struct {
			Data struct {
				ProcessingInfo struct{ State string } `json:"processing_info"`
			}
		}
		err := call(ctx, a, social.Request{URL: "/media/upload", Query: url.Values{"command": {"STATUS"}, "media_id": {id}}}, &out)
		if err != nil {
			return false, err
		}
		switch out.Data.ProcessingInfo.State {
		case "", "succeeded": // no state means there was nothing to process
			return true, nil
		case "failed":
			return false, social.Errf(social.Invalid, "X could not process %s.", m.Name).WithFix("Export the video as MP4 with H.264 video and AAC audio.")
		}
		return false, nil
	})
}

func describe(ctx context.Context, a *social.Account, id, alt string) error {
	return call(ctx, a, social.Request{URL: "/media/metadata", JSON: map[string]any{
		"id": id, "metadata": map[string]any{"alt_text": map[string]any{"text": social.Truncate(alt, 1000)}},
	}}, nil)
}

func (provider) Delete(ctx context.Context, a *social.Account, postID string) error {
	if viaBuffer(a) {
		return needsAPI("Deleting a post")
	}
	err := call(ctx, a, social.Request{Method: http.MethodDelete, URL: "/tweets/" + postID}, nil)
	var e *social.Error
	if errors.As(err, &e) && e.Status == http.StatusNotFound {
		return nil // already gone
	}
	if err == nil {
		did(a, "delete", priceUndo)
	}
	return err
}
