package pinterest

import (
	"context"
	"encoding/base64"
	"maps"
	"net/http"
	"os"
	"slices"
	"time"

	"github.com/medpar/vocero/internal/social"
)

// Variables so tests do not wait.
var (
	pollEvery = 5 * time.Second
	pollMax   = 10 * time.Minute
)

// Keys of social.Post.State.
const (
	stateMedia = "media_id" // saved once the video is uploaded
	statePin   = "pin_id"
)

// Publish implements social.Provider.
func (Provider) Publish(ctx context.Context, a *social.Account, p *social.Post) (*social.Published, error) {
	if p.State[statePin] == "" {
		body, err := describe(p)
		if err != nil {
			return nil, err
		}
		if p.Media[0].Kind == social.Video {
			body["media_source"], err = videoSource(ctx, a, p)
		} else {
			body["media_source"], err = imageSource(p.Media)
		}
		if err != nil {
			return nil, err
		}
		var out pin
		if err := call(ctx, a, social.Request{URL: "/pins", JSON: body, Publishes: true, Timeout: 5 * time.Minute}, &out); err != nil {
			return nil, err
		}
		if err := p.Save(statePin, out.ID); err != nil {
			return nil, err
		}
	}
	pinID := p.State[statePin]
	return &social.Published{ID: pinID, URL: pinURL(pinID)}, nil
}

// describe builds everything of the Pin except its media, so mistakes show up
// before a video is uploaded.
func describe(p *social.Post) (map[string]any, error) {
	if len(p.Media) == 0 {
		return nil, social.Errf(social.Invalid, "Pins need an image or a video.")
	}
	board := p.Options.Str("board", "")
	if board == "" {
		return nil, social.Errf(social.Invalid, "Choose the Pinterest board for this Pin.")
	}
	body := map[string]any{"board_id": board}
	for _, f := range []struct {
		key, name, value string
		limit            int
	}{
		{"title", "title", p.Options.Str("title", ""), 100},
		{"description", "text", p.Text, 800},
		{"link", "link", p.Options.Str("link", ""), 2048},
	} {
		if n := social.Count(f.value, social.Runes); n > f.limit {
			return nil, social.Errf(social.Invalid, "The Pinterest %s has %d characters and the limit is %d.", f.name, n, f.limit)
		}
		if f.value != "" {
			body[f.key] = f.value
		}
	}
	if alt := p.Media[0].Alt; alt != "" {
		body["alt_text"] = social.Truncate(alt, 500)
	}
	if p.Options.Bool("ai_modified", false) {
		body["ai_disclosures"] = map[string]any{"values": []string{"AI_MODIFIED"}}
	}
	return body, nil
}

// encoded reads an image for a JSON body. Sending the bytes instead of an
// address means that posting works from a server without a public one.
func encoded(path string) (mime, data string, err error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", "", err
	}
	return http.DetectContentType(b), base64.StdEncoding.EncodeToString(b), nil
}

func imageSource(media []social.Media) (map[string]any, error) {
	items := make([]map[string]any, len(media))
	for i, m := range media {
		_, data, err := encoded(m.Path)
		if err != nil {
			return nil, err
		}
		items[i] = map[string]any{"content_type": m.Mime, "data": data}
	}
	if len(items) == 1 {
		items[0]["source_type"] = "image_base64"
		return items[0], nil
	}
	return map[string]any{"source_type": "multiple_image_base64", "items": items, "index": 0}, nil
}

// videoSource uploads the video, waits until Pinterest accepts it and picks a
// cover.
func videoSource(ctx context.Context, a *social.Account, p *social.Post) (map[string]any, error) {
	v := p.Media[0]
	if p.State[stateMedia] == "" {
		mediaID, err := uploadVideo(ctx, a, v)
		if err != nil {
			return nil, err
		}
		if err := p.Save(stateMedia, mediaID); err != nil {
			return nil, err
		}
	}
	mediaID := p.State[stateMedia]
	err := social.Poll(ctx, pollEvery, pollMax, func() (bool, error) {
		var out struct {
			Status string `json:"status"`
		}
		if err := call(ctx, a, social.Request{URL: "/media/" + mediaID}, &out); err != nil {
			return false, err
		}
		if out.Status == "failed" {
			// Forget the upload so that a retry sends the file again.
			if err := p.Save(stateMedia, ""); err != nil {
				return false, err
			}
			return false, social.Errf(social.Invalid, "Pinterest could not process the video.").
				WithFix("Use an MP4 with H.264 that lasts 4 seconds to 5 minutes.")
		}
		return out.Status == "succeeded", nil
	})
	if err != nil {
		return nil, err
	}
	src := map[string]any{"source_type": "video_id", "media_id": mediaID}
	if v.Cover != "" {
		mime, data, err := encoded(v.Cover)
		if err != nil {
			return nil, err
		}
		if mime == "image/jpeg" || mime == "image/png" {
			src["cover_image_content_type"], src["cover_image_data"] = mime, data
			return src, nil
		}
	}
	src["cover_image_key_frame_time"] = int(p.Options.Num("cover_seconds", 0))
	return src, nil
}

// uploadVideo registers the video and sends it to Pinterest's S3 bucket.
func uploadVideo(ctx context.Context, a *social.Account, v social.Media) (string, error) {
	var reg struct {
		MediaID string            `json:"media_id"`
		URL     string            `json:"upload_url"`
		Params  map[string]string `json:"upload_parameters"`
	}
	if err := call(ctx, a, social.Request{URL: "/media", JSON: map[string]string{"media_type": "video"}}, &reg); err != nil {
		return "", err
	}
	var parts []social.Part
	for _, k := range slices.Sorted(maps.Keys(reg.Params)) {
		parts = append(parts, social.Part{Name: k, Value: reg.Params[k]})
	}
	// S3 ignores every field after the file.
	parts = append(parts, social.Part{Name: "file", Path: v.Path, Filename: "video", Mime: v.Mime})
	_, err := social.Call(ctx, social.Request{URL: reg.URL, Multipart: parts, Timeout: 2 * time.Hour}, nil,
		func(_ *social.Response, e *social.Error) {
			// The upload address is good for a short while only. A new attempt
			// registers a new one.
			e.Kind, e.Message, e.Fix = social.Transient, "Pinterest did not accept the video upload.", ""
		})
	return reg.MediaID, err
}
