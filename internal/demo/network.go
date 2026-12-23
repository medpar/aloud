// Package demo runs Vocero with sample data on simulated networks, so people
// can look around before they connect anything. Nothing leaves the machine.
package demo

import (
	"context"
	"hash/fnv"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/medpar/vocero/internal/social"
	"github.com/medpar/vocero/internal/store"
)

// network behaves like a real one from the outside: same name, limits and
// options, but publishing only waits a moment.
type network struct{ info social.Info }

var world struct {
	sync.Mutex
	posts   []sent
	threads map[string][]talk // by account handle
}

type sent struct {
	platform, id string
	at           time.Time
	answered     bool
}

type talk struct {
	comment *social.Comment
	conv    social.Conversation
	msgs    []social.Message
}

// Simulate replaces every network with a simulated one.
func Simulate() {
	for _, in := range social.All() {
		if len(in.App) > 0 {
			in.Connect = nil // another way in than the main one
		}
		in.App, in.Setup, in.Callback = nil, nil, false
		social.Register(network{in})
	}
}

// Info implements social.Provider.
func (n network) Info() social.Info { return n.info }

// Publish implements social.Provider.
func (n network) Publish(ctx context.Context, a *social.Account, p *social.Post) (*social.Published, error) {
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-time.After(time.Duration(600+len(p.Text)*4) * time.Millisecond):
	}
	if strings.Contains(strings.ToLower(p.Text), "fail") {
		return nil, social.Errf(social.Invalid, "The demo refuses posts that contain the word fail.").WithFix("Remove the word and try again.")
	}
	id := store.ID("demo")
	world.Lock()
	world.posts = append(world.posts, sent{n.info.ID, id, time.Now(), false})
	world.Unlock()
	return &social.Published{ID: id, URL: link(n.info.ID, a.Username, id)}, nil
}

func link(platform, user, id string) string {
	return "https://example.com/" + platform + "/" + user + "/" + id
}

// Login implements social.Credentials.
func (n network) Login(_ context.Context, fields map[string]string) ([]social.Account, error) {
	name := "demo"
	for _, k := range []string{"username", "handle", "identifier", "chat", "server"} {
		if v := strings.Trim(fields[k], "@ "); v != "" {
			name = v
		}
	}
	return []social.Account{account(name)}, nil
}

func account(name string) social.Account {
	return social.Account{ExternalID: name, Username: name, Name: name, Token: social.Token{Access: "demo"}}
}

// AuthURL implements social.OAuth: the consent screen says yes at once.
func (n network) AuthURL(_ context.Context, r social.AuthRequest) (string, error) {
	return r.Redirect + "?" + url.Values{"state": {r.State}, "code": {"demo"}}.Encode(), nil
}

// Exchange implements social.OAuth.
func (n network) Exchange(context.Context, social.AuthRequest, url.Values) ([]social.Account, error) {
	if n.info.ID == "facebook" {
		return []social.Account{account("lumenbikes.shop"), account("lumenbikes.club")}, nil
	}
	return []social.Account{account("new.account")}, nil
}

// Delete implements social.Deleter.
func (network) Delete(context.Context, *social.Account, string) error { return nil }

// Edit implements social.Editor.
func (network) Edit(context.Context, *social.Account, string, string) error { return nil }

// Choices implements social.Chooser.
func (network) Choices(context.Context, *social.Account, string, string) ([]social.Choice, error) {
	return []social.Choice{{Value: "1", Label: "Workshop"}, {Value: "2", Label: "City rides"}, {Value: "3", Label: "New arrivals"}}, nil
}

var people = []social.Person{
	{ID: "p1", Name: "Noor Haddad", Username: "noor.rides"}, {ID: "p2", Name: "Jonas Weber", Username: "jonasweber"},
	{ID: "p3", Name: "Mia Lindqvist", Username: "mialindq"}, {ID: "p4", Name: "Tomás Ferreira", Username: "tomasfer"},
	{ID: "p5", Name: "Priya Nair", Username: "priyacycles"}, {ID: "p6", Name: "Eli Carter", Username: "elic"},
}

var remarks = []string{"This made my morning.", "Is the shop open on Sunday?", "Finally. Been waiting for this one.", "How much is shipping to Lisbon?"}

// Comments implements social.Commenter. New posts get a comment after a while.
func (n network) Comments(_ context.Context, a *social.Account, _ social.CommentQuery) ([]social.Comment, error) {
	world.Lock()
	defer world.Unlock()
	var out []social.Comment
	for _, t := range world.threads[n.info.ID+"/"+a.Username] {
		if t.comment != nil {
			out = append(out, *t.comment)
		}
	}
	for i := range world.posts {
		p := &world.posts[i]
		if p.platform != n.info.ID || p.answered || time.Since(p.at) < 20*time.Second {
			continue
		}
		p.answered = true
		h := fnv.New32a()
		h.Write([]byte(p.id))
		k := int(h.Sum32() % 1000)
		out = append(out, social.Comment{ID: "c" + p.id, PostID: p.id, Text: remarks[k%len(remarks)], Author: people[k%len(people)], At: time.Now()})
	}
	return out, nil
}

// Reply implements social.Commenter.
func (network) Reply(_ context.Context, a *social.Account, c social.Comment, text string) (*social.Comment, error) {
	return &social.Comment{ID: store.ID("c"), PostID: c.PostID, ParentID: c.ID, Text: text, Mine: true, Author: social.Person{Username: a.Username}, At: time.Now()}, nil
}

// HideComment implements social.CommentHider.
func (network) HideComment(context.Context, *social.Account, social.Comment, bool) error { return nil }

// LikeComment implements social.CommentLiker.
func (network) LikeComment(context.Context, *social.Account, social.Comment, bool) error { return nil }

// DeleteComment implements social.CommentDeleter.
func (network) DeleteComment(context.Context, *social.Account, social.Comment) error { return nil }

// PrivateReply implements social.PrivateReplier.
func (network) PrivateReply(_ context.Context, _ *social.Account, c social.Comment, text string) (*social.Message, error) {
	return &social.Message{ID: store.ID("m"), ConversationID: "dm" + c.Author.ID, Text: text, Mine: true, At: time.Now()}, nil
}

// Conversations implements social.Messenger.
func (n network) Conversations(_ context.Context, a *social.Account, _ time.Time) ([]social.Conversation, error) {
	world.Lock()
	defer world.Unlock()
	var out []social.Conversation
	for _, t := range world.threads[n.info.ID+"/"+a.Username] {
		if t.comment == nil {
			out = append(out, t.conv)
		}
	}
	return out, nil
}

// Messages implements social.Messenger.
func (n network) Messages(_ context.Context, a *social.Account, c social.Conversation, _ time.Time) ([]social.Message, error) {
	world.Lock()
	defer world.Unlock()
	for _, t := range world.threads[n.info.ID+"/"+a.Username] {
		if t.conv.ID == c.ID && t.comment == nil {
			return t.msgs, nil
		}
	}
	return nil, nil
}

// Send implements social.Messenger.
func (network) Send(_ context.Context, _ *social.Account, c social.Conversation, text string, _ []social.Media) (*social.Message, error) {
	return &social.Message{ID: store.ID("m"), ConversationID: c.ID, Text: text, Mine: true, At: time.Now()}, nil
}

// Actions implements social.Engager.
func (network) Actions() []string { return []string{social.Like, social.Repost, social.Follow} }

// Engage implements social.Engager.
func (network) Engage(context.Context, *social.Account, string, string) error { return nil }

// Cost implements social.Coster with the prices of X.
func (n network) Cost(_ *social.Account, p *social.Post) (float64, string) {
	if n.info.ID != "x" {
		return 0, ""
	}
	if social.HasLink(p.Text) {
		return 0.20, "It has a link. Without one it would cost $0.015."
	}
	if len(p.Thread) == 0 {
		return 0.015, ""
	}
	return 0.015 * float64(1+len(p.Thread)), "Every post of the thread costs $0.015."
}
