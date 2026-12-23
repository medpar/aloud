package meta

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"strings"

	"github.com/medpar/vocero/internal/social"
)

// VerifyToken is the app setting Meta calls "Verify token".
var VerifyToken = social.Field{Key: "verify_token", Label: "Webhook verify token", Type: "string",
	Help: "Any word you make up. Type the same one in the webhook settings at Meta. Only needed for instant comments and messages."}

// AppSecret is the secret of the Meta app itself. Apps made for Instagram or
// Threads have a second pair of keys for signing in, but Meta's webhook guide
// tells to check deliveries with this one.
var AppSecret = social.Field{Key: "app_secret", Label: "Meta app secret", Type: "secret",
	Help: "In App settings > Basic. Different from the secret above. Only needed for instant comments and messages."}

// Challenge answers the request Meta sends when the webhook address is saved.
func Challenge(r *http.Request, app map[string]string) (int, []byte, bool) {
	q := r.URL.Query()
	if r.Method != http.MethodGet || q.Get("hub.mode") != "subscribe" {
		return 0, nil, false
	}
	if want := app["verify_token"]; want == "" || !hmac.Equal([]byte(q.Get("hub.verify_token")), []byte(want)) {
		return http.StatusForbidden, []byte("The verify token does not match."), true
	}
	return http.StatusOK, []byte(q.Get("hub.challenge")), true
}

// Verify checks that a delivery was signed with one of the app's secrets.
func Verify(r *http.Request, body []byte, app map[string]string) error {
	got, err := hex.DecodeString(strings.TrimPrefix(r.Header.Get("X-Hub-Signature-256"), "sha256="))
	if err == nil {
		for _, key := range []string{"app_secret", "client_secret"} {
			if app[key] == "" {
				continue
			}
			mac := hmac.New(sha256.New, []byte(app[key]))
			mac.Write(body)
			if hmac.Equal(got, mac.Sum(nil)) {
				return nil
			}
		}
	}
	return social.Errf(social.Invalid, "The webhook signature does not match the app secret.").WithFix("Check the app secret in the network settings.")
}

// Delivery is the body of an Instagram or Page webhook.
type Delivery struct {
	Entry []Entry `json:"entry"`
}

// Entry holds what happened to one account.
type Entry struct {
	ID        ID       `json:"id"`
	Time      Time     `json:"time"`
	Messaging []Event  `json:"messaging"`
	Changes   []Change `json:"changes"`
	// Instagram Login apps get the change on the entry itself.
	Change
}

// Change is one changed field.
type Change struct {
	Field string          `json:"field"`
	Value json.RawMessage `json:"value"`
}

// All returns the changes of an entry wherever Meta put them.
func (e Entry) All() []Change {
	if e.Field != "" {
		return append(e.Changes, e.Change)
	}
	return e.Changes
}

// Event is one direct message event.
type Event struct {
	Sender    struct{ ID ID } `json:"sender"`
	Recipient struct{ ID ID } `json:"recipient"`
	Timestamp Time            `json:"timestamp"`
	Message   struct {
		ID          string `json:"mid"`
		Text        string `json:"text"`
		Echo        bool   `json:"is_echo"`
		Deleted     bool   `json:"is_deleted"`
		Attachments []struct {
			Type    string `json:"type"`
			Payload struct {
				URL string `json:"url"`
			} `json:"payload"`
		} `json:"attachments"`
	} `json:"message"`
}

// Messages turns the direct messages of an entry into events. Reactions, read
// receipts, deletions and handoff notices are left out.
func (e Entry) Messages() []social.InboundEvent {
	var out []social.InboundEvent
	for _, ev := range e.Messaging {
		in := ev.Message
		if in.ID == "" || in.Deleted || ev.Sender.ID == ev.Recipient.ID {
			continue
		}
		mine := in.Echo || ev.Sender.ID == e.ID
		other := ev.Sender.ID
		if mine {
			other = ev.Recipient.ID
		}
		m := &social.Message{ID: in.ID, ConversationID: string(other), Text: in.Text, Mine: mine,
			From: social.Person{ID: string(ev.Sender.ID)}, At: ev.Timestamp.Time}
		for _, a := range in.Attachments {
			if a.Payload.URL != "" {
				m.Attachments = append(m.Attachments, social.Attachment{Kind: a.Type, URL: a.Payload.URL})
			}
		}
		c := &social.Conversation{ID: string(other), Person: social.Person{ID: string(other)}, At: m.At}
		if !mine {
			c.Until = m.At.Add(Window)
		}
		out = append(out, social.InboundEvent{AccountExternalID: string(e.ID), Conversation: c, Message: m})
	}
	return out
}
