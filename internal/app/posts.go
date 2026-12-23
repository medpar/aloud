package app

import (
	"bytes"
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/medpar/vocero/internal/social"
	"github.com/medpar/vocero/internal/store"
)

// Post statuses.
const (
	Draft      = "draft"      // not going out until someone schedules it
	InReview   = "review"     // waiting for approval
	Scheduled  = "scheduled"  // goes out at its time
	Publishing = "publishing" // going out now, or waiting to try again
	Published  = "published"
	Partial    = "partial" // out on some accounts, failed on others
	Failed     = "failed"
	Removed    = "removed" // deleted from the networks
)

// Target statuses. A target is one account a post goes to.
const (
	held    = "held"    // the post is a draft or in review
	waiting = "pending" // goes out at due_at
	// then Publishing, Published, Failed or Removed.
)

// Strings is a list that also accepts a single string in JSON.
type Strings []string

// UnmarshalJSON reads "x" as ["x"].
func (s *Strings) UnmarshalJSON(b []byte) error {
	if len(b) > 0 && b[0] == '"' {
		var one string
		if err := json.Unmarshal(b, &one); err != nil {
			return err
		}
		*s = nil
		if one != "" {
			*s = Strings{one}
		}
		return nil
	}
	return json.Unmarshal(b, (*[]string)(s))
}

// ThreadPart is one follow-up post of a thread.
type ThreadPart struct {
	Text  string  `json:"text"`
	Media Strings `json:"media,omitempty" doc:"Media ids or public URLs."`
}

// UnmarshalJSON also accepts a plain string.
func (t *ThreadPart) UnmarshalJSON(b []byte) error {
	if len(b) > 0 && b[0] == '"' {
		return json.Unmarshal(b, &t.Text)
	}
	type plain ThreadPart
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	return d.Decode((*plain)(t))
}

// Custom replaces parts of a post for one account. Absent parts stay as they are.
type Custom struct {
	Text         *string        `json:"text,omitempty"`
	Media        *Strings       `json:"media,omitempty" doc:"Media ids or public URLs."`
	Thread       *[]ThreadPart  `json:"thread,omitempty"`
	FirstComment *string        `json:"firstComment,omitempty"`
	Options      social.Options `json:"options,omitempty"`
}

// Repeat publishes a post again and again.
type Repeat struct {
	Every      int        `json:"every,omitempty" doc:"Default 1."`
	Unit       string     `json:"unit" doc:"day, week or month."`
	Count      int        `json:"count,omitempty" doc:"Stop after this many posts, counting the first."`
	Until      *time.Time `json:"until,omitempty" doc:"Stop after this time."`
	Variations []string   `json:"variations,omitempty" doc:"Texts to rotate through, so the same words do not repeat."`
	Done       int        `json:"done,omitempty" doc:"Posts made so far. Set by Vocero."`
	From       *time.Time `json:"from,omitempty" doc:"First time of the series. Set by Vocero."`
}

// ReviewState is where a post is in approval.
type ReviewState struct {
	Status string    `json:"status" doc:"requested, approved or changes."`
	By     string    `json:"by,omitempty"`
	At     time.Time `json:"at,omitzero"`
	Note   string    `json:"note,omitempty"`
}

// PostInput creates or changes a post. When changing, absent fields stay.
type PostInput struct {
	ID             string                     `path:"id" json:"-"`
	Text           *string                    `json:"text,omitempty" doc:"What to say."`
	To             *Strings                   `json:"to,omitempty" doc:"Where to publish: account ids, a network name when you have one account there (x), network:username (x:acme), group:name, or all."`
	Media          *Strings                   `json:"media,omitempty" doc:"Media ids or public URLs, in order. URLs are downloaded."`
	Thread         *[]ThreadPart              `json:"thread,omitempty" doc:"Posts that follow the first one. Each is a string or {text, media}."`
	FirstComment   *string                    `json:"firstComment,omitempty" doc:"A comment to add under the post once it is out."`
	At             *string                    `json:"at,omitempty" doc:"now, queue, draft, an ISO 8601 time, or words like \"in 2h\", \"tomorrow 09:00\", \"friday 6pm\". Without it a new post is a draft."`
	Timezone       *string                    `json:"timezone,omitempty" doc:"For times without an offset. Default: the profile's."`
	Queue          string                     `json:"queueId,omitempty" doc:"Queue to use with at: queue. Default: the profile's first."`
	Profile        string                     `json:"profileId,omitempty" doc:"Default: the profile of the accounts."`
	Options        *map[string]social.Options `json:"options,omitempty" doc:"Settings of each network, by network name: {\"youtube\": {\"title\": \"...\"}}. See the platform list."`
	Custom         *map[string]Custom         `json:"custom,omitempty" doc:"Different text, media, thread, firstComment or options for one account or network. Keys work like to."`
	Tags           *Strings                   `json:"tags,omitempty"`
	Repeat         *Repeat                    `json:"repeat,omitempty" doc:"Publish it again on a rhythm. A unit of none stops it."`
	Review         *bool                      `json:"review,omitempty" doc:"Wait for a person to approve it before it goes out."`
	TrackLinks     bool                       `json:"trackLinks,omitempty" doc:"Replace links with short ones that count clicks."`
	AllowDuplicate bool                       `json:"allowDuplicate,omitempty" doc:"Publish even when the same text went to the same account within a day."`
	DryRun         bool                       `json:"dryRun,omitempty" doc:"Check everything and return the result without saving."`
	IdempotencyKey string                     `json:"idempotencyKey,omitempty" doc:"Any unique string. Sending the same request twice with it creates one post."`
}

// Target is a post on one account.
type Target struct {
	ID          string         `json:"id"`
	Account     string         `json:"accountId"`
	Platform    string         `json:"platform"`
	Username    string         `json:"username,omitempty"`
	Status      string         `json:"status" doc:"held, pending, publishing, published, failed or removed."`
	URL         string         `json:"url,omitempty" doc:"Public link of the published post."`
	RemoteID    string         `json:"remoteId,omitempty"`
	Error       *TargetError   `json:"error,omitempty"`
	Warnings    []string       `json:"warnings,omitempty"`
	RetryAt     *time.Time     `json:"retryAt,omitempty" doc:"When Vocero tries again."`
	Attempts    int            `json:"attempts,omitempty"`
	Cost        float64        `json:"cost,omitempty" doc:"US dollars charged by the network."`
	PublishedAt *time.Time     `json:"publishedAt,omitempty"`
	Custom      *Custom        `json:"custom,omitempty"`
	Stats       social.Metrics `json:"stats,omitempty" doc:"Latest metrics. A metric that is absent is one the network does not report."`
}

// TargetError says why a post did not go out.
type TargetError struct {
	Kind    string `json:"kind" doc:"invalid, auth, rate_limit, transient, uncertain (it may be live, look before retrying) or unsupported."`
	Message string `json:"message"`
	Fix     string `json:"fix,omitempty"`
}

// Post is a post with everything it goes to.
type Post struct {
	ID           string                    `json:"id"`
	ProfileID    string                    `json:"profileId"`
	Status       string                    `json:"status" doc:"draft, review, scheduled, publishing, published, partial, failed or removed."`
	Text         string                    `json:"text"`
	Media        []Media                   `json:"media,omitempty"`
	Thread       []ThreadPart              `json:"thread,omitempty"`
	FirstComment string                    `json:"firstComment,omitempty"`
	Options      map[string]social.Options `json:"options,omitempty"`
	Tags         []string                  `json:"tags,omitempty"`
	At           *time.Time                `json:"at,omitempty" doc:"When it goes out."`
	Timezone     string                    `json:"timezone"`
	QueueID      string                    `json:"queueId,omitempty"`
	Repeat       *Repeat                   `json:"repeat,omitempty"`
	ParentID     string                    `json:"parentId,omitempty" doc:"First post of a repeating series."`
	Review       *ReviewState              `json:"review,omitempty"`
	Author       string                    `json:"author"`
	AuthorKind   string                    `json:"authorKind" doc:"user, agent, system or guest."`
	Targets      []Target                  `json:"targets"`
	Issues       []Issue                   `json:"issues,omitempty" doc:"What to fix (error) or know (warning). Set when creating, changing or checking."`
	Cost         float64                   `json:"estimatedCost,omitempty" doc:"US dollars the networks will charge."`
	Created      time.Time                 `json:"createdAt"`
	Updated      time.Time                 `json:"updatedAt"`
	PublishedAt  *time.Time                `json:"publishedAt,omitempty"`
	media        []string
	inLine       bool // holds the lock on free queue slots
}

const postColumns = `id, profile_id, status, text, media, thread, first_comment, options, tags, scheduled_at, timezone, queue_id, repeat, parent_id, review, author, author_kind, created_at, updated_at, published_at`

// readPosts runs a query over postColumns and loads targets and media.
func (a *App) readPosts(ctx context.Context, tail string, args ...any) ([]Post, error) {
	rows, err := a.DB.R.QueryContext(ctx, "SELECT "+postColumns+" FROM posts "+tail, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Post{}
	at := map[string]int{}
	var files []string
	for rows.Next() {
		var p Post
		var media, thread, options, tags, repeat, review string
		var when, created, updated, published int64
		if err := rows.Scan(&p.ID, &p.ProfileID, &p.Status, &p.Text, &media, &thread, &p.FirstComment, &options, &tags, &when, &p.Timezone, &p.QueueID,
			&repeat, &p.ParentID, &review, &p.Author, &p.AuthorKind, &created, &updated, &published); err != nil {
			return nil, err
		}
		store.Into(media, &p.media)
		store.Into(thread, &p.Thread)
		store.Into(options, &p.Options)
		store.Into(tags, &p.Tags)
		store.Into(repeat, &p.Repeat)
		store.Into(review, &p.Review)
		p.At, p.PublishedAt = when2(when), when2(published)
		p.Created, p.Updated = store.Time(created), store.Time(updated)
		p.Targets = []Target{}
		files = append(files, p.media...)
		at[p.ID] = len(out)
		out = append(out, p)
	}
	if err := rows.Err(); err != nil || len(out) == 0 {
		return out, err
	}
	ids := slices.Collect(maps.Keys(at))
	rows, err = a.DB.R.QueryContext(ctx, `SELECT t.post_id, t.id, t.account_id, t.platform, a.username, a.name, t.status, t.url, t.remote_id, t.error, t.warnings, t.due_at, t.attempts, t.cost, t.published_at, t.custom, coalesce(r.stats, '')
		FROM targets t JOIN accounts a ON a.id = t.account_id LEFT JOIN remote_posts r ON r.account_id = t.account_id AND r.remote_id = t.remote_id AND t.remote_id <> '' WHERE t.post_id IN (`+marks(len(ids))+`) ORDER BY t.id`, anys(ids)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var t Target
		var post, name, problem, warnings, custom, stats string
		var due, published int64
		if err := rows.Scan(&post, &t.ID, &t.Account, &t.Platform, &t.Username, &name, &t.Status, &t.URL, &t.RemoteID, &problem, &warnings, &due, &t.Attempts, &t.Cost, &published, &custom, &stats); err != nil {
			return nil, err
		}
		t.Username = cmp.Or(t.Username, name)
		store.Into(problem, &t.Error)
		store.Into(warnings, &t.Warnings)
		store.Into(custom, &t.Custom)
		store.Into(stats, &t.Stats)
		if t.Status == waiting && t.Attempts > 0 {
			t.RetryAt = when2(due)
		}
		t.PublishedAt = when2(published)
		p := &out[at[post]]
		p.Targets = append(p.Targets, t)
	}
	if err := rows.Err(); err != nil || len(files) == 0 {
		return out, err
	}
	library, err := a.mediaByID(ctx, files)
	for i := range out {
		for _, id := range out[i].media {
			if m, ok := library[id]; ok {
				out[i].Media = append(out[i].Media, m)
			}
		}
	}
	return out, err
}

func (a *App) mediaByID(ctx context.Context, ids []string) (map[string]Media, error) {
	slices.Sort(ids)
	ids = slices.Compact(ids)
	rows, err := a.DB.R.QueryContext(ctx, "SELECT "+mediaColumns+" FROM media WHERE id IN ("+marks(len(ids))+")", anys(ids)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]Media{}
	for rows.Next() {
		m, err := a.scanMedia(rows)
		if err != nil {
			return nil, err
		}
		out[m.ID] = *m
	}
	return out, rows.Err()
}

func when2(ms int64) *time.Time {
	if ms == 0 {
		return nil
	}
	t := store.Time(ms)
	return &t
}

// Post returns one post the actor may see.
func (a *App) Post(ctx context.Context, id string) (*Post, error) {
	got, err := a.readPosts(ctx, "WHERE id = ?", id)
	if err != nil {
		return nil, err
	}
	if len(got) == 0 || !Who(ctx).Sees(got[0].ProfileID) {
		return nil, missing("post")
	}
	return &got[0], nil
}

// PostQuery filters posts.
type PostQuery struct {
	Profile  string `query:"profileId"`
	Status   string `query:"status" doc:"draft, review, scheduled, publishing, published, partial, failed or removed. Several can go together, separated by commas."`
	Account  string `query:"accountId"`
	Platform string `query:"platform"`
	Tag      string `query:"tag"`
	Search   string `query:"q" doc:"Text to find."`
	From     string `query:"from" doc:"Posts going out from this day or time, such as 2027-01-15."`
	Until    string `query:"until" doc:"Posts going out until this day, included, or before this time."`
	Cursor   string `query:"cursor"`
	Limit    int    `query:"limit" doc:"1 to 200. Default 50."`
}

// The time a post is sorted by: when it went out, goes out, or was last changed.
const postTime = "CASE WHEN published_at > 0 THEN published_at WHEN scheduled_at > 0 THEN scheduled_at ELSE updated_at END"

// ListPosts returns posts. Upcoming ones come soonest first, others newest first.
func (a *App) ListPosts(ctx context.Context, q PostQuery) (*List[Post], error) {
	limit := page(q.Limit, 50)
	if err := cmp.Or(among("status", q.Status, Draft, InReview, Scheduled, Publishing, Published, Partial, Failed, Removed), network(q.Platform)); err != nil {
		return nil, err
	}
	where, args := scope(ctx, "profile_id")
	and := func(cond string, v ...any) { where, args = where+" AND "+cond, append(args, v...) }
	if q.Profile != "" {
		and("profile_id = ?", q.Profile)
	}
	order, sign := "DESC", "<"
	if q.Status != "" {
		list := strings.Split(q.Status, ",")
		and("status IN ("+marks(len(list))+")", anys(list)...)
		if !slices.ContainsFunc(list, func(s string) bool { return s != Scheduled && s != InReview && s != Publishing }) {
			order, sign = "ASC", ">"
		}
	}
	if q.Account != "" {
		and("EXISTS (SELECT 1 FROM targets t WHERE t.post_id = posts.id AND t.account_id = ?)", q.Account)
	}
	if q.Platform != "" {
		and("EXISTS (SELECT 1 FROM targets t WHERE t.post_id = posts.id AND t.platform = ?)", q.Platform)
	}
	if q.Tag != "" {
		and("EXISTS (SELECT 1 FROM json_each(iif(posts.tags = '', '[]', posts.tags)) WHERE value = ?)", q.Tag)
	}
	if q.Search != "" {
		and("instr(lower(text), lower(?))", q.Search)
	}
	for _, b := range []struct{ v, cond, field string }{{q.From, "scheduled_at >= ?", "from"}, {q.Until, "scheduled_at < ? AND scheduled_at > 0", "until"}} {
		if b.v != "" {
			tz := a.zone(ctx, q.Profile)
			t, err := time.ParseInLocation(time.DateOnly, b.v, tz)
			if err == nil && b.field == "until" {
				t = t.AddDate(0, 0, 1)
			}
			if err != nil {
				t, err = ParseWhen(b.v, a.Now(), tz)
			}
			if err != nil {
				return nil, bad(b.field, "%q is not a day or a time.", b.v).with("Write it as 2027-01-15 or 2027-01-15T09:00.")
			}
			and(b.cond, store.MS(t))
		}
	}
	if q.Cursor != "" {
		at, id, ok := strings.Cut(q.Cursor, ".")
		if !ok {
			return nil, bad("cursor", "This cursor is not valid.")
		}
		and("("+postTime+", id) "+sign+" (CAST(? AS INTEGER), ?)", at, id)
	}
	posts, err := a.readPosts(ctx, "WHERE "+where+" ORDER BY "+postTime+" "+order+", id "+order+" LIMIT ?", append(args, limit+1)...)
	if err != nil {
		return nil, err
	}
	out := &List[Post]{Data: posts}
	if len(posts) > limit {
		out.Data = posts[:limit]
		out.Next = posts[limit-1].cursor()
	}
	return out, nil
}

func (p *Post) cursor() string {
	t := p.Updated
	if p.At != nil {
		t = *p.At
	}
	if p.PublishedAt != nil {
		t = *p.PublishedAt
	}
	return fmt.Sprintf("%d.%s", t.UnixMilli(), p.ID)
}

// Counts is how many posts are in each status.
func (a *App) PostCounts(ctx context.Context, profile string) (map[string]int, error) {
	where, args := scope(ctx, "profile_id")
	if profile != "" {
		where, args = where+" AND profile_id = ?", append(args, profile)
	}
	rows, err := a.DB.R.QueryContext(ctx, "SELECT status, count(*) FROM posts WHERE "+where+" GROUP BY status", args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var s string
		var n int
		if err := rows.Scan(&s, &n); err != nil {
			return nil, err
		}
		out[s] = n
	}
	return out, rows.Err()
}

// resolve finds the accounts named by to.
func (a *App) resolve(ctx context.Context, to []string, profile string) ([]*Account, error) {
	all, err := a.ListAccounts(ctx, AccountQuery{Profile: profile})
	if err != nil {
		return nil, err
	}
	var out []*Account
	add := func(x *Account) {
		if !slices.ContainsFunc(out, func(y *Account) bool { return y.ID == x.ID }) {
			out = append(out, x)
		}
	}
	names := func(list []*Account) string {
		s := make([]string, len(list))
		for i, x := range list {
			s[i] = x.Platform + ":" + cmp.Or(x.Username, x.ID)
		}
		return strings.Join(s, ", ")
	}
	for _, want := range to {
		want = strings.TrimSpace(want)
		low := strings.ToLower(want)
		if low == "all" {
			for i := range all {
				if all[i].Status == "ok" {
					add(&all[i])
				}
			}
			continue
		}
		if name, ok := strings.CutPrefix(want, "group:"); ok || strings.HasPrefix(want, "grp_") {
			groups, err := a.ListGroups(ctx)
			if err != nil {
				return nil, err
			}
			i := slices.IndexFunc(groups, func(g Group) bool { return g.ID == name || strings.EqualFold(g.Name, name) })
			if i < 0 {
				return nil, bad("to", "There is no group called %s.", name)
			}
			for j := range all {
				if slices.Contains(groups[i].Accounts, all[j].ID) {
					add(&all[j])
				}
			}
			continue
		}
		platform, user, both := strings.Cut(low, ":")
		var hits []*Account
		for i := range all {
			x := &all[i]
			name := strings.ToLower(strings.TrimPrefix(x.Username, "@"))
			switch {
			case x.ID == want:
				hits = []*Account{x}
			case both && x.Platform == platform && (name == strings.TrimPrefix(user, "@") || strings.EqualFold(x.Name, user)),
				!both && x.Platform == low,
				!both && name != "" && name == strings.TrimPrefix(low, "@"):
				hits = append(hits, x)
				continue
			default:
				continue
			}
			break
		}
		switch {
		case len(hits) == 0:
			e := bad("to", "No connected account matches %q.", want).with("Connect one first.")
			if len(all) > 0 {
				list := make([]*Account, len(all))
				for i := range all {
					list[i] = &all[i]
				}
				e.Fix = "Use one of: " + names(list) + "."
			}
			return nil, e
		case len(hits) > 1:
			return nil, bad("to", "%q matches several accounts.", want).with("Say which: " + names(hits) + ".")
		}
		add(hits[0])
	}
	for _, x := range out {
		if x.ProfileID != out[0].ProfileID {
			return nil, bad("to", "These accounts belong to different profiles.").with("Create one post for each profile.")
		}
	}
	return out, nil
}

// keep downloads URLs into the library and checks ids.
func (a *App) keep(ctx context.Context, items []string, field string) ([]string, error) {
	out := make([]string, 0, len(items))
	for _, it := range items {
		var m *Media
		var err error
		if strings.Contains(it, "://") {
			m, err = a.FetchMedia(ctx, it)
		} else {
			m, err = a.GetMedia(ctx, it)
		}
		if err != nil {
			var e *Error
			if errors.As(err, &e) {
				e.Field = field
				if e.Status == 404 {
					e = bad(field, "There is no media file %s.", it).with("Upload it first, or pass a public URL.")
				}
				return nil, e
			}
			return nil, err
		}
		out = append(out, m.ID)
	}
	return out, nil
}

func (a *App) keepThread(ctx context.Context, in []ThreadPart) ([]ThreadPart, error) {
	out := make([]ThreadPart, len(in))
	for i, t := range in {
		media, err := a.keep(ctx, t.Media, "thread")
		if err != nil {
			return nil, err
		}
		out[i] = ThreadPart{Text: strings.TrimSpace(t.Text), Media: media}
	}
	return out, nil
}

func (a *App) leaveLine(p *Post) {
	if p.inLine {
		p.inLine = false
		a.queueing.Unlock()
	}
}

// contentFor applies the overrides of one account.
func (p *Post) contentFor(t *Target) content {
	c := content{Text: p.Text, Media: p.media, Thread: p.Thread, FirstComment: p.FirstComment, Options: social.Options{}}
	maps.Copy(c.Options, p.Options[t.Platform])
	if x := t.Custom; x != nil {
		if x.Text != nil {
			c.Text = *x.Text
		}
		if x.Media != nil {
			c.Media = *x.Media
		}
		if x.Thread != nil {
			c.Thread = *x.Thread
		}
		if x.FirstComment != nil {
			c.FirstComment = *x.FirstComment
		}
		maps.Copy(c.Options, x.Options)
	}
	return c
}

// CreatePost writes, checks and schedules a post.
func (a *App) CreatePost(ctx context.Context, in PostInput) (*Post, error) {
	who := Who(ctx)
	idem, hash := "", ""
	if in.IdempotencyKey != "" && !in.DryRun {
		idem, hash = who.ID+":"+in.IdempotencyKey, store.Hash(store.JSON(in))
		if p, err := a.byIdem(ctx, idem, hash); p != nil || err != nil {
			return p, err
		}
	}
	p := &Post{ID: store.ID("post"), Status: Draft, Author: who.Name, AuthorKind: who.Kind, Created: a.Now(), Targets: []Target{}}
	if in.To == nil {
		in.To = &Strings{}
	}
	defer a.leaveLine(p)
	accounts, now, err := a.apply(ctx, p, in)
	if err != nil {
		return nil, err
	}
	// The same request may arrive twice at the same moment. The slower one then
	// fails somewhere below, and answers with the post the faster one made.
	twice := func(err error) (*Post, error) {
		if idem != "" {
			if first, e := a.byIdem(ctx, idem, hash); first != nil || e != nil {
				return first, e
			}
		}
		return nil, err
	}
	if err := a.judge(ctx, p, accounts, in); err != nil {
		return twice(err)
	}
	if in.DryRun {
		p.ID, p.Updated = "", p.Created
		return a.withMedia(ctx, p)
	}
	err = a.DB.Tx(ctx, func(tx *sql.Tx) error {
		_, err := tx.Exec("INSERT INTO posts (id, profile_id, status, text, timezone, author, author_kind, idem, idem_hash, created_at, updated_at) VALUES (?, ?, ?, '', '', ?, ?, ?, ?, ?, ?)",
			p.ID, p.ProfileID, p.Status, p.Author, p.AuthorKind, sql.NullString{String: idem, Valid: idem != ""}, hash, store.MS(p.Created), a.now())
		if err != nil {
			return err
		}
		return a.write(tx, p)
	})
	if err != nil {
		return twice(err)
	}
	return a.saved(ctx, p, "created", now)
}

func (a *App) byIdem(ctx context.Context, idem, hash string) (*Post, error) {
	var id, was string
	err := a.DB.R.QueryRowContext(ctx, "SELECT id, idem_hash FROM posts WHERE idem = ?", idem).Scan(&id, &was)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if was != hash {
		return nil, conflict("This idempotency key was already used for a different post, %s.", id)
	}
	return a.Post(ctx, id)
}

// saved finishes a create or update: log, events and an immediate start.
func (a *App) saved(ctx context.Context, p *Post, verb string, now bool) (*Post, error) {
	detail := map[string]string{Draft: "draft", InReview: "waiting for approval", Scheduled: "scheduled"}[p.Status]
	if now && p.Status == Scheduled {
		detail = "publishing now"
	}
	a.note(ctx, verb+" a post", p.ID, detail)
	out, err := a.Post(ctx, p.ID)
	if err != nil {
		return nil, err
	}
	out.Issues, out.Cost = p.Issues, p.Cost
	a.changed("posts")
	switch p.Status {
	case InReview:
		a.emit(ctx, Event{Type: "post.review_requested", Profile: p.ProfileID, Data: map[string]any{"post": out}})
	case Scheduled:
		a.emit(ctx, Event{Type: "post.scheduled", Profile: p.ProfileID, Data: map[string]any{"post": out}})
	}
	a.Wake()
	return out, nil
}

func (a *App) withMedia(ctx context.Context, p *Post) (*Post, error) {
	lib, err := a.mediaByID(ctx, slices.Clone(p.media))
	for _, id := range p.media {
		p.Media = append(p.Media, lib[id])
	}
	return p, err
}

// apply changes p as in says. It returns the accounts of the post and whether
// it should go out right away.
func (a *App) apply(ctx context.Context, p *Post, in PostInput) (accounts []*Account, now bool, err error) {
	if in.Text != nil {
		p.Text = strings.TrimSpace(*in.Text)
	}
	if in.FirstComment != nil {
		p.FirstComment = strings.TrimSpace(*in.FirstComment)
	}
	if in.Tags != nil {
		p.Tags = nil
		for _, t := range *in.Tags {
			if t = strings.TrimSpace(t); t != "" && !slices.Contains(p.Tags, t) {
				p.Tags = append(p.Tags, t)
			}
		}
	}
	if in.Media != nil {
		if p.media, err = a.keep(ctx, *in.Media, "media"); err != nil {
			return nil, false, err
		}
	}
	if in.Thread != nil {
		if p.Thread, err = a.keepThread(ctx, *in.Thread); err != nil {
			return nil, false, err
		}
	}
	if in.Options != nil {
		p.Options = map[string]social.Options{}
		for k, o := range *in.Options {
			if social.Get(k) == nil {
				return nil, false, bad("options", "There is no network called %s.", k).with("Options are grouped by network: {\"youtube\": {\"title\": \"...\"}}.")
			}
			if len(o) > 0 {
				p.Options[k] = o
			}
		}
	}

	// Who it goes to.
	if in.To != nil {
		if accounts, err = a.resolve(ctx, *in.To, in.Profile); err != nil {
			return nil, false, err
		}
		old := p.Targets
		p.Targets = []Target{}
		for _, x := range accounts {
			t := Target{ID: store.ID("tgt"), Account: x.ID, Platform: x.Platform, Username: x.Username}
			if i := slices.IndexFunc(old, func(o Target) bool { return o.Account == x.ID }); i >= 0 {
				t = old[i]
			}
			p.Targets = append(p.Targets, t)
		}
	} else {
		for i := range p.Targets {
			x, err := a.Account(ctx, p.Targets[i].Account)
			if err != nil {
				return nil, false, err
			}
			accounts = append(accounts, x)
		}
	}
	profile := cmp.Or(in.Profile, p.ProfileID)
	if len(accounts) > 0 {
		profile = accounts[0].ProfileID
	}
	prof, err := a.Profile(ctx, profile)
	if err != nil {
		return nil, false, err
	}
	p.ProfileID = prof.ID
	if in.Custom != nil {
		for i := range p.Targets {
			p.Targets[i].Custom = nil
		}
		// Networks first, so a rule for one account wins over it.
		keys := slices.SortedFunc(maps.Keys(*in.Custom), func(x, y string) int {
			return cmp.Or(cmp.Compare(boolInt(social.Get(x) == nil), boolInt(social.Get(y) == nil)), strings.Compare(x, y))
		})
		for _, key := range keys {
			if err := a.customize(ctx, p, accounts, key, (*in.Custom)[key]); err != nil {
				return nil, false, err
			}
		}
	}

	// When it goes out.
	if in.Timezone != nil {
		p.Timezone = *in.Timezone
	}
	p.Timezone = cmp.Or(p.Timezone, prof.Timezone)
	tz, err := time.LoadLocation(p.Timezone)
	if err != nil {
		return nil, false, bad("timezone", "%q is not a timezone. Use a name such as Europe/Madrid.", p.Timezone)
	}
	if in.At != nil {
		p.QueueID = ""
		switch strings.ToLower(strings.TrimSpace(*in.At)) {
		case "", "draft":
			p.Status, p.At = Draft, nil
		case "now":
			t := a.Now()
			p.Status, p.At, now = Scheduled, &t, true
		case "queue":
			q, err := a.queue(ctx, in.Queue, prof.ID)
			if err != nil {
				return nil, false, err
			}
			// One post at a time takes the next free slot, and leaves the line when
			// it is saved. Two at once would take the same one.
			a.queueing.Lock()
			p.inLine = true
			next, err := a.freeSlots(ctx, q, 1)
			if err != nil {
				return nil, false, err
			}
			if len(next) == 0 {
				return nil, false, bad("at", "The queue %s has no posting times.", q.Name).with("Add times to the queue, or give the post a time.")
			}
			p.Status, p.At, p.QueueID = Scheduled, &next[0], q.ID
		default:
			t, err := ParseWhen(*in.At, a.Now(), tz)
			if err != nil {
				return nil, false, err
			}
			if t.Before(a.Now().Add(-5 * time.Minute)) {
				return nil, false, bad("at", "%s has already passed.", t.In(tz).Format("Mon 2 Jan 2006 15:04 MST")).with("Use a later time, or now.")
			}
			if t.After(a.Now().AddDate(5, 0, 0)) {
				return nil, false, bad("at", "That is more than five years away.")
			}
			p.Status, p.At = Scheduled, &t
		}
	}
	if in.Repeat != nil {
		if p.Repeat, err = cleanRepeat(in.Repeat, p.Repeat); err != nil {
			return nil, false, err
		}
	}
	if p.Repeat != nil && in.At != nil {
		p.Repeat.From = nil // it counts from the new time on
	}
	if in.TrackLinks && !in.DryRun {
		if err := a.shorten(ctx, p); err != nil {
			return nil, false, err
		}
	}

	// Whether someone has to look at it first.
	ask := Who(ctx).Review || in.Review != nil && *in.Review
	if p.Status == Scheduled && ask {
		p.Status, p.Review = InReview, &ReviewState{Status: "requested", By: Who(ctx).Name, At: a.Now()}
	} else if p.Status == InReview && in.Review != nil && !*in.Review && !Who(ctx).Review {
		p.Status, p.Review = Scheduled, nil
	}
	return accounts, now, nil
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func cleanRepeat(r, was *Repeat) (*Repeat, error) {
	if r.Unit == "none" || r.Unit == "" {
		return nil, nil
	}
	out := *r
	out.Every = max(r.Every, 1)
	out.Done, out.From = 0, nil
	if was != nil {
		out.Done, out.From = was.Done, was.From
	}
	if !slices.Contains([]string{"day", "week", "month"}, out.Unit) || out.Every > 366 {
		return nil, bad("repeat", "Repeat every so many days, weeks or months, such as {\"every\": 2, \"unit\": \"week\"}.")
	}
	if out.Count < 0 {
		return nil, bad("repeat", "The number of repeats cannot be negative.")
	}
	return &out, nil
}

// customize sets the overrides of the accounts that key names.
func (a *App) customize(ctx context.Context, p *Post, accounts []*Account, key string, c Custom) error {
	if c.Media != nil {
		ids, err := a.keep(ctx, *c.Media, "custom")
		if err != nil {
			return err
		}
		list := Strings(ids)
		c.Media = &list
	}
	if c.Thread != nil {
		parts, err := a.keepThread(ctx, *c.Thread)
		if err != nil {
			return err
		}
		c.Thread = &parts
	}
	hit := false
	low := strings.ToLower(key)
	for i, x := range accounts {
		if x.ID != key && x.Platform != low && !strings.EqualFold(x.Platform+":"+strings.TrimPrefix(x.Username, "@"), strings.Replace(low, ":@", ":", 1)) {
			continue
		}
		hit = true
		mine := c
		if was := p.Targets[i].Custom; was != nil { // a network rule was applied before
			mine = *was
			mine.Text, mine.Media = cmp.Or(c.Text, was.Text), cmp.Or(c.Media, was.Media)
			mine.Thread, mine.FirstComment = cmp.Or(c.Thread, was.Thread), cmp.Or(c.FirstComment, was.FirstComment)
			mine.Options = maps.Clone(was.Options)
			if mine.Options == nil {
				mine.Options = social.Options{}
			}
			maps.Copy(mine.Options, c.Options)
		}
		if mine.Text == nil && mine.Media == nil && mine.Thread == nil && mine.FirstComment == nil && len(mine.Options) == 0 {
			continue
		}
		p.Targets[i].Custom = &mine
	}
	if !hit {
		return bad("custom", "%q is not one of the accounts of this post.", key)
	}
	return nil
}

// judge checks a post and refuses to schedule one that cannot work.
func (a *App) judge(ctx context.Context, p *Post, accounts []*Account, in PostInput) error {
	p.Issues, p.Cost = nil, 0
	if len(accounts) == 0 && p.Status != Draft {
		return bad("to", "Say which accounts to publish to.")
	}
	for i, x := range accounts {
		t := &p.Targets[i]
		if t.Status == Published || t.Status == Removed {
			continue
		}
		c := p.contentFor(t)
		p.Issues = append(p.Issues, a.check(ctx, x, c)...)
		p.Cost += a.cost(x, c)
		if p.Status != Draft && !in.AllowDuplicate {
			if twin := a.twin(ctx, p, x.ID, c); twin != "" {
				p.Issues = append(p.Issues, Issue{Level: "error", Account: x.ID, Platform: x.Platform, Field: "text",
					Message: fmt.Sprintf("The same post already goes to %s within a day of this time (%s).", x.label(), twin), Fix: "Change the text, or send allowDuplicate."})
			}
		}
	}
	if len(accounts) == 0 {
		return nil
	}
	if p.Status == Draft && !in.DryRun {
		return nil
	}
	if n := countErrors(p.Issues); n > 0 && !in.DryRun {
		msg := "This post cannot go out yet."
		if n == 1 {
			i := slices.IndexFunc(p.Issues, func(x Issue) bool { return x.Level == "error" })
			msg = p.Issues[i].Message
			return &Error{Status: 422, Code: "post_invalid", Message: msg, Fix: p.Issues[i].Fix, Field: p.Issues[i].Field, Issues: p.Issues}
		}
		return &Error{Status: 422, Code: "post_invalid", Message: msg, Fix: "Fix the problems listed in issues.", Issues: p.Issues}
	}
	return nil
}

func countErrors(issues []Issue) (n int) {
	for _, i := range issues {
		if i.Level == "error" {
			n++
		}
	}
	return
}

// twin finds another post with the same content for the same account within a day.
func (a *App) twin(ctx context.Context, p *Post, account string, c content) string {
	at := a.now()
	if p.At != nil {
		at = store.MS(*p.At)
	}
	near, err := a.readPosts(ctx, `WHERE id <> ? AND status IN ('scheduled', 'review', 'publishing', 'published', 'partial') AND scheduled_at BETWEEN ? AND ?
		AND id IN (SELECT post_id FROM targets WHERE account_id = ? AND status <> 'failed' AND status <> 'removed')`, p.ID, at-86_400_000, at+86_400_000, account)
	if err != nil {
		return ""
	}
	for i := range near {
		if near[i].ParentID != "" && near[i].ParentID == cmp.Or(p.ParentID, p.ID) || p.ParentID == near[i].ID {
			continue // a repeat of itself
		}
		for j := range near[i].Targets {
			t := &near[i].Targets[j]
			if t.Account != account {
				continue
			}
			if o := near[i].contentFor(t); o.Text == c.Text && slices.Equal(o.Media, c.Media) {
				return near[i].ID
			}
		}
	}
	return ""
}

func (a *App) cost(x *Account, c content) float64 {
	k, ok := social.Get(x.Platform).(social.Coster)
	if !ok {
		return 0
	}
	usd, _ := k.Cost(&social.Account{Platform: x.Platform, Meta: x.meta}, costPost(c))
	return usd
}

// write stores the post and its targets.
func (a *App) write(tx *sql.Tx, p *Post) error {
	var at int64
	if p.At != nil {
		at = store.MS(*p.At)
	}
	if _, err := tx.Exec(`UPDATE posts SET profile_id = ?, status = ?, text = ?, media = ?, thread = ?, first_comment = ?, options = ?, tags = ?, scheduled_at = ?, timezone = ?,
		queue_id = ?, repeat = ?, parent_id = ?, review = ?, updated_at = ? WHERE id = ?`, p.ProfileID, p.Status, p.Text, store.JSON(p.media), store.JSON(p.Thread), p.FirstComment, store.JSON(p.Options),
		store.JSON(p.Tags), at, p.Timezone, p.QueueID, store.JSON(p.Repeat), p.ParentID, store.JSON(p.Review), a.now(), p.ID); err != nil {
		return err
	}
	status := waiting
	if p.Status == Draft || p.Status == InReview {
		status = held
	}
	kept := []any{p.ID}
	for i := range p.Targets {
		t := &p.Targets[i]
		kept = append(kept, t.ID)
		if t.Status == Published || t.Status == Removed {
			continue
		}
		t.Status = status
		if _, err := tx.Exec(`INSERT INTO targets (id, post_id, account_id, platform, custom, status, due_at) VALUES (?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT DO UPDATE SET custom = excluded.custom, status = excluded.status, due_at = excluded.due_at, attempts = 0, error = ''`,
			t.ID, p.ID, t.Account, t.Platform, store.JSON(t.Custom), status, at); err != nil {
			return err
		}
	}
	_, err := tx.Exec("DELETE FROM targets WHERE post_id = ? AND id NOT IN ("+marks(len(kept)-1)+")", kept...)
	return err
}

// UpdatePost changes a post that is not out yet.
func (a *App) UpdatePost(ctx context.Context, in PostInput) (*Post, error) {
	p, err := a.Post(ctx, in.ID)
	if err != nil {
		return nil, err
	}
	was := p.Status
	content := in.Text != nil || in.To != nil || in.Media != nil || in.Thread != nil || in.FirstComment != nil || in.Options != nil || in.At != nil || in.Custom != nil || in.Repeat != nil || in.Review != nil
	switch p.Status {
	case Publishing, Published, Removed, Partial:
		if content {
			e := conflict("This post is already %s, so its content cannot change.", map[string]string{Publishing: "going out", Published: "published", Removed: "removed", Partial: "out on some accounts"}[p.Status])
			return nil, e.with("Duplicate it, or edit the published text on networks that allow it.")
		}
	case Failed:
		if in.At == nil {
			now := "now"
			in.At = &now
		}
	}
	if !content { // tags only
		if in.Tags != nil {
			if _, err := a.DB.W.ExecContext(ctx, "UPDATE posts SET tags = ?, updated_at = ? WHERE id = ?", store.JSON([]string(*in.Tags)), a.now(), p.ID); err != nil {
				return nil, err
			}
		}
		return a.Post(ctx, p.ID)
	}
	// Someone who needs approval cannot change what was already approved.
	if who := Who(ctx); who.Review && p.Status == Scheduled && in.At == nil {
		yes := true
		in.Review = &yes
	}
	defer a.leaveLine(p)
	accounts, now, err := a.apply(ctx, p, in)
	if err != nil {
		return nil, err
	}
	if err := a.judge(ctx, p, accounts, in); err != nil {
		return nil, err
	}
	if in.DryRun {
		p.Media = nil
		return a.withMedia(ctx, p)
	}
	err = a.DB.Tx(ctx, func(tx *sql.Tx) error {
		var status string
		if err := tx.QueryRow("SELECT status FROM posts WHERE id = ?", p.ID).Scan(&status); err != nil {
			return missing("post")
		}
		if status != was {
			return conflict("This post started going out while you were editing it.")
		}
		return a.write(tx, p)
	})
	if err != nil {
		return nil, err
	}
	return a.saved(ctx, p, "changed", now)
}

// DeletePost removes a post from Vocero. It does not touch the networks.
func (a *App) DeletePost(ctx context.Context, id string) error {
	p, err := a.Post(ctx, id)
	if err != nil {
		return err
	}
	res, err := a.DB.W.ExecContext(ctx, "DELETE FROM posts WHERE id = ? AND NOT EXISTS (SELECT 1 FROM targets WHERE post_id = posts.id AND status = 'publishing')", id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return conflict("This post is going out right now. Try again in a moment.")
	}
	a.note(ctx, "deleted a post", id, social.Truncate(p.Text, 80))
	a.changed("posts")
	return nil
}

// DuplicatePost copies a post as a draft.
func (a *App) DuplicatePost(ctx context.Context, id string) (*Post, error) {
	p, err := a.Post(ctx, id)
	if err != nil {
		return nil, err
	}
	who := Who(ctx)
	p.ID, p.Status, p.At, p.QueueID, p.Repeat, p.ParentID, p.Review = store.ID("post"), Draft, nil, "", nil, "", nil
	p.Author, p.AuthorKind = who.Name, who.Kind
	for i := range p.Targets {
		p.Targets[i].ID, p.Targets[i].Status = store.ID("tgt"), held
	}
	err = a.DB.Tx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.Exec("INSERT INTO posts (id, profile_id, status, text, timezone, author, author_kind, created_at, updated_at) VALUES (?, ?, ?, '', '', ?, ?, ?, ?)",
			p.ID, p.ProfileID, p.Status, p.Author, p.AuthorKind, a.now(), a.now()); err != nil {
			return err
		}
		return a.write(tx, p)
	})
	if err != nil {
		return nil, err
	}
	return a.Post(ctx, p.ID)
}

// PostAccounts names a post and, optionally, some of its accounts.
type PostAccounts struct {
	ID       string  `path:"id" json:"-"`
	Accounts Strings `json:"accounts,omitempty" doc:"Account ids. Empty means every account it applies to."`
}

func (in PostAccounts) has(account string) bool {
	return len(in.Accounts) == 0 || slices.Contains(in.Accounts, account)
}

// RetryPost publishes again where a post failed. Steps that worked are not repeated.
func (a *App) RetryPost(ctx context.Context, in PostAccounts) (*Post, error) {
	p, err := a.Post(ctx, in.ID)
	if err != nil {
		return nil, err
	}
	if Who(ctx).Review {
		return nil, forbidden("Your posts need approval, so a person has to retry this one.")
	}
	n := 0
	for _, t := range p.Targets {
		if in.has(t.Account) && (t.Status == Failed || t.Status == waiting && t.Attempts > 0) {
			n++
			if _, err := a.DB.W.ExecContext(ctx, "UPDATE targets SET status = 'pending', attempts = 0, due_at = ?, error = '', state = json_remove(iif(state = '', '{}', state), '$._inflight') WHERE id = ? AND status IN ('failed', 'pending')", a.now(), t.ID); err != nil {
				return nil, err
			}
		}
	}
	if n == 0 {
		return nil, conflict("Nothing failed here, so there is nothing to retry.")
	}
	if err := a.settle(ctx, p.ID); err != nil {
		return nil, err
	}
	a.note(ctx, "retried a post", p.ID, "")
	a.Wake()
	return a.Post(ctx, p.ID)
}

// ConfirmInput says that a post whose result was unclear is in fact live.
type ConfirmInput struct {
	ID      string `path:"id" json:"-"`
	Account string `json:"accountId"`
	URL     string `json:"url,omitempty" doc:"Its public link, if you have it."`
}

// ConfirmPublished marks a failed target as published after a person checked.
func (a *App) ConfirmPublished(ctx context.Context, in ConfirmInput) (*Post, error) {
	p, err := a.Post(ctx, in.ID)
	if err != nil {
		return nil, err
	}
	res, err := a.DB.W.ExecContext(ctx, "UPDATE targets SET status = 'published', error = '', url = ?, published_at = ? WHERE post_id = ? AND account_id = ? AND status = 'failed'", in.URL, a.now(), p.ID, in.Account)
	if err != nil {
		return nil, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, conflict("This post did not fail on that account.")
	}
	if err := a.settle(ctx, p.ID); err != nil {
		return nil, err
	}
	return a.Post(ctx, p.ID)
}

// Unpublish deletes a published post from the networks that allow it.
func (a *App) Unpublish(ctx context.Context, in PostAccounts) (*Post, error) {
	return a.onPublished(ctx, in, "removed a published post", func(ctx context.Context, x *Account, t *Target) error {
		d, ok := social.Get(x.Platform).(social.Deleter)
		if !ok {
			return social.Errf(social.Unsupported, "%s does not let apps delete posts.", social.Get(x.Platform).Info().Name).WithFix("Delete it on the network.")
		}
		sa, err := a.ready(ctx, x)
		if err != nil {
			return err
		}
		if err := d.Delete(ctx, sa, t.RemoteID); err != nil {
			return err
		}
		_, err = a.DB.W.ExecContext(ctx, "UPDATE targets SET status = 'removed' WHERE id = ?", t.ID)
		return err
	})
}

// EditInput changes the text of a published post.
type EditInput struct {
	ID       string  `path:"id" json:"-"`
	Text     string  `json:"text"`
	Accounts Strings `json:"accounts,omitempty" doc:"Account ids. Empty means every account whose network allows editing."`
}

// EditPublished changes the text on networks that allow it.
func (a *App) EditPublished(ctx context.Context, in EditInput) (*Post, error) {
	in.Text = strings.TrimSpace(in.Text)
	if in.Text == "" {
		return nil, bad("text", "Write the new text.")
	}
	sel := PostAccounts{ID: in.ID, Accounts: in.Accounts}
	if len(sel.Accounts) == 0 {
		p, err := a.Post(ctx, in.ID)
		if err != nil {
			return nil, err
		}
		for _, t := range p.Targets {
			if _, ok := social.Get(t.Platform).(social.Editor); ok && t.Status == Published {
				sel.Accounts = append(sel.Accounts, t.Account)
			}
		}
		if len(sel.Accounts) == 0 {
			return nil, bad("", "None of the networks of this post lets apps edit published posts.")
		}
	}
	return a.onPublished(ctx, sel, "edited a published post", func(ctx context.Context, x *Account, t *Target) error {
		e, ok := social.Get(x.Platform).(social.Editor)
		if !ok {
			return social.Errf(social.Unsupported, "%s does not let apps edit posts.", social.Get(x.Platform).Info().Name)
		}
		sa, err := a.ready(ctx, x)
		if err != nil {
			return err
		}
		if err := e.Edit(ctx, sa, t.RemoteID, in.Text); err != nil {
			return err
		}
		c := Custom{}
		if t.Custom != nil {
			c = *t.Custom
		}
		c.Text = &in.Text
		_, err = a.DB.W.ExecContext(ctx, "UPDATE targets SET custom = ? WHERE id = ?", store.JSON(c), t.ID)
		return err
	})
}

// onPublished runs fn for each published target and reports what failed.
func (a *App) onPublished(ctx context.Context, in PostAccounts, action string, fn func(context.Context, *Account, *Target) error) (*Post, error) {
	p, err := a.Post(ctx, in.ID)
	if err != nil {
		return nil, err
	}
	if Who(ctx).Review {
		return nil, forbidden("Your posts need approval, so a person has to change published ones.")
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	done := 0
	var issues []Issue
	for i := range p.Targets {
		t := &p.Targets[i]
		if t.Status != Published || t.RemoteID == "" || !in.has(t.Account) {
			continue
		}
		x, err := a.Account(ctx, t.Account)
		if err == nil {
			err = fn(ctx, x, t)
		}
		if err != nil {
			e := a.explainFor(ctx, x, err)
			var own *Error
			if errors.As(e, &own) {
				issues = append(issues, Issue{Level: "error", Account: t.Account, Platform: t.Platform, Message: own.Message, Fix: own.Fix})
			}
			continue
		}
		done++
	}
	if done == 0 {
		if len(issues) == 0 {
			return nil, conflict("This post is not published on those accounts.")
		}
		return nil, &Error{Status: 422, Code: "network", Message: issues[0].Message, Fix: issues[0].Fix, Issues: issues}
	}
	a.note(ctx, action, p.ID, "")
	if err := a.settle(ctx, p.ID); err != nil {
		return nil, err
	}
	out, err := a.Post(ctx, p.ID)
	if out != nil {
		out.Issues = issues
	}
	return out, err
}
