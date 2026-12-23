package bluesky

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/medpar/vocero/internal/social"
)

// Comments reads replies, mentions and quotes from the notification feed.
func (provider) Comments(ctx context.Context, a *social.Account, q social.CommentQuery) ([]social.Comment, error) {
	var out []social.Comment
	query := url.Values{"limit": {"100"}, "reasons": {"reply", "mention", "quote"}}
	for range 10 {
		var page struct {
			Cursor        string `json:"cursor"`
			Notifications []struct {
				ref
				Author        profile   `json:"author"`
				Reason        string    `json:"reason"`
				ReasonSubject string    `json:"reasonSubject"`
				IndexedAt     time.Time `json:"indexedAt"`
				Record        struct {
					Text  string    `json:"text"`
					Reply *replyRef `json:"reply"`
				} `json:"record"`
			} `json:"notifications"`
		}
		if err := get(ctx, a, "app.bsky.notification.listNotifications", query, &page); err != nil {
			return nil, err
		}
		for _, n := range page.Notifications {
			if !n.IndexedAt.After(q.Since) {
				return out, nil // newest first, so the rest is known
			}
			_, _, rkey := splitURI(n.URI)
			c := social.Comment{
				ID: n.URI, PostID: n.URI, Text: n.Record.Text, Author: n.Author.person(), At: n.IndexedAt,
				Mention: n.Reason != "reply",
				URL:     "https://bsky.app/profile/" + n.Author.Handle + "/post/" + rkey,
				Extra:   map[string]string{"cid": n.CID},
			}
			if r := n.Record.Reply; r != nil {
				c.PostID = r.Root.URI
				c.Extra["root_uri"], c.Extra["root_cid"] = r.Root.URI, r.Root.CID
				if r.Parent.URI != r.Root.URI {
					c.ParentID = r.Parent.URI
				}
			}
			if did, _, _ := splitURI(c.PostID); did != a.ExternalID && n.ReasonSubject != "" && n.Reason != "mention" {
				c.PostID = n.ReasonSubject // our post inside someone else's thread, or the one quoted
			}
			out = append(out, c)
		}
		if page.Cursor == "" || len(page.Notifications) == 0 {
			break
		}
		query.Set("cursor", page.Cursor)
	}
	return out, nil
}

// Reply answers a comment. Bluesky needs the post answered and the first post
// of its thread.
func (provider) Reply(ctx context.Context, a *social.Account, c social.Comment, text string) (*social.Comment, error) {
	parent := ref{c.ID, c.Extra["cid"]}
	root := ref{c.Extra["root_uri"], c.Extra["root_cid"]}
	if parent.URI == "" || parent.CID == "" {
		v, err := findPost(ctx, a, first(c.ID, c.PostID))
		if err != nil {
			return nil, err
		}
		parent, root = v.ref, ref{}
		if v.Record.Reply != nil {
			root = v.Record.Reply.Root
		}
	}
	if root.URI == "" {
		root = parent
	}
	marks, err := facets(ctx, a, text)
	if err != nil {
		return nil, err
	}
	at := time.Now()
	r, err := createRecord(ctx, a, postType, postRecord{
		Type: postType, Text: text, Facets: marks, Reply: &replyRef{Root: root, Parent: parent}, CreatedAt: stamp(at),
	})
	if err != nil {
		return nil, err
	}
	return &social.Comment{
		ID: r.URI, PostID: root.URI, ParentID: c.ID, Text: text, At: at, Mine: true, URL: webURL(a, r.URI),
		Author: social.Person{ID: a.ExternalID, Name: a.Name, Username: a.Username, Avatar: a.Avatar, URL: a.URL},
		Extra:  map[string]string{"cid": r.CID, "root_uri": root.URI, "root_cid": root.CID},
	}, nil
}

// LikeComment likes a reply or takes the like back.
func (p provider) LikeComment(ctx context.Context, a *social.Account, c social.Comment, like bool) error {
	action := social.Unlike
	if like {
		action = social.Like
	}
	return p.Engage(ctx, a, action, c.ID)
}

// DeleteComment removes a reply this account wrote.
func (provider) DeleteComment(ctx context.Context, a *social.Account, c social.Comment) error {
	if did, _, _ := splitURI(c.ID); did != a.ExternalID {
		return social.Errf(social.Unsupported, "Bluesky only lets people delete their own replies.").WithFix("Hide the reply instead.")
	}
	return deleteRecord(ctx, a, c.ID)
}

// HideComment moves a reply behind "hidden replies" for everyone. The list of
// hidden replies lives in the threadgate of the account's own post.
func (provider) HideComment(ctx context.Context, a *social.Account, c social.Comment, hidden bool) error {
	root := first(c.Extra["root_uri"], c.PostID)
	did, _, rkey := splitURI(root)
	if did != a.ExternalID {
		return social.Errf(social.Unsupported, "Bluesky only lets people hide replies in threads they started.")
	}
	const gate = "app.bsky.feed.threadgate"
	rec := map[string]json.RawMessage{}
	cid, err := rawGet(ctx, a, "at://"+did+"/"+gate+"/"+rkey, &rec)
	if err != nil && !notFound(err) {
		return err
	}
	var list []string
	json.Unmarshal(rec["hiddenReplies"], &list)
	kept := []string{}
	for _, u := range list {
		if u != c.ID {
			kept = append(kept, u)
		}
	}
	if hidden {
		if len(kept) >= 300 {
			return social.Errf(social.Invalid, "Bluesky lets you hide up to 300 replies per post.")
		}
		kept = append(kept, c.ID)
	}
	next := map[string]any{"$type": gate, "post": root, "createdAt": now()}
	for k, v := range rec {
		next[k] = v
	}
	next["hiddenReplies"] = kept
	_, err = putRecord(ctx, a, gate, rkey, next, cid)
	return err
}

// chat calls the message service through the account's server.
func chat(ctx context.Context, a *social.Account, r social.Request, method string, out any) error {
	r.URL, r.Bearer = xrpc(a, "chat.bsky.convo."+method), a.Token.Access
	r.Header = map[string]string{"atproto-proxy": chatProxy}
	_, err := social.Call(ctx, r, out, readChatError)
	return err
}

// readChatError keeps an app password without message access from looking like
// a dead session: everything else on the account still works.
func readChatError(r *social.Response, e *social.Error) {
	message := strings.ToLower(string(r.Body))
	if strings.Contains(message, "bad token method") || strings.Contains(message, "bad token scope") || strings.Contains(message, "insufficient access") {
		e.Kind, e.Code = social.Unsupported, "InvalidToken"
		e.Message = "This app password cannot read direct messages."
		e.Fix = "Create an app password with \"Allow access to your direct messages\" ticked and reconnect the account."
		return
	}
	readError(r, e)
	switch e.Code {
	case "MessagesDisabled", "NotFollowedBySender":
		e.Kind, e.Message, e.Fix = social.Invalid, "This person does not accept messages from you on Bluesky.", ""
	case "BlockedActor", "BlockedSubject":
		e.Kind, e.Message, e.Fix = social.Invalid, "One of you has blocked the other on Bluesky.", ""
	case "ConvoLocked":
		e.Kind, e.Message, e.Fix = social.Invalid, "This conversation is locked.", ""
	}
}

type message struct {
	Type   string `json:"$type"`
	ID     string `json:"id"`
	Text   string `json:"text"`
	Sender struct {
		DID string `json:"did"`
	} `json:"sender"`
	SentAt time.Time `json:"sentAt"`
}

type convo struct {
	ID          string    `json:"id"`
	Members     []profile `json:"members"`
	LastMessage *message  `json:"lastMessage"`
	Kind        struct {
		Name string `json:"name"` // groups only
	} `json:"kind"`
}

func (provider) Conversations(ctx context.Context, a *social.Account, since time.Time) ([]social.Conversation, error) {
	var out []social.Conversation
	query := url.Values{"limit": {"100"}}
	for range 5 {
		var page struct {
			Cursor string  `json:"cursor"`
			Convos []convo `json:"convos"`
		}
		if err := chat(ctx, a, social.Request{Query: query}, "listConvos", &page); err != nil {
			return nil, err
		}
		for _, c := range page.Convos {
			if c.LastMessage == nil || !c.LastMessage.SentAt.After(since) {
				continue
			}
			v := social.Conversation{ID: c.ID, At: c.LastMessage.SentAt}
			if c.Kind.Name != "" {
				v.Person = social.Person{ID: c.ID, Name: c.Kind.Name}
			} else {
				for _, m := range c.Members {
					if m.DID != a.ExternalID {
						v.Person = m.person()
					}
				}
			}
			out = append(out, v)
		}
		if page.Cursor == "" {
			break
		}
		query.Set("cursor", page.Cursor)
	}
	return out, nil
}

func (provider) Messages(ctx context.Context, a *social.Account, c social.Conversation, since time.Time) ([]social.Message, error) {
	var out []social.Message
	query := url.Values{"limit": {"100"}, "convoId": {c.ID}}
	for range 5 {
		var page struct {
			Cursor   string    `json:"cursor"`
			Messages []message `json:"messages"`
			People   []profile `json:"relatedProfiles"`
		}
		if err := chat(ctx, a, social.Request{Query: query}, "getMessages", &page); err != nil {
			return nil, err
		}
		people := map[string]social.Person{c.Person.ID: c.Person}
		for _, p := range page.People {
			people[p.DID] = p.person()
		}
		for _, m := range page.Messages {
			if !m.SentAt.After(since) {
				return out, nil // newest first
			}
			if m.Type != "" && !strings.HasSuffix(m.Type, "#messageView") {
				continue // deleted, or a note such as "Anna joined"
			}
			from, ok := people[m.Sender.DID]
			if !ok {
				from = social.Person{ID: m.Sender.DID}
			}
			out = append(out, social.Message{
				ID: m.ID, ConversationID: c.ID, Text: m.Text, From: from, Mine: m.Sender.DID == a.ExternalID, At: m.SentAt,
			})
		}
		if page.Cursor == "" {
			break
		}
		query.Set("cursor", page.Cursor)
	}
	return out, nil
}

func (provider) Send(ctx context.Context, a *social.Account, c social.Conversation, text string, media []social.Media) (*social.Message, error) {
	if len(media) > 0 {
		return nil, social.Errf(social.Unsupported, "Bluesky messages cannot carry files.").WithFix("Send a link instead.")
	}
	if social.Count(text, social.Graphemes) > 1000 {
		return nil, social.Errf(social.Invalid, "A Bluesky message can have up to 1000 characters.")
	}
	marks, err := facets(ctx, a, text)
	if err != nil {
		return nil, err
	}
	in := map[string]any{"text": text}
	if len(marks) > 0 {
		in["facets"] = marks
	}
	var m message
	r := social.Request{Method: http.MethodPost, JSON: map[string]any{"convoId": c.ID, "message": in}, Publishes: true}
	if err := chat(ctx, a, r, "sendMessage", &m); err != nil {
		return nil, err
	}
	me := social.Person{ID: a.ExternalID, Name: a.Name, Username: a.Username, Avatar: a.Avatar, URL: a.URL}
	return &social.Message{ID: m.ID, ConversationID: c.ID, Text: text, From: me, Mine: true, At: m.SentAt}, nil
}

// PrivateReply opens the conversation with the author of a comment and writes
// there.
func (p provider) PrivateReply(ctx context.Context, a *social.Account, c social.Comment, text string) (*social.Message, error) {
	var out struct {
		Convo convo `json:"convo"`
	}
	r := social.Request{Query: url.Values{"members": {c.Author.ID}}}
	if err := chat(ctx, a, r, "getConvoForMembers", &out); err != nil {
		return nil, err
	}
	return p.Send(ctx, a, social.Conversation{ID: out.Convo.ID, Person: c.Author}, text, nil)
}
