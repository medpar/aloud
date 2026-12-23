package linkedin

import (
	"cmp"
	"context"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"time"

	"github.com/medpar/vocero/internal/social"
)

func (provider) Publish(ctx context.Context, a *social.Account, p *social.Post) (*social.Published, error) {
	urn := p.State["post"]
	if urn == "" {
		visibility := p.Options.Str("visibility", "PUBLIC")
		if visibility == "CONNECTIONS" && isOrg(a) {
			return nil, social.Errf(social.Invalid, "A Page has no connections, so it cannot limit a post to them.").WithFix("Choose Anyone or LinkedIn members.")
		}
		content, err := content(ctx, a, p)
		if err != nil {
			return nil, err
		}
		body := map[string]any{
			"author": a.ExternalID, "commentary": format(p.Text), "visibility": visibility, "lifecycleState": "PUBLISHED",
			"distribution":              map[string]any{"feedDistribution": "MAIN_FEED", "targetEntities": []any{}, "thirdPartyDistributionChannels": []any{}},
			"isReshareDisabledByAuthor": p.Options.Bool("no_reshares", false),
		}
		if content != nil {
			body["content"] = content
		}
		res, err := rest(ctx, a, social.Request{URL: "/rest/posts", JSON: body, Publishes: true}, nil)
		if err != nil {
			return nil, err
		}
		if urn = res.Header.Get("X-Restli-Id"); urn == "" {
			return nil, social.Errf(social.Uncertain, "LinkedIn accepted the post but did not say which one it is.").WithFix("Check the account before you try again.")
		}
		if err := p.Save("post", urn); err != nil {
			return nil, err
		}
	}
	out := &social.Published{ID: urn, URL: postURL(urn)}
	if p.FirstComment != "" && p.State["comment"] == "" {
		c, err := comment(ctx, a, urn, "", p.FirstComment)
		if err != nil {
			out.Warnings = append(out.Warnings, "The post is live, but the first comment failed. "+err.Error())
		} else if err := p.Save("comment", c.ID); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// content uploads the media and describes what goes under the text. It is nil
// for a post with only text.
func content(ctx context.Context, a *social.Account, p *social.Post) (map[string]any, error) {
	o := p.Options
	if answers := o.Strs("poll_options"); len(answers) > 0 {
		return poll(p, answers)
	}
	link := o.Str("link", "")
	if link != "" && (len(p.Media) > 1 || len(p.Media) == 1 && p.Media[0].Kind != social.Image) {
		return nil, social.Errf(social.Invalid, "A link card on LinkedIn can only have one image.").WithFix("Remove the link card or the other media.")
	}
	if len(p.Media) > 1 && slices.ContainsFunc(p.Media, func(m social.Media) bool { return m.Kind != social.Image }) {
		return nil, social.Errf(social.Invalid, "A post on LinkedIn can have images, or one video, or one document.").WithFix("Keep only one kind of media.")
	}
	items := make([]map[string]any, len(p.Media))
	for i, m := range p.Media {
		urn, err := upload(ctx, a, p, i, m)
		if err != nil {
			return nil, err
		}
		items[i] = map[string]any{"id": urn}
		if m.Alt != "" && m.Kind != social.Document {
			items[i]["altText"] = social.Truncate(m.Alt, 4000)
		}
	}
	title := o.Str("title", "")
	switch {
	case link != "":
		u, err := url.Parse(link)
		if err != nil || u.Host == "" {
			return nil, social.Errf(social.Invalid, "%q is not a full web address.", link).WithFix("Start it with https://.")
		}
		card := map[string]any{"source": link, "title": cmp.Or(title, u.Host)} // LinkedIn needs a title
		if s := o.Str("link_description", ""); s != "" {
			card["description"] = s
		}
		if len(items) == 1 {
			card["thumbnail"] = items[0]["id"]
			if alt := items[0]["altText"]; alt != nil {
				card["thumbnailAltText"] = alt
			}
		}
		return map[string]any{"article": card}, nil
	case len(items) == 0:
		return nil, nil
	case len(items) > 1:
		return map[string]any{"multiImage": map[string]any{"images": items}}, nil
	}
	if p.Media[0].Kind == social.Document {
		title = cmp.Or(title, p.Media[0].Name)
	}
	if title != "" && p.Media[0].Kind != social.Image {
		items[0]["title"] = title
	}
	return map[string]any{"media": items[0]}, nil
}

func poll(p *social.Post, answers []string) (map[string]any, error) {
	question := p.Options.Str("poll_question", p.Text)
	switch {
	case len(p.Media) > 0 || p.Options.Str("link", "") != "":
		return nil, social.Errf(social.Invalid, "A poll on LinkedIn cannot have media or a link card.").WithFix("Remove them or the poll.")
	case len(answers) < 2 || len(answers) > 4:
		return nil, social.Errf(social.Invalid, "A poll on LinkedIn needs two to four answers and this one has %d.", len(answers))
	case question == "" || social.Count(question, social.UTF16) > 140:
		return nil, social.Errf(social.Invalid, "A poll on LinkedIn needs a question of up to 140 characters.").WithFix("Fill in the poll question.")
	}
	options := make([]map[string]string, len(answers))
	for i, s := range answers {
		if n := social.Count(s, social.UTF16); n > 30 {
			return nil, social.Errf(social.Invalid, "The poll answer %q has %d characters and the limit is 30.", s, n)
		}
		options[i] = map[string]string{"text": s}
	}
	return map[string]any{"poll": map[string]any{"question": question, "options": options,
		"settings": map[string]string{"duration": p.Options.Str("poll_length", "THREE_DAYS")}}}, nil
}

// upload sends one file, unless an earlier attempt did, and returns its URN.
func upload(ctx context.Context, a *social.Account, p *social.Post, i int, m social.Media) (string, error) {
	key := "media." + strconv.Itoa(i)
	urn := p.State[key]
	if urn == "" {
		var err error
		if m.Kind == social.Video {
			urn, err = uploadVideo(ctx, a, m)
		} else {
			urn, err = uploadFile(ctx, a, m)
		}
		if err != nil {
			return "", err
		}
		if err := p.Save(key, urn); err != nil {
			return "", err
		}
	}
	if m.Kind == social.Image {
		return urn, nil // ready at once
	}
	err := wait(ctx, a, m, urn)
	if social.KindOf(err) == social.Invalid {
		_ = p.Save(key, "") // LinkedIn could not use this file, so a retry sends it again
	}
	return urn, err
}

// uploadFile sends an image or a document, which LinkedIn takes in one piece.
func uploadFile(ctx context.Context, a *social.Account, m social.Media) (string, error) {
	kind := m.Kind + "s"
	var out struct {
		Value struct{ UploadURL, Image, Document string }
	}
	_, err := rest(ctx, a, social.Request{URL: "/rest/" + kind + "?action=initializeUpload",
		JSON: map[string]any{"initializeUploadRequest": map[string]string{"owner": a.ExternalID}}}, &out)
	if err != nil {
		return "", err
	}
	_, err = put(ctx, out.Value.UploadURL, m.Path, 0, -1, social.Request{Bearer: a.Token.Access, Type: m.Mime})
	return out.Value.Image + out.Value.Document, err // only one is set
}

func put(ctx context.Context, to, path string, off, size int64, r social.Request) (*social.Response, error) {
	f, n, err := social.FileRange(path, off, size)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	r.Method, r.URL, r.Body, r.Length, r.Timeout = http.MethodPut, to, f, n, 10*time.Minute
	return social.Call(ctx, r, nil, readError)
}

func uploadVideo(ctx context.Context, a *social.Account, m social.Media) (string, error) {
	var out struct {
		Value struct {
			Video, UploadToken, ThumbnailUploadURL string
			UploadInstructions                     []struct {
				UploadURL           string
				FirstByte, LastByte int64
			}
		}
	}
	_, err := rest(ctx, a, social.Request{URL: "/rest/videos?action=initializeUpload", JSON: map[string]any{"initializeUploadRequest": map[string]any{
		"owner": a.ExternalID, "fileSizeBytes": m.Size, "uploadCaptions": false, "uploadThumbnail": m.Cover != "",
	}}}, &out)
	if err != nil {
		return "", err
	}
	v := out.Value
	parts := make([]string, len(v.UploadInstructions))
	for i, part := range v.UploadInstructions {
		res, err := put(ctx, part.UploadURL, m.Path, part.FirstByte, part.LastByte-part.FirstByte+1, social.Request{Type: "application/octet-stream"})
		if err != nil {
			return "", err
		}
		parts[i] = res.Header.Get("Etag")
	}
	if m.Cover != "" && v.ThumbnailUploadURL != "" {
		_, err := put(ctx, v.ThumbnailUploadURL, m.Cover, 0, -1, social.Request{Type: "application/octet-stream", Header: map[string]string{"media-type-family": "STILLIMAGE"}})
		if err != nil {
			return "", err
		}
	}
	_, err = rest(ctx, a, social.Request{URL: "/rest/videos?action=finalizeUpload", JSON: map[string]any{"finalizeUploadRequest": map[string]any{
		"video": v.Video, "uploadToken": v.UploadToken, "uploadedPartIds": parts,
	}}}, nil)
	return v.Video, err
}

var mediaPoll = 5 * time.Second

// wait blocks until LinkedIn has processed a video or a document, so that a
// broken file fails here and not in a post nobody can see.
func wait(ctx context.Context, a *social.Account, m social.Media, urn string) error {
	return social.Poll(ctx, mediaPoll, 15*time.Minute, func() (bool, error) {
		var out struct{ Status, ProcessingFailureReason string }
		err := get(ctx, a, "/rest/"+m.Kind+"s/"+enc(urn), &out)
		if status(err) == http.StatusForbidden {
			// Apps with only Share on LinkedIn may upload but not look.
			// LinkedIn publishes the post by itself when the file is ready.
			return true, nil
		}
		if err != nil {
			return false, err
		}
		if out.Status == "PROCESSING_FAILED" {
			return false, social.Errf(social.Invalid, "LinkedIn could not process %s. %s", m.Name, out.ProcessingFailureReason).WithFix("Export the video as MP4 with H.264, or the document as PDF.")
		}
		return out.Status == "AVAILABLE", nil
	})
}
