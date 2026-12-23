package youtube

import (
	"context"
	"net/url"
	"time"

	"github.com/medpar/vocero/internal/social"
)

// maxPages stops a first import of a busy channel from using up the quota:
// each page of 100 threads costs a unit.
const maxPages = 10

type ytComment struct {
	ID      string `json:"id"`
	Snippet struct {
		VideoID  string `json:"videoId"`
		ParentID string `json:"parentId"`
		Text     string `json:"textDisplay"`
		Author   string `json:"authorDisplayName"`
		Avatar   string `json:"authorProfileImageUrl"`
		URL      string `json:"authorChannelUrl"`
		Channel  struct {
			Value string `json:"value"`
		} `json:"authorChannelId"`
		Likes      int       `json:"likeCount"`
		Moderation string    `json:"moderationStatus"`
		At         time.Time `json:"publishedAt"`
	} `json:"snippet"`
}

// convert takes videoID apart because comments fetched outside a thread do
// not carry it.
func (c ytComment) convert(a *social.Account, videoID string) social.Comment {
	s := c.Snippet
	return social.Comment{
		ID: c.ID, PostID: videoID, ParentID: s.ParentID, Text: s.Text, At: s.At, Likes: s.Likes,
		Author: social.Person{ID: s.Channel.Value, Name: s.Author, Username: s.Author, Avatar: s.Avatar, URL: s.URL},
		Hidden: s.Moderation == "heldForReview" || s.Moderation == "rejected",
		Mine:   s.Channel.Value != "" && s.Channel.Value == a.ExternalID,
		URL:    watchURL(videoID) + "&lc=" + c.ID,
	}
}

type thread struct {
	ID      string `json:"id"`
	Snippet struct {
		VideoID string    `json:"videoId"`
		Top     ytComment `json:"topLevelComment"`
		Replies int       `json:"totalReplyCount"`
	} `json:"snippet"`
	Replies struct {
		Comments []ytComment `json:"comments"`
	} `json:"replies"`
}

// Comments implements social.Commenter. With Since it reads the feed of the
// whole channel, 1 unit per 100 threads. That feed carries at most 5 replies
// per thread. Asking for posts without Since reads every reply.
func (Provider) Comments(ctx context.Context, a *social.Account, q social.CommentQuery) ([]social.Comment, error) {
	if len(q.PostIDs) == 0 || !q.Since.IsZero() {
		return threads(ctx, a, url.Values{"allThreadsRelatedToChannelId": {a.ExternalID}}, q.Since, false)
	}
	var out []social.Comment
	for _, v := range q.PostIDs {
		found, err := threads(ctx, a, url.Values{"videoId": {v}}, q.Since, true)
		if e, ok := err.(*social.Error); ok && (e.Code == "commentsDisabled" || e.Code == "videoNotFound") {
			continue
		}
		if err != nil {
			return nil, err
		}
		out = append(out, found...)
	}
	return out, nil
}

func threads(ctx context.Context, a *social.Account, q url.Values, since time.Time, allReplies bool) ([]social.Comment, error) {
	var out []social.Comment
	add := func(c ytComment, videoID string) {
		if !c.Snippet.At.Before(since) {
			out = append(out, c.convert(a, videoID))
		}
	}
	q.Set("part", "snippet,replies")
	q.Set("maxResults", "100")
	q.Set("order", "time")
	q.Set("textFormat", "plainText")
	for range maxPages {
		var page struct {
			Items []thread `json:"items"`
			Next  string   `json:"nextPageToken"`
		}
		if err := call(ctx, a, social.Request{URL: api + "/commentThreads", Query: q}, &page); err != nil {
			return nil, err
		}
		older := false
		for _, t := range page.Items {
			add(t.Snippet.Top, t.Snippet.VideoID)
			older = older || t.Snippet.Top.Snippet.At.Before(since)
			replies := t.Replies.Comments
			if allReplies && t.Snippet.Replies > len(replies) {
				var err error
				if replies, err = repliesOf(ctx, a, t.ID); err != nil {
					return nil, err
				}
			}
			for _, r := range replies {
				add(r, t.Snippet.VideoID)
			}
		}
		if page.Next == "" || older {
			break
		}
		q.Set("pageToken", page.Next)
	}
	return out, nil
}

func repliesOf(ctx context.Context, a *social.Account, parent string) ([]ytComment, error) {
	var out []ytComment
	q := url.Values{"part": {"snippet"}, "parentId": {parent}, "maxResults": {"100"}, "textFormat": {"plainText"}}
	for range maxPages {
		var page struct {
			Items []ytComment `json:"items"`
			Next  string      `json:"nextPageToken"`
		}
		if err := call(ctx, a, social.Request{URL: api + "/comments", Query: q}, &page); err != nil {
			return nil, err
		}
		out = append(out, page.Items...)
		if page.Next == "" {
			break
		}
		q.Set("pageToken", page.Next)
	}
	return out, nil
}

// Reply implements social.Commenter. YouTube has a single level of replies, so
// an answer to a reply goes under the comment that started the thread.
func (Provider) Reply(ctx context.Context, a *social.Account, c social.Comment, text string) (*social.Comment, error) {
	if c.ID == "" {
		return comment(ctx, a, c.PostID, text, true)
	}
	parent := c.ID
	if c.ParentID != "" {
		parent = c.ParentID
	}
	var out ytComment
	err := call(ctx, a, social.Request{URL: api + "/comments", Query: url.Values{"part": {"snippet"}}, Publishes: true,
		JSON: map[string]any{"snippet": map[string]string{"parentId": parent, "textOriginal": text}}}, &out)
	if err != nil {
		return nil, err
	}
	r := out.convert(a, c.PostID)
	r.ParentID, r.Mine = parent, true
	return &r, nil
}

// comment starts a thread on a video. alone is false for a first comment,
// which must not make an already published video look uncertain.
func comment(ctx context.Context, a *social.Account, videoID, text string, alone bool) (*social.Comment, error) {
	var out thread
	err := call(ctx, a, social.Request{URL: api + "/commentThreads", Query: url.Values{"part": {"snippet"}}, Publishes: alone,
		JSON: map[string]any{"snippet": map[string]any{
			"videoId":         videoID,
			"topLevelComment": map[string]any{"snippet": map[string]string{"textOriginal": text}},
		}}}, &out)
	if err != nil {
		return nil, err
	}
	c := out.Snippet.Top.convert(a, videoID)
	c.Mine = true
	return &c, nil
}

func moderate(ctx context.Context, a *social.Account, commentID, status string) error {
	return call(ctx, a, social.Request{Method: "POST", URL: api + "/comments/setModerationStatus",
		Query: url.Values{"id": {commentID}, "moderationStatus": {status}}}, nil)
}

// HideComment implements social.CommentHider. "Held for review" is the state
// that hides a comment and can still be undone.
func (Provider) HideComment(ctx context.Context, a *social.Account, c social.Comment, hidden bool) error {
	if hidden {
		return moderate(ctx, a, c.ID, "heldForReview")
	}
	return moderate(ctx, a, c.ID, "published")
}

// DeleteComment implements social.CommentDeleter. YouTube only deletes
// comments for their author. Rejecting is what removes someone else's.
func (Provider) DeleteComment(ctx context.Context, a *social.Account, c social.Comment) error {
	if c.Mine {
		return call(ctx, a, social.Request{Method: "DELETE", URL: api + "/comments", Query: url.Values{"id": {c.ID}}}, nil)
	}
	return moderate(ctx, a, c.ID, "rejected")
}
