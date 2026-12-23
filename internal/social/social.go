// Package social defines what Vocero needs from a social network, and the
// helpers every adapter shares. An adapter implements Provider plus whichever
// optional interfaces the network's API really supports. The rest of the
// program discovers support with type assertions, so a missing capability is
// simply absent instead of a stub that fails at runtime.
package social

import (
	"context"
	"net/http"
	"net/url"
	"sort"
	"time"
)

// Provider is the minimum every network implements.
type Provider interface {
	Info() Info
	// Publish sends one post. It must call p.Save after every step that has a
	// public side effect, and skip steps already present in p.State, so a
	// publish interrupted by a restart resumes instead of posting twice.
	Publish(ctx context.Context, a *Account, p *Post) (*Published, error)
}

// Info describes a network to the API, the UI, the CLI and AI agents.
type Info struct {
	ID       string   `json:"id"`
	Name     string   `json:"name"`
	Auth     string   `json:"auth"`              // "oauth" or "credentials"
	Connect  []Field  `json:"connect,omitempty"` // asked when connecting with credentials
	App      []Field  `json:"app,omitempty"`     // developer app settings an admin enters once
	Limits   Limits   `json:"limits"`
	Options  []Field  `json:"options,omitempty"` // per-post options, keys of Post.Options
	Features []string `json:"features"`          // filled by Describe; adapters leave it empty
	Setup    []string `json:"setup,omitempty"`   // how to get credentials, one step per line
	SetupURL string   `json:"setupUrl,omitempty"`
	Notes    []string `json:"notes,omitempty"` // facts a user must know (cost, audits, quotas)
	// Callback is true when the network must be able to reach this server over
	// public HTTPS (it downloads media by URL or delivers webhooks).
	Callback bool `json:"needsPublicUrl,omitempty"`
	// Every is the shortest pause between two reads of the same account, for
	// networks whose small daily quota publishing needs too. Each read then
	// covers few posts. Zero lets the core decide.
	Every time.Duration `json:"-"`
	// Keep is how long the network lets others' comments, messages and names
	// be stored. Zero means no limit.
	Keep time.Duration `json:"-"`
}

// Limits are checked before anything is scheduled.
type Limits struct {
	Text          int      `json:"text"`     // 0 = no limit
	TextUnit      string   `json:"textUnit"` // see Count
	Title         int      `json:"title,omitempty"`
	FirstComment  int      `json:"firstComment,omitempty"` // 0 = same as Text
	Images        int      `json:"images"`                 // most images in one post
	Videos        int      `json:"videos"`
	Documents     int      `json:"documents,omitempty"`
	DocumentBytes int64    `json:"documentBytes,omitempty"`
	MaxMedia      int      `json:"maxMedia,omitempty"` // most items in total, when mixed
	Mixed         bool     `json:"mixed"`              // images and videos together
	NeedsMedia    bool     `json:"needsMedia,omitempty"`
	NeedsVideo    bool     `json:"needsVideo,omitempty"`
	ImageTypes    []string `json:"imageTypes,omitempty"` // mime types accepted as is
	VideoTypes    []string `json:"videoTypes,omitempty"`
	ImageBytes    int64    `json:"imageBytes,omitempty"`
	ImagePixels   int      `json:"imagePixels,omitempty"`    // longest side; larger images are resized
	ImageShort    int      `json:"imageShortSide,omitempty"` // shortest side, for networks that say "1080p"
	VideoBytes    int64    `json:"videoBytes,omitempty"`
	MinVideoSecs  float64  `json:"minVideoSeconds,omitempty"`
	MaxVideoSecs  float64  `json:"maxVideoSeconds,omitempty"`
	MinAspect     float64  `json:"minAspect,omitempty"` // width / height
	MaxAspect     float64  `json:"maxAspect,omitempty"`
	Thread        int      `json:"thread,omitempty"` // most posts in a thread, 0 = unsupported
}

// Field is one input: a credential, an app setting or a post option.
type Field struct {
	Key      string   `json:"key"`
	Label    string   `json:"label"`
	Type     string   `json:"type"` // string, text, secret, bool, number, select, strings, choice
	Help     string   `json:"help,omitempty"`
	Required bool     `json:"required,omitempty"`
	Default  any      `json:"default,omitempty"`
	Values   []Choice `json:"values,omitempty"` // for select
	Max      int      `json:"max,omitempty"`    // characters or items
	// Type "choice" is loaded from the network with Chooser.Choices(Key).
}

// Choice is one value of a select or choice field.
type Choice struct {
	Value string `json:"value"`
	Label string `json:"label"`
}

// Account is a connected account with its secrets decrypted.
type Account struct {
	ID         string
	Platform   string
	ExternalID string
	Username   string
	Name       string
	Avatar     string
	URL        string
	Token      Token
	Meta       map[string]string // adapter-private, not secret (page id, server URL, "via")
	App        map[string]string // developer app settings, by Field.Key of Info.App
	Bill       func(what string, usd float64)
}

// Charge records what a call outside of Publish cost, on networks that charge.
// The same thing is only counted once, so name reads after what was read and
// the day, if the network does not charge twice for it on one day.
func (a *Account) Charge(what string, usd float64) {
	if a.Bill != nil {
		a.Bill(what, usd)
	}
}

// Token holds an account's secrets. Everything here is encrypted at rest.
type Token struct {
	Access    string            `json:"access,omitempty"`
	Refresh   string            `json:"refresh,omitempty"`
	ExpiresAt time.Time         `json:"expiresAt,omitzero"`
	Scopes    []string          `json:"scopes,omitempty"`
	Extra     map[string]string `json:"extra,omitempty"`
}

// Media kinds.
const (
	Image    = "image"
	Video    = "video"
	Document = "document"
)

// Media is one file on local disk, already converted to what Limits ask for.
type Media struct {
	ID       string
	Kind     string // Image, Video or Document
	Path     string
	Name     string // original file name
	Mime     string
	Size     int64
	Width    int
	Height   int
	Seconds  float64
	Alt      string
	URL      string // public signed HTTPS URL, valid for 24 hours; empty when the server has no public address
	Cover    string // path of a cover image for a video, may be empty
	CoverURL string
}

// Post is what gets published to one account.
type Post struct {
	ID           string // Vocero's target id, stable across retries: use it for idempotency keys
	Text         string
	Media        []Media
	Thread       []ThreadItem // posts after the first one
	FirstComment string
	Options      Options
	State        map[string]string // what earlier attempts saved
	Save         func(key, value string) error
}

// ThreadItem is one follow-up post of a thread.
type ThreadItem struct {
	Text  string
	Media []Media
}

// Published is the result of a publish.
type Published struct {
	ID       string   // the network's id, used later for metrics, comments and deletion
	URL      string   // public link, may be empty when the network does not give one
	Warnings []string // things that did not work but did not stop the post, in plain words
}

// Person is someone on a network.
type Person struct {
	ID       string `json:"id"`
	Name     string `json:"name,omitempty"`
	Username string `json:"username,omitempty"`
	Avatar   string `json:"avatar,omitempty"`
	URL      string `json:"url,omitempty"`
}

// Comment is a public comment, reply or mention.
type Comment struct {
	ID       string
	PostID   string // network id of the post it belongs to
	ParentID string // comment it answers, empty at top level
	Text     string
	Author   Person
	At       time.Time
	Likes    int
	Hidden   bool
	Mine     bool // written by the connected account
	Mention  bool // a mention outside the account's own posts
	URL      string
	Extra    map[string]string // ids the adapter needs to answer (cid, root, ...)
}

// Conversation is a private message thread.
type Conversation struct {
	ID     string
	Person Person
	At     time.Time
	// Until is when the network stops accepting a free reply. Zero = no limit.
	Until time.Time
	Extra map[string]string
}

// Message is one private message.
type Message struct {
	ID             string
	ConversationID string
	Text           string
	From           Person
	Mine           bool
	At             time.Time
	Attachments    []Attachment
}

// Attachment is a file on a message.
type Attachment struct {
	Kind string `json:"kind"`
	URL  string `json:"url"`
}

// Review is a business review.
type Review struct {
	ID     string
	Author Person
	Rating int // 1 to 5, 0 when the network has no stars
	Text   string
	At     time.Time
	Reply  string
	URL    string
}

// Metric names. A network that does not report a metric leaves it out of the
// map: "not reported" and zero are different things.
const (
	Impressions = "impressions"
	Reach       = "reach"
	Views       = "views"
	Likes       = "likes"
	Comments    = "comments"
	Shares      = "shares"
	Saves       = "saves"
	Clicks      = "clicks"
	Followers   = "followers"
	Following   = "following"
	Posts       = "posts"
)

// Metrics maps a metric name to its value.
type Metrics map[string]int64

// ExternalPost is a post read back from the network.
type ExternalPost struct {
	ID    string
	URL   string
	Text  string
	Image string // thumbnail URL
	At    time.Time
	Stats Metrics // when the listing already includes them
}

// AuthRequest carries everything an OAuth flow needs.
type AuthRequest struct {
	App      map[string]string
	Redirect string
	State    string
	Verifier string            // PKCE code verifier, always set
	Params   map[string]string // extra input from the connect form (server URL, login type)
}

// Checker finds what the network would refuse and Limits cannot express, such
// as a poll with one answer. It runs while the post is being written, so it
// must not use the network or the account's token.
type Checker interface {
	Check(a *Account, p *Post) error
}

// OAuth is implemented by networks connected through a consent screen.
type OAuth interface {
	AuthURL(ctx context.Context, r AuthRequest) (string, error)
	// Exchange returns every account the grant gives access to. When there is
	// more than one (Facebook Pages, LinkedIn organizations) the user picks.
	Exchange(ctx context.Context, r AuthRequest, callback url.Values) ([]Account, error)
}

// Credentials is implemented by networks connected with keys or passwords.
type Credentials interface {
	Login(ctx context.Context, fields map[string]string) ([]Account, error)
}

// Refresher renews a token. The core calls it before the token expires.
type Refresher interface {
	Refresh(ctx context.Context, a *Account) (Token, error)
}

// Deleter removes a published post.
type Deleter interface {
	Delete(ctx context.Context, a *Account, postID string) error
}

// Editor changes the text of a published post.
type Editor interface {
	Edit(ctx context.Context, a *Account, postID, text string) error
}

// Chooser lists values for "choice" fields: boards, channels, playlists.
type Chooser interface {
	Choices(ctx context.Context, a *Account, field, query string) ([]Choice, error)
}

// CommentQuery narrows a comment read. Networks with account-level feeds use
// Since; networks that only list by post use PostIDs.
type CommentQuery struct {
	PostIDs []string
	Since   time.Time
}

// Commenter reads and answers public comments.
type Commenter interface {
	Comments(ctx context.Context, a *Account, q CommentQuery) ([]Comment, error)
	// Reply answers c. With c.ID empty it comments on the post c.PostID.
	Reply(ctx context.Context, a *Account, c Comment, text string) (*Comment, error)
}

// CommentHider hides a comment from everyone except its author.
type CommentHider interface {
	HideComment(ctx context.Context, a *Account, c Comment, hidden bool) error
}

// CommentLiker likes a comment as the account.
type CommentLiker interface {
	LikeComment(ctx context.Context, a *Account, c Comment, like bool) error
}

// CommentDeleter deletes a comment.
type CommentDeleter interface {
	DeleteComment(ctx context.Context, a *Account, c Comment) error
}

// PrivateReplier answers a public comment with a private message.
type PrivateReplier interface {
	PrivateReply(ctx context.Context, a *Account, c Comment, text string) (*Message, error)
}

// Messenger reads and sends private messages.
type Messenger interface {
	Conversations(ctx context.Context, a *Account, since time.Time) ([]Conversation, error)
	Messages(ctx context.Context, a *Account, c Conversation, since time.Time) ([]Message, error)
	Send(ctx context.Context, a *Account, c Conversation, text string, media []Media) (*Message, error)
}

// Reviewer reads and answers business reviews.
type Reviewer interface {
	Reviews(ctx context.Context, a *Account, since time.Time) ([]Review, error)
	ReplyReview(ctx context.Context, a *Account, reviewID, text string) error
}

// PostAnalyst reads metrics of posts, keyed by the network's post id.
type PostAnalyst interface {
	PostMetrics(ctx context.Context, a *Account, ids []string) (map[string]Metrics, error)
}

// AccountAnalyst reads account totals: followers and whatever else exists.
type AccountAnalyst interface {
	AccountMetrics(ctx context.Context, a *Account) (Metrics, error)
}

// PostLister reads recent posts, including those made outside Vocero.
type PostLister interface {
	RecentPosts(ctx context.Context, a *Account, since time.Time, limit int) ([]ExternalPost, error)
}

// Engagement actions.
const (
	Like       = "like"
	Unlike     = "unlike"
	Repost     = "repost"
	Unrepost   = "unrepost"
	Bookmark   = "bookmark"
	Unbookmark = "unbookmark"
	Follow     = "follow"
	Unfollow   = "unfollow"
)

// Engager acts on other people's posts and profiles. target is a post URL or
// id, or a username for follow and unfollow.
type Engager interface {
	Actions() []string
	Engage(ctx context.Context, a *Account, action, target string) error
}

// Coster prices a publish in US dollars before it happens. Only networks that
// charge for their API implement it.
type Coster interface {
	Cost(a *Account, p *Post) (usd float64, why string)
}

// InboundEvent is one thing a network told us through a webhook. Exactly one
// of Comment, Message and Review is set.
type InboundEvent struct {
	AccountExternalID string
	Comment           *Comment
	Conversation      *Conversation // set together with Message
	Message           *Message
	Review            *Review
}

// Webhooker receives events the network pushes to /hooks/{platform}.
type Webhooker interface {
	// Challenge answers the network's subscription handshake. handled is false
	// when the request is a normal delivery.
	Challenge(r *http.Request, body []byte, app map[string]string) (status int, reply []byte, handled bool)
	// Receive verifies the signature and decodes a delivery.
	Receive(r *http.Request, body []byte, app map[string]string) ([]InboundEvent, error)
}

// Subscriber turns on webhook delivery for one account after it connects.
type Subscriber interface {
	Subscribe(ctx context.Context, a *Account, callbackURL string) error
}

var registry = map[string]Provider{}

// Register adds an adapter. Adapters call it from init.
func Register(p Provider) { registry[p.Info().ID] = p }

// Get returns an adapter, or nil.
func Get(id string) Provider { return registry[id] }

// All returns every adapter's Info in display order.
func All() []Info {
	out := make([]Info, 0, len(registry))
	for _, p := range registry {
		out = append(out, Describe(p))
	}
	sort.Slice(out, func(i, j int) bool { return rank(out[i].ID) < rank(out[j].ID) })
	return out
}

var order = []string{"x", "instagram", "facebook", "threads", "linkedin", "tiktok", "youtube", "pinterest",
	"bluesky", "mastodon", "googlebusiness", "telegram", "discord", "slack"}

func rank(id string) string {
	for i, o := range order {
		if o == id {
			return string(rune('a' + i))
		}
	}
	return "z" + id
}

// Describe returns p.Info with Features filled from what p implements.
func Describe(p Provider) Info {
	in := p.Info()
	if len(in.Features) > 0 {
		return in
	}
	f := []string{"publish"}
	add := func(ok bool, name string) {
		if ok {
			f = append(f, name)
		}
	}
	add(in.Limits.Thread > 0, "thread")
	_, ok := p.(Deleter)
	add(ok, "delete")
	_, ok = p.(Editor)
	add(ok, "edit")
	_, ok = p.(Commenter)
	add(ok, "comments")
	_, ok = p.(CommentHider)
	add(ok, "hide_comment")
	_, ok = p.(CommentLiker)
	add(ok, "like_comment")
	_, ok = p.(CommentDeleter)
	add(ok, "delete_comment")
	_, ok = p.(PrivateReplier)
	add(ok, "private_reply")
	_, ok = p.(Messenger)
	add(ok, "messages")
	_, ok = p.(Reviewer)
	add(ok, "reviews")
	_, ok = p.(PostAnalyst)
	add(ok, "post_metrics")
	_, ok = p.(AccountAnalyst)
	add(ok, "account_metrics")
	_, ok = p.(PostLister)
	add(ok, "import_posts")
	_, ok = p.(Engager)
	add(ok, "engage")
	_, ok = p.(Webhooker)
	add(ok, "realtime")
	in.Features = f
	return in
}
