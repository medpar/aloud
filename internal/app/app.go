// Package app is Vocero itself: accounts, posts, the publishing engine, the
// inbox, automations and analytics. The HTTP API, the MCP server and the CLI
// are thin layers over it.
package app

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/medpar/vocero/internal/social"
	"github.com/medpar/vocero/internal/store"
)

// App holds everything a running Vocero needs.
type App struct {
	DB  *store.DB
	Log *slog.Logger
	// URL is the public address, without a trailing slash.
	URL     string
	Version string
	Now     func() time.Time
	// Setup, when set, is what the first person needs to create the owner account.
	Setup string

	wake     chan struct{}
	busy     sync.Map      // account id -> struct{}, one publish at a time per account
	slots    chan struct{} // publishing
	hooks    chan struct{} // webhook deliveries
	chores   chan struct{} // inbox, metrics, automations
	images   chan struct{}
	cleaned  time.Time
	jobs     sync.WaitGroup
	tries    limiter
	known    sync.Map      // email and address that signed in with the right password
	hashing  chan struct{} // checking a password is slow on purpose
	queueing sync.Mutex    // from looking for a free queue slot to taking it
	settings sync.Map
	watchers sync.Map // chan string -> struct{}
}

// New prepares an App. Call Run to start background work.
func New(db *store.DB, url string, log *slog.Logger) *App {
	return &App{
		DB: db, Log: log, URL: strings.TrimRight(url, "/"), Now: func() time.Time { return time.Now().UTC() },
		wake: make(chan struct{}, 1), slots: make(chan struct{}, 4), hooks: make(chan struct{}, 4), chores: make(chan struct{}, 2), images: make(chan struct{}, 1), hashing: make(chan struct{}, 2),
	}
}

// Public reports whether networks can reach this server over HTTPS.
func (a *App) Public() bool {
	return strings.HasPrefix(a.URL, "https://") && !strings.Contains(a.URL, "://localhost") && !strings.Contains(a.URL, "://127.")
}

// Limited reports whether the actor may only use some profiles.
func (x *Actor) Limited() bool { return len(x.Profiles) > 0 }

func (a *App) now() int64 { return a.Now().UnixMilli() }

// Error is an error meant for whoever made the request.
type Error struct {
	Status  int     `json:"-"`
	Code    string  `json:"code"`
	Message string  `json:"message"`
	Fix     string  `json:"fix,omitempty"`
	Field   string  `json:"field,omitempty"`
	Issues  []Issue `json:"issues,omitempty"`
	Data    any     `json:"data,omitempty"`
}

func (e *Error) Error() string {
	if e.Fix != "" {
		return e.Message + " " + e.Fix
	}
	return e.Message
}

func bad(field, format string, args ...any) *Error {
	return &Error{Status: http.StatusBadRequest, Code: "invalid", Field: field, Message: fmt.Sprintf(format, args...)}
}

// among refuses a filter with a value that does not exist. Without it a typo
// reads as "there is nothing".
func among(field, value string, known ...string) error {
	for v := range strings.SplitSeq(value, ",") {
		if value != "" && !slices.Contains(known, v) {
			return bad(field, "There is no %s called %q.", field, v).with("Use " + strings.Join(known, ", ") + ".")
		}
	}
	return nil
}

func network(id string) error {
	var ids []string
	for _, x := range social.All() {
		ids = append(ids, x.ID)
	}
	return among("platform", id, ids...)
}

func missing(what string) *Error {
	return &Error{Status: http.StatusNotFound, Code: "not_found", Message: "There is no " + what + " with this id."}
}

func conflict(format string, args ...any) *Error {
	return &Error{Status: http.StatusConflict, Code: "conflict", Message: fmt.Sprintf(format, args...)}
}

func forbidden(format string, args ...any) *Error {
	return &Error{Status: http.StatusForbidden, Code: "forbidden", Message: fmt.Sprintf(format, args...)}
}

// Access levels, from least to most.
const (
	Read  = 1 // viewer, read-only key
	Write = 2 // editor, normal key
	Admin = 3 // admin, full key
	Owner = 4
)

var levels = map[string]int{"read": Read, "viewer": Read, "write": Write, "editor": Write, "full": Admin, "admin": Admin, "owner": Owner}

// Actor is who is making a request.
type Actor struct {
	Kind     string   `json:"kind"` // user, agent, system or guest
	ID       string   `json:"id"`
	Name     string   `json:"name"`
	Role     string   `json:"role"`
	Email    string   `json:"email,omitempty"`
	Review   bool     `json:"needsReview"`        // posts wait for approval
	Profiles []string `json:"profiles,omitempty"` // empty = every profile
	User     string   `json:"-"`                  // the person behind a key
}

// Level is the actor's access level.
func (x *Actor) Level() int { return levels[x.Role] }

// Sees reports whether the actor may touch a profile.
func (x *Actor) Sees(profile string) bool {
	return len(x.Profiles) == 0 || slices.Contains(x.Profiles, profile)
}

type actorKey struct{}

// As attaches the actor to a context.
func As(ctx context.Context, x *Actor) context.Context { return context.WithValue(ctx, actorKey{}, x) }

var system = &Actor{Kind: "system", ID: "system", Name: "Vocero", Role: "owner"}

// Who returns the actor of a context. Background work is the system.
func Who(ctx context.Context) *Actor {
	if x, ok := ctx.Value(actorKey{}).(*Actor); ok {
		return x
	}
	return system
}

// scope returns an SQL condition limiting column to the actor's profiles.
func scope(ctx context.Context, column string) (string, []any) {
	x := Who(ctx)
	if len(x.Profiles) == 0 {
		return "1=1", nil
	}
	args := make([]any, len(x.Profiles))
	for i, p := range x.Profiles {
		args[i] = p
	}
	return column + " IN (" + marks(len(args)) + ")", args
}

func marks(n int) string { return strings.TrimSuffix(strings.Repeat("?,", n), ",") }

func anys[T any](in []T) []any {
	out := make([]any, len(in))
	for i, v := range in {
		out[i] = v
	}
	return out
}

// Wake makes the background loop look for due work now.
func (a *App) Wake() {
	select {
	case a.wake <- struct{}{}:
	default:
	}
}

// Changes returns a channel that says which part of the data changed: posts,
// inbox or accounts. Call stop when done.
func (a *App) Changes() (ch chan string, stop func()) {
	ch = make(chan string, 8)
	a.watchers.Store(ch, struct{}{})
	return ch, func() { a.watchers.Delete(ch) }
}

func (a *App) changed(what string) {
	a.watchers.Range(func(k, _ any) bool {
		select {
		case k.(chan string) <- what:
		default: // a slow reader has news waiting already
		}
		return true
	})
}

// Setting reads a setting, or def when it was never set.
func (a *App) Setting(key, def string) string {
	if v, ok := a.settings.Load(key); ok {
		if v.(string) == "" {
			return def
		}
		return v.(string)
	}
	var v string
	_ = a.DB.R.QueryRow("SELECT value FROM settings WHERE key = ?", key).Scan(&v)
	a.settings.Store(key, v)
	if v == "" {
		return def
	}
	return v
}

// SetSetting stores a setting. An empty value resets it.
func (a *App) SetSetting(ctx context.Context, key, value string) error {
	_, err := a.DB.W.ExecContext(ctx, "INSERT INTO settings VALUES (?, ?) ON CONFLICT DO UPDATE SET value = excluded.value", key, value)
	if err == nil {
		a.settings.Store(key, value)
	}
	return err
}

// List is a page of results.
type List[T any] struct {
	Data []T    `json:"data"`
	Next string `json:"next,omitempty" doc:"Pass it as cursor to get the next page. Absent on the last page."`
}

// Activity is one line of the activity log.
type Activity struct {
	ID      string    `json:"id"`
	At      time.Time `json:"at"`
	Actor   string    `json:"actor"`
	Action  string    `json:"action"`
	Subject string    `json:"subject,omitempty"`
	Detail  string    `json:"detail,omitempty"`
}

// note adds a line to the activity log.
func (a *App) note(ctx context.Context, action, subject, detail string) {
	_, err := a.DB.W.ExecContext(ctx, "INSERT INTO activity VALUES (?, ?, ?, ?, ?, ?)",
		store.ID("act"), a.now(), Who(ctx).Name, action, subject, detail)
	if err != nil {
		a.Log.Error("activity log", "err", err)
	}
}

// ActivityQuery filters the activity log.
type ActivityQuery struct {
	Subject string `query:"subject" doc:"Only entries about this id."`
	Cursor  string `query:"cursor"`
	Limit   int    `query:"limit" doc:"1 to 200. Default 50."`
}

// ListActivity returns the newest activity first.
func (a *App) ListActivity(ctx context.Context, q ActivityQuery) (*List[Activity], error) {
	limit := page(q.Limit, 50)
	where, args := "1=1", []any{}
	if q.Subject != "" {
		where, args = where+" AND subject = ?", append(args, q.Subject)
	}
	if q.Cursor != "" {
		where, args = where+" AND id < ?", append(args, q.Cursor)
	}
	rows, err := a.DB.R.QueryContext(ctx, "SELECT id, at, actor, action, subject, detail FROM activity WHERE "+where+" ORDER BY id DESC LIMIT ?", append(args, limit+1)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := &List[Activity]{Data: []Activity{}}
	for rows.Next() {
		var x Activity
		var at int64
		if err := rows.Scan(&x.ID, &at, &x.Actor, &x.Action, &x.Subject, &x.Detail); err != nil {
			return nil, err
		}
		x.At = store.Time(at)
		out.Data = append(out.Data, x)
	}
	if len(out.Data) > limit {
		out.Data = out.Data[:limit]
		out.Next = out.Data[limit-1].ID
	}
	return out, rows.Err()
}

func page(limit, def int) int {
	if limit <= 0 {
		return def
	}
	return min(limit, 200)
}

// limiter counts attempts per key over 15 minutes.
type limiter struct {
	mu   sync.Mutex
	hits map[string]*hit
}

type hit struct {
	n    int
	last time.Time
}

const tryWindow = 15 * time.Minute

// take counts an attempt and reports whether it is within the limit. Counting
// comes first, so attempts at the same moment cannot slip through together.
func (l *limiter) take(key string, most int, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	h := l.hits[key]
	if h == nil || now.Sub(h.last) > tryWindow {
		if len(l.hits) >= 5000 {
			for k, v := range l.hits {
				if now.Sub(v.last) > tryWindow || len(l.hits) >= 5000 {
					delete(l.hits, k)
				}
			}
		}
		if l.hits == nil {
			l.hits = map[string]*hit{}
		}
		h = &hit{}
		l.hits[key] = h
	}
	if h.n >= most {
		return false
	}
	h.n++
	h.last = now
	return true
}

func (l *limiter) forget(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.hits, key)
}
