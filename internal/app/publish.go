package app

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/medpar/vocero/internal/social"
	"github.com/medpar/vocero/internal/store"
)

const (
	tooLate     = 24 * time.Hour // a post later than this is not worth publishing blindly
	maxAttempts = 6
	inFlight    = "_inflight" // in a target's state while a post may be on its way out
)

var backoff = []time.Duration{time.Minute, 5 * time.Minute, 15 * time.Minute, time.Hour, 3 * time.Hour}

// due is one kind of background work. It starts what is due and returns when
// it wants to be asked again, or the zero time when nothing is waiting.
type due func(ctx context.Context) time.Time

// Run does the background work until ctx ends. It sleeps until the next thing
// is due, so an idle Vocero uses no processor time.
func (a *App) Run(ctx context.Context) {
	if err := a.recoverPosts(ctx); err != nil {
		a.Log.Error("recovering interrupted posts", "err", err)
	}
	// Work already under way may finish after ctx ends, for a few seconds.
	work, stop := context.WithCancel(context.WithoutCancel(ctx))
	defer stop()
	for ctx.Err() == nil {
		next := a.Now().Add(time.Hour)
		for _, f := range []due{a.duePosts, a.dueDeliveries, a.dueRuns, a.dueInboxes, a.dueMetrics, a.dueTokens, a.dueWatches, a.dueCleanup} {
			if t := f(work); !t.IsZero() && t.Before(next) {
				next = t
			}
		}
		timer := time.NewTimer(max(next.Sub(a.Now()), 20*time.Millisecond))
		select {
		case <-ctx.Done():
		case <-a.wake:
		case <-timer.C:
		}
		timer.Stop()
	}
	done := make(chan struct{})
	go func() { a.jobs.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(8 * time.Second):
		a.Log.Warn("stopping with work under way; it continues at the next start")
	}
}

// spawn runs one job in the background if its lane has room.
func (a *App) spawn(lane chan struct{}, job func()) bool {
	select {
	case lane <- struct{}{}:
	default:
		return false
	}
	a.jobs.Go(func() {
		defer a.Wake()
		defer func() { <-lane }()
		defer func() {
			if r := recover(); r != nil {
				a.Log.Error("a background job crashed", "panic", r)
			}
		}()
		job()
	})
	return true
}

// recoverPosts picks up what a crash or restart interrupted.
func (a *App) recoverPosts(ctx context.Context) error {
	type row struct{ id, post, state, platform string }
	rows, err := a.DB.R.QueryContext(ctx, "SELECT id, post_id, state, platform FROM targets WHERE status = 'publishing'")
	if err != nil {
		return err
	}
	var all []row
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.id, &r.post, &r.state, &r.platform); err != nil {
			rows.Close()
			return err
		}
		all = append(all, r)
	}
	rows.Close()
	for _, r := range all {
		var state map[string]string
		store.Into(r.state, &state)
		if state[inFlight] == "" {
			_, err = a.DB.W.ExecContext(ctx, "UPDATE targets SET status = 'pending', due_at = ? WHERE id = ?", a.now(), r.id)
		} else {
			name := social.Get(r.platform).Info().Name
			_, err = a.DB.W.ExecContext(ctx, "UPDATE targets SET status = 'failed', error = ? WHERE id = ?", store.JSON(TargetError{Kind: string(social.Uncertain),
				Message: "Vocero stopped while " + name + " was receiving this post, so it may already be live.", Fix: "Look at the account. If it is not there, retry."}), r.id)
		}
		if err == nil {
			err = a.settle(ctx, r.post)
		}
		if err != nil {
			return err
		}
	}
	return rows.Err()
}

// duePosts starts every post whose time has come.
func (a *App) duePosts(ctx context.Context) time.Time {
	rows, err := a.DB.R.QueryContext(ctx, `SELECT t.id, t.account_id, t.due_at, a.cooldown, a.platform FROM targets t JOIN accounts a ON a.id = t.account_id
		WHERE t.status = 'pending' ORDER BY t.due_at LIMIT 200`)
	if err != nil {
		a.Log.Error("looking for due posts", "err", err)
		return a.Now().Add(10 * time.Second)
	}
	type job struct {
		id, account, platform string
		at                    int64
	}
	var ready []job
	var next int64
	now := a.now()
	for rows.Next() {
		var j job
		var cooldown int64
		if err := rows.Scan(&j.id, &j.account, &j.at, &cooldown, &j.platform); err != nil {
			break
		}
		j.at = max(j.at, cooldown)
		if j.at <= now {
			ready = append(ready, j)
		} else if next == 0 || j.at < next {
			next = j.at
		}
	}
	rows.Close()
	for _, j := range ready {
		// One post at a time per account, so threads and order stay intact.
		if _, taken := a.busy.LoadOrStore(j.account, struct{}{}); taken {
			continue // whoever holds it wakes the loop when done
		}
		if !a.spawn(a.slots, func() {
			defer a.busy.Delete(j.account)
			a.publish(ctx, j.id)
		}) {
			a.busy.Delete(j.account)
			break
		}
	}
	return store.Time(next)
}

// publish sends one post to one account and records what happened.
func (a *App) publish(ctx context.Context, id string) {
	var postID, state string
	var due int64
	err := a.DB.Tx(ctx, func(tx *sql.Tx) error {
		err := tx.QueryRow("UPDATE targets SET status = 'publishing', attempts = attempts + 1 WHERE id = ? AND status = 'pending' RETURNING post_id, state, due_at", id).Scan(&postID, &state, &due)
		if err != nil {
			return err
		}
		_, err = tx.Exec("UPDATE posts SET status = 'publishing' WHERE id = ?", postID)
		return err
	})
	if errors.Is(err, sql.ErrNoRows) {
		return // cancelled or changed meanwhile
	}
	if err != nil {
		a.Log.Error("claiming a post", "target", id, "err", err)
		return
	}
	a.changed("posts")
	if err := a.repeatPost(ctx, postID); err != nil {
		a.Log.Error("scheduling the next repeat", "post", postID, "err", err)
	}
	p, err := a.Post(ctx, postID)
	if err != nil {
		a.Log.Error("loading a post", "post", postID, "err", err)
		return
	}
	t := &p.Targets[slices.IndexFunc(p.Targets, func(t Target) bool { return t.ID == id })]
	x, err := a.Account(ctx, t.Account)
	var done *social.Published
	c := p.contentFor(t)
	if err == nil {
		done, err = a.send(ctx, x, t, c, state, due)
	}
	if err != nil {
		a.failed(ctx, x, p, t, err)
	} else {
		a.succeeded(ctx, x, t, c, done)
	}
	if err := a.settle(ctx, postID); err != nil {
		a.Log.Error("saving a post", "post", postID, "err", err)
	}
}

func (a *App) send(ctx context.Context, x *Account, t *Target, c content, saved string, due int64) (*social.Published, error) {
	if x.Status == "paused" {
		return nil, social.Errf(social.Invalid, "The account was paused when this post was due.").WithFix("Resume the account and retry.")
	}
	if late := a.Now().Sub(store.Time(due)); late > tooLate && t.Attempts <= 1 {
		return nil, social.Errf(social.Invalid, "Vocero was not running when this post was due, %.0f hours ago.", late.Hours()).WithFix("Retry to publish it now.")
	}
	for _, i := range a.check(ctx, x, c) {
		if i.Level == "error" {
			return nil, social.Errf(social.Invalid, "%s", i.Message).WithFix(i.Fix)
		}
	}
	// Large videos on slow lines take a while.
	ctx, cancel := context.WithTimeout(ctx, 45*time.Minute)
	defer cancel()
	sa, err := a.ready(ctx, x)
	if err != nil {
		return nil, err
	}
	pr := social.Get(x.Platform)
	lim := pr.Info().Limits
	post := &social.Post{ID: t.ID, Text: c.Text, FirstComment: c.FirstComment, Options: c.Options, State: map[string]string{}}
	store.Into(saved, &post.State)
	if post.Media, err = a.prepare(ctx, c.Media, lim); err != nil {
		return nil, err
	}
	for _, part := range c.Thread {
		m, err := a.prepare(ctx, part.Media, lim)
		if err != nil {
			return nil, err
		}
		post.Thread = append(post.Thread, social.ThreadItem{Text: part.Text, Media: m})
	}
	post.Save = func(key, value string) error {
		post.State[key] = value
		_, err := a.DB.W.ExecContext(context.WithoutCancel(ctx), "UPDATE targets SET state = ? WHERE id = ?", store.JSON(post.State), t.ID)
		return err
	}
	ctx = social.WatchPublish(ctx, func(flying bool) {
		v := ""
		if flying {
			v = "1"
		}
		if err := post.Save(inFlight, v); err != nil {
			a.Log.Error("saving progress", "target", t.ID, "err", err)
		}
	})
	return pr.Publish(ctx, sa, post)
}

func (a *App) succeeded(ctx context.Context, x *Account, t *Target, c content, done *social.Published) {
	cost := a.cost(x, c)
	err := a.DB.Tx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.Exec("UPDATE targets SET status = 'published', remote_id = ?, url = ?, warnings = ?, cost = ?, error = '', state = '', published_at = ? WHERE id = ?",
			done.ID, done.URL, store.JSON(done.Warnings), cost, a.now(), t.ID); err != nil {
			return err
		}
		if done.ID == "" {
			return nil
		}
		_, err := tx.Exec("INSERT INTO remote_posts (id, account_id, remote_id, target_id, url, text, at) VALUES (?, ?, ?, ?, ?, ?, ?) ON CONFLICT DO UPDATE SET target_id = excluded.target_id",
			store.ID("rp"), x.ID, done.ID, t.ID, done.URL, c.Text, a.now())
		return err
	})
	if err != nil {
		// The post is live. Losing this would publish it again after a restart.
		a.Log.Error("a post went out but could not be saved", "target", t.ID, "remote", done.ID, "err", err)
	}
	// Comments arrive soon after a post goes out, so read the inbox more often.
	_, _ = a.DB.W.ExecContext(ctx, "UPDATE accounts SET inbox_quiet = 0, inbox_at = min(inbox_at, ?), metrics_at = min(metrics_at, ?) WHERE id = ?", a.now()+3*60_000, a.now()+30*60_000, x.ID)
	a.Log.Info("published", "platform", x.Platform, "account", x.Username, "target", t.ID)
}

func (a *App) failed(ctx context.Context, x *Account, p *Post, t *Target, err error) {
	te := TargetError{Kind: string(social.KindOf(err)), Message: err.Error()}
	var se *social.Error
	if errors.As(err, &se) {
		te.Message, te.Fix = se.Message, se.Fix
	}
	kind := social.Kind(te.Kind)
	retry := time.Duration(0)
	switch kind {
	case social.Transient:
		if t.Attempts < maxAttempts {
			retry = backoff[min(max(t.Attempts, 1), len(backoff))-1]
		}
	case social.RateLimit:
		wait := time.Minute
		if se != nil {
			wait = max(wait, se.RetryAfter)
		}
		if x != nil {
			_, _ = a.DB.W.ExecContext(ctx, "UPDATE accounts SET cooldown = ? WHERE id = ?", a.now()+wait.Milliseconds(), x.ID)
		}
		if wait <= tooLate && t.Attempts < 3*maxAttempts {
			retry = wait
		}
	case social.Auth:
		if x != nil {
			a.problem(ctx, x, te.Message+" "+te.Fix)
		}
	}
	status, at := Failed, int64(0)
	if retry > 0 {
		status, at = waiting, a.now()+retry.Milliseconds()
	}
	_, dbErr := a.DB.W.ExecContext(ctx, "UPDATE targets SET status = ?, error = ?, due_at = max(due_at, ?) WHERE id = ?", status, store.JSON(te), at, t.ID)
	a.Log.Warn("a post did not go out", "platform", t.Platform, "target", t.ID, "kind", te.Kind, "retry", retry.String(), "err", te.Message, "db", dbErr)
}

// settle works out the status of a post from its targets and announces the end.
func (a *App) settle(ctx context.Context, id string) error {
	var was, now string
	err := a.DB.Tx(ctx, func(tx *sql.Tx) error {
		n := map[string]int{}
		var tried int
		rows, err := tx.Query("SELECT status, attempts FROM targets WHERE post_id = ?", id)
		if err != nil {
			return err
		}
		total := 0
		for rows.Next() {
			var s string
			var attempts int
			if err := rows.Scan(&s, &attempts); err != nil {
				rows.Close()
				return err
			}
			n[s]++
			total++
			tried += attempts
		}
		rows.Close()
		if err := tx.QueryRow("SELECT status FROM posts WHERE id = ?", id).Scan(&was); err != nil {
			return err
		}
		switch {
		case total == 0:
			now = was
		case n[held] == total:
			now = was
		case n[Publishing] > 0 || n[waiting] > 0:
			now = Publishing
			if tried == 0 && n[waiting] == total {
				now = Scheduled
			}
		case n[Failed] == total:
			now = Failed
		case n[Failed] > 0:
			now = Partial
		case n[Removed] == total:
			now = Removed
		default:
			now = Published
		}
		_, err = tx.Exec("UPDATE posts SET status = ?1, updated_at = ?2, published_at = iif(?1 IN ('published', 'partial') AND published_at = 0, ?2, published_at) WHERE id = ?3", now, a.now(), id)
		return err
	})
	if err != nil {
		return err
	}
	a.changed("posts")
	if was == now {
		return nil
	}
	if now == Published || now == Partial || now == Failed {
		p, err := a.Post(As(ctx, system), id)
		if err != nil {
			return err
		}
		detail := ""
		for _, t := range p.Targets {
			if t.Error != nil {
				detail = strings.TrimSpace(t.Error.Message + " " + t.Error.Fix)
			}
		}
		a.note(As(ctx, system), map[string]string{Published: "published a post", Partial: "published a post on some accounts", Failed: "could not publish a post"}[now], id, detail)
		a.emit(ctx, Event{Type: "post." + now, Profile: p.ProfileID, Key: fmt.Sprintf("%s.%d", id, a.now()), Post: p, Data: map[string]any{"post": p}})
	}
	return nil
}

// repeatPost creates the next copy of a repeating post when this one goes out.
func (a *App) repeatPost(ctx context.Context, id string) error {
	return a.DB.Tx(ctx, func(tx *sql.Tx) error {
		var raw, parent, zone, text string
		var at int64
		if err := tx.QueryRow("SELECT repeat, parent_id, scheduled_at, timezone, text FROM posts WHERE id = ?", id).Scan(&raw, &parent, &at, &zone, &text); err != nil || raw == "" {
			return err
		}
		var r Repeat
		store.Into(raw, &r)
		r.Done++
		// This copy has done its part: the rule moves on to the next one.
		if _, err := tx.Exec("UPDATE posts SET repeat = '' WHERE id = ?", id); err != nil {
			return err
		}
		tz, err := time.LoadLocation(zone)
		if err != nil {
			tz = time.UTC
		}
		next := nextRepeat(store.Time(at).In(tz), r)
		for next.Before(a.Now()) {
			next = nextRepeat(next, r)
		}
		if r.Count > 0 && r.Done >= r.Count || r.Until != nil && next.After(*r.Until) {
			return nil
		}
		if n := len(r.Variations); n > 0 {
			// The first post used its own text, so it takes a turn too.
			if r.Done == 1 && !slices.Contains(r.Variations, text) {
				r.Variations = append(r.Variations, text)
				n++
			}
			i := slices.Index(r.Variations, text)
			text = r.Variations[(i+1)%n]
		}
		copyID, ms := store.ID("post"), store.MS(next)
		if _, err := tx.Exec(`INSERT INTO posts (id, profile_id, status, text, media, thread, first_comment, options, tags, scheduled_at, timezone, repeat, parent_id, author, author_kind, created_at, updated_at)
			SELECT ?, profile_id, 'scheduled', ?, media, thread, first_comment, options, tags, ?, timezone, ?, ?, author, author_kind, ?, ? FROM posts WHERE id = ?`,
			copyID, text, ms, store.JSON(r), cmp.Or(parent, id), a.now(), a.now(), id); err != nil {
			return err
		}
		rows, err := tx.Query("SELECT account_id, platform, custom FROM targets WHERE post_id = ? ORDER BY id", id)
		if err != nil {
			return err
		}
		var list [][3]string
		for rows.Next() {
			var v [3]string
			if err := rows.Scan(&v[0], &v[1], &v[2]); err != nil {
				rows.Close()
				return err
			}
			list = append(list, v)
		}
		rows.Close()
		for _, v := range list {
			if _, err := tx.Exec("INSERT INTO targets (id, post_id, account_id, platform, custom, status, due_at) VALUES (?, ?, ?, ?, ?, 'pending', ?)", store.ID("tgt"), copyID, v[0], v[1], v[2], ms); err != nil {
				return err
			}
		}
		return nil
	})
}

// nextRepeat adds one step in local time, so 09:00 stays 09:00 when clocks change.
func nextRepeat(t time.Time, r Repeat) time.Time {
	every := max(r.Every, 1)
	switch r.Unit {
	case "week":
		return t.AddDate(0, 0, 7*every)
	case "month":
		// The 31st becomes the last day of shorter months.
		first := time.Date(t.Year(), t.Month()+time.Month(every), 1, t.Hour(), t.Minute(), t.Second(), 0, t.Location())
		last := first.AddDate(0, 1, -1).Day()
		return first.AddDate(0, 0, min(t.Day(), last)-1)
	default:
		return t.AddDate(0, 0, every)
	}
}

// dueTokens renews permissions before they run out.
func (a *App) dueTokens(ctx context.Context) time.Time {
	const day = 86_400_000
	rows, err := a.DB.R.QueryContext(ctx, "SELECT id, token_expires, refresh_at FROM accounts WHERE token_expires > 0 AND status <> 'reconnect'")
	if err != nil {
		return time.Time{}
	}
	now := a.now()
	var next int64
	var ids []string
	for rows.Next() {
		var id string
		var exp, at int64
		if rows.Scan(&id, &exp, &at) != nil {
			continue
		}
		if at == 0 {
			// Long-lived tokens are renewed a week early. Short-lived ones are
			// renewed when used, and weekly so an idle account stays connected.
			at = now + 7*day
			if exp-now > day {
				at = max(exp-7*day, now)
			}
			_, _ = a.DB.W.ExecContext(ctx, "UPDATE accounts SET refresh_at = ? WHERE id = ?", at, id)
		}
		if at <= now {
			ids = append(ids, id)
		} else if next == 0 || at < next {
			next = at
		}
	}
	rows.Close()
	if len(ids) > 0 {
		_, _ = a.DB.W.ExecContext(ctx, "UPDATE accounts SET refresh_at = ? WHERE id IN ("+marks(len(ids))+")", append([]any{now + day/12}, anys(ids)...)...)
		a.spawn(a.chores, func() {
			for _, id := range ids {
				if x, err := a.Account(ctx, id); err == nil {
					if sa, err := a.open(ctx, x); err == nil {
						if err := a.renew(ctx, x, sa); err != nil {
							a.Log.Warn("renewing a permission", "account", id, "err", err)
						}
					}
				}
			}
		})
	}
	return store.Time(next)
}

// dueCleanup removes what nobody needs any more, once a day.
func (a *App) dueCleanup(ctx context.Context) time.Time {
	next := a.cleaned.Add(24 * time.Hour)
	if a.Now().Before(next) {
		return next
	}
	if a.spawn(a.chores, func() {
		now := a.now()
		const day = 86_400_000
		for _, q := range []struct {
			sql string
			arg int64
		}{
			{"DELETE FROM sessions WHERE expires_at < ?", now},
			{"DELETE FROM connects WHERE expires_at < ?", now},
			{"DELETE FROM connect_links WHERE expires_at < ?", now},
			{"DELETE FROM share_links WHERE expires_at < ?", now},
			{"DELETE FROM upload_links WHERE expires_at < ?", now},
			{"DELETE FROM invites WHERE expires_at < ?", now},
			{"DELETE FROM oauth_codes WHERE expires_at < ?", now},
			{"DELETE FROM api_keys WHERE kind = 'app' AND max(last_used, created_at) < ?", now - 90*day},
			{"DELETE FROM oauth_clients WHERE created_at < ? AND id NOT IN (SELECT client FROM api_keys)", now - 7*day},
			{"DELETE FROM deliveries WHERE created_at < ?", now - 14*day},
			{"DELETE FROM runs WHERE status IN ('done', 'failed', 'stopped') AND created_at < ?", now - 90*day},
			{"DELETE FROM activity WHERE at < ?", now - 180*day},
			{"DELETE FROM post_days WHERE day < strftime('%Y-%m-%d', ? / 1000, 'unixepoch')", now - 730*day},
		} {
			if _, err := a.DB.W.ExecContext(ctx, q.sql, q.arg); err != nil {
				a.Log.Error("cleaning up", "query", q.sql, "err", err)
			}
		}
		for _, in := range social.All() {
			if in.Keep == 0 { // some networks do not allow storing what others wrote for long
				continue
			}
			before := now - in.Keep.Milliseconds()
			_, _ = a.DB.W.ExecContext(ctx, "DELETE FROM threads WHERE last_at < ? AND account_id IN (SELECT id FROM accounts WHERE platform = ?)", before, in.ID)
			_, _ = a.DB.W.ExecContext(ctx, "DELETE FROM contacts WHERE last_at < ? AND platform = ?", before, in.ID)
		}
		a.purgeMedia(ctx)
		_, _ = a.DB.W.ExecContext(ctx, "PRAGMA optimize")
	}) {
		a.cleaned = a.Now()
		return a.cleaned.Add(24 * time.Hour)
	}
	return time.Time{} // wakes when the lane is free
}
