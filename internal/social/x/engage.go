package x

import (
	"context"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/medpar/vocero/internal/social"
)

// Actions leaves out like and follow: X removed them from every self-serve
// plan on April 20, 2026.
func (provider) Actions() []string {
	return []string{social.Repost, social.Unrepost, social.Bookmark, social.Unbookmark}
}

func (provider) Engage(ctx context.Context, a *social.Account, action, target string) error {
	if viaBuffer(a) {
		return needsAPI("This action")
	}
	id, err := idOf(target)
	if err != nil {
		return err
	}
	r := social.Request{URL: "/users/" + a.ExternalID}
	usd := priceAct
	switch action {
	case social.Repost, social.Unrepost:
		r.URL += "/retweets"
	case social.Bookmark, social.Unbookmark:
		r.URL += "/bookmarks"
		usd = priceManage
	default:
		return social.Errf(social.Unsupported, "X does not offer the action %q to pay-per-use apps.", action)
	}
	if action == social.Unrepost {
		usd = priceUndo
	}
	if strings.HasPrefix(action, "un") {
		r.Method, r.URL = http.MethodDelete, r.URL+"/"+id
	} else {
		r.JSON = map[string]string{"tweet_id": id}
	}
	err = call(ctx, a, r, nil)
	if err == nil {
		did(a, action, usd)
	}
	return err
}

type dm struct {
	ID          string    `json:"id"`
	Text        string    `json:"text"`
	Chat        string    `json:"dm_conversation_id"`
	SenderID    string    `json:"sender_id"`
	CreatedAt   time.Time `json:"created_at"`
	Attachments struct {
		MediaKeys []string `json:"media_keys"`
	} `json:"attachments"`
}

// events reads private messages, newest first, until it reaches since. Each
// one costs $0.010 and X cannot filter them by date, so pages are small.
func events(ctx context.Context, a *social.Account, path string, since time.Time) (list []dm, includes page, err error) {
	v := url.Values{
		"max_results": {"10"}, "event_types": {"MessageCreate"},
		"dm_event.fields": {"id,text,created_at,dm_conversation_id,event_type,attachments"},
		"expansions":      {"sender_id,attachments.media_keys"}, "user.fields": {"profile_image_url"}, "media.fields": {"type,url,preview_image_url"},
	}
	for range 10 {
		var p struct {
			Data []dm
			page
		}
		if err = call(ctx, a, social.Request{URL: path, Query: v}, &p); err != nil {
			return
		}
		includes.Includes.Users = append(includes.Includes.Users, p.Includes.Users...)
		includes.Includes.Media = append(includes.Includes.Media, p.Includes.Media...)
		for _, u := range p.Includes.Users {
			read(a, "user", u.ID, priceReadUser)
		}
		for _, e := range p.Data {
			read(a, "message", e.ID, priceReadMessage)
		}
		for _, e := range p.Data {
			if e.CreatedAt.Before(since) {
				return
			}
			list = append(list, e)
		}
		if p.Meta.Next == "" || since.IsZero() {
			return
		}
		v.Set("pagination_token", p.Meta.Next)
	}
	return
}

func (provider) Conversations(ctx context.Context, a *social.Account, since time.Time) ([]social.Conversation, error) {
	if viaBuffer(a) {
		return nil, needsAPI("Reading private messages")
	}
	list, p, err := events(ctx, a, "/dm_events", since)
	if err != nil {
		return nil, err
	}
	var out []social.Conversation
	for _, e := range list { // newest first, so the first of a chat dates it
		i := slices.IndexFunc(out, func(c social.Conversation) bool { return c.ID == e.Chat })
		if i < 0 {
			i = len(out)
			out = append(out, social.Conversation{ID: e.Chat, At: e.CreatedAt, Person: social.Person{ID: other(e.Chat, a.ExternalID)}})
		}
		if c := &out[i]; c.Person.Username == "" && e.SenderID != a.ExternalID {
			c.Person = person(p.Includes.Users, e.SenderID)
		}
	}
	return out, nil
}

// other finds who a one-to-one chat is with. Its id is both user ids joined.
func other(chat, mine string) string {
	x, y, _ := strings.Cut(chat, "-")
	if x == mine {
		return y
	}
	return x
}

func (provider) Messages(ctx context.Context, a *social.Account, c social.Conversation, since time.Time) ([]social.Message, error) {
	if viaBuffer(a) {
		return nil, needsAPI("Reading private messages")
	}
	list, p, err := events(ctx, a, "/dm_conversations/"+c.ID+"/dm_events", since)
	if err != nil {
		return nil, err
	}
	out := make([]social.Message, len(list))
	for i, e := range list {
		m := social.Message{ID: e.ID, ConversationID: c.ID, Text: e.Text, From: person(p.Includes.Users, e.SenderID), Mine: e.SenderID == a.ExternalID, At: e.CreatedAt}
		for _, f := range p.Includes.Media {
			if slices.Contains(e.Attachments.MediaKeys, f.Key) {
				kind := social.Video
				if f.Type == "photo" {
					kind = social.Image
				}
				m.Attachments = append(m.Attachments, social.Attachment{Kind: kind, URL: f.Preview + f.URL})
			}
		}
		out[len(list)-1-i] = m // oldest first
	}
	return out, nil
}

func (provider) Send(ctx context.Context, a *social.Account, c social.Conversation, text string, media []social.Media) (*social.Message, error) {
	if viaBuffer(a) {
		return nil, needsAPI("Sending private messages")
	}
	return send(ctx, a, "/dm_conversations/"+c.ID+"/messages", text, media)
}

// PrivateReply opens a chat with the author, which X refuses when they do not
// accept messages from this account.
func (provider) PrivateReply(ctx context.Context, a *social.Account, c social.Comment, text string) (*social.Message, error) {
	if viaBuffer(a) {
		return nil, needsAPI("Sending private messages")
	}
	return send(ctx, a, "/dm_conversations/with/"+c.Author.ID+"/messages", text, nil)
}

func send(ctx context.Context, a *social.Account, path, text string, media []social.Media) (*social.Message, error) {
	if len(media) > 1 {
		return nil, social.Errf(social.Invalid, "A private message on X can carry one file.").WithFix("Send the files one by one.")
	}
	body := map[string]any{}
	if text != "" {
		body["text"] = text
	}
	for _, m := range media {
		id, err := upload(ctx, a, m, "dm_")
		if err != nil {
			return nil, err
		}
		if err := wait(ctx, a, m, id); err != nil {
			return nil, err
		}
		body["attachments"] = []map[string]string{{"media_id": id}}
	}
	var out struct {
		Data struct {
			Chat string `json:"dm_conversation_id"`
			ID   string `json:"dm_event_id"`
		}
	}
	if err := call(ctx, a, social.Request{URL: path, JSON: body, Publishes: true}, &out); err != nil {
		return nil, err
	}
	did(a, "message", priceMessage)
	return &social.Message{ID: out.Data.ID, ConversationID: out.Data.Chat, Text: text, Mine: true, At: time.Now().UTC(),
		From: social.Person{ID: a.ExternalID, Name: a.Name, Username: a.Username, Avatar: a.Avatar}}, nil
}
