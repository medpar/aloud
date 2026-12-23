package bluesky

import (
	"context"
	"math/rand/v2"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/medpar/vocero/internal/social"
)

// ref is a strong reference: the address of a record and the hash of the
// version meant.
type ref struct {
	URI string `json:"uri"`
	CID string `json:"cid"`
}

type replyRef struct {
	Root   ref `json:"root"`
	Parent ref `json:"parent"`
}

// newTID returns a timestamp identifier, the record key format posts need.
func newTID(at time.Time) string {
	const alphabet = "234567abcdefghijklmnopqrstuvwxyz"
	n := uint64(at.UnixMicro())<<10 | uint64(rand.IntN(1024))
	var b [13]byte
	for i := len(b) - 1; i >= 0; i-- {
		b[i] = alphabet[n&31]
		n >>= 5
	}
	return string(b[:])
}

func now() string { return stamp(time.Now()) }

func stamp(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05.000Z") }

// splitURI cuts at://did/collection/rkey.
func splitURI(uri string) (did, collection, rkey string) {
	p := strings.SplitN(strings.TrimPrefix(uri, "at://"), "/", 3)
	if len(p) != 3 {
		return "", "", ""
	}
	return p[0], p[1], p[2]
}

// putRecord writes a record at a key Vocero chose. Writing the same record
// twice changes nothing, so a retry after a lost answer cannot post twice:
// that is why an unanswered call may be retried here.
func putRecord(ctx context.Context, a *social.Account, collection, rkey string, record any, swap string) (ref, error) {
	in := map[string]any{"repo": a.ExternalID, "collection": collection, "rkey": rkey, "record": record}
	if swap != "" {
		in["swapRecord"] = swap
	}
	var out ref
	_, err := social.Call(ctx, social.Request{
		URL: xrpc(a, "com.atproto.repo.putRecord"), JSON: in, Bearer: a.Token.Access,
		Publishes: collection == postType,
	}, &out, readError)
	if e, ok := err.(*social.Error); ok && e.Kind == social.Uncertain {
		e.Kind, e.Fix = social.Transient, ""
	}
	return out, err
}

// createRecord adds a record at a new key: likes, reposts, follows, replies.
func createRecord(ctx context.Context, a *social.Account, collection string, record any) (ref, error) {
	var out ref
	_, err := social.Call(ctx, social.Request{
		URL:    xrpc(a, "com.atproto.repo.createRecord"),
		JSON:   map[string]any{"repo": a.ExternalID, "collection": collection, "record": record},
		Bearer: a.Token.Access, Publishes: collection == postType,
	}, &out, readError)
	return out, err
}

func deleteRecord(ctx context.Context, a *social.Account, uri string) error {
	did, collection, rkey := splitURI(uri)
	if did != a.ExternalID {
		return social.Errf(social.Invalid, "Only things this account made can be deleted.")
	}
	return post(ctx, a, "com.atproto.repo.deleteRecord", map[string]string{"repo": did, "collection": collection, "rkey": rkey}, nil)
}

type postView struct {
	ref
	Author profile `json:"author"`
	Record struct {
		Text      string    `json:"text"`
		CreatedAt string    `json:"createdAt"`
		Reply     *replyRef `json:"reply"`
	} `json:"record"`
	Embed         embedView `json:"embed"`
	ReplyCount    int64     `json:"replyCount"`
	RepostCount   int64     `json:"repostCount"`
	LikeCount     int64     `json:"likeCount"`
	QuoteCount    int64     `json:"quoteCount"`
	BookmarkCount *int64    `json:"bookmarkCount"`
	ViewCount     *int64    `json:"viewCount"` // only sent to the author, when Bluesky decides to
	IndexedAt     time.Time `json:"indexedAt"`
	EditedAt      time.Time `json:"editedAt"`
	Viewer        struct {
		Like   string `json:"like"`
		Repost string `json:"repost"`
	} `json:"viewer"`
}

type profile struct {
	DID            string `json:"did"`
	Handle         string `json:"handle"`
	DisplayName    string `json:"displayName"`
	Avatar         string `json:"avatar"`
	FollowersCount *int64 `json:"followersCount"`
	FollowsCount   *int64 `json:"followsCount"`
	PostsCount     *int64 `json:"postsCount"`
	Viewer         struct {
		Following string `json:"following"`
	} `json:"viewer"`
}

func (p profile) person() social.Person {
	return social.Person{ID: p.DID, Name: p.DisplayName, Username: p.Handle, Avatar: p.Avatar, URL: "https://bsky.app/profile/" + p.Handle}
}

func profileOf(ctx context.Context, a *social.Account, actor string) (profile, error) {
	var p profile
	err := get(ctx, a, "app.bsky.actor.getProfile", url.Values{"actor": {actor}}, &p)
	return p, err
}

// getPosts reads posts by address, 25 at a time, which is the most the API
// takes. Deleted posts are missing from the answer.
func getPosts(ctx context.Context, a *social.Account, uris []string) ([]postView, error) {
	var all []postView
	for len(uris) > 0 {
		n := min(len(uris), 25)
		var out struct {
			Posts []postView `json:"posts"`
		}
		if err := get(ctx, a, "app.bsky.feed.getPosts", url.Values{"uris": uris[:n]}, &out); err != nil {
			return nil, err
		}
		all, uris = append(all, out.Posts...), uris[n:]
	}
	return all, nil
}

// findPost reads the post a person pointed at with a link or an address.
func findPost(ctx context.Context, a *social.Account, target string) (*postView, error) {
	uri, err := postURI(ctx, a, target)
	if err != nil {
		return nil, err
	}
	posts, err := getPosts(ctx, a, []string{uri})
	if err != nil {
		return nil, err
	}
	if len(posts) == 0 {
		return nil, social.Errf(social.Invalid, "That Bluesky post does not exist or was deleted.")
	}
	return &posts[0], nil
}

// postURI turns https://bsky.app/profile/{handle}/post/{key} into an at:// one.
func postURI(ctx context.Context, a *social.Account, target string) (string, error) {
	target = strings.TrimSpace(target)
	if strings.HasPrefix(target, "at://") {
		return target, nil
	}
	u, err := url.Parse(target)
	if err != nil || u.Host == "" {
		return "", social.Errf(social.Invalid, "%q is not a link to a Bluesky post.", target)
	}
	p := strings.Split(strings.Trim(u.Path, "/"), "/")
	if len(p) < 4 || p[0] != "profile" || p[2] != "post" {
		return "", social.Errf(social.Invalid, "%q is not a link to a Bluesky post.", target)
	}
	did, err := actorDID(ctx, a, p[1])
	if err != nil {
		return "", err
	}
	return "at://" + did + "/" + postType + "/" + p[3], nil
}

func actorDID(ctx context.Context, a *social.Account, actor string) (string, error) {
	actor = strings.TrimPrefix(strings.TrimSpace(actor), "https://bsky.app/profile/")
	actor = strings.Trim(strings.TrimPrefix(actor, "@"), "/")
	if strings.HasPrefix(actor, "did:") {
		return actor, nil
	}
	return resolveHandle(ctx, a.Meta["pds"], a.Token.Access, actor)
}

func webURL(a *social.Account, uri string) string {
	_, _, rkey := splitURI(uri)
	who := a.Username
	if who == "" {
		who = a.ExternalID
	}
	return "https://bsky.app/profile/" + who + "/post/" + rkey
}

// rawGet fetches a record as it is stored, so it can be written back with only
// some fields changed.
func rawGet(ctx context.Context, a *social.Account, uri string, value any) (cid string, err error) {
	did, collection, rkey := splitURI(uri)
	out := struct {
		CID   string `json:"cid"`
		Value any    `json:"value"`
	}{Value: value}
	err = get(ctx, a, "com.atproto.repo.getRecord", url.Values{"repo": {did}, "collection": {collection}, "rkey": {rkey}}, &out)
	return out.CID, err
}

func notFound(err error) bool {
	e, ok := err.(*social.Error)
	return ok && (e.Code == "RecordNotFound" || e.Status == http.StatusNotFound)
}
