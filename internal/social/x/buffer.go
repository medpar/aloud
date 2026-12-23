package x

import (
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/medpar/vocero/internal/social"
)

// Buffer publishes what it receives at once: Vocero keeps the schedule, so
// Buffer's limit on queued posts does not matter. Its free plan allows 1,000
// requests per channel every 30 days, so this file spends as few as it can.

const (
	bufferAPI     = "https://api.buffer.com"
	bufferUploads = "https://uploads.buffer.com/uploads"
)

// Login lists the X accounts connected in Buffer.
func (provider) Login(ctx context.Context, fields map[string]string) ([]social.Account, error) {
	key := strings.TrimSpace(fields["buffer_api_key"])
	if key == "" {
		return nil, social.UseOAuth
	}
	var who struct {
		Account struct{ Organizations []struct{ ID string } }
	}
	if err := graphql(ctx, key, `query { account { organizations { id } } }`, nil, false, &who); err != nil {
		return nil, err
	}
	var out []social.Account
	for _, org := range who.Account.Organizations {
		var list struct {
			Channels []struct {
				ID, Name, DisplayName, Service, ServiceID, Avatar, ExternalLink string
				IsDisconnected, IsLocked                                        bool
				Metadata                                                        struct{ SubscriptionType string }
			}
		}
		err := graphql(ctx, key, `query($org: OrganizationId!) { channels(input: {organizationId: $org}) {
			id name displayName service serviceId avatar externalLink isDisconnected isLocked
			metadata { ... on TwitterMetadata { subscriptionType } } } }`, map[string]any{"org": org.ID}, false, &list)
		if err != nil {
			return nil, err
		}
		for _, c := range list.Channels {
			if c.Service != "twitter" || c.IsDisconnected || c.IsLocked || slices.ContainsFunc(out, func(a social.Account) bool { return a.ExternalID == c.ServiceID }) {
				continue
			}
			a := social.Account{Platform: "x", ExternalID: c.ServiceID, Username: c.Name, Name: cmp.Or(c.DisplayName, c.Name), Avatar: c.Avatar,
				URL:   cmp.Or(c.ExternalLink, "https://x.com/"+c.Name),
				Token: social.Token{Access: key}, Meta: map[string]string{"via": "buffer", "channel": c.ID, "organization": org.ID}}
			setPlan(&a, c.Metadata.SubscriptionType)
			out = append(out, a)
		}
	}
	if len(out) == 0 {
		return nil, social.Errf(social.Invalid, "This Buffer account has no working X account.").WithFix("Connect or reconnect X at buffer.com, then try again.")
	}
	return out, nil
}

type bufferPost struct {
	ID, Status, ExternalLink string
	Error                    struct{ Message string }
}

const bufferPostFields = `id status externalLink error { message }`

func publishBuffer(ctx context.Context, a *social.Account, p *social.Post) (*social.Published, error) {
	for _, o := range []struct{ key, what string }{
		{"poll_options", "A poll"}, {"reply_settings", "Choosing who can reply"}, {"reply_to", "Replying to a post"},
		{"community_id", "Posting in a community"}, {"paid_partnership", "The paid partnership label"},
	} {
		if len(p.Options.Strs(o.key)) > 0 || p.Options.Bool(o.key, false) {
			return nil, needsAPI(o.what)
		}
	}
	posted := bufferPost{ID: p.State["buffer"]}
	if posted.ID == "" {
		input, err := bufferInput(ctx, a, p)
		if err != nil {
			return nil, err
		}
		var out struct {
			CreatePost struct {
				Post    bufferPost
				Message string
			}
		}
		err = graphql(ctx, a.Token.Access, `mutation($input: CreatePostInput!) { createPost(input: $input) {
			... on PostActionSuccess { post { `+bufferPostFields+` } }
			... on MutationError { message } } }`, map[string]any{"input": input}, true, &out)
		if err != nil {
			return nil, err
		}
		if out.CreatePost.Message != "" {
			return nil, social.Errf(social.Invalid, "Buffer refused the post: %s.", strings.TrimSuffix(out.CreatePost.Message, "."))
		}
		posted = out.CreatePost.Post
		if err := p.Save("buffer", posted.ID); err != nil {
			return nil, err
		}
	}
	if err := follow(ctx, a, p, &posted); err != nil {
		return nil, err
	}
	m := statusID.FindStringSubmatch(posted.ExternalLink)
	if m == nil {
		return &social.Published{ID: posted.ID, Warnings: []string{"Buffer published the post but did not say where it is on X."}}, nil
	}
	return &social.Published{ID: m[1] + m[2], URL: posted.ExternalLink}, nil
}

// bufferInput uploads the media and describes the post and its thread. X shows
// a first comment as one more post of the thread, so it goes in as one.
func bufferInput(ctx context.Context, a *social.Account, p *social.Post) (map[string]any, error) {
	text, replies := split(p)
	items := append([]social.ThreadItem{{Text: text, Media: p.Media}}, p.Thread...)
	for _, t := range replies {
		items = append(items, social.ThreadItem{Text: t})
	}
	thread := make([]map[string]any, len(items))
	for i, t := range items {
		assets := []any{}
		for j, m := range t.Media {
			key := fmt.Sprintf("asset.%d.%d", i, j)
			id := uploaded(p.State[key])
			if id == "" {
				var err error
				if id, err = uploadBuffer(ctx, a, m); err != nil {
					return nil, err
				}
				if err := p.Save(key, stamp(id)); err != nil {
					return nil, err
				}
			}
			asset := map[string]any{"id": id}
			if m.Kind == social.Image && m.Alt != "" {
				asset["metadata"] = map[string]any{"altText": m.Alt}
			}
			assets = append(assets, map[string]any{m.Kind: asset}) // Buffer calls the kinds image and video too
		}
		thread[i] = map[string]any{"text": t.Text, "assets": assets}
	}
	twitter := map[string]any{}
	if len(thread) > 1 {
		twitter["thread"] = thread
	}
	if p.Options.Bool("made_with_ai", false) {
		twitter["isAiGenerated"] = true
	}
	input := map[string]any{
		"channelId": a.Meta["channel"], "schedulingType": "automatic", "mode": "shareNow",
		"text": text, "assets": thread[0]["assets"],
	}
	if len(twitter) > 0 {
		input["metadata"] = map[string]any{"twitter": twitter}
	}
	return input, nil
}

// bufferPoll is the first wait before asking Buffer about a post. Each next
// wait doubles, up to a minute.
var bufferPoll = 5 * time.Second

// follow waits until Buffer has sent the post to X or given up.
func follow(ctx context.Context, a *social.Account, p *social.Post, posted *bufferPost) error {
	for n := range 9 {
		switch posted.Status {
		case "sent":
			return nil
		case "error":
			// Forget the failed post, so a retry creates a new one.
			if err := p.Save("buffer", ""); err != nil {
				return err
			}
			why := cmp.Or(strings.TrimSuffix(posted.Error.Message, "."), "Buffer gave no reason")
			if _, replies := split(p); len(p.Thread)+len(replies) > 0 {
				return social.Errf(social.Uncertain, "X did not accept the whole thread: %s.", why).WithFix("Look at the account before you retry, because part of it may be live.")
			}
			return social.Errf(social.Invalid, "X did not accept the post: %s.", why)
		case "draft", "needs_approval":
			return social.Errf(social.Invalid, "Buffer is holding the post until someone approves it.").WithFix("Approve it in Buffer, or use the API key of someone who can publish without approval.")
		}
		if n == 8 {
			break
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(min(bufferPoll<<n, time.Minute)):
		}
		var out struct{ Post bufferPost }
		err := graphql(ctx, a.Token.Access, `query($id: PostId!) { post(input: {id: $id}) { `+bufferPostFields+` } }`, map[string]any{"id": posted.ID}, false, &out)
		if err != nil {
			return err
		}
		posted.Status, posted.ExternalLink, posted.Error = out.Post.Status, out.Post.ExternalLink, out.Post.Error
	}
	return social.Errf(social.Transient, "Buffer has not sent the post to X yet.").WithFix("Check that the channel's queue is not paused in Buffer.")
}

// bufferPart is how much goes in one request. Buffer takes up to 100 MB.
const bufferPart = 48 << 20

// uploadBuffer sends one file with the tus protocol and returns its asset id.
func uploadBuffer(ctx context.Context, a *social.Account, m social.Media) (string, error) {
	ext := map[string]string{"image/jpeg": "jpg", "image/png": "png", "image/webp": "webp", "image/gif": "gif", "video/mp4": "mp4", "video/quicktime": "mov", "video/webm": "webm"}[m.Mime]
	if ext == "" {
		return "", social.Errf(social.Invalid, "Buffer does not accept files like %s.", m.Name).WithFix("Use a JPG, PNG, GIF or MP4 file.")
	}
	b64 := base64.StdEncoding.EncodeToString
	create := map[string]string{
		"Tus-Resumable": "1.0.0", "Upload-Length": strconv.FormatInt(m.Size, 10),
		"Upload-Metadata": "filename " + b64([]byte("media."+ext)) + ",organizationId " + b64([]byte(a.Meta["organization"])),
	}
	var asset struct{ ID string }
	send := func(method, to string, header map[string]string, off, size int64) (*social.Response, error) {
		r := social.Request{Method: method, URL: to, Bearer: a.Token.Access, Header: header, Timeout: 10 * time.Minute}
		if size > 0 {
			f, n, err := social.FileRange(m.Path, off, size)
			if err != nil {
				return nil, err
			}
			defer f.Close()
			r.Body, r.Length, r.Type = io.Reader(f), n, "application/offset+octet-stream"
		}
		return social.Call(ctx, r, &asset, readBuffer)
	}
	if m.Size <= bufferPart {
		_, err := send(http.MethodPost, bufferUploads, create, 0, m.Size)
		return asset.ID, err
	}
	res, err := send(http.MethodPost, bufferUploads, create, 0, 0)
	if err != nil {
		return "", err
	}
	base, _ := url.Parse(bufferUploads)
	at, err := base.Parse(res.Header.Get("Location"))
	if err != nil {
		return "", err
	}
	for off := int64(0); off < m.Size; off += bufferPart {
		_, err := send(http.MethodPatch, at.String(), map[string]string{"Tus-Resumable": "1.0.0", "Upload-Offset": strconv.FormatInt(off, 10)}, off, bufferPart)
		if err != nil {
			return "", err
		}
	}
	return asset.ID, nil
}

// bufferMetrics finds posts by their link to X in the channel's sent posts, so
// one request answers for a hundred of them.
func bufferMetrics(ctx context.Context, a *social.Account, ids []string) (map[string]social.Metrics, error) {
	out := map[string]social.Metrics{}
	var after any
	for range 3 {
		var list struct {
			Posts struct {
				Edges []struct {
					Node struct {
						ID, ExternalLink string
						Metrics          []struct {
							Type  string
							Value float64
						}
					}
				}
				PageInfo struct {
					HasNextPage bool
					EndCursor   string
				}
			}
		}
		err := graphql(ctx, a.Token.Access, `query($input: PostsInput!, $after: String) { posts(first: 100, after: $after, input: $input) {
			edges { node { id externalLink metrics { type value } } } pageInfo { hasNextPage endCursor } } }`, map[string]any{"after": after, "input": map[string]any{
			"organizationId": a.Meta["organization"], "filter": map[string]any{"status": []string{"sent"}, "channelIds": []string{a.Meta["channel"]}},
			"sort": []any{map[string]string{"field": "createdAt", "direction": "desc"}},
		}}, false, &list)
		if err != nil {
			return nil, err
		}
		for _, e := range list.Posts.Edges {
			id := e.Node.ID
			if m := statusID.FindStringSubmatch(e.Node.ExternalLink); m != nil {
				id = m[1] + m[2]
			}
			if !slices.Contains(ids, id) || len(e.Node.Metrics) == 0 {
				continue // Buffer has no numbers until it collects them, once a day
			}
			m := social.Metrics{}
			for _, x := range e.Node.Metrics {
				switch x.Type {
				case "reactions":
					m[social.Likes] = int64(x.Value)
				case "comments":
					m[social.Comments] = int64(x.Value)
				case "reposts":
					m[social.Shares] = int64(x.Value)
				case "impressions", "views", "clicks":
					// Buffer sends 0 for what X did not report, and says X
					// does not give it these.
					if x.Value > 0 {
						m[x.Type] = int64(x.Value)
					}
				}
			}
			out[id] = m
		}
		if len(out) == len(ids) || !list.Posts.PageInfo.HasNextPage {
			break
		}
		after = list.Posts.PageInfo.EndCursor
	}
	return out, nil
}

type bufferError struct {
	Message    string
	Extensions struct {
		Code       string
		RetryAfter int `json:"retryAfterSeconds"`
	}
}

func graphql(ctx context.Context, key, query string, vars map[string]any, publishes bool, out any) error {
	var answer struct {
		Data   json.RawMessage
		Errors []bufferError
	}
	_, err := social.Call(ctx, social.Request{URL: bufferAPI, Bearer: key, JSON: map[string]any{"query": query, "variables": vars}, Publishes: publishes}, &answer, readBuffer)
	if err != nil {
		return err
	}
	if len(answer.Errors) > 0 {
		first := answer.Errors[0]
		e := social.Errf(social.Transient, "Buffer had a problem: %s.", strings.TrimSuffix(first.Message, "."))
		if publishes {
			e.Kind = social.Uncertain
		}
		e.RetryAfter = time.Duration(first.Extensions.RetryAfter) * time.Second
		explain(e, first.Extensions.Code)
		return e
	}
	return json.Unmarshal(answer.Data, out)
}

// explain fills e from one of Buffer's error codes and leaves it as it is for
// a code it does not know.
func explain(e *social.Error, code string) {
	e.Code = code
	switch code {
	case "UNAUTHORIZED":
		e.Kind, e.Message, e.Fix = social.Auth, "Buffer no longer accepts this API key.", "Create a new key in Buffer and connect the account again."
	case "INSUFFICIENT_SCOPE", "FORBIDDEN":
		e.Kind, e.Message, e.Fix = social.Auth, "This Buffer API key lacks a permission.", "Create a key with access to your account, posts, insights and assets, and connect the account again."
	case "NOT_FOUND":
		e.Kind, e.Message, e.Fix = social.Invalid, "Buffer cannot find this post or channel any more.", "Connect the account again."
	case "RATE_LIMIT_EXCEEDED":
		e.Kind, e.Message = social.RateLimit, "The request limit of your Buffer plan is used up for now."
	}
}

func readBuffer(r *social.Response, e *social.Error) {
	switch r.Status {
	case 401:
		explain(e, "UNAUTHORIZED")
	case 403:
		explain(e, "FORBIDDEN")
	case 413:
		e.Message = "The file is too large for Buffer."
	case 415, 422:
		e.Message = "Buffer could not read the file."
	case 429:
		explain(e, "RATE_LIMIT_EXCEEDED")
	}
}
