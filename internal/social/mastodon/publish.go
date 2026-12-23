package mastodon

import (
	"context"
	"fmt"
	"net/http"
	"time"

	"github.com/medpar/vocero/internal/social"
)

// Publish posts the status, then the thread as replies to each other, then the
// first comment.
func (*provider) Publish(ctx context.Context, a *social.Account, p *social.Post) (*social.Published, error) {
	items := append([]social.ThreadItem{{Text: p.Text, Media: p.Media}}, p.Thread...)
	var parent string
	for i, it := range items {
		id, err := publishItem(ctx, a, p, i, it, parent)
		if err != nil {
			return nil, err
		}
		parent = id
	}
	out := &social.Published{ID: p.State["id0"], URL: p.State["url"]}
	if p.FirstComment != "" {
		if _, err := publishItem(ctx, a, p, len(items), social.ThreadItem{Text: p.FirstComment}, out.ID); err != nil {
			out.Warnings = append(out.Warnings, "The post is live, but the first comment failed: "+err.Error())
		}
	}
	return out, nil
}

func publishItem(ctx context.Context, a *social.Account, p *social.Post, i int, it social.ThreadItem, parent string) (string, error) {
	key := fmt.Sprintf("id%d", i)
	if id := p.State[key]; id != "" {
		return id, nil
	}
	o := p.Options
	in := map[string]any{"status": it.Text, "visibility": o.Str("visibility", "public")}
	set := func(k, v string) {
		if v != "" {
			in[k] = v
		}
	}
	set("in_reply_to_id", parent)
	set("language", o.Str("language", ""))
	set("spoiler_text", o.Str("spoiler_text", "")) // replies keep the warning, as they do on Mastodon itself
	if o.Bool("sensitive", false) {
		in["sensitive"] = true
	}
	if i == 0 {
		set("quote_approval_policy", o.Str("quote_policy", ""))
		if q := o.Str("quote", ""); q != "" {
			quoted, err := findStatus(ctx, a, q)
			if err != nil {
				return "", err
			}
			in["quoted_status_id"] = quoted
		}
		if answers := o.Strs("poll_options"); len(answers) > 0 {
			if len(it.Media) > 0 {
				return "", social.Errf(social.Invalid, "A Mastodon poll cannot have images or video.").WithFix("Remove the media or the poll.")
			}
			in["poll"] = map[string]any{
				"options": answers, "expires_in": int(o.Num("poll_hours", 24) * 3600),
				"multiple": o.Bool("poll_multiple", false), "hide_totals": o.Bool("poll_hide_totals", false),
			}
		}
	}
	var media []string
	for n, m := range it.Media {
		id, err := upload(ctx, a, p, fmt.Sprintf("media%d.%d", i, n), m)
		if err != nil {
			return "", err
		}
		media = append(media, id)
	}
	if len(media) > 0 {
		in["media_ids"] = media
	}

	s, err := postOnce(ctx, a, p, fmt.Sprintf("lost%d", i), social.Request{
		URL: "/api/v1/statuses", JSON: in, Publishes: true,
		Header: map[string]string{"Idempotency-Key": fmt.Sprintf("%s-%d", p.ID, i)},
	})
	if err != nil {
		return "", err
	}
	if i == 0 {
		if err := p.Save("url", first(s.URL, s.URI)); err != nil {
			return "", err
		}
	}
	return s.ID, p.Save(key, s.ID)
}

// postOnce sends a status that carries an idempotency key. Mastodon remembers
// the key for an hour and answers a repeat with the first status, so within
// that hour a lost answer is safe to retry. Later it is up to a person.
func postOnce(ctx context.Context, a *social.Account, p *social.Post, key string, r social.Request) (*status, error) {
	if lost, err := time.Parse(time.RFC3339, p.State[key]); err == nil && time.Since(lost) > 50*time.Minute {
		if err := p.Save(key, ""); err != nil {
			return nil, err
		}
		return nil, social.Errf(social.Uncertain, "Your Mastodon server did not confirm the post.").WithFix("It may be live. Check the account before you retry.")
	}
	var s status
	_, err := call(ctx, a, r, &s)
	if e, ok := err.(*social.Error); ok && e.Kind == social.Uncertain {
		if p.State[key] == "" {
			if err := p.Save(key, time.Now().UTC().Format(time.RFC3339)); err != nil {
				return nil, err
			}
		}
		e.Kind, e.Fix = social.Transient, ""
	}
	if err != nil {
		return nil, err
	}
	return &s, nil
}

// upload sends a file and waits until the server has converted it.
func upload(ctx context.Context, a *social.Account, p *social.Post, key string, m social.Media) (string, error) {
	id := p.State[key]
	if id != "" {
		err := ready(ctx, a, id)
		if !gone(err) {
			return id, err
		}
		// Servers drop uploads that no post used in time.
	}
	id, done, err := sendFile(ctx, a, m)
	if err != nil {
		return "", err
	}
	if err := p.Save(key, id); err != nil || done {
		return id, err
	}
	return id, ready(ctx, a, id)
}

func sendFile(ctx context.Context, a *social.Account, m social.Media) (id string, done bool, err error) {
	parts := []social.Part{{Name: "file", Path: m.Path, Filename: m.Name, Mime: m.Mime}}
	if m.Alt != "" {
		parts = append(parts, social.Part{Name: "description", Value: social.Truncate(m.Alt, 1500)})
	}
	if m.Cover != "" {
		parts = append(parts, social.Part{Name: "thumbnail", Path: m.Cover, Filename: "cover.jpg", Mime: "image/jpeg"})
	}
	var out struct {
		ID string `json:"id"`
	}
	res, err := call(ctx, a, social.Request{URL: "/api/v2/media", Multipart: parts, Timeout: 15 * time.Minute}, &out)
	if err != nil {
		return "", false, err
	}
	return out.ID, res.Status == http.StatusOK, nil
}

// ready waits while the server answers 206, which means still processing.
func ready(ctx context.Context, a *social.Account, id string) error {
	return social.Poll(ctx, 2*time.Second, 15*time.Minute, func() (bool, error) {
		res, err := call(ctx, a, social.Request{URL: "/api/v1/media/" + id}, nil)
		return err == nil && res.Status == http.StatusOK, err
	})
}

// Delete removes a status. One that is already gone counts as deleted.
func (*provider) Delete(ctx context.Context, a *social.Account, postID string) error {
	_, err := call(ctx, a, social.Request{Method: http.MethodDelete, URL: "/api/v1/statuses/" + postID}, nil)
	if gone(err) {
		return nil
	}
	return err
}

// Edit changes the text. The API drops whatever an edit leaves out, so the
// warning, the media and the poll are sent back as they are.
func (*provider) Edit(ctx context.Context, a *social.Account, postID, text string) error {
	var s status
	if err := get(ctx, a, "/api/v1/statuses/"+postID, nil, &s); err != nil {
		return err
	}
	var source struct {
		SpoilerText string `json:"spoiler_text"`
	}
	if err := get(ctx, a, "/api/v1/statuses/"+postID+"/source", nil, &source); err != nil {
		return err
	}
	in := map[string]any{"status": text, "spoiler_text": source.SpoilerText, "sensitive": s.Sensitive}
	if s.Language != "" {
		in["language"] = s.Language
	}
	if len(s.Attachments) > 0 {
		ids := []string{}
		for _, m := range s.Attachments {
			ids = append(ids, m.ID)
		}
		in["media_ids"] = ids
	}
	if s.Poll != nil {
		left := time.Until(s.Poll.ExpiresAt)
		if s.Poll.Expired || left < 5*time.Minute { // the shortest poll the server accepts
			return social.Errf(social.Invalid, "Mastodon cannot edit a post whose poll has ended.")
		}
		answers := []string{}
		for _, o := range s.Poll.Options {
			answers = append(answers, o.Title)
		}
		in["poll"] = map[string]any{"options": answers, "multiple": s.Poll.Multiple, "expires_in": int(left.Seconds())}
	}
	_, err := call(ctx, a, social.Request{Method: http.MethodPut, URL: "/api/v1/statuses/" + postID, JSON: in}, nil)
	return err
}
