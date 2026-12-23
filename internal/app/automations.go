package app

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/xml"
	"errors"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/medpar/vocero/internal/netguard"
	"github.com/medpar/vocero/internal/social"
	"github.com/medpar/vocero/internal/store"
)

// Automation does something by itself when something happens.
type Automation struct {
	ID      string     `json:"id"`
	Name    string     `json:"name"`
	Enabled bool       `json:"enabled"`
	Trigger Trigger    `json:"trigger"`
	Steps   []Step     `json:"steps"`
	Once    bool       `json:"oncePerPerson" doc:"Run only once for each person."`
	URL     string     `json:"url,omitempty" doc:"For the webhook trigger: send a POST with JSON here."`
	Runs    int        `json:"runs"`
	Failed  int        `json:"failed,omitempty" doc:"Runs that failed."`
	Last    *time.Time `json:"lastRunAt,omitempty"`
	Created time.Time  `json:"createdAt"`
}

// Trigger says when an automation runs.
type Trigger struct {
	Type      string   `json:"type" doc:"comment, message, mention, review, post_published, post_failed, post_performance, rss, account_disconnected, webhook or manual."`
	Accounts  []string `json:"accounts,omitempty" doc:"Only these account ids. Empty means all."`
	Platforms []string `json:"platforms,omitempty" doc:"Only these networks. Empty means all."`
	Posts     []string `json:"posts,omitempty" doc:"Only comments on these posts, by Vocero id, network id or link."`
	Keywords  []string `json:"keywords,omitempty" doc:"Only text with one of these words. Empty means any text."`
	Exact     bool     `json:"exact,omitempty" doc:"The whole text must be the keyword."`
	Rating    int      `json:"maxRating,omitempty" doc:"Only reviews with this many stars or fewer."`
	Metric    string   `json:"metric,omitempty" doc:"For post_performance: likes, comments, shares, views or impressions."`
	Above     int64    `json:"above,omitempty" doc:"For post_performance: run when the metric reaches this."`
	Feed      string   `json:"feed,omitempty" doc:"For rss: address of an RSS or Atom feed."`
}

// Step is one thing an automation does.
type Step struct {
	Type   string     `json:"type" doc:"reply, private_reply, message, like, hide, delete, tag, untag, wait, post, comment, repost, webhook or stop."`
	If     *Condition `json:"if,omitempty" doc:"Skip the step unless this is true."`
	Text   string     `json:"text,omitempty" doc:"What to say. {name}, {username}, {text}, {title}, {link} and fields of a webhook are filled in."`
	Texts  []string   `json:"variations,omitempty" doc:"More texts to rotate through."`
	Tag    string     `json:"tag,omitempty"`
	For    string     `json:"for,omitempty" doc:"For wait: 10m, 2h or 3d."`
	To     Strings    `json:"to,omitempty" doc:"For post: where to publish. For repost: which of your accounts repost it."`
	At     string     `json:"at,omitempty" doc:"For post: now, queue, draft or a time such as in 2h. Default now."`
	Media  Strings    `json:"media,omitempty" doc:"For post: media ids or URLs. {image} is the picture of a feed entry."`
	URL    string     `json:"url,omitempty" doc:"For webhook: where to send the event as JSON."`
	Review bool       `json:"review,omitempty" doc:"For post: wait for approval."`
}

// Condition compares one value of the event.
type Condition struct {
	Field string `json:"field" doc:"text, name, username, rating, tags, link or a field of a webhook."`
	Is    string `json:"is" doc:"contains, not_contains, equals, not_equals, above or below."`
	Value string `json:"value"`
}

var (
	triggerTypes = []string{"comment", "message", "mention", "review", "post_published", "post_failed", "post_performance", "rss", "account_disconnected", "webhook", "manual"}
	inboxTypes   = []string{"comment", "message", "mention", "review"}
	stepTypes    = []string{"reply", "private_reply", "message", "like", "hide", "delete", "tag", "untag", "wait", "post", "comment", "repost", "webhook", "stop"}
	waitPattern  = regexp.MustCompile(`^(\d{1,4})\s*(m|h|d)$`)
	varPattern   = regexp.MustCompile(`\{([a-zA-Z0-9_.]+)\}`)
)

// AutomationInput creates or changes an automation.
type AutomationInput struct {
	ID      string   `path:"id" json:"-"`
	Name    *string  `json:"name,omitempty"`
	Enabled *bool    `json:"enabled,omitempty" doc:"A new automation is on unless you say false."`
	Trigger *Trigger `json:"trigger,omitempty"`
	Steps   *[]Step  `json:"steps,omitempty"`
	Once    *bool    `json:"oncePerPerson,omitempty" doc:"Default true for comments and messages."`
}

type autoState struct {
	Token string   `json:"token,omitempty"`
	Seen  []string `json:"seen,omitempty"`
	Error string   `json:"error,omitempty"`
}

// ListAutomations returns every automation.
func (a *App) ListAutomations(ctx context.Context) ([]Automation, error) {
	return a.automations(ctx, "")
}

func (a *App) automations(ctx context.Context, where string, args ...any) ([]Automation, error) {
	rows, err := a.DB.R.QueryContext(ctx, `SELECT id, name, enabled, trigger, steps, once, state, created_at,
		(SELECT count(*) FROM runs WHERE automation_id = automations.id), (SELECT count(*) FROM runs WHERE automation_id = automations.id AND status = 'failed'),
		(SELECT coalesce(max(created_at), 0) FROM runs WHERE automation_id = automations.id) FROM automations `+where+" ORDER BY id", args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Automation{}
	for rows.Next() {
		x := Automation{Steps: []Step{}}
		var trigger, steps, state string
		var at, last int64
		if err := rows.Scan(&x.ID, &x.Name, &x.Enabled, &trigger, &steps, &x.Once, &state, &at, &x.Runs, &x.Failed, &last); err != nil {
			return nil, err
		}
		store.Into(trigger, &x.Trigger)
		store.Into(steps, &x.Steps)
		var st autoState
		store.Into(state, &st)
		// Whoever knows the address can start the automation, so only those who
		// could start it anyway get to see it.
		if w := Who(ctx); st.Token != "" && w.Level() >= Write && !w.Review {
			x.URL = a.URL + "/a/" + st.Token
		}
		x.Created, x.Last = store.Time(at), when2(last)
		out = append(out, x)
	}
	return out, rows.Err()
}

// Automation returns one automation.
func (a *App) Automation(ctx context.Context, id string) (*Automation, error) {
	got, err := a.automations(ctx, "WHERE id = ?", id)
	if err != nil {
		return nil, err
	}
	if len(got) == 0 {
		return nil, missing("automation")
	}
	return &got[0], nil
}

// SaveAutomation creates or changes an automation.
func (a *App) SaveAutomation(ctx context.Context, in AutomationInput) (*Automation, error) {
	if x := Who(ctx); x.Review || len(x.Profiles) > 0 {
		return nil, forbidden("Automations act on every profile without approval, so this key cannot change them.")
	}
	x := &Automation{ID: store.ID("aut"), Enabled: true, Steps: []Step{}}
	fresh := in.ID == ""
	if !fresh {
		var err error
		if x, err = a.Automation(ctx, in.ID); err != nil {
			return nil, err
		}
	}
	was := x.Enabled && !fresh
	if in.Name != nil {
		x.Name = strings.TrimSpace(*in.Name)
	}
	if in.Trigger != nil {
		x.Trigger = *in.Trigger
	}
	if in.Steps != nil {
		x.Steps = *in.Steps
	}
	if in.Enabled != nil {
		x.Enabled = *in.Enabled
	}
	if in.Once != nil {
		x.Once = *in.Once
	} else if fresh {
		x.Once = x.Trigger.Type == "comment" || x.Trigger.Type == "message"
	}
	if x.Name == "" {
		x.Name = "When " + strings.ReplaceAll(x.Trigger.Type, "_", " ")
	}
	if err := a.checkAutomation(ctx, x); err != nil {
		return nil, err
	}
	state := autoState{}
	if x.Trigger.Type == "webhook" {
		state.Token = store.Secret()
	}
	err := a.DB.Tx(ctx, func(tx *sql.Tx) error {
		if fresh {
			_, err := tx.Exec("INSERT INTO automations (id, name, enabled, trigger, kind, steps, once, state, enabled_at, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)",
				x.ID, x.Name, x.Enabled, store.JSON(x.Trigger), x.Trigger.Type, store.JSON(x.Steps), x.Once, store.JSON(state), a.now(), a.now())
			return err
		}
		var old, raw string
		if err := tx.QueryRow("SELECT kind, state FROM automations WHERE id = ?", x.ID).Scan(&old, &raw); err != nil {
			return err
		}
		// The webhook address stays. A feed starts over when it is turned on again,
		// so entries from the pause are not published in one go.
		if old == x.Trigger.Type && (x.Trigger.Type != "rss" || was && in.Trigger == nil) {
			store.Into(raw, &state)
		}
		_, err := tx.Exec("UPDATE automations SET name = ?, enabled = ?, trigger = ?, kind = ?, steps = ?, once = ?, state = ?, check_at = 0, enabled_at = iif(?, enabled_at, ?) WHERE id = ?",
			x.Name, x.Enabled, store.JSON(x.Trigger), x.Trigger.Type, store.JSON(x.Steps), x.Once, store.JSON(state), was, a.now(), x.ID)
		return err
	})
	if err != nil {
		return nil, err
	}
	a.note(ctx, iff(fresh, "created an automation", "changed an automation"), x.ID, x.Name)
	a.Wake()
	return a.Automation(ctx, x.ID)
}

func (a *App) checkAutomation(ctx context.Context, x *Automation) error {
	t := &x.Trigger
	if !slices.Contains(triggerTypes, t.Type) {
		return bad("trigger", "%q is not a trigger.", t.Type).with("Use one of: " + strings.Join(triggerTypes, ", ") + ".")
	}
	for _, id := range t.Accounts {
		if _, err := a.Account(ctx, id); err != nil {
			return bad("trigger", "There is no account %s.", id)
		}
	}
	switch t.Type {
	case "rss":
		if u, err := url.Parse(t.Feed); err != nil || (u.Scheme != "https" && u.Scheme != "http") {
			return bad("trigger", "Give the address of the feed.")
		}
		if _, _, err := a.readFeed(ctx, t.Feed); err != nil {
			return bad("trigger", "Could not read the feed: %v.", err)
		}
	case "post_performance":
		if t.Above <= 0 || !slices.Contains([]string{social.Likes, social.Comments, social.Shares, social.Views, social.Impressions, social.Saves, social.Clicks}, t.Metric) {
			return bad("trigger", "Choose a metric and the number it has to reach.")
		}
	}
	if len(x.Steps) == 0 {
		return bad("steps", "Add at least one step.")
	}
	inbox := slices.Contains(inboxTypes, t.Type)
	for i, s := range x.Steps {
		where := fmt.Sprintf("Step %d", i+1)
		if !slices.Contains(stepTypes, s.Type) {
			return bad("steps", "%s: %q is not a step.", where, s.Type).with("Use one of: " + strings.Join(stepTypes, ", ") + ".")
		}
		if s.If != nil && !slices.Contains([]string{"contains", "not_contains", "equals", "not_equals", "above", "below"}, s.If.Is) {
			return bad("steps", "%s: a condition is contains, not_contains, equals, not_equals, above or below.", where)
		}
		empty := strings.TrimSpace(s.Text) == "" && len(s.Texts) == 0
		switch s.Type {
		case "reply", "private_reply", "message", "like", "hide", "delete", "tag", "untag":
			if !inbox && t.Type != "manual" {
				return bad("steps", "%s: %s needs a comment, message, mention or review to act on.", where, s.Type)
			}
			if s.Type == "private_reply" && t.Type != "comment" && t.Type != "manual" {
				return bad("steps", "%s: only comments can be answered privately. Use reply.", where)
			}
			if strings.HasSuffix(s.Type, "tag") && strings.TrimSpace(s.Tag) == "" {
				return bad("steps", "%s: say which tag.", where)
			}
			if empty && slices.Contains([]string{"reply", "private_reply", "message"}, s.Type) {
				return bad("steps", "%s: write the text.", where)
			}
		case "wait":
			if _, ok := parseWait(s.For); !ok {
				return bad("steps", "%s: say how long to wait, such as 10m, 2h or 3d.", where)
			}
		case "post":
			if len(s.To) == 0 {
				return bad("steps", "%s: say where to publish.", where)
			}
			if empty && len(s.Media) == 0 {
				return bad("steps", "%s: write the text.", where)
			}
			if _, err := a.resolve(ctx, s.To, ""); err != nil {
				return err
			}
		case "comment", "repost":
			if t.Type != "post_published" && t.Type != "post_performance" {
				return bad("steps", "%s: %s needs one of your published posts, so use it with post_published or post_performance.", where, s.Type)
			}
			if s.Type == "comment" && empty {
				return bad("steps", "%s: write the comment.", where)
			}
		case "webhook":
			if u, err := url.Parse(s.URL); err != nil || (u.Scheme != "https" && u.Scheme != "http") {
				return bad("steps", "%s: give the address to send the event to.", where)
			}
		}
	}
	return nil
}

func parseWait(s string) (time.Duration, bool) {
	m := waitPattern.FindStringSubmatch(strings.TrimSpace(strings.ToLower(s)))
	if m == nil {
		return 0, false
	}
	n, _ := strconv.Atoi(m[1])
	return time.Duration(n) * map[string]time.Duration{"m": time.Minute, "h": time.Hour, "d": 24 * time.Hour}[m[2]], n > 0
}

// DeleteAutomation removes an automation and its runs.
func (a *App) DeleteAutomation(ctx context.Context, id string) error {
	return a.deleteRow(ctx, "automations", id, "automation", "deleted an automation")
}

// trigger starts the automations that react to an event.
func (a *App) trigger(ctx context.Context, e Event) error {
	kind := map[string]string{"comment.received": "comment", "message.received": "message", "mention.received": "mention", "review.received": "review",
		"post.published": "post_published", "post.partial": "post_published", "post.failed": "post_failed", "account.disconnected": "account_disconnected"}[e.Type]
	if kind == "" {
		return nil
	}
	list, err := a.automations(ctx, "WHERE enabled = 1 AND kind = ?", kind)
	if err != nil || len(list) == 0 {
		return err
	}
	for i := range list {
		x := &list[i]
		switch kind {
		case "comment", "message", "mention", "review":
			if a.matches(ctx, &x.Trigger, e) && !a.isOurs(ctx, e.Item) {
				key := e.Key
				vars := itemVars(e)
				if x.Once && e.Item.Author != nil {
					key = e.Item.Author.ID
				}
				if err := a.start(ctx, x.ID, key, vars); err != nil {
					return err
				}
			}
		case "post_published":
			for _, t := range e.Post.Targets {
				if t.Status == Published && fits(&x.Trigger, t.Account, t.Platform) && hasKeyword(&x.Trigger, e.Post.contentFor(&t).Text) {
					vars := map[string]string{"text": e.Post.contentFor(&t).Text, "link": t.URL, "platform": t.Platform, "_account": t.Account, "_remote": t.RemoteID}
					if err := a.start(ctx, x.ID, t.ID, vars); err != nil {
						return err
					}
				}
			}
		case "post_failed":
			for _, t := range e.Post.Targets {
				if t.Status == Failed && fits(&x.Trigger, t.Account, t.Platform) {
					vars := map[string]string{"text": e.Post.Text, "error": t.Error.Message, "platform": t.Platform, "username": t.Username, "link": a.URL + "/posts/" + e.Post.ID}
					if err := a.start(ctx, x.ID, t.ID+e.Key, vars); err != nil {
						return err
					}
				}
			}
		case "account_disconnected":
			if fits(&x.Trigger, e.Account.ID, e.Account.Platform) {
				vars := map[string]string{"platform": e.Account.Platform, "username": e.Account.Username, "error": e.Account.Problem, "link": a.URL + "/accounts"}
				if err := a.start(ctx, x.ID, e.Key, vars); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func fits(t *Trigger, account, platform string) bool {
	return (len(t.Accounts) == 0 || slices.Contains(t.Accounts, account)) && (len(t.Platforms) == 0 || slices.Contains(t.Platforms, platform))
}

// hasKeyword matches whole words, so "art" does not match "start".
func hasKeyword(t *Trigger, text string) bool {
	if len(t.Keywords) == 0 {
		return true
	}
	low := strings.ToLower(strings.TrimSpace(text))
	for _, k := range t.Keywords {
		k = strings.ToLower(strings.TrimSpace(k))
		if k == "" {
			continue
		}
		if t.Exact {
			if strings.TrimFunc(low, func(r rune) bool { return unicode.IsPunct(r) || unicode.IsSpace(r) }) == strings.TrimFunc(k, unicode.IsPunct) {
				return true
			}
			continue
		}
		for from := 0; ; {
			i := strings.Index(low[from:], k)
			if i < 0 {
				break
			}
			start, end := from+i, from+i+len(k)
			if !letterBefore(low[:start]) && !letterAfter(low[end:]) {
				return true
			}
			from = start + 1
		}
	}
	return false
}

func letterBefore(s string) bool {
	r := []rune(s)
	return len(r) > 0 && (unicode.IsLetter(r[len(r)-1]) || unicode.IsDigit(r[len(r)-1]))
}

func letterAfter(s string) bool {
	for _, r := range s {
		return unicode.IsLetter(r) || unicode.IsDigit(r)
	}
	return false
}

func (a *App) matches(ctx context.Context, t *Trigger, e Event) bool {
	if !fits(t, e.Account.ID, e.Account.Platform) || !hasKeyword(t, e.Item.Text) {
		return false
	}
	if t.Rating > 0 && e.Thread.Rating > t.Rating {
		return false
	}
	if len(t.Posts) == 0 {
		return true
	}
	ref := cmp.Or(e.Thread.Post, &PostRef{})
	return slices.ContainsFunc(t.Posts, func(p string) bool {
		return p != "" && (p == e.Thread.postID || p == ref.ID || p == ref.URL)
	})
}

// isOurs stops two connected accounts from answering each other forever.
func (a *App) isOurs(ctx context.Context, m *Item) bool {
	if m.Author == nil {
		return false
	}
	var n int
	_ = a.DB.R.QueryRowContext(ctx, "SELECT count(*) FROM accounts WHERE platform = ? AND external_id = ?", m.Author.Platform, m.Author.remote).Scan(&n)
	return n > 0
}

func itemVars(e Event) map[string]string {
	v := map[string]string{"text": e.Item.Text, "link": e.Item.URL, "platform": e.Account.Platform, "_account": e.Account.ID, "_item": e.Item.ID, "_thread": e.Item.Thread}
	if c := e.Item.Author; c != nil {
		v["name"] = cmp.Or(firstName(c.Name), c.Username)
		v["username"] = c.Username
		v["_contact"] = c.ID
	}
	if e.Thread.Rating > 0 {
		v["rating"] = strconv.Itoa(e.Thread.Rating)
	}
	return v
}

func firstName(s string) string {
	if f := strings.Fields(s); len(f) > 0 {
		return f[0]
	}
	return ""
}

// start queues a run. The same event never starts it twice.
func (a *App) start(ctx context.Context, automation, key string, vars map[string]string) error {
	_, err := a.DB.W.ExecContext(ctx, "INSERT INTO runs (id, automation_id, event_key, status, due_at, vars, created_at) VALUES (?, ?, ?, 'waiting', ?, ?, ?) ON CONFLICT DO NOTHING",
		store.ID("run"), automation, key, a.now(), store.JSON(vars), a.now())
	a.Wake()
	return err
}

// ManualRun starts an automation by hand.
type ManualRun struct {
	ID      string            `path:"id" json:"-"`
	Thread  string            `json:"threadId,omitempty" doc:"Conversation or message to act on."`
	Contact string            `json:"contactId,omitempty" doc:"Contact to write to, in their latest private conversation."`
	Vars    map[string]string `json:"vars,omitempty" doc:"Values for the texts, such as {\"title\": \"...\"}."`
}

// RunAutomation starts an automation now.
func (a *App) RunAutomation(ctx context.Context, in ManualRun) error {
	if Who(ctx).Review {
		return forbidden("What you publish needs approval, so you cannot start automations.")
	}
	x, err := a.Automation(ctx, in.ID)
	if err != nil {
		return err
	}
	vars := map[string]string{}
	if in.Contact != "" && in.Thread == "" {
		_ = a.DB.R.QueryRowContext(ctx, "SELECT id FROM threads WHERE contact_id = ? AND kind = 'dm' ORDER BY last_at DESC LIMIT 1", in.Contact).Scan(&in.Thread)
		if in.Thread == "" {
			return conflict("This contact has no private conversation with you yet.").with("Networks only let you write to people who wrote first.")
		}
	}
	if in.Thread != "" {
		t, err := a.GetThread(ctx, in.Thread)
		if err != nil {
			return err
		}
		ac, err := a.Account(ctx, t.Account)
		if err != nil {
			return err
		}
		i := slices.IndexFunc(t.Items, func(m Item) bool { return m.ID == in.Thread })
		for j := len(t.Items) - 1; i < 0 && j >= 0; j-- {
			if !t.Items[j].Mine {
				i = j
			}
		}
		if i >= 0 {
			vars = itemVars(Event{Account: ac, Item: &t.Items[i], Thread: t})
		}
	}
	for k, v := range in.Vars {
		if !strings.HasPrefix(k, "_") {
			vars[k] = v
		}
	}
	return a.start(ctx, x.ID, store.ID("manual"), vars)
}

// WebhookAutomation returns the automation that an address starts.
func (a *App) WebhookAutomation(ctx context.Context, token string) (id string, err error) {
	if a.DB.R.QueryRowContext(ctx, "SELECT id FROM automations WHERE kind = 'webhook' AND enabled = 1 AND json_extract(state, '$.token') = ?", token).Scan(&id) != nil {
		return "", missing("webhook")
	}
	return id, nil
}

// IncomingWebhook starts an automation with what a program sent.
func (a *App) IncomingWebhook(ctx context.Context, id string, body map[string]any) error {
	vars := map[string]string{}
	flatten("", body, vars)
	key := cmp.Or(vars["id"], store.ID("hook"))
	return a.start(ctx, id, key, vars)
}

// flatten turns {"a": {"b": 1}} into a.b = 1.
func flatten(prefix string, v any, out map[string]string) {
	if len(out) > 200 {
		return
	}
	switch v := v.(type) {
	case map[string]any:
		for k, x := range v {
			flatten(strings.TrimPrefix(prefix+"."+k, "."), x, out)
		}
	case []any:
		for i, x := range v {
			flatten(prefix+"."+strconv.Itoa(i), x, out)
		}
	case string:
		out[strings.TrimLeft(prefix, "_")] = v
	case nil:
	default:
		out[strings.TrimLeft(prefix, "_")] = strings.Trim(store.JSON(v), `"`)
	}
}

// Run is one execution of an automation.
type Run struct {
	ID         string            `json:"id"`
	Automation string            `json:"automationId"`
	Status     string            `json:"status" doc:"waiting, running, done, stopped or failed."`
	Step       int               `json:"step" doc:"Steps done so far."`
	Next       *time.Time        `json:"nextAt,omitempty"`
	About      map[string]string `json:"about"`
	Log        []RunLog          `json:"log"`
	At         time.Time         `json:"at"`
}

// RunLog is what one step did.
type RunLog struct {
	Step int       `json:"step"`
	Type string    `json:"type"`
	Did  string    `json:"did"`
	OK   bool      `json:"ok"`
	At   time.Time `json:"at"`
}

// RunQuery filters runs.
type RunQuery struct {
	ID     string `path:"id"`
	Status string `query:"status"`
	Cursor string `query:"cursor"`
	Limit  int    `query:"limit"`
}

// ListRuns returns the runs of an automation, newest first.
func (a *App) ListRuns(ctx context.Context, q RunQuery) (*List[Run], error) {
	limit := page(q.Limit, 50)
	if err := among("status", q.Status, "waiting", "running", "done", "stopped", "failed"); err != nil {
		return nil, err
	}
	where, args := "automation_id = ?", []any{q.ID}
	if q.Status != "" {
		where, args = where+" AND status = ?", append(args, q.Status)
	}
	if q.Cursor != "" {
		where, args = where+" AND id < ?", append(args, q.Cursor)
	}
	rows, err := a.DB.R.QueryContext(ctx, "SELECT id, automation_id, status, step, due_at, vars, log, created_at FROM runs WHERE "+where+" ORDER BY id DESC LIMIT ?", append(args, limit+1)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := &List[Run]{Data: []Run{}}
	for rows.Next() {
		r := Run{Log: []RunLog{}, About: map[string]string{}}
		var vars, log string
		var due, at int64
		if err := rows.Scan(&r.ID, &r.Automation, &r.Status, &r.Step, &due, &vars, &log, &at); err != nil {
			return nil, err
		}
		var all map[string]string
		store.Into(vars, &all)
		for k, v := range all {
			if !strings.HasPrefix(k, "_") && len(r.About) < 12 {
				r.About[k] = social.Truncate(v, 200)
			}
		}
		store.Into(log, &r.Log)
		r.At = store.Time(at)
		if r.Status == "waiting" {
			r.Next = when2(due)
		}
		out.Data = append(out.Data, r)
	}
	if len(out.Data) > limit {
		out.Data = out.Data[:limit]
		out.Next = out.Data[limit-1].ID
	}
	return out, rows.Err()
}

func (a *App) dueRuns(ctx context.Context) time.Time {
	var id string
	var at int64
	for {
		if a.DB.R.QueryRowContext(ctx, "SELECT id, due_at FROM runs WHERE status = 'waiting' ORDER BY due_at LIMIT 1").Scan(&id, &at) != nil {
			return time.Time{}
		}
		if at > a.now() {
			return store.Time(at)
		}
		if _, err := a.DB.W.ExecContext(ctx, "UPDATE runs SET status = 'running' WHERE id = ?", id); err != nil {
			return a.Now().Add(10 * time.Second)
		}
		one := id
		if !a.spawn(a.chores, func() { a.run(ctx, one) }) {
			_, _ = a.DB.W.ExecContext(ctx, "UPDATE runs SET status = 'waiting' WHERE id = ?", id)
			return time.Time{}
		}
	}
}

// run executes the steps of a run until it ends or has to wait. The position
// is saved before each step, so a crash skips a step instead of repeating it.
func (a *App) run(ctx context.Context, id string) {
	var automation, rawVars, rawLog, rawSteps, name string
	var step int
	var enabled bool
	err := a.DB.R.QueryRowContext(ctx, "SELECT r.automation_id, r.step, r.vars, r.log, a.steps, a.name, a.enabled FROM runs r JOIN automations a ON a.id = r.automation_id WHERE r.id = ?", id).
		Scan(&automation, &step, &rawVars, &rawLog, &rawSteps, &name, &enabled)
	if err != nil {
		return
	}
	ctx = As(ctx, &Actor{Kind: "system", ID: automation, Name: "Automation: " + name, Role: "owner"})
	var steps []Step
	vars := map[string]string{}
	log := []RunLog{}
	store.Into(rawSteps, &steps)
	store.Into(rawVars, &vars)
	store.Into(rawLog, &log)
	save := func(status string, due int64) {
		_, err := a.DB.W.ExecContext(ctx, "UPDATE runs SET status = ?, step = ?, due_at = ?, vars = ?, log = ? WHERE id = ?", status, step, due, store.JSON(vars), store.JSON(log), id)
		if err != nil {
			a.Log.Error("saving an automation run", "run", id, "err", err)
		}
	}
	if !enabled {
		log = append(log, RunLog{Step: step + 1, Type: "stop", Did: "The automation was turned off.", OK: true, At: a.Now()})
		save("stopped", 0)
		return
	}
	for step < len(steps) {
		s := steps[step]
		note := func(ok bool, did string) {
			log = append(log, RunLog{Step: step, Type: s.Type, Did: did, OK: ok, At: a.Now()})
		}
		step++
		if s.If != nil && !a.holds(ctx, s.If, vars) {
			note(true, "Skipped, because the condition was not met.")
			continue
		}
		if s.Type == "stop" {
			note(true, "Stopped.")
			save("stopped", 0)
			return
		}
		if s.Type == "wait" {
			d, _ := parseWait(s.For)
			note(true, "Waited "+s.For+".")
			save("waiting", a.now()+d.Milliseconds())
			return
		}
		save("running", 0)
		did, err := a.perform(ctx, s, automation, vars)
		if err != nil {
			kind := errKind(err)
			tries, _ := strconv.Atoi(vars["_tries"])
			if (kind == social.RateLimit || kind == social.Transient) && tries < 4 {
				step--
				vars["_tries"] = strconv.Itoa(tries + 1)
				save("waiting", a.now()+backoff[tries].Milliseconds())
				return
			}
			note(false, err.Error())
			save("failed", 0)
			return
		}
		delete(vars, "_tries")
		note(true, did)
	}
	save("done", 0)
}

func errKind(err error) social.Kind {
	var own *Error
	if errors.As(err, &own) {
		return social.Kind(own.Code)
	}
	return social.KindOf(err)
}

func (a *App) holds(ctx context.Context, c *Condition, vars map[string]string) bool {
	have := vars[c.Field]
	if c.Field == "tags" && vars["_contact"] != "" {
		if p, err := a.Contact(ctx, vars["_contact"]); err == nil {
			have = "," + strings.Join(p.Tags, ",") + ","
		}
		want := "," + c.Value + ","
		return strings.Contains(strings.ToLower(have), strings.ToLower(want)) == !strings.HasPrefix(c.Is, "not_")
	}
	low, want := strings.ToLower(have), strings.ToLower(c.Value)
	switch c.Is {
	case "contains":
		return strings.Contains(low, want)
	case "not_contains":
		return !strings.Contains(low, want)
	case "equals":
		return low == want
	case "not_equals":
		return low != want
	}
	x, err1 := strconv.ParseFloat(have, 64)
	y, err2 := strconv.ParseFloat(c.Value, 64)
	return err1 == nil && err2 == nil && (c.Is == "above" && x > y || c.Is == "below" && x < y)
}

// fill replaces {name} with its value. Unknown names become empty.
func fill(text string, vars map[string]string) string {
	out := varPattern.ReplaceAllStringFunc(text, func(m string) string {
		key := m[1 : len(m)-1]
		if strings.HasPrefix(key, "_") {
			return ""
		}
		return vars[key]
	})
	return strings.TrimSpace(out)
}

// say picks the next variation of a step's text.
func (a *App) say(ctx context.Context, s Step, automation string, vars map[string]string) string {
	texts := s.Texts
	if strings.TrimSpace(s.Text) != "" {
		texts = append([]string{s.Text}, texts...)
	}
	var n int
	_ = a.DB.R.QueryRowContext(ctx, "SELECT count(*) FROM runs WHERE automation_id = ?", automation).Scan(&n)
	return fill(texts[n%len(texts)], vars)
}

// perform does one step and says what it did.
func (a *App) perform(ctx context.Context, s Step, automation string, vars map[string]string) (string, error) {
	item := vars["_item"]
	switch s.Type {
	case "reply", "private_reply", "message":
		text := a.say(ctx, s, automation, vars)
		target := item
		if s.Type == "message" {
			target = ""
			_ = a.DB.R.QueryRowContext(ctx, "SELECT id FROM threads WHERE contact_id = ? AND account_id = ? AND kind = 'dm' ORDER BY last_at DESC LIMIT 1", vars["_contact"], vars["_account"]).Scan(&target)
			if target == "" {
				return "", errors.New("There is no private conversation with this person, and networks only let you write to people who wrote first.")
			}
		}
		if target == "" {
			return "", errors.New("There is nothing to answer.")
		}
		_, err := a.Reply(ctx, ReplyInput{ID: target, Text: text, Private: s.Type == "private_reply"})
		return "Sent: " + social.Truncate(text, 160), err
	case "like", "hide", "delete":
		_, err := a.Moderate(ctx, ModerateInput{ID: item, Action: s.Type})
		return map[string]string{"like": "Liked it.", "hide": "Hid it.", "delete": "Deleted it."}[s.Type], err
	case "tag", "untag":
		c, err := a.Contact(ctx, vars["_contact"])
		if err != nil {
			return "", errors.New("There is no contact to tag.")
		}
		tag := fill(s.Tag, vars)
		tags := slices.DeleteFunc(slices.Clone(c.Tags), func(t string) bool { return strings.EqualFold(t, tag) })
		if s.Type == "tag" {
			tags = append(tags, tag)
		}
		list := Strings(tags)
		_, err = a.UpdateContact(ctx, ContactInput{ID: c.ID, Tags: &list})
		return map[string]string{"tag": "Added the tag " + tag + ".", "untag": "Removed the tag " + tag + "."}[s.Type], err
	case "post":
		text, at := a.say(ctx, s, automation, vars), cmp.Or(s.At, "now")
		in := PostInput{Text: &text, To: &s.To, At: &at, Review: &s.Review}
		media := Strings{}
		for _, m := range s.Media {
			if m = fill(m, vars); m != "" {
				media = append(media, m)
			}
		}
		in.Media = &media
		p, err := a.CreatePost(ctx, in)
		if err != nil {
			return "", err
		}
		return "Created a post: " + p.ID, nil
	case "comment":
		text := a.say(ctx, s, automation, vars)
		return "Commented: " + social.Truncate(text, 160), a.commentOn(ctx, vars["_account"], vars["_remote"], text)
	case "repost":
		by := []string(s.To)
		if len(by) == 0 {
			by = []string{vars["_account"]}
		}
		list, err := a.resolve(ctx, by, "")
		if err != nil {
			return "", err
		}
		n := 0
		for _, x := range list {
			if x.Platform != vars["platform"] {
				continue
			}
			if err := a.Engage(ctx, EngageInput{Account: x.ID, Action: social.Repost, Target: cmp.Or(vars["link"], vars["_remote"])}); err != nil {
				return "", err
			}
			n++
		}
		if n == 0 {
			return "", errors.New("None of the accounts is on the network of this post.")
		}
		return fmt.Sprintf("Reposted from %d accounts.", n), nil
	case "webhook":
		about := map[string]string{}
		for k, v := range vars {
			if !strings.HasPrefix(k, "_") {
				about[k] = v
			}
		}
		code, _, err := a.post(ctx, s.URL, []byte(store.JSON(map[string]any{"automationId": automation, "data": about})), nil)
		if err == nil && (code < 200 || code > 299) {
			err = &social.Error{Kind: social.Transient, Message: fmt.Sprintf("%s answered %d.", s.URL, code)}
		}
		return fmt.Sprintf("Sent to %s.", s.URL), err
	}
	return "", errors.New("unknown step")
}

// commentOn writes a comment under one of your own published posts.
func (a *App) commentOn(ctx context.Context, account, remote, text string) error {
	x, err := a.Account(ctx, account)
	if err != nil {
		return err
	}
	c, ok := social.Get(x.Platform).(social.Commenter)
	if !ok || remote == "" {
		return social.ErrUnsupported("Commenting")
	}
	if err := a.afford(ctx, x); err != nil {
		return err
	}
	sa, err := a.ready(ctx, x)
	if err != nil {
		return a.explainFor(ctx, x, err)
	}
	if _, err := c.Reply(ctx, sa, social.Comment{PostID: remote}, text); err != nil {
		return a.explainFor(ctx, x, err)
	}
	return nil
}

// performance starts automations for posts that reached a number.
func (a *App) performance(ctx context.Context, x *Account, remote, link, text string, stats social.Metrics, published time.Time) {
	list, err := a.automations(ctx, "WHERE enabled = 1 AND kind = 'post_performance' AND enabled_at <= ?", store.MS(published))
	if err != nil {
		return
	}
	for _, m := range list {
		if v, ok := stats[m.Trigger.Metric]; ok && v >= m.Trigger.Above && fits(&m.Trigger, x.ID, x.Platform) {
			_ = a.start(ctx, m.ID, x.ID+"/"+remote, map[string]string{"text": text, "link": link, "platform": x.Platform, m.Trigger.Metric: itoa(v), "_account": x.ID, "_remote": remote})
		}
	}
}

const feedEvery = 15 * time.Minute

// dueWatches reads the feeds automations follow.
func (a *App) dueWatches(ctx context.Context) time.Time {
	var id, trigger, state string
	var at int64
	for {
		if a.DB.R.QueryRowContext(ctx, "SELECT id, trigger, state, check_at FROM automations WHERE kind = 'rss' AND enabled = 1 ORDER BY check_at LIMIT 1").Scan(&id, &trigger, &state, &at) != nil {
			return time.Time{}
		}
		if at > a.now() {
			return store.Time(at)
		}
		_, _ = a.DB.W.ExecContext(ctx, "UPDATE automations SET check_at = ? WHERE id = ?", a.now()+feedEvery.Milliseconds(), id)
		var t Trigger
		var st autoState
		store.Into(trigger, &t)
		store.Into(state, &st)
		one := id
		if !a.spawn(a.chores, func() { a.watch(ctx, one, t, st) }) {
			_, _ = a.DB.W.ExecContext(ctx, "UPDATE automations SET check_at = ? WHERE id = ?", at, id)
			return time.Time{}
		}
	}
}

func (a *App) watch(ctx context.Context, id string, t Trigger, st autoState) {
	entries, _, err := a.readFeed(ctx, t.Feed)
	first := st.Seen == nil
	st.Error = ""
	if err != nil {
		st.Error = err.Error()
	} else {
		seen := []string{}
		slices.Reverse(entries) // oldest first, so posts go out in order
		for _, e := range entries {
			key := store.Hash(cmp.Or(e["id"], e["link"], e["title"]))[:16]
			seen = append(seen, key)
			if first || slices.Contains(st.Seen, key) || !hasKeyword(&t, e["title"]+" "+e["text"]) {
				continue // what was there before the automation is not news
			}
			delete(e, "id")
			if err := a.start(ctx, id, key, e); err != nil {
				a.Log.Error("starting an automation", "err", err)
			}
		}
		for _, k := range st.Seen {
			if len(seen) < 500 && !slices.Contains(seen, k) {
				seen = append(seen, k)
			}
		}
		st.Seen = seen
	}
	_, _ = a.DB.W.ExecContext(ctx, "UPDATE automations SET state = ? WHERE id = ? AND kind = 'rss'", store.JSON(st), id)
}

var tags = regexp.MustCompile(`<[^>]*>`)

// readFeed returns the entries of an RSS or Atom feed, newest first.
func (a *App) readFeed(ctx context.Context, link string) (entries []map[string]string, title string, err error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, link, nil)
	if err != nil {
		return nil, "", err
	}
	req.Header.Set("User-Agent", social.UserAgent)
	res, err := netguard.Client(true).Do(req)
	if err != nil {
		return nil, "", err
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return nil, "", fmt.Errorf("the server answered %d", res.StatusCode)
	}
	return parseFeed(io.LimitReader(res.Body, 8<<20))
}

func parseFeed(r io.Reader) (entries []map[string]string, title string, err error) {
	type media struct {
		URL  string `xml:"url,attr"`
		Type string `xml:"type,attr"`
	}
	type link struct {
		Href string `xml:"href,attr"`
		Rel  string `xml:"rel,attr"`
		Text string `xml:",chardata"`
	}
	type entry struct {
		Title       string  `xml:"title"`
		Links       []link  `xml:"link"`
		GUID        string  `xml:"guid"`
		ID          string  `xml:"id"`
		Description string  `xml:"description"`
		Summary     string  `xml:"summary"`
		Content     string  `xml:"content"`
		Enclosure   []media `xml:"enclosure"`
		Media       []media `xml:"http://search.yahoo.com/mrss/ content"`
		Thumb       []media `xml:"http://search.yahoo.com/mrss/ thumbnail"`
	}
	var doc struct {
		Title   string  `xml:"title"`
		Entries []entry `xml:"entry"`
		Items   []entry `xml:"item"`
		Channel struct {
			Title string  `xml:"title"`
			Items []entry `xml:"item"`
		} `xml:"channel"`
	}
	d := xml.NewDecoder(r)
	d.Strict = false
	d.CharsetReader = func(charset string, in io.Reader) (io.Reader, error) { return in, nil }
	if err := d.Decode(&doc); err != nil {
		return nil, "", errors.New("this is not an RSS or Atom feed")
	}
	clean := func(s string) string {
		return strings.Join(strings.Fields(html.UnescapeString(tags.ReplaceAllString(html.UnescapeString(s), " "))), " ")
	}
	for _, e := range slices.Concat(doc.Channel.Items, doc.Items, doc.Entries) {
		v := map[string]string{"title": clean(e.Title), "text": social.Truncate(clean(cmp.Or(e.Description, e.Summary, e.Content)), 2000), "id": cmp.Or(e.GUID, e.ID)}
		for _, l := range e.Links {
			if u := strings.TrimSpace(cmp.Or(l.Href, l.Text)); u != "" && (v["link"] == "" || l.Rel == "alternate") {
				v["link"] = u
			}
		}
		for _, m := range slices.Concat(e.Media, e.Enclosure, e.Thumb) {
			if v["image"] == "" && m.URL != "" && (strings.HasPrefix(m.Type, "image/") || m.Type == "") {
				v["image"] = m.URL
			}
		}
		entries = append(entries, v)
	}
	return entries, clean(cmp.Or(doc.Channel.Title, doc.Title)), nil
}
