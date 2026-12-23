package youtube

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/medpar/vocero/internal/social"
)

const (
	videoUpload     = host + "/upload/youtube/v3/videos"
	thumbnailUpload = host + "/upload/youtube/v3/thumbnails/set"

	// Chunks bound how long one request runs and how much a broken connection
	// repeats. YouTube wants multiples of 256 KB.
	chunkSize = 64 << 20

	defaultCategory = "22" // People & Blogs
	maxShort        = 180  // seconds
)

// Variables so tests do not wait.
var (
	pollEvery = 15 * time.Second
	pollMax   = 10 * time.Minute
)

// Keys of social.Post.State.
const (
	stateSession   = "session" // resumable upload address, valid for days
	stateVideo     = "video_id"
	stateThumbnail = "thumbnail"
	statePlaylist  = "playlist"
	stateComment   = "comment"
)

// Publish implements social.Provider. The video is live once its last byte
// arrives. Whatever comes after that can only add a warning.
func (Provider) Publish(ctx context.Context, a *social.Account, p *social.Post) (*social.Published, error) {
	if len(p.Media) == 0 || p.Media[0].Kind != social.Video {
		return nil, social.Errf(social.Invalid, "YouTube posts need a video.")
	}
	if p.State[stateVideo] == "" {
		videoID, err := upload(ctx, a, p)
		if err != nil {
			return nil, err
		}
		if err := p.Save(stateVideo, videoID); err != nil {
			return nil, err
		}
	}
	videoID := p.State[stateVideo]
	out := &social.Published{ID: videoID, URL: watchURL(videoID)}
	after := func(key, what string, wanted bool, do func() error) {
		if !wanted || p.State[key] != "" {
			return
		}
		err := do()
		if err == nil {
			err = p.Save(key, "done")
		}
		if err != nil {
			out.Warnings = append(out.Warnings, "The video is on YouTube, but "+what+": "+err.Error())
		}
	}
	after(stateThumbnail, "its thumbnail was not set", p.Media[0].Cover != "", func() error {
		return setThumbnail(ctx, a, videoID, p.Media[0])
	})
	playlist := p.Options.Str("playlist", "")
	after(statePlaylist, "it was not added to the playlist", playlist != "", func() error {
		return addToPlaylist(ctx, a, videoID, playlist)
	})
	after(stateComment, "the first comment was not posted", p.FirstComment != "", func() error {
		_, err := comment(ctx, a, videoID, p.FirstComment, false)
		return err
	})
	return out, nil
}

func checkText(what, s string) error {
	if strings.ContainsAny(s, "<>") {
		return social.Errf(social.Invalid, "YouTube does not accept the characters < and > in the %s.", what)
	}
	return nil
}

// metadata builds the video resource, failing before the upload on what
// YouTube would refuse.
func metadata(p *social.Post) (map[string]any, error) {
	title := strings.TrimSpace(p.Options.Str("title", ""))
	if title == "" {
		first, _, _ := strings.Cut(strings.TrimSpace(p.Text), "\n")
		title = social.Truncate(strings.TrimSpace(first), 100)
	}
	if title == "" {
		return nil, social.Errf(social.Invalid, "YouTube videos need a title.")
	}
	if n := social.Count(title, social.Runes); n > 100 {
		return nil, social.Errf(social.Invalid, "The YouTube title has %d characters and the limit is 100.", n)
	}
	if err := checkText("title", title); err != nil {
		return nil, err
	}
	if err := checkText("description", p.Text); err != nil {
		return nil, err
	}
	tags := p.Options.Strs("tags")
	if n := tagLength(tags); n > 500 {
		return nil, social.Errf(social.Invalid, "The YouTube tags add up to %d characters and the limit is 500.", n)
	}
	return map[string]any{
		"snippet": snippet{Title: title, Description: p.Text, Tags: tags, Category: p.Options.Str("category", defaultCategory)},
		"status": map[string]any{
			"privacyStatus":           p.Options.Str("privacy", "public"),
			"selfDeclaredMadeForKids": p.Options.Bool("made_for_kids", false),
			"containsSyntheticMedia":  p.Options.Bool("synthetic_media", false),
		},
	}, nil
}

// tagLength counts like YouTube: separators count, and a tag with spaces is
// wrapped in quotes.
func tagLength(tags []string) int {
	n := max(len(tags)-1, 0)
	for _, t := range tags {
		n += social.Count(t, social.Runes)
		if strings.Contains(t, " ") {
			n += 2
		}
	}
	return n
}

// upload sends the video, continuing after the last byte YouTube stored when
// an earlier attempt already opened a session.
func upload(ctx context.Context, a *social.Account, p *social.Post) (string, error) {
	v := p.Media[0]
	session, sent := p.State[stateSession], int64(0)
	if session != "" {
		videoID, next, err := send(ctx, a, session, v, -1)
		switch {
		case err == errGone:
			session = ""
		case err != nil || videoID != "":
			return videoID, err
		}
		sent = next
	}
	if session == "" {
		var err error
		if session, err = open(ctx, a, p); err != nil {
			return "", err
		}
		if err := p.Save(stateSession, session); err != nil {
			return "", err
		}
	}
	for {
		off := sent
		if sent >= v.Size {
			off = -1
		}
		videoID, next, err := send(ctx, a, session, v, off)
		if err == errGone {
			return "", social.Errf(social.Transient, "The YouTube upload expired and has to start again.")
		}
		if err != nil || videoID != "" {
			return videoID, err
		}
		if next <= sent {
			return "", social.Errf(social.Transient, "YouTube did not store the last part of the upload.")
		}
		sent = next
	}
}

// open starts a resumable session and returns its address.
func open(ctx context.Context, a *social.Account, p *social.Post) (string, error) {
	video, err := metadata(p)
	if err != nil {
		return "", err
	}
	part := "snippet,status"
	if p.Options.Bool("paid_promotion", false) {
		part += ",paidProductPlacementDetails"
		video["paidProductPlacementDetails"] = map[string]bool{"hasPaidProductPlacement": true}
	}
	v := p.Media[0]
	res, err := social.Call(ctx, social.Request{
		URL: videoUpload, Bearer: a.Token.Access, JSON: video,
		Query: url.Values{"uploadType": {"resumable"}, "part": {part},
			"notifySubscribers": {strconv.FormatBool(p.Options.Bool("notify_subscribers", true))}},
		Header: map[string]string{
			"X-Upload-Content-Length": strconv.FormatInt(v.Size, 10),
			"X-Upload-Content-Type":   v.Mime,
		},
	}, nil, readError)
	if err != nil {
		return "", err
	}
	session := res.Header.Get("Location")
	if session == "" {
		return "", social.Errf(social.Transient, "YouTube did not open the upload.")
	}
	return session, nil
}

// errGone means that YouTube no longer knows the upload session.
var errGone = social.Errf(social.Transient, "gone")

// send uploads one chunk from off and returns the video id when it was the
// last one, or the offset to continue from. A negative off uploads nothing and
// only asks how far the session got.
func send(ctx context.Context, a *social.Account, session string, v social.Media, off int64) (videoID string, next int64, err error) {
	r := social.Request{Method: "PUT", URL: session, Bearer: a.Token.Access, Timeout: 30 * time.Minute}
	if off < 0 {
		r.Header = map[string]string{"Content-Range": fmt.Sprintf("bytes */%d", v.Size)}
	} else {
		body, n, err := social.FileRange(v.Path, off, chunkSize)
		if err != nil {
			return "", 0, err
		}
		defer body.Close()
		r.Body, r.Length, r.Type = body, n, v.Mime
		r.Header = map[string]string{"Content-Range": fmt.Sprintf("bytes %d-%d/%d", off, off+n-1, v.Size)}
		r.Publishes = off+n == v.Size
	}
	res, err := social.Call(ctx, r, nil, readError)
	if e, ok := err.(*social.Error); ok {
		if e.Status == 404 || e.Status == 410 {
			return "", 0, errGone
		}
		if e.Kind == social.Uncertain {
			// The session itself says whether the last chunk arrived, so
			// trying again never uploads the video twice.
			e.Kind, e.Fix = social.Transient, ""
		}
		return "", 0, e
	}
	if err != nil {
		return "", 0, err
	}
	if res.Status == http.StatusPermanentRedirect { // "resume incomplete"
		// Range is "bytes=0-1048575", or missing when nothing is stored.
		if _, last, ok := strings.Cut(res.Header.Get("Range"), "-"); ok {
			if n, err := strconv.ParseInt(last, 10, 64); err == nil {
				next = n + 1
			}
		}
		return "", next, nil
	}
	var video struct {
		ID string `json:"id"`
	}
	if json.Unmarshal(res.Body, &video) != nil || video.ID == "" {
		return "", 0, social.Errf(social.Transient, "YouTube sent an answer Vocero could not read.")
	}
	return video.ID, v.Size, nil
}

func setThumbnail(ctx context.Context, a *social.Account, videoID string, v social.Media) error {
	if v.Height >= v.Width && v.Seconds <= maxShort {
		// YouTube ignores a Short's thumbnail that arrives before the video
		// is processed.
		if err := waitProcessed(ctx, a, videoID); err != nil {
			return err
		}
	}
	mime, err := sniff(v.Cover)
	if err != nil {
		return err
	}
	body, n, err := social.FileRange(v.Cover, 0, -1)
	if err != nil {
		return err
	}
	defer body.Close()
	return call(ctx, a, social.Request{URL: thumbnailUpload, Query: url.Values{"videoId": {videoID}, "uploadType": {"media"}},
		Body: body, Length: n, Type: mime, Timeout: 5 * time.Minute}, nil)
}

func sniff(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	head := make([]byte, 512)
	n, err := f.Read(head)
	return http.DetectContentType(head[:n]), err
}

func waitProcessed(ctx context.Context, a *social.Account, videoID string) error {
	return social.Poll(ctx, pollEvery, pollMax, func() (bool, error) {
		var out struct {
			Items []struct {
				Processing struct {
					Status string `json:"processingStatus"`
				} `json:"processingDetails"`
			} `json:"items"`
		}
		err := call(ctx, a, social.Request{URL: api + "/videos", Query: url.Values{"part": {"processingDetails"}, "id": {videoID}}}, &out)
		if err != nil || len(out.Items) == 0 {
			return false, err
		}
		switch out.Items[0].Processing.Status {
		case "succeeded":
			return true, nil
		case "failed", "terminated":
			return false, social.Errf(social.Invalid, "YouTube could not process the video.").WithFix("Open YouTube Studio to see why.")
		}
		return false, nil
	})
}

func addToPlaylist(ctx context.Context, a *social.Account, videoID, playlist string) error {
	err := call(ctx, a, social.Request{URL: api + "/playlistItems", Query: url.Values{"part": {"snippet"}}, JSON: map[string]any{
		"snippet": map[string]any{
			"playlistId": playlist,
			"resourceId": map[string]string{"kind": "youtube#video", "videoId": videoID},
		}}}, nil)
	if e, ok := err.(*social.Error); ok && e.Code == "videoAlreadyInPlaylist" {
		return nil
	}
	return err
}
