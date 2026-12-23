package bluesky

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/medpar/vocero/internal/social"
)

type postRecord struct {
	Type      string    `json:"$type"`
	Text      string    `json:"text"`
	Facets    []facet   `json:"facets,omitempty"`
	Reply     *replyRef `json:"reply,omitempty"`
	Embed     any       `json:"embed,omitempty"`
	Langs     []string  `json:"langs,omitempty"`
	Labels    any       `json:"labels,omitempty"`
	Tags      []string  `json:"tags,omitempty"`
	CreatedAt string    `json:"createdAt"`
}

// Publish writes the post, then the rest of the thread, then the first
// comment. Each record and its key are saved before they are sent, so another
// attempt sends exactly the same bytes to the same place.
func (provider) Publish(ctx context.Context, a *social.Account, p *social.Post) (*social.Published, error) {
	if _, _, err := replyRules(p.Options.Strs("replies")); err != nil {
		return nil, err
	}
	out := &social.Published{}
	items := append([]social.ThreadItem{{Text: p.Text, Media: p.Media}}, p.Thread...)
	var root, parent ref
	for i, it := range items {
		var reply *replyRef
		if i > 0 {
			reply = &replyRef{Root: root, Parent: parent}
		}
		r, err := publishItem(ctx, a, p, i, it, reply, out)
		if err != nil {
			return nil, err
		}
		parent = r
		if i > 0 {
			continue
		}
		root = r
		out.ID, out.URL = r.URI, webURL(a, r.URI)
		if err := gates(ctx, a, p, r); err != nil {
			out.Warnings = append(out.Warnings, "The post is live, but Bluesky did not apply the reply and quote settings: "+err.Error())
		}
	}
	if p.FirstComment != "" {
		it := social.ThreadItem{Text: p.FirstComment}
		if _, err := publishItem(ctx, a, p, len(items), it, &replyRef{Root: root, Parent: root}, out); err != nil {
			out.Warnings = append(out.Warnings, "The post is live, but the first comment failed: "+err.Error())
		}
	}
	return out, nil
}

func publishItem(ctx context.Context, a *social.Account, p *social.Post, i int, it social.ThreadItem, reply *replyRef, out *social.Published) (ref, error) {
	key := func(name string) string { return fmt.Sprintf("%s%d", name, i) }
	if cid := p.State[key("cid")]; cid != "" {
		return ref{p.State[key("uri")], cid}, nil
	}
	saved := p.State[key("record")]
	if saved == "" {
		rec, err := buildRecord(ctx, a, p, i, it, reply, out)
		if err != nil {
			return ref{}, err
		}
		b, err := json.Marshal(rec)
		if err != nil {
			return ref{}, err
		}
		saved = string(b)
		if err := errors.Join(p.Save(key("rkey"), newTID(time.Now())), p.Save(key("record"), saved)); err != nil {
			return ref{}, err
		}
	}
	r, err := putRecord(ctx, a, postType, p.State[key("rkey")], json.RawMessage(saved), "")
	if err != nil {
		if e, ok := err.(*social.Error); ok && e.Code == "BlobNotFound" {
			// Servers drop files no post uses after a while. Upload them again.
			lost := p.Save(key("record"), "")
			for n := range it.Media {
				lost = errors.Join(lost, p.Save(fmt.Sprintf("blob%d.%d", i, n), ""), p.Save(fmt.Sprintf("job%d.%d", i, n), ""))
			}
			if lost != nil {
				return ref{}, lost
			}
		}
		return ref{}, err
	}
	return r, errors.Join(p.Save(key("uri"), r.URI), p.Save(key("cid"), r.CID))
}

func buildRecord(ctx context.Context, a *social.Account, p *social.Post, i int, it social.ThreadItem, reply *replyRef, out *social.Published) (*postRecord, error) {
	rec := &postRecord{Type: postType, Text: it.Text, Reply: reply, Langs: p.Options.Strs("langs"), CreatedAt: now()}
	var err error
	if rec.Facets, err = facets(ctx, a, it.Text); err != nil {
		return nil, err
	}
	media, err := mediaEmbed(ctx, a, p, i, it.Media)
	if err != nil {
		return nil, err
	}
	if media == nil && p.Options.Bool("link_card", true) {
		if l := links(it.Text); len(l) > 0 {
			link := it.Text[l[0].Start:l[0].End]
			c, err := cardEmbed(ctx, a, link)
			if err != nil {
				out.Warnings = append(out.Warnings, "Bluesky shows no preview for "+link+" because Vocero could not read the page.")
			} else {
				media = c
			}
		}
	}
	rec.Embed = media
	if i > 0 {
		return rec, nil
	}
	rec.Tags = p.Options.Strs("tags")
	if l := p.Options.Strs("content_warning"); len(l) > 0 {
		values := []map[string]string{}
		for _, v := range l {
			values = append(values, map[string]string{"val": v})
		}
		rec.Labels = map[string]any{"$type": "com.atproto.label.defs#selfLabels", "values": values}
	}
	if q := p.Options.Str("quote", ""); q != "" {
		quoted, err := findPost(ctx, a, q)
		if err != nil {
			return nil, err
		}
		record := map[string]any{"$type": "app.bsky.embed.record", "record": quoted.ref}
		rec.Embed = record
		if media != nil {
			rec.Embed = map[string]any{"$type": "app.bsky.embed.recordWithMedia", "record": record, "media": media}
		}
	}
	return rec, nil
}

type ratio struct {
	Width  int `json:"width"`
	Height int `json:"height"`
}

func aspect(m social.Media) *ratio {
	if m.Width <= 0 || m.Height <= 0 {
		return nil
	}
	return &ratio{m.Width, m.Height}
}

type imageItem struct {
	Type  string          `json:"$type,omitempty"`
	Image json.RawMessage `json:"image"`
	Alt   string          `json:"alt"`
	Ratio *ratio          `json:"aspectRatio,omitempty"`
}

// mediaEmbed uploads the files and returns the embed that shows them, or nil.
func mediaEmbed(ctx context.Context, a *social.Account, p *social.Post, item int, media []social.Media) (any, error) {
	if len(media) == 0 {
		return nil, nil
	}
	if m := media[0]; m.Kind == social.Video {
		if len(media) > 1 {
			return nil, social.Errf(social.Invalid, "Bluesky takes one video per post and no images next to it.")
		}
		blob, err := uploadVideo(ctx, a, p, fmt.Sprintf("%d.0", item), m)
		if err != nil {
			return nil, err
		}
		v := map[string]any{"$type": "app.bsky.embed.video", "video": blob}
		if m.Alt != "" {
			v["alt"] = m.Alt
		}
		if r := aspect(m); r != nil {
			v["aspectRatio"] = r
		}
		return v, nil
	}
	if len(media) > 10 {
		return nil, social.Errf(social.Invalid, "Bluesky takes up to 10 images per post.")
	}
	var items []imageItem
	for n, m := range media {
		if m.Kind != social.Image {
			return nil, social.Errf(social.Invalid, "Bluesky takes images or one video, not both and no other files.")
		}
		key := fmt.Sprintf("blob%d.%d", item, n)
		blob := p.State[key]
		if blob == "" {
			b, err := uploadBlob(ctx, a, m)
			if err != nil {
				return nil, err
			}
			blob = string(b)
			if err := p.Save(key, blob); err != nil {
				return nil, err
			}
		}
		items = append(items, imageItem{Image: json.RawMessage(blob), Alt: m.Alt, Ratio: aspect(m)})
	}
	if len(items) <= 4 {
		return map[string]any{"$type": "app.bsky.embed.images", "images": items}, nil
	}
	// The older images embed stops at four; galleries need a ratio for each.
	for n := range items {
		items[n].Type = "app.bsky.embed.gallery#image"
		if items[n].Ratio == nil {
			items[n].Ratio = &ratio{1, 1}
		}
	}
	return map[string]any{"$type": "app.bsky.embed.gallery", "items": items}, nil
}

func uploadBlob(ctx context.Context, a *social.Account, m social.Media) (json.RawMessage, error) {
	f, size, err := social.FileRange(m.Path, 0, -1)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return sendBlob(ctx, a, social.Request{Body: f, Type: m.Mime, Length: size})
}

func sendBlob(ctx context.Context, a *social.Account, r social.Request) (json.RawMessage, error) {
	r.Method, r.URL, r.Bearer, r.Timeout = http.MethodPost, xrpc(a, "com.atproto.repo.uploadBlob"), a.Token.Access, 5*time.Minute
	var out struct {
		Blob json.RawMessage `json:"blob"`
	}
	_, err := social.Call(ctx, r, &out, readError)
	return out.Blob, err
}

func cardEmbed(ctx context.Context, a *social.Account, link string) (any, error) {
	c, thumb, err := card(ctx, link)
	if err != nil {
		return nil, err
	}
	if thumb != nil {
		blob, err := sendBlob(ctx, a, social.Request{
			Body: strings.NewReader(string(thumb)), Type: http.DetectContentType(thumb), Length: int64(len(thumb)),
		})
		if err == nil { // a card without its picture is still better than none
			c.Thumb = blob
		}
	}
	return map[string]any{"$type": "app.bsky.embed.external", "external": c}, nil
}

type videoJob struct {
	JobID   string          `json:"jobId"`
	State   string          `json:"state"`
	Blob    json.RawMessage `json:"blob"`
	Error   string          `json:"error"`
	Message string          `json:"message"`
}

// uploadVideo hands the file to Bluesky's video service, which converts it and
// stores the result on the account's own server.
func uploadVideo(ctx context.Context, a *social.Account, p *social.Post, key string, m social.Media) (json.RawMessage, error) {
	if b := p.State["blob"+key]; b != "" {
		return json.RawMessage(b), nil
	}
	job := videoJob{JobID: p.State["job"+key]}
	if job.JobID == "" {
		var err error
		if job, err = sendVideo(ctx, a, m); err != nil {
			return nil, err
		}
		if err := p.Save("job"+key, job.JobID); err != nil {
			return nil, err
		}
	}
	err := social.Poll(ctx, 2*time.Second, 15*time.Minute, func() (bool, error) {
		if len(job.Blob) > 0 {
			return true, nil
		}
		if job.State == "JOB_STATE_FAILED" {
			if err := p.Save("job"+key, ""); err != nil {
				return false, err
			}
			why := first(job.Message, job.Error, "no reason given")
			return false, social.Errf(social.Invalid, "Bluesky could not process the video: %s.", strings.TrimRight(why, "."))
		}
		var out struct {
			Job videoJob `json:"jobStatus"`
		}
		_, err := social.Call(ctx, social.Request{
			URL: videoURL + "/xrpc/app.bsky.video.getJobStatus", Query: url.Values{"jobId": {job.JobID}},
		}, &out, readError)
		if social.KindOf(err) == social.Invalid { // the service forgot the job; start over next time
			if err := p.Save("job"+key, ""); err != nil {
				return false, err
			}
		}
		job.State, job.Blob, job.Error, job.Message = out.Job.State, out.Job.Blob, out.Job.Error, out.Job.Message
		return len(job.Blob) > 0, err
	})
	if err != nil {
		return nil, err
	}
	return job.Blob, p.Save("blob"+key, string(job.Blob))
}

func sendVideo(ctx context.Context, a *social.Account, m social.Media) (videoJob, error) {
	host, err := url.Parse(a.Meta["pds"])
	if err != nil {
		return videoJob{}, err
	}
	// The video service writes to the account's server, so the token is made
	// out to that server and only allows uploading.
	var auth struct {
		Token string `json:"token"`
	}
	err = get(ctx, a, "com.atproto.server.getServiceAuth", url.Values{
		"aud": {"did:web:" + host.Host},
		"lxm": {"com.atproto.repo.uploadBlob"},
		"exp": {fmt.Sprint(time.Now().Add(30 * time.Minute).Unix())},
	}, &auth)
	if err != nil {
		return videoJob{}, err
	}
	f, err := os.Open(m.Path)
	if err != nil {
		return videoJob{}, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return videoJob{}, err
	}
	// The schema wraps the answer in jobStatus, the service has also sent it
	// bare, and a video it has seen before comes back as an error with the job.
	var out struct {
		videoJob
		Wrapped *videoJob `json:"jobStatus"`
	}
	res, err := social.Call(ctx, social.Request{
		Method: http.MethodPost, URL: videoURL + "/xrpc/app.bsky.video.uploadVideo",
		Query:  url.Values{"did": {a.ExternalID}, "name": {m.ID + ".mp4"}},
		Bearer: auth.Token, Body: f, Type: "video/mp4", Length: st.Size(), Timeout: 30 * time.Minute,
	}, nil, readError)
	if res == nil {
		return videoJob{}, err
	}
	json.Unmarshal(res.Body, &out)
	job := out.videoJob
	if out.Wrapped != nil {
		job = *out.Wrapped
	}
	if err != nil && (res.Status != http.StatusConflict || job.JobID == "" && len(job.Blob) == 0) {
		if job.Message != "" {
			err = social.Errf(social.KindOf(err), "Bluesky refused the video: %s.", strings.TrimRight(job.Message, "."))
		}
		return videoJob{}, err
	}
	if job.JobID == "" && len(job.Blob) == 0 {
		return videoJob{}, social.Errf(social.Transient, "Bluesky's video service did not start the job.")
	}
	return job, nil
}

// gates limits who can reply to and quote a post. The records share the
// post's key, which is how Bluesky links them.
func gates(ctx context.Context, a *social.Account, p *social.Post, root ref) error {
	_, _, rkey := splitURI(root.URI)
	if p.State["gates"] != "" {
		return nil
	}
	allow, limited, err := replyRules(p.Options.Strs("replies"))
	if err != nil {
		return err
	}
	if limited {
		rec := map[string]any{"$type": "app.bsky.feed.threadgate", "post": root.URI, "allow": allow, "createdAt": now()}
		if _, err := putRecord(ctx, a, "app.bsky.feed.threadgate", rkey, rec, ""); err != nil {
			return err
		}
	}
	if !p.Options.Bool("allow_quotes", true) {
		rec := map[string]any{"$type": "app.bsky.feed.postgate", "post": root.URI, "createdAt": now(),
			"embeddingRules": []any{map[string]string{"$type": "app.bsky.feed.postgate#disableRule"}}}
		if _, err := putRecord(ctx, a, "app.bsky.feed.postgate", rkey, rec, ""); err != nil {
			return err
		}
	}
	return p.Save("gates", "done")
}

// replyRules translates the option. No rule at all means nobody can reply; no
// threadgate means everyone can.
func replyRules(who []string) (allow []any, limited bool, err error) {
	allow = []any{}
	for _, w := range who {
		switch {
		case w == "everyone":
			return nil, false, nil
		case w == "nobody":
		case w == "mentioned":
			allow = append(allow, map[string]string{"$type": "app.bsky.feed.threadgate#mentionRule"})
		case w == "following":
			allow = append(allow, map[string]string{"$type": "app.bsky.feed.threadgate#followingRule"})
		case w == "followers":
			allow = append(allow, map[string]string{"$type": "app.bsky.feed.threadgate#followerRule"})
		case strings.HasPrefix(w, "at://"):
			allow = append(allow, map[string]string{"$type": "app.bsky.feed.threadgate#listRule", "list": w})
		default:
			return nil, false, social.Errf(social.Invalid, "%q is not a valid reply setting.", w)
		}
	}
	return allow, len(who) > 0, nil
}

// Delete removes a post.
func (provider) Delete(ctx context.Context, a *social.Account, postID string) error {
	return deleteRecord(ctx, a, postID)
}

// editWait is how long Edit gives Bluesky to accept a change, checked once per
// editPause. Variables so tests need not wait.
var editWait, editPause = 15 * time.Second, 3 * time.Second

// Edit changes a post in place. The account's server stores any change, but
// Bluesky only shows it when it follows the rules of the edit beta, so this
// checks them first, waits for Bluesky to take the new version, and puts the
// old one back when it does not.
func (provider) Edit(ctx context.Context, a *social.Account, postID, text string) error {
	v, err := findPost(ctx, a, postID)
	if err != nil {
		return err
	}
	if !v.EditedAt.IsZero() {
		return social.Errf(social.Invalid, "Bluesky allows one edit per post, and this one was already edited.")
	}
	if made, err := time.Parse(time.RFC3339, v.Record.CreatedAt); err != nil || time.Since(made) > 5*time.Minute {
		return social.Errf(social.Invalid, "Bluesky only allows edits in the first five minutes after publishing.").WithFix("Delete the post and publish it again.")
	}
	var old map[string]json.RawMessage
	cid, err := rawGet(ctx, a, v.URI, &old)
	if err != nil {
		return err
	}
	marks, err := facets(ctx, a, text)
	if err != nil {
		return err
	}
	changed := map[string]any{}
	for k, x := range old {
		changed[k] = x
	}
	changed["text"] = text
	delete(changed, "facets")
	if len(marks) > 0 {
		changed["facets"] = marks
	}
	_, _, rkey := splitURI(v.URI)
	after, err := putRecord(ctx, a, postType, rkey, changed, cid)
	if err != nil {
		return err
	}
	err = social.Poll(ctx, editPause, editWait, func() (bool, error) {
		posts, err := getPosts(ctx, a, []string{v.URI})
		return err == nil && len(posts) == 1 && posts[0].CID == after.CID, err
	})
	if err == nil {
		return nil
	}
	if _, undo := putRecord(ctx, a, postType, rkey, old, after.CID); undo != nil {
		return undo
	}
	return social.Errf(social.Invalid, "Bluesky did not accept the edit, so the post still shows the original text.").
		WithFix("Editing is a beta feature on Bluesky. Delete the post and publish it again.")
}
