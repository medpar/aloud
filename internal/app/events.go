package app

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/medpar/vocero/internal/netguard"
	"github.com/medpar/vocero/internal/social"
	"github.com/medpar/vocero/internal/store"
)

// EventTypes are the events a webhook can receive.
var EventTypes = []string{
	"post.scheduled", "post.review_requested", "post.approved", "post.changes_requested", "post.published", "post.partial", "post.failed",
	"comment.received", "mention.received", "message.received", "review.received",
	"account.connected", "account.disconnected",
}

// Event is something that happened. Webhooks and automations react to it.
type Event struct {
	Type    string
	Profile string
	Key     string // identifies the event, so an automation runs once for it
	Data    map[string]any

	// What automations look at.
	Account *Account
	Post    *Post
	Item    *Item
	Thread  *Thread
}

// emit hands an event to webhooks and automations.
func (a *App) emit(ctx context.Context, e Event) {
	ctx = context.WithoutCancel(ctx)
	if err := a.queueWebhooks(ctx, e); err != nil {
		a.Log.Error("queueing webhooks", "event", e.Type, "err", err)
	}
	if err := a.trigger(ctx, e); err != nil {
		a.Log.Error("starting automations", "event", e.Type, "err", err)
	}
}

// Webhook sends events to a URL.
type Webhook struct {
	ID       string    `json:"id"`
	Name     string    `json:"name"`
	URL      string    `json:"url"`
	Events   []string  `json:"events" doc:"Empty means all."`
	Profiles []string  `json:"profiles,omitempty" doc:"Only events of these profiles. Empty means all."`
	Enabled  bool      `json:"enabled"`
	Failures int       `json:"failures,omitempty" doc:"Failed deliveries in a row. The webhook turns off at 50."`
	Secret   string    `json:"secret,omitempty" doc:"Shown once, when created. Signs deliveries as Standard Webhooks describes."`
	Created  time.Time `json:"createdAt"`
}

// WebhookInput creates or changes a webhook.
type WebhookInput struct {
	ID       string    `path:"id" json:"-"`
	Name     *string   `json:"name,omitempty"`
	URL      *string   `json:"url,omitempty"`
	Events   *[]string `json:"events,omitempty"`
	Profiles *[]string `json:"profiles,omitempty"`
	Enabled  *bool     `json:"enabled,omitempty"`
}

// ListWebhooks returns every webhook.
func (a *App) ListWebhooks(ctx context.Context) ([]Webhook, error) {
	rows, err := a.DB.R.QueryContext(ctx, "SELECT id, name, url, events, profiles, enabled, failures, created_at FROM webhooks ORDER BY id")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Webhook{}
	for rows.Next() {
		w := Webhook{Events: []string{}}
		var events, profiles string
		var at int64
		if err := rows.Scan(&w.ID, &w.Name, &w.URL, &events, &profiles, &w.Enabled, &w.Failures, &at); err != nil {
			return nil, err
		}
		store.Into(events, &w.Events)
		store.Into(profiles, &w.Profiles)
		w.Created = store.Time(at)
		out = append(out, w)
	}
	return out, rows.Err()
}

func (a *App) webhook(ctx context.Context, id string) (*Webhook, error) {
	all, err := a.ListWebhooks(ctx)
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(all, func(w Webhook) bool { return w.ID == id })
	if i < 0 {
		return nil, missing("webhook")
	}
	return &all[i], nil
}

// SaveWebhook creates or changes a webhook.
func (a *App) SaveWebhook(ctx context.Context, in WebhookInput) (*Webhook, error) {
	w := &Webhook{ID: store.ID("whk"), Enabled: true, Events: []string{}, Created: a.Now()}
	if in.ID != "" {
		var err error
		if w, err = a.webhook(ctx, in.ID); err != nil {
			return nil, err
		}
	}
	if in.URL != nil {
		w.URL = strings.TrimSpace(*in.URL)
	}
	u, err := url.Parse(w.URL)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return nil, bad("url", "Give the webhook a web address that starts with https:// or http://.")
	}
	if in.Name != nil {
		w.Name = strings.TrimSpace(*in.Name)
	}
	if w.Name == "" {
		w.Name = u.Host
	}
	if in.Events != nil {
		for _, e := range *in.Events {
			if !slices.Contains(EventTypes, e) {
				return nil, bad("events", "There is no event called %s.", e).with("Use: " + strings.Join(EventTypes, ", ") + ".")
			}
		}
		w.Events = *in.Events
	}
	if in.Profiles != nil {
		w.Profiles = *in.Profiles
	}
	if in.Enabled != nil {
		w.Enabled = *in.Enabled
		if w.Enabled {
			w.Failures = 0
		}
	}
	if in.ID != "" {
		_, err = a.DB.W.ExecContext(ctx, "UPDATE webhooks SET name = ?, url = ?, events = ?, profiles = ?, enabled = ?, failures = ? WHERE id = ?",
			w.Name, w.URL, store.JSON(w.Events), store.JSON(w.Profiles), w.Enabled, w.Failures, w.ID)
		return w, err
	}
	key := make([]byte, 24)
	rand.Read(key)
	w.Secret = "whsec_" + base64.StdEncoding.EncodeToString(key)
	_, err = a.DB.W.ExecContext(ctx, "INSERT INTO webhooks (id, name, url, secret, events, profiles, created_at) VALUES (?, ?, ?, ?, ?, ?, ?)",
		w.ID, w.Name, w.URL, a.DB.Seal(w.Secret), store.JSON(w.Events), store.JSON(w.Profiles), a.now())
	if err == nil {
		a.note(ctx, "added a webhook", w.ID, w.URL)
	}
	return w, err
}

// DeleteWebhook removes a webhook and its log.
func (a *App) DeleteWebhook(ctx context.Context, id string) error {
	return a.deleteRow(ctx, "webhooks", id, "webhook", "deleted a webhook")
}

func (a *App) queueWebhooks(ctx context.Context, e Event) error {
	if !slices.Contains(EventTypes, e.Type) {
		return nil
	}
	hooks, err := a.ListWebhooks(ctx)
	if err != nil {
		return err
	}
	queued := false
	id := store.ID("evt")
	payload := ""
	for _, w := range hooks {
		if !w.Enabled || len(w.Events) > 0 && !slices.Contains(w.Events, e.Type) || len(w.Profiles) > 0 && !slices.Contains(w.Profiles, e.Profile) {
			continue
		}
		if payload == "" {
			body := map[string]any{"id": id, "type": e.Type, "timestamp": a.Now().Format(time.RFC3339), "profileId": e.Profile, "data": e.Data}
			if p, err := a.Profile(As(ctx, system), e.Profile); err == nil && p.ExternalID != "" {
				body["externalId"] = p.ExternalID
			}
			payload = store.JSON(body)
		}
		if _, err := a.DB.W.ExecContext(ctx, "INSERT INTO deliveries (id, webhook_id, event_id, event, payload, status, due_at, created_at) VALUES (?, ?, ?, ?, ?, 'pending', ?, ?)",
			store.ID("dlv"), w.ID, id, e.Type, payload, a.now(), a.now()); err != nil {
			return err
		}
		queued = true
	}
	if queued {
		a.Wake()
	}
	return nil
}

// TestWebhook sends a sample event.
func (a *App) TestWebhook(ctx context.Context, id string) (*Delivery, error) {
	w, err := a.webhook(ctx, id)
	if err != nil {
		return nil, err
	}
	d := store.ID("dlv")
	evt := store.ID("evt")
	body := store.JSON(map[string]any{"id": evt, "type": "test", "timestamp": a.Now().Format(time.RFC3339), "data": map[string]any{"message": "Vocero can reach this webhook."}})
	if _, err := a.DB.W.ExecContext(ctx, "INSERT INTO deliveries (id, webhook_id, event_id, event, payload, status, due_at, created_at) VALUES (?, ?, ?, 'test', ?, 'sending', ?, ?)", d, w.ID, evt, body, a.now(), a.now()); err != nil {
		return nil, err
	}
	a.deliver(ctx, d)
	return a.delivery(ctx, d)
}

// Delivery is one attempt to send an event to a webhook.
type Delivery struct {
	ID       string     `json:"id"`
	Webhook  string     `json:"webhookId"`
	Event    string     `json:"event"`
	Status   string     `json:"status" doc:"pending, sending, delivered or failed."`
	Attempts int        `json:"attempts"`
	Code     int        `json:"code,omitempty" doc:"HTTP status of the last answer."`
	Answer   string     `json:"answer,omitempty" doc:"Start of the last answer, or what went wrong."`
	Payload  string     `json:"payload"`
	RetryAt  *time.Time `json:"retryAt,omitempty"`
	Created  time.Time  `json:"createdAt"`
}

// DeliveryQuery filters the webhook log.
type DeliveryQuery struct {
	Webhook string `query:"webhookId"`
	Status  string `query:"status"`
	Cursor  string `query:"cursor"`
	Limit   int    `query:"limit"`
}

// ListDeliveries returns the webhook log of the last 14 days, newest first.
func (a *App) ListDeliveries(ctx context.Context, q DeliveryQuery) (*List[Delivery], error) {
	limit := page(q.Limit, 50)
	if err := among("status", q.Status, "pending", "sending", "delivered", "failed"); err != nil {
		return nil, err
	}
	where, args := "1=1", []any{}
	for _, f := range [][2]string{{"webhook_id = ?", q.Webhook}, {"status = ?", q.Status}, {"id < ?", q.Cursor}} {
		if f[1] != "" {
			where, args = where+" AND "+f[0], append(args, f[1])
		}
	}
	out := &List[Delivery]{Data: []Delivery{}}
	rows, err := a.DB.R.QueryContext(ctx, "SELECT id, webhook_id, event, status, attempts, code, answer, payload, due_at, created_at FROM deliveries WHERE "+where+" ORDER BY id DESC LIMIT ?", append(args, limit+1)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var d Delivery
		var due, at int64
		if err := rows.Scan(&d.ID, &d.Webhook, &d.Event, &d.Status, &d.Attempts, &d.Code, &d.Answer, &d.Payload, &due, &at); err != nil {
			return nil, err
		}
		d.Created = store.Time(at)
		if d.Status == "pending" && d.Attempts > 0 {
			d.RetryAt = when2(due)
		}
		out.Data = append(out.Data, d)
	}
	if len(out.Data) > limit {
		out.Data = out.Data[:limit]
		out.Next = out.Data[limit-1].ID
	}
	return out, rows.Err()
}

func (a *App) delivery(ctx context.Context, id string) (*Delivery, error) {
	got, err := a.ListDeliveries(ctx, DeliveryQuery{Cursor: id + "~", Limit: 1})
	if err != nil || len(got.Data) == 0 || got.Data[0].ID != id {
		return nil, missing("delivery")
	}
	return &got.Data[0], nil
}

// Redeliver sends a logged event again.
func (a *App) Redeliver(ctx context.Context, id string) (*Delivery, error) {
	res, err := a.DB.W.ExecContext(ctx, "UPDATE deliveries SET status = 'sending' WHERE id = ? AND status <> 'sending'", id)
	if err != nil {
		return nil, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		if d, err := a.delivery(ctx, id); err != nil {
			return nil, err
		} else {
			return d, conflict("This is being sent right now.")
		}
	}
	a.deliver(ctx, id)
	return a.delivery(ctx, id)
}

var retries = []time.Duration{10 * time.Second, time.Minute, 5 * time.Minute, 30 * time.Minute, 2 * time.Hour, 8 * time.Hour}

func (a *App) dueDeliveries(ctx context.Context) time.Time {
	var id string
	var at int64
	for {
		if a.DB.R.QueryRowContext(ctx, "SELECT id, due_at FROM deliveries WHERE status = 'pending' ORDER BY due_at LIMIT 1").Scan(&id, &at) != nil {
			return time.Time{}
		}
		if at > a.now() {
			return store.Time(at)
		}
		if _, err := a.DB.W.ExecContext(ctx, "UPDATE deliveries SET status = 'sending' WHERE id = ?", id); err != nil {
			return a.Now().Add(10 * time.Second)
		}
		one := id
		if !a.spawn(a.hooks, func() { a.deliver(ctx, one) }) {
			_, _ = a.DB.W.ExecContext(ctx, "UPDATE deliveries SET status = 'pending' WHERE id = ?", id)
			return time.Time{}
		}
	}
}

// deliver sends one event and records the answer.
func (a *App) deliver(ctx context.Context, id string) {
	var hook, evt, payload, link string
	var sealed []byte
	var attempts int
	err := a.DB.R.QueryRowContext(ctx, "SELECT d.webhook_id, d.event_id, d.payload, d.attempts, w.url, w.secret FROM deliveries d JOIN webhooks w ON w.id = d.webhook_id WHERE d.id = ?", id).
		Scan(&hook, &evt, &payload, &attempts, &link, &sealed)
	if err != nil {
		return
	}
	var secret string
	code, answer := 0, ""
	if err = a.DB.Unseal(sealed, &secret); err == nil {
		code, answer, err = a.post(ctx, link, []byte(payload), a.signature(evt, payload, secret))
	}
	if err != nil {
		answer = err.Error()
	}
	attempts++
	status, due := "delivered", int64(0)
	if err != nil || code < 200 || code > 299 {
		status = "failed"
		if attempts <= len(retries) && code != http.StatusGone {
			status, due = "pending", a.now()+retries[attempts-1].Milliseconds()
		}
	}
	ctx = context.WithoutCancel(ctx)
	_, _ = a.DB.W.ExecContext(ctx, "UPDATE deliveries SET status = ?, attempts = ?, due_at = ?, code = ?, answer = ? WHERE id = ?", status, attempts, due, code, social.Truncate(answer, 500), id)
	if status == "delivered" {
		_, _ = a.DB.W.ExecContext(ctx, "UPDATE webhooks SET failures = 0 WHERE id = ? AND failures > 0", hook)
		return
	}
	var fails int
	_ = a.DB.W.QueryRowContext(ctx, "UPDATE webhooks SET failures = failures + 1, enabled = iif(failures >= 49, 0, enabled) WHERE id = ? RETURNING failures", hook).Scan(&fails)
	if fails == 50 {
		a.note(As(ctx, system), "turned off a webhook", hook, "It failed 50 times in a row.")
	}
}

// signature returns Standard Webhooks headers.
func (a *App) signature(id, payload, secret string) map[string]string {
	at := strconv.FormatInt(a.Now().Unix(), 10)
	key, _ := base64.StdEncoding.DecodeString(strings.TrimPrefix(secret, "whsec_"))
	mac := hmac.New(sha256.New, key)
	fmt.Fprintf(mac, "%s.%s.%s", id, at, payload)
	return map[string]string{"webhook-id": id, "webhook-timestamp": at, "webhook-signature": "v1," + base64.StdEncoding.EncodeToString(mac.Sum(nil))}
}

// post sends JSON to an address someone configured. It does not follow
// redirects, because the address that was checked is the one that counts.
func (a *App) post(ctx context.Context, link string, body []byte, headers map[string]string) (int, string, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, link, bytes.NewReader(body))
	if err != nil {
		return 0, "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", social.UserAgent)
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	res, err := netguard.Client(false).Do(req)
	if err != nil {
		return 0, "", err
	}
	defer res.Body.Close()
	answer, _ := io.ReadAll(io.LimitReader(res.Body, 2000))
	return res.StatusCode, string(answer), nil
}
