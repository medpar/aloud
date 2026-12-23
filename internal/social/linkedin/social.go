package linkedin

import (
	"cmp"
	"context"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/medpar/vocero/internal/social"
)

// remark is a comment as LinkedIn returns it. Its URN joins the post's
// activity and the comment's own id: urn:li:comment:(urn:li:activity:1,2).
type remark struct {
	ID, CommentUrn, Actor, ParentComment string
	Created                              struct{ Time int64 }
	Message                              struct{ Text string }
	LikesSummary                         struct{ TotalLikes int }
}

func (r remark) comment(a *social.Account, post string) social.Comment {
	return social.Comment{ID: r.CommentUrn, PostID: post, ParentID: r.ParentComment, Text: r.Message.Text, Author: social.Person{ID: r.Actor},
		At: time.UnixMilli(r.Created.Time).UTC(), Likes: r.LikesSummary.TotalLikes, Mine: r.Actor == a.ExternalID,
		URL: postURL(post) + "?commentUrn=" + enc(r.CommentUrn)}
}

// Comments asks for the Page's notifications, because LinkedIn counts requests
// by the day and most checks find nothing new. Those only name the comments, so
// the text takes one more request for each post that has some.
func (provider) Comments(ctx context.Context, a *social.Account, q social.CommentQuery) ([]social.Comment, error) {
	if !isOrg(a) {
		return nil, needsPage("Reading comments")
	}
	news, err := notified(ctx, a, q.Since)
	if err != nil || len(news) == 0 {
		return nil, err
	}
	posts, err := activities(ctx, a, q.PostIDs)
	if err != nil {
		return nil, err
	}
	var out []social.Comment
	for activity, ids := range news {
		post := cmp.Or(posts[activity], activity)
		for batch := range slices.Chunk(ids, 50) {
			var found struct{ Results map[string]remark }
			err := get(ctx, a, "/rest/socialActions/"+enc(post)+"/comments?ids="+list(batch), &found)
			if social.KindOf(err) == social.Invalid {
				continue // the post is gone, which must not hide the other comments
			}
			if err != nil {
				return nil, err
			}
			for _, r := range found.Results {
				out = append(out, r.comment(a, post))
			}
		}
	}
	slices.SortFunc(out, func(x, y social.Comment) int { return x.At.Compare(y.At) })
	names(ctx, a, out)
	return out, nil
}

// notified returns the ids of new comments by the activity they are on.
func notified(ctx context.Context, a *social.Account, since time.Time) (map[string][]string, error) {
	const size = 100
	path := "/rest/organizationalEntityNotifications?q=criteria&actions=List(COMMENT,ADMIN_COMMENT)&organizationalEntity=" + enc(a.ExternalID)
	if !since.IsZero() {
		path += "&timeRange=(start:" + millis(since) + ",end:" + millis(time.Now()) + ")"
	}
	out := map[string][]string{}
	for start := 0; ; start += size {
		var page struct {
			Elements []struct{ SourcePost, GeneratedActivity string }
		}
		if err := get(ctx, a, path+"&count="+strconv.Itoa(size)+"&start="+strconv.Itoa(start), &page); err != nil {
			return nil, err
		}
		for _, n := range page.Elements {
			if id := commentID(n.GeneratedActivity); !slices.Contains(out[n.SourcePost], id) {
				out[n.SourcePost] = append(out[n.SourcePost], id)
			}
		}
		if len(page.Elements) < size {
			return out, nil
		}
	}
}

// activities finds the activity behind each post, because notifications and
// comments use that URN and not the one the post was created with.
func activities(ctx context.Context, a *social.Account, posts []string) (map[string]string, error) {
	out := map[string]string{}
	for batch := range slices.Chunk(posts, 50) {
		var meta struct {
			Results map[string]struct{ Entity string }
		}
		if err := get(ctx, a, "/rest/socialMetadata?ids="+list(batch), &meta); err != nil {
			return nil, err
		}
		for post, m := range meta.Results {
			out[m.Entity] = post
		}
	}
	return out, nil
}

// commentID takes the comment's own id out of its URN.
func commentID(urn string) string {
	return strings.Trim(urn[strings.LastIndexByte(urn, ',')+1:], " )")
}

// names fills in who wrote the comments. LinkedIn only sends their URNs, and
// hides the members who limit their visibility, so a failure is no error.
func names(ctx context.Context, a *social.Account, comments []social.Comment) {
	var people, pages []string
	for _, c := range comments {
		kind, id, _ := strings.Cut(strings.TrimPrefix(c.Author.ID, "urn:li:"), ":")
		if key := "(id:" + id + ")"; kind == "person" && !slices.Contains(people, key) {
			people = append(people, key)
		} else if kind == "organization" && !slices.Contains(pages, id) {
			pages = append(pages, id)
		}
	}
	known := map[string]social.Person{}
	for batch := range slices.Chunk(people, 50) {
		var out struct{ Results map[string]member }
		_, _ = social.Call(ctx, social.Request{URL: host + "/v2/people?ids=List(" + strings.Join(batch, ",") + ")", Bearer: a.Token.Access,
			Header: map[string]string{"X-Restli-Protocol-Version": "2.0.0"}}, &out, readError)
		for _, m := range out.Results {
			known["urn:li:person:"+m.ID] = social.Person{Name: m.name()}
		}
	}
	for batch := range slices.Chunk(pages, 50) {
		var out struct {
			Results map[string]struct{ LocalizedName, VanityName string }
		}
		_ = get(ctx, a, "/rest/organizationsLookup?ids="+list(batch), &out)
		for id, o := range out.Results {
			known["urn:li:organization:"+id] = social.Person{Name: o.LocalizedName, Username: o.VanityName, URL: "https://www.linkedin.com/company/" + cmp.Or(o.VanityName, id)}
		}
	}
	for i := range comments {
		p := known[comments[i].Author.ID]
		p.ID = comments[i].Author.ID
		comments[i].Author = p
	}
}

func (provider) Reply(ctx context.Context, a *social.Account, c social.Comment, text string) (*social.Comment, error) {
	// LinkedIn has two levels, so an answer to a reply goes under the comment
	// that reply is under.
	return comment(ctx, a, c.PostID, cmp.Or(c.ParentID, c.ID), text)
}

func comment(ctx context.Context, a *social.Account, post, parent, text string) (*social.Comment, error) {
	body := map[string]any{"actor": a.ExternalID, "object": post, "message": message(text)}
	if parent != "" {
		body["parentComment"] = parent
	}
	var out remark
	_, err := rest(ctx, a, social.Request{URL: "/rest/socialActions/" + enc(cmp.Or(parent, post)) + "/comments", JSON: body, Publishes: true}, &out)
	if err != nil {
		return nil, err
	}
	c := out.comment(a, post)
	c.Mine, c.ParentID, c.Author = true, parent, social.Person{ID: a.ExternalID, Name: a.Name, Username: a.Username, Avatar: a.Avatar, URL: a.URL}
	return &c, nil
}

func (provider) DeleteComment(ctx context.Context, a *social.Account, c social.Comment) error {
	path := "/rest/socialActions/" + enc(c.PostID) + "/comments/" + commentID(c.ID)
	if isOrg(a) {
		path += "?actor=" + enc(a.ExternalID)
	}
	_, err := rest(ctx, a, social.Request{Method: http.MethodDelete, URL: path}, nil)
	if status(err) == http.StatusNotFound {
		return nil // already gone
	}
	return err
}

func (provider) LikeComment(ctx context.Context, a *social.Account, c social.Comment, like bool) error {
	return react(ctx, a, c.ID, like)
}

func (provider) Actions() []string { return []string{social.Like, social.Unlike} }

func (provider) Engage(ctx context.Context, a *social.Account, action, target string) error {
	urn, err := urnOf(target)
	if err != nil {
		return err
	}
	return react(ctx, a, urn, action == social.Like)
}

func react(ctx context.Context, a *social.Account, urn string, like bool) error {
	r := social.Request{URL: "/rest/reactions?actor=" + enc(a.ExternalID), JSON: map[string]string{"root": urn, "reactionType": "LIKE"}}
	if !like {
		r = social.Request{Method: http.MethodDelete, URL: "/rest/reactions/(actor:" + enc(a.ExternalID) + ",entity:" + enc(urn) + ")"}
	}
	_, err := rest(ctx, a, r, nil)
	return err
}

var postLink = regexp.MustCompile(`(activity|share|ugcPost)[:-](\d+)`)

// urnOf reads a post's URN from a link, in either of LinkedIn's two forms:
// /feed/update/urn:li:share:1 and /posts/name_title-activity-1-abcd.
func urnOf(target string) (string, error) {
	m := postLink.FindStringSubmatch(target)
	if m == nil {
		return "", social.Errf(social.Invalid, "%q is not a link to a post on LinkedIn.", target).WithFix("Use Copy link to post from the post's menu.")
	}
	return "urn:li:" + m[1] + ":" + m[2], nil
}

func millis(t time.Time) string { return strconv.FormatInt(t.UnixMilli(), 10) }
