// Package youtube publishes videos with the YouTube Data API v3 and reads
// comments and statistics.
//
// Docs:
//   - https://developers.google.com/youtube/v3/docs/videos/insert
//   - https://developers.google.com/youtube/v3/guides/using_resumable_upload_protocol
//   - https://developers.google.com/youtube/v3/docs/videos (limits and fields)
//   - https://developers.google.com/youtube/v3/docs/videos/update
//   - https://developers.google.com/youtube/v3/docs/videos/batchGetStats
//   - https://developers.google.com/youtube/v3/docs/thumbnails/set
//   - https://developers.google.com/youtube/v3/docs/commentThreads
//   - https://developers.google.com/youtube/v3/docs/comments/setModerationStatus
//   - https://developers.google.com/youtube/v3/docs/playlistItems
//   - https://developers.google.com/youtube/v3/docs/videos/rate
//   - https://developers.google.com/youtube/v3/docs/subscriptions
//   - https://developers.google.com/youtube/v3/docs/errors
//   - https://developers.google.com/youtube/v3/determine_quota_cost
//   - https://developers.google.com/youtube/v3/revision_history
package youtube

import (
	"context"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/medpar/vocero/internal/social"
	"github.com/medpar/vocero/internal/social/google"
)

const (
	id   = "youtube"
	host = "https://youtube.googleapis.com"
	api  = host + "/youtube/v3"

	// One scope covers uploads, playlists, comments and statistics, so people
	// see a single box to tick.
	scope = "https://www.googleapis.com/auth/youtube.force-ssl"
)

func init() { social.Register(Provider{}) }

// Provider is the YouTube adapter.
type Provider struct{}

// Info implements social.Provider.
func (Provider) Info() social.Info {
	return social.Info{
		ID: id, Name: "YouTube", Auth: "oauth", App: google.App,
		Limits: social.Limits{
			Text: 5000, TextUnit: social.Runes, Title: 100, FirstComment: 10000,
			Videos: 1, NeedsMedia: true, NeedsVideo: true,
			VideoTypes: []string{"video/mp4", "video/quicktime", "video/webm", "video/mpeg", "video/x-msvideo"},
			VideoBytes: 256 << 30, MaxVideoSecs: 12 * 60 * 60,
		},
		Options: []social.Field{
			{Key: "title", Label: "Title", Type: "string", Max: 100, Help: "The first line of the text by default. The whole text becomes the description."},
			{Key: "privacy", Label: "Visibility", Type: "select", Default: "public", Values: []social.Choice{
				{Value: "public", Label: "Public"}, {Value: "unlisted", Label: "Unlisted"}, {Value: "private", Label: "Private"},
			}},
			{Key: "tags", Label: "Tags", Type: "strings", Help: "Up to 500 characters in total."},
			{Key: "category", Label: "Category", Type: "choice", Default: defaultCategory},
			{Key: "playlist", Label: "Playlist", Type: "choice"},
			{Key: "made_for_kids", Label: "Made for kids", Type: "bool", Default: false, Help: "YouTube turns off comments and notifications on these videos."},
			{Key: "synthetic_media", Label: "Altered or synthetic content", Type: "bool", Default: false,
				Help: "Turn on when realistic content was made or changed with AI. YouTube requires you to say so."},
			{Key: "paid_promotion", Label: "Paid promotion", Type: "bool", Default: false},
			{Key: "notify_subscribers", Label: "Notify subscribers", Type: "bool", Default: true},
		},
		Setup: []string{
			"Open the Google Cloud console, create a project, and enable the YouTube Data API v3 in it.",
			"Open Google Auth Platform, choose Get started, and enter an app name and your email address.",
			"Choose the Personal audience if only your own Google account will connect, or External for any other account.",
			"Under Data access, add the scope " + scope,
			"Under Clients, create a client of type Web application with this redirect URI: {callback}",
			"If you chose External, open Audience and publish the app, so connections do not end after 7 days.",
			"Copy the client ID and client secret here.",
		},
		SetupURL: google.Console,
		Notes: []string{
			"The API is free. A Google Cloud project can upload 100 videos per day, plus 10,000 units per day for everything else. Both start over at midnight Pacific time.",
			"A thumbnail, a playlist, a first comment, a reply, an edit and a deletion cost 50 units each. Most reads cost 1.",
			"Since November 2, 2026, videos uploaded through apps that Google has not audited can be public. Older advice says they are locked as private.",
			google.TokenNote,
			"An External app that Google has not verified shows a warning screen when connecting and accepts at most 100 people.",
			"The channel must be verified by phone for videos over 15 minutes and for custom thumbnails.",
			"Hiding a comment moves it to \"held for review\". Deleting someone else's comment rejects it for good.",
			"A like made through the API is saved in your account but does not change the public like count.",
		},
	}
}

// AuthURL implements social.OAuth.
func (Provider) AuthURL(_ context.Context, r social.AuthRequest) (string, error) {
	return google.AuthURL(r, scope), nil
}

type thumbnails map[string]struct {
	URL string `json:"url"`
}

func (t thumbnails) best() string {
	for _, k := range []string{"high", "medium", "default"} {
		if u := t[k].URL; u != "" {
			return u
		}
	}
	return ""
}

type channel struct {
	ID      string `json:"id"`
	Snippet struct {
		Title      string     `json:"title"`
		Handle     string     `json:"customUrl"`
		Country    string     `json:"country"`
		Thumbnails thumbnails `json:"thumbnails"`
	} `json:"snippet"`
	Details struct {
		Playlists struct {
			Uploads string `json:"uploads"`
		} `json:"relatedPlaylists"`
	} `json:"contentDetails"`
	Statistics struct {
		Views       *int64 `json:"viewCount,string"`
		Subscribers *int64 `json:"subscriberCount,string"`
		Videos      *int64 `json:"videoCount,string"`
	} `json:"statistics"`
}

func myChannels(ctx context.Context, a *social.Account, part string) ([]channel, error) {
	var out struct {
		Items []channel `json:"items"`
	}
	err := call(ctx, a, social.Request{URL: api + "/channels", Query: url.Values{"part": {part}, "mine": {"true"}}}, &out)
	return out.Items, err
}

// Exchange implements social.OAuth. The person picks one channel on Google's
// screen, so a grant normally covers exactly one.
func (Provider) Exchange(ctx context.Context, r social.AuthRequest, callback url.Values) ([]social.Account, error) {
	tok, err := google.Exchange(ctx, r, callback, scope)
	if err != nil {
		return nil, err
	}
	channels, err := myChannels(ctx, &social.Account{Token: tok}, "snippet,contentDetails")
	if err != nil {
		return nil, err
	}
	if len(channels) == 0 {
		return nil, social.Errf(social.Invalid, "This Google account has no YouTube channel.").
			WithFix("Create a channel on YouTube, then connect again.")
	}
	out := make([]social.Account, 0, len(channels))
	for _, c := range channels {
		a := social.Account{Platform: id, ExternalID: c.ID, Name: c.Snippet.Title, Username: strings.TrimPrefix(c.Snippet.Handle, "@"),
			Avatar: c.Snippet.Thumbnails.best(), URL: "https://www.youtube.com/channel/" + c.ID, Token: tok,
			Meta: map[string]string{"uploads": c.Details.Playlists.Uploads, "country": c.Snippet.Country}}
		out = append(out, a)
	}
	return out, nil
}

// Refresh implements social.Refresher.
func (Provider) Refresh(ctx context.Context, a *social.Account) (social.Token, error) {
	return google.Refresh(ctx, a)
}

// Choices implements social.Chooser for playlists and categories.
func (Provider) Choices(ctx context.Context, a *social.Account, field, query string) ([]social.Choice, error) {
	r := social.Request{}
	switch field {
	case "playlist":
		r.URL = api + "/playlists"
		r.Query = url.Values{"part": {"snippet"}, "mine": {"true"}, "maxResults": {"50"}}
	case "category":
		region := a.Meta["country"]
		if region == "" {
			region = "US"
		}
		r.URL = api + "/videoCategories"
		r.Query = url.Values{"part": {"snippet"}, "regionCode": {region}}
	default:
		return nil, social.Errf(social.Invalid, "YouTube has no list for %q.", field)
	}
	var out []social.Choice
	for {
		var page struct {
			Items []struct {
				ID      string `json:"id"`
				Snippet struct {
					Title      string `json:"title"`
					Assignable *bool  `json:"assignable"` // categories only
				} `json:"snippet"`
			} `json:"items"`
			Next string `json:"nextPageToken"`
		}
		if err := call(ctx, a, r, &page); err != nil {
			return nil, err
		}
		for _, i := range page.Items {
			if i.Snippet.Assignable != nil && !*i.Snippet.Assignable {
				continue
			}
			if strings.Contains(strings.ToLower(i.Snippet.Title), strings.ToLower(query)) {
				out = append(out, social.Choice{Value: i.ID, Label: i.Snippet.Title})
			}
		}
		if page.Next == "" {
			return out, nil
		}
		r.Query.Set("pageToken", page.Next)
	}
}

type snippet struct {
	Title         string   `json:"title"`
	Description   string   `json:"description"`
	Tags          []string `json:"tags,omitempty"`
	Category      string   `json:"categoryId,omitempty"`
	Language      string   `json:"defaultLanguage,omitempty"`
	AudioLanguage string   `json:"defaultAudioLanguage,omitempty"`
}

// Edit implements social.Editor: it changes the description. YouTube clears
// whatever part of the snippet is left out, so the rest is sent back as is.
func (Provider) Edit(ctx context.Context, a *social.Account, postID, text string) error {
	if err := checkText("description", text); err != nil {
		return err
	}
	var out struct {
		Items []struct {
			Snippet snippet `json:"snippet"`
		} `json:"items"`
	}
	err := call(ctx, a, social.Request{URL: api + "/videos", Query: url.Values{"part": {"snippet"}, "id": {postID}}}, &out)
	if err != nil {
		return err
	}
	if len(out.Items) == 0 {
		return social.Errf(social.Invalid, "This video is no longer on YouTube.")
	}
	s := out.Items[0].Snippet
	s.Description = text
	return call(ctx, a, social.Request{Method: "PUT", URL: api + "/videos", Query: url.Values{"part": {"snippet"}},
		JSON: map[string]any{"id": postID, "snippet": s}}, nil)
}

// Delete implements social.Deleter.
func (Provider) Delete(ctx context.Context, a *social.Account, postID string) error {
	err := call(ctx, a, social.Request{Method: "DELETE", URL: api + "/videos", Query: url.Values{"id": {postID}}}, nil)
	if e, ok := err.(*social.Error); ok && e.Status == 404 {
		return nil // already gone
	}
	return err
}

// AccountMetrics implements social.AccountAnalyst.
func (Provider) AccountMetrics(ctx context.Context, a *social.Account) (social.Metrics, error) {
	channels, err := myChannels(ctx, a, "statistics")
	if err != nil {
		return nil, err
	}
	for _, c := range channels {
		if c.ID == a.ExternalID {
			return metrics(map[string]*int64{social.Followers: c.Statistics.Subscribers, social.Views: c.Statistics.Views,
				social.Posts: c.Statistics.Videos}), nil
		}
	}
	return nil, social.Errf(social.Auth, "This connection no longer gives access to the YouTube channel.").WithFix("Reconnect the account.")
}

func metrics(in map[string]*int64) social.Metrics {
	m := social.Metrics{}
	for k, v := range in {
		if v != nil {
			m[k] = *v
		}
	}
	return m
}

// PostMetrics implements social.PostAnalyst. videos:batchGetStats has a daily
// allowance of its own, so reading numbers never uses up the one for posting.
func (Provider) PostMetrics(ctx context.Context, a *social.Account, ids []string) (map[string]social.Metrics, error) {
	out := map[string]social.Metrics{}
	for batch := range slices.Chunk(ids, 50) {
		var res struct {
			Items []struct {
				ID         string `json:"id"`
				Statistics struct {
					Views    *int64 `json:"viewCount,string"`
					Likes    *int64 `json:"likeCount,string"`
					Comments *int64 `json:"commentCount,string"`
				} `json:"statistics"`
			} `json:"items"`
		}
		err := call(ctx, a, social.Request{URL: api + "/videos:batchGetStats",
			Query: url.Values{"part": {"id,statistics"}, "id": {strings.Join(batch, ",")}}}, &res)
		if err != nil {
			return nil, err
		}
		for _, v := range res.Items {
			s := v.Statistics
			out[v.ID] = metrics(map[string]*int64{social.Views: s.Views, social.Likes: s.Likes, social.Comments: s.Comments})
		}
	}
	return out, nil
}

// RecentPosts implements social.PostLister. It reads the channel's uploads
// playlist, which costs 1 unit per 50 videos. Search has its own small quota.
func (p Provider) RecentPosts(ctx context.Context, a *social.Account, since time.Time, limit int) ([]social.ExternalPost, error) {
	playlist := a.Meta["uploads"]
	if playlist == "" {
		channels, err := myChannels(ctx, a, "contentDetails")
		if err != nil {
			return nil, err
		}
		if len(channels) == 0 {
			return nil, nil
		}
		playlist = channels[0].Details.Playlists.Uploads
	}
	posts, err := uploads(ctx, a, playlist, since, limit)
	if err != nil || len(posts) == 0 {
		return nil, err
	}
	ids := make([]string, len(posts))
	for i := range posts {
		ids[i] = posts[i].ID
	}
	stats, err := p.PostMetrics(ctx, a, ids)
	if err != nil {
		return nil, err
	}
	for i := range posts {
		posts[i].Stats = stats[posts[i].ID]
	}
	return posts, nil
}

func uploads(ctx context.Context, a *social.Account, playlist string, since time.Time, limit int) ([]social.ExternalPost, error) {
	var out []social.ExternalPost
	q := url.Values{"part": {"snippet,contentDetails"}, "playlistId": {playlist}, "maxResults": {"50"}}
	for {
		var page struct {
			Items []struct {
				Snippet struct {
					Title       string     `json:"title"`
					Description string     `json:"description"`
					PublishedAt time.Time  `json:"publishedAt"`
					Thumbnails  thumbnails `json:"thumbnails"`
				} `json:"snippet"`
				Details struct {
					VideoID     string    `json:"videoId"`
					PublishedAt time.Time `json:"videoPublishedAt"`
				} `json:"contentDetails"`
			} `json:"items"`
			Next string `json:"nextPageToken"`
		}
		err := call(ctx, a, social.Request{URL: api + "/playlistItems", Query: q}, &page)
		if e, ok := err.(*social.Error); ok && e.Status == 404 {
			return nil, nil // a channel without videos has no uploads playlist
		}
		if err != nil {
			return nil, err
		}
		for _, i := range page.Items {
			at := i.Details.PublishedAt
			if at.IsZero() {
				at = i.Snippet.PublishedAt
			}
			if at.Before(since) || limit > 0 && len(out) == limit {
				return out, nil
			}
			text := i.Snippet.Description
			if !strings.HasPrefix(text, i.Snippet.Title) {
				text = strings.TrimSpace(i.Snippet.Title + "\n\n" + text)
			}
			out = append(out, social.ExternalPost{ID: i.Details.VideoID, URL: watchURL(i.Details.VideoID), Text: text,
				Image: i.Snippet.Thumbnails.best(), At: at})
		}
		if page.Next == "" {
			return out, nil
		}
		q.Set("pageToken", page.Next)
	}
}

func watchURL(videoID string) string { return "https://www.youtube.com/watch?v=" + videoID }

// Actions implements social.Engager.
func (Provider) Actions() []string {
	return []string{social.Like, social.Unlike, social.Follow, social.Unfollow}
}

// Engage implements social.Engager.
func (Provider) Engage(ctx context.Context, a *social.Account, action, target string) error {
	switch action {
	case social.Like, social.Unlike:
		rating := "like"
		if action == social.Unlike {
			rating = "none"
		}
		return call(ctx, a, social.Request{Method: "POST", URL: api + "/videos/rate",
			Query: url.Values{"id": {videoID(target)}, "rating": {rating}}}, nil)
	case social.Follow:
		channelID, err := findChannel(ctx, a, target)
		if err != nil {
			return err
		}
		return call(ctx, a, social.Request{URL: api + "/subscriptions", Query: url.Values{"part": {"snippet"}}, JSON: map[string]any{
			"snippet": map[string]any{"resourceId": map[string]string{"kind": "youtube#channel", "channelId": channelID}}}}, nil)
	case social.Unfollow:
		channelID, err := findChannel(ctx, a, target)
		if err != nil {
			return err
		}
		sub, err := firstID(ctx, a, "/subscriptions", url.Values{"part": {"id"}, "mine": {"true"}, "forChannelId": {channelID}})
		if err != nil || sub == "" { // no subscription: nothing to undo
			return err
		}
		return call(ctx, a, social.Request{Method: "DELETE", URL: api + "/subscriptions", Query: url.Values{"id": {sub}}}, nil)
	}
	return social.ErrUnsupported("This action")
}

func firstID(ctx context.Context, a *social.Account, path string, q url.Values) (string, error) {
	var out struct {
		Items []struct {
			ID string `json:"id"`
		} `json:"items"`
	}
	if err := call(ctx, a, social.Request{URL: api + path, Query: q}, &out); err != nil || len(out.Items) == 0 {
		return "", err
	}
	return out.Items[0].ID, nil
}

// videoID accepts an id or any of YouTube's link shapes.
func videoID(target string) string {
	u, err := url.Parse(target)
	if err != nil || u.Host == "" {
		return target
	}
	if v := u.Query().Get("v"); v != "" {
		return v
	}
	return u.Path[strings.LastIndex(u.Path, "/")+1:] // youtu.be/ID, /shorts/ID, /live/ID
}

// findChannel accepts a channel id, a handle or a channel link.
func findChannel(ctx context.Context, a *social.Account, target string) (string, error) {
	name := strings.TrimSuffix(target, "/")
	name = name[strings.LastIndex(name, "/")+1:]
	if len(name) == 24 && strings.HasPrefix(name, "UC") {
		return name, nil
	}
	found, err := firstID(ctx, a, "/channels", url.Values{"part": {"id"}, "forHandle": {"@" + strings.TrimPrefix(name, "@")}})
	if err == nil && found == "" {
		err = social.Errf(social.Invalid, "YouTube has no channel called %s.", name)
	}
	return found, err
}
