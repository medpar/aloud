package app

import (
	"cmp"
	"context"
	"encoding/csv"
	"errors"
	"io"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/medpar/vocero/internal/social"
	"github.com/medpar/vocero/internal/store"
)

func (a *App) readsMetrics(x *Account) bool {
	p := social.Get(x.Platform)
	_, posts := p.(social.PostAnalyst)
	_, account := p.(social.AccountAnalyst)
	_, list := p.(social.PostLister)
	if !posts && !account && !list {
		return false
	}
	if x.Settings.Metrics != nil {
		return *x.Settings.Metrics
	}
	return !a.charges(x)
}

// dueMetrics reads the numbers of the accounts whose turn it is.
func (a *App) dueMetrics(ctx context.Context) time.Time {
	var id string
	var at int64
	for {
		if a.DB.R.QueryRowContext(ctx, "SELECT id, metrics_at FROM accounts WHERE status = 'ok' ORDER BY metrics_at LIMIT 1").Scan(&id, &at) != nil {
			return time.Time{}
		}
		if at > a.now() {
			return store.Time(at)
		}
		x, err := a.Account(As(ctx, system), id)
		if err != nil {
			return a.Now().Add(time.Minute)
		}
		if !a.readsMetrics(x) {
			_, _ = a.DB.W.ExecContext(ctx, "UPDATE accounts SET metrics_at = ? WHERE id = ?", a.now()+86_400_000, id)
			continue
		}
		if a.afford(ctx, x) != nil {
			n := a.Now()
			_, _ = a.DB.W.ExecContext(ctx, "UPDATE accounts SET metrics_at = ? WHERE id = ?", store.MS(time.Date(n.Year(), n.Month()+1, 1, 0, 0, 0, 0, time.UTC)), id)
			continue
		}
		_, _ = a.DB.W.ExecContext(ctx, "UPDATE accounts SET metrics_at = ? WHERE id = ?", a.now()+6*3_600_000, id)
		if !a.spawn(a.chores, func() { a.measure(ctx, x) }) {
			_, _ = a.DB.W.ExecContext(ctx, "UPDATE accounts SET metrics_at = ? WHERE id = ?", at, id)
			return time.Time{}
		}
	}
}

// measure reads one account's numbers and decides when to look again. New
// posts change fast, so they are read hourly; old ones once a day.
func (a *App) measure(ctx context.Context, x *Account) {
	ctx, cancel := context.WithTimeout(As(ctx, system), 5*time.Minute)
	defer cancel()
	err := a.readMetrics(ctx, x)
	wait := 6 * time.Hour
	if len(a.recentIDs(ctx, x.ID, 2, 1)) > 0 {
		wait = time.Hour
	}
	wait = max(wait, social.Get(x.Platform).Info().Every)
	if err != nil {
		var se *social.Error
		if errors.As(err, &se) && se.Kind == social.Auth {
			a.problem(ctx, x, err.Error())
		} else if se != nil {
			wait = max(wait, se.RetryAfter)
		}
		a.Log.Warn("reading metrics", "platform", x.Platform, "account", x.Username, "err", err)
	}
	_, _ = a.DB.W.ExecContext(context.WithoutCancel(ctx), "UPDATE accounts SET metrics_at = ? WHERE id = ?", a.now()+wait.Milliseconds(), x.ID)
}

func (a *App) readMetrics(ctx context.Context, x *Account) error {
	sa, err := a.ready(ctx, x)
	if err != nil {
		return err
	}
	p := social.Get(x.Platform)
	today := a.Now().Format(time.DateOnly)
	var first error
	keep := func(e error) {
		if e != nil && social.KindOf(e) != social.Unsupported && first == nil {
			first = e
		}
	}
	if m, ok := p.(social.AccountAnalyst); ok {
		stats, err := m.AccountMetrics(ctx, sa)
		keep(err)
		if len(stats) > 0 {
			_, err := a.DB.W.ExecContext(ctx, "INSERT INTO account_days VALUES (?, ?, ?) ON CONFLICT DO UPDATE SET stats = excluded.stats", x.ID, today, store.JSON(stats))
			keep(err)
		}
	}
	if l, ok := p.(social.PostLister); ok {
		// The first read brings in the last three months, so charts are not empty.
		var known int
		_ = a.DB.R.QueryRowContext(ctx, "SELECT count(*) FROM remote_posts WHERE account_id = ?", x.ID).Scan(&known)
		since, most := a.Now().AddDate(0, 0, -14), 50
		if known == 0 {
			since, most = a.Now().AddDate(0, 0, -90), 200
		}
		posts, err := l.RecentPosts(ctx, sa, since, most)
		keep(err)
		for _, v := range posts {
			if v.ID == "" || v.At.IsZero() {
				continue
			}
			_, err := a.DB.W.ExecContext(ctx, `INSERT INTO remote_posts (id, account_id, remote_id, url, text, image, at) VALUES (?, ?, ?, ?, ?, ?, ?)
				ON CONFLICT DO UPDATE SET url = iif(excluded.url = '', url, excluded.url), image = iif(excluded.image = '', image, excluded.image), text = iif(excluded.text = '', text, excluded.text)`,
				store.ID("rp"), x.ID, v.ID, v.URL, v.Text, v.Image, store.MS(v.At))
			keep(err)
			if len(v.Stats) > 0 {
				keep(a.record(ctx, x, v.ID, v.Stats, today))
			}
		}
	}
	if m, ok := p.(social.PostAnalyst); ok {
		const hour = 3_600_000
		now := a.now()
		order, most := "at DESC", 100
		if p.Info().Every > 0 { // little quota: take turns
			order, most = "stats_at", 3
		}
		rows, err := a.DB.R.QueryContext(ctx, `SELECT remote_id FROM remote_posts WHERE account_id = ?1 AND at > ?2 - 90 * 24 * ?3 AND
			stats_at < ?2 - CASE WHEN at > ?2 - 48 * ?3 THEN ?3 / 2 WHEN at > ?2 - 14 * 24 * ?3 THEN 6 * ?3 ELSE 24 * ?3 END ORDER BY `+order+` LIMIT ?4`, x.ID, now, hour, most)
		if err != nil {
			return err
		}
		var ids []string
		for rows.Next() {
			var id string
			if rows.Scan(&id) == nil {
				ids = append(ids, id)
			}
		}
		rows.Close()
		if len(ids) > 0 {
			got, err := m.PostMetrics(ctx, sa, ids)
			keep(err)
			for id, stats := range got {
				keep(a.record(ctx, x, id, stats, today))
			}
			if err == nil { // posts the network says nothing about wait their turn too
				_, err = a.DB.W.ExecContext(ctx, "UPDATE remote_posts SET stats_at = ? WHERE account_id = ? AND remote_id IN ("+marks(len(ids))+")", append([]any{now, x.ID}, anys(ids)...)...)
				keep(err)
			}
		}
	}
	return first
}

func engagement(m social.Metrics) (n int64) {
	for _, k := range []string{social.Likes, social.Comments, social.Shares, social.Saves} {
		n += m[k]
	}
	return
}

func (a *App) record(ctx context.Context, x *Account, remote string, stats social.Metrics, day string) error {
	var id, link, text string
	var at int64
	err := a.DB.W.QueryRowContext(ctx, "UPDATE remote_posts SET stats = ?, engagement = ?, stats_at = ? WHERE account_id = ? AND remote_id = ? RETURNING id, url, text, at",
		store.JSON(stats), engagement(stats), a.now(), x.ID, remote).Scan(&id, &link, &text, &at)
	if err != nil {
		return err
	}
	_, err = a.DB.W.ExecContext(ctx, "INSERT INTO post_days VALUES (?, ?, ?) ON CONFLICT DO UPDATE SET stats = excluded.stats", id, day, store.JSON(stats))
	a.performance(ctx, x, remote, link, text, stats, store.Time(at))
	return err
}

// RefreshMetrics reads the numbers of an account now.
func (a *App) RefreshMetrics(ctx context.Context, account string) (*Account, error) {
	x, err := a.Account(ctx, account)
	if err != nil {
		return nil, err
	}
	if !a.readsMetrics(x) {
		return nil, conflict("Metrics are off for this account.").with("Turn them on in the account's settings.")
	}
	if err := a.afford(ctx, x); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	_, _ = a.DB.W.ExecContext(ctx, "UPDATE remote_posts SET stats_at = 0 WHERE account_id = ? AND at > ?", x.ID, a.now()-14*86_400_000)
	if err := a.readMetrics(ctx, x); err != nil {
		return nil, a.explainFor(ctx, x, err)
	}
	return a.Account(ctx, account)
}

// StatsQuery chooses what to report on.
type StatsQuery struct {
	Profile  string `query:"profileId"`
	Account  string `query:"accountId"`
	Platform string `query:"platform"`
	Days     int    `query:"days" doc:"Last days to look at, today included. Default 28."`
	From     string `query:"from" doc:"First day, such as 2027-01-01. Wins over days."`
	Until    string `query:"until" doc:"Last day, included. Default today."`
	Sort     string `query:"sort" doc:"Order of the best posts: engagement (default), a metric, or newest."`
	Limit    int    `query:"limit" doc:"How many posts to list. Default 10."`
}

// PostStats is one published post with its numbers.
type PostStats struct {
	ID         string         `json:"id"`
	Account    string         `json:"accountId"`
	Platform   string         `json:"platform"`
	Username   string         `json:"username"`
	PostID     string         `json:"postId,omitempty" doc:"Vocero's post id. Absent on posts made elsewhere."`
	Text       string         `json:"text"`
	Image      string         `json:"image,omitempty"`
	URL        string         `json:"url,omitempty"`
	At         time.Time      `json:"at"`
	Stats      social.Metrics `json:"stats"`
	Engagement int64          `json:"engagement"`
}

// Totals sums the posts of a period.
type Totals struct {
	Posts      int            `json:"posts"`
	Engagement int64          `json:"engagement" doc:"Likes, comments, shares and saves together."`
	Rate       *float64       `json:"engagementRate,omitempty" doc:"Engagement divided by impressions (or views, or reach), on posts that report both."`
	Stats      social.Metrics `json:"stats" doc:"A metric that is absent is one no network reported."`
	base, hits int64
}

func (t *Totals) add(p *PostStats) {
	t.Posts++
	t.Engagement += p.Engagement
	if t.Stats == nil {
		t.Stats = social.Metrics{}
	}
	for k, v := range p.Stats {
		t.Stats[k] += v
	}
	for _, k := range []string{social.Impressions, social.Views, social.Reach} {
		if v := p.Stats[k]; v > 0 {
			t.base += v
			t.hits += p.Engagement
			break
		}
	}
}

func (t *Totals) finish() {
	if t.Stats == nil {
		t.Stats = social.Metrics{}
	}
	if t.base > 0 {
		r := float64(t.hits) / float64(t.base)
		t.Rate = &r
	}
}

// Day is one day of a series.
type Day struct {
	Day        string `json:"day"`
	Posts      int    `json:"posts"`
	Engagement int64  `json:"engagement"`
	Views      int64  `json:"views" doc:"Impressions, or views where the network reports those."`
	Followers  *int64 `json:"followers,omitempty"`
}

// AccountStats is the summary of one account.
type AccountStats struct {
	Account   string `json:"accountId"`
	Platform  string `json:"platform"`
	Username  string `json:"username"`
	Followers *int64 `json:"followers,omitempty"`
	Gained    *int64 `json:"followersGained,omitempty" doc:"Change over the period, since the first day Vocero measured."`
	Totals
}

// Slotted is how posts do at one hour of the week.
type Slotted struct {
	Day        int     `json:"day" doc:"0 is Sunday."`
	Hour       int     `json:"hour"`
	Posts      int     `json:"posts"`
	Engagement float64 `json:"averageEngagement"`
}

// Report is the analytics of a period.
type Report struct {
	From      string         `json:"from"`
	Until     string         `json:"until"`
	Timezone  string         `json:"timezone"`
	Now       Totals         `json:"totals"`
	Before    Totals         `json:"previous" doc:"The same number of days just before."`
	Followers *int64         `json:"followers,omitempty"`
	Gained    *int64         `json:"followersGained,omitempty"`
	Days      []Day          `json:"days"`
	Accounts  []AccountStats `json:"accounts"`
	Posts     []PostStats    `json:"posts" doc:"Best posts of the period."`
	BestTimes []Slotted      `json:"bestTimes" doc:"Hours of the week, best first, from the last 90 days. Empty until there are 10 posts."`
}

// zone is the timezone of a profile, or of the first one.
func (a *App) zone(ctx context.Context, profile string) *time.Location {
	if p, err := a.Profile(ctx, profile); err == nil {
		if tz, err := time.LoadLocation(p.Timezone); err == nil {
			return tz
		}
	}
	return time.UTC
}

func (a *App) period(ctx context.Context, q StatsQuery) (from, until time.Time, tz *time.Location, err error) {
	tz = a.zone(ctx, q.Profile)
	if err = network(q.Platform); err != nil {
		return from, until, tz, err
	}
	now := a.Now().In(tz)
	last := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, tz)
	if q.Until != "" {
		if last, err = time.ParseInLocation(time.DateOnly, q.Until, tz); err != nil {
			return from, until, tz, bad("until", "Write the day as 2027-01-31.")
		}
	}
	days := q.Days
	if days <= 0 {
		days = 28
	}
	from = last.AddDate(0, 0, 1-min(days, 730))
	if q.From != "" {
		if from, err = time.ParseInLocation(time.DateOnly, q.From, tz); err != nil {
			return from, until, tz, bad("from", "Write the day as 2027-01-01.")
		}
	}
	until = last.AddDate(0, 0, 1)
	if !from.Before(until) || until.Sub(from) > 800*24*time.Hour {
		return from, until, tz, bad("from", "Choose a period of one day to two years.")
	}
	return from, until, tz, nil
}

func (a *App) postStats(ctx context.Context, q StatsQuery, from, until time.Time) ([]PostStats, error) {
	where, args := scope(ctx, "a.profile_id")
	for _, f := range [][2]string{{"a.profile_id = ?", q.Profile}, {"r.account_id = ?", q.Account}, {"a.platform = ?", q.Platform}} {
		if f[1] != "" {
			where, args = where+" AND "+f[0], append(args, f[1])
		}
	}
	rows, err := a.DB.R.QueryContext(ctx, `SELECT r.id, r.account_id, a.platform, a.username, a.name, coalesce(t.post_id, ''), r.text, r.image, r.url, r.at, r.stats, r.engagement
		FROM remote_posts r JOIN accounts a ON a.id = r.account_id LEFT JOIN targets t ON t.id = r.target_id
		WHERE `+where+" AND r.at >= ? AND r.at < ? ORDER BY r.at DESC", append(args, store.MS(from), store.MS(until))...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []PostStats{}
	for rows.Next() {
		p := PostStats{Stats: social.Metrics{}}
		var stats, name string
		var at int64
		if err := rows.Scan(&p.ID, &p.Account, &p.Platform, &p.Username, &name, &p.PostID, &p.Text, &p.Image, &p.URL, &at, &stats, &p.Engagement); err != nil {
			return nil, err
		}
		p.Username = cmp.Or(p.Username, name)
		p.At = store.Time(at)
		store.Into(stats, &p.Stats)
		out = append(out, p)
	}
	return out, rows.Err()
}

// Stats reports on a period.
func (a *App) Stats(ctx context.Context, q StatsQuery) (*Report, error) {
	from, until, tz, err := a.period(ctx, q)
	if err != nil {
		return nil, err
	}
	n := int(until.Sub(from).Hours()/24 + 0.5)
	before := from.AddDate(0, 0, -n)
	posts, err := a.postStats(ctx, q, before, until)
	if err != nil {
		return nil, err
	}
	r := &Report{From: from.Format(time.DateOnly), Until: until.AddDate(0, 0, -1).Format(time.DateOnly), Timezone: tz.String(), Days: make([]Day, n), Accounts: []AccountStats{}, Posts: []PostStats{}, BestTimes: []Slotted{}}
	index := map[string]int{}
	for i := range r.Days {
		r.Days[i].Day = from.AddDate(0, 0, i).Format(time.DateOnly)
		index[r.Days[i].Day] = i
	}
	accounts, err := a.ListAccounts(ctx, AccountQuery{Profile: q.Profile, Platform: q.Platform})
	if err != nil {
		return nil, err
	}
	per := map[string]*AccountStats{}
	for _, x := range accounts {
		if q.Account == "" || q.Account == x.ID {
			per[x.ID] = &AccountStats{Account: x.ID, Platform: x.Platform, Username: cmp.Or(x.Username, x.Name)}
		}
	}
	for i := range posts {
		p := &posts[i]
		if p.At.Before(from) {
			r.Before.add(p)
			continue
		}
		r.Now.add(p)
		if x := per[p.Account]; x != nil {
			x.Totals.add(p)
		}
		if d, ok := index[p.At.In(tz).Format(time.DateOnly)]; ok {
			r.Days[d].Posts++
			r.Days[d].Engagement += p.Engagement
			r.Days[d].Views += cmp.Or(p.Stats[social.Impressions], p.Stats[social.Views], p.Stats[social.Reach])
		}
		r.Posts = append(r.Posts, *p)
	}
	r.Now.finish()
	r.Before.finish()
	if err := a.followers(ctx, r, per, index); err != nil {
		return nil, err
	}
	for _, x := range per {
		x.Totals.finish()
		r.Accounts = append(r.Accounts, *x)
	}
	slices.SortFunc(r.Accounts, func(x, y AccountStats) int {
		return cmp.Or(cmp.Compare(y.Engagement, x.Engagement), strings.Compare(x.Platform+x.Username, y.Platform+y.Username))
	})
	sortPosts(r.Posts, q.Sort)
	limit := q.Limit
	if limit <= 0 {
		limit = 10
	}
	r.Posts = r.Posts[:min(len(r.Posts), limit, 200)]
	r.BestTimes, err = a.bestTimes(ctx, q, tz)
	return r, err
}

func sortPosts(list []PostStats, by string) {
	slices.SortStableFunc(list, func(x, y PostStats) int {
		switch by {
		case "", "engagement":
			return cmp.Compare(y.Engagement, x.Engagement)
		case "newest":
			return y.At.Compare(x.At)
		}
		return cmp.Compare(y.Stats[by], x.Stats[by])
	})
}

// followers fills the follower series. A day without a reading keeps the last one.
func (a *App) followers(ctx context.Context, r *Report, per map[string]*AccountStats, index map[string]int) error {
	if len(per) == 0 {
		return nil
	}
	ids := slices.Collect(maps.Keys(per))
	rows, err := a.DB.R.QueryContext(ctx, "SELECT account_id, day, json_extract(stats, '$.followers') FROM account_days WHERE account_id IN ("+marks(len(ids))+") AND day <= ? AND json_extract(stats, '$.followers') IS NOT NULL ORDER BY day", append(anys(ids), r.Until)...)
	if err != nil {
		return err
	}
	defer rows.Close()
	type reading struct {
		at int // index of the day, -1 before the period
		n  int64
	}
	series := map[string][]reading{}
	for rows.Next() {
		var id, day string
		var n int64
		if err := rows.Scan(&id, &day, &n); err != nil {
			return err
		}
		i, ok := index[day]
		if !ok {
			i = -1
		}
		series[id] = append(series[id], reading{i, n})
	}
	var total, gained int64
	for id, list := range series {
		first, last := list[0].n, list[len(list)-1].n
		for _, v := range list {
			if v.at <= 0 {
				first = v.n
			}
		}
		diff := last - first
		per[id].Followers, per[id].Gained = &last, &diff
		total += last
		gained += diff
		j := 0
		for i := range r.Days {
			for j+1 < len(list) && list[j+1].at <= i {
				j++
			}
			if list[j].at > i {
				continue // not measured yet
			}
			sum := list[j].n
			if r.Days[i].Followers != nil {
				sum += *r.Days[i].Followers
			}
			r.Days[i].Followers = &sum
		}
	}
	if len(series) > 0 {
		r.Followers, r.Gained = &total, &gained
	}
	return rows.Err()
}

func (a *App) bestTimes(ctx context.Context, q StatsQuery, tz *time.Location) ([]Slotted, error) {
	posts, err := a.postStats(ctx, q, a.Now().AddDate(0, 0, -90), a.Now())
	if err != nil || len(posts) < 10 {
		return []Slotted{}, err
	}
	// Compare each post with the usual of its account, so a big account does not decide alone.
	sum, count := map[string]float64{}, map[string]float64{}
	for _, p := range posts {
		sum[p.Account] += float64(p.Engagement)
		count[p.Account]++
	}
	type cell struct{ day, hour int }
	score, hits, cells := map[cell]float64{}, map[cell]int64{}, map[cell]int{}
	for _, p := range posts {
		t := p.At.In(tz)
		c := cell{int(t.Weekday()), t.Hour()}
		if usual := sum[p.Account] / count[p.Account]; usual > 0 {
			score[c] += float64(p.Engagement) / usual
		}
		hits[c] += p.Engagement
		cells[c]++
	}
	out := []Slotted{}
	for c, n := range cells {
		out = append(out, Slotted{Day: c.day, Hour: c.hour, Posts: n, Engagement: float64(hits[c]) / float64(n)})
	}
	// One lucky post should not beat a slot that keeps working.
	rank := func(s Slotted) float64 {
		c := cell{s.Day, s.Hour}
		return (score[c] + 2) / (float64(s.Posts) + 2)
	}
	slices.SortFunc(out, func(x, y Slotted) int {
		return cmp.Or(cmp.Compare(rank(y), rank(x)), cmp.Compare(x.Day*24+x.Hour, y.Day*24+y.Hour))
	})
	return out, nil
}

// PostHistory is how the numbers of one post grew.
type PostHistory struct {
	Account  string         `json:"accountId"`
	Platform string         `json:"platform"`
	Day      string         `json:"day"`
	Stats    social.Metrics `json:"stats"`
}

// PostGrowth returns the daily numbers of a post, by account.
func (a *App) PostGrowth(ctx context.Context, id string) ([]PostHistory, error) {
	if _, err := a.Post(ctx, id); err != nil {
		return nil, err
	}
	rows, err := a.DB.R.QueryContext(ctx, "SELECT t.account_id, t.platform, d.day, d.stats FROM targets t JOIN remote_posts r ON r.account_id = t.account_id AND r.remote_id = t.remote_id JOIN post_days d ON d.post_id = r.id WHERE t.post_id = ? ORDER BY d.day", id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []PostHistory{}
	for rows.Next() {
		var h PostHistory
		var stats string
		if err := rows.Scan(&h.Account, &h.Platform, &h.Day, &stats); err != nil {
			return nil, err
		}
		store.Into(stats, &h.Stats)
		out = append(out, h)
	}
	return out, rows.Err()
}

var metricOrder = []string{social.Impressions, social.Views, social.Reach, social.Likes, social.Comments, social.Shares, social.Saves, social.Clicks}

// ExportStats writes the posts of a period as CSV.
func (a *App) ExportStats(ctx context.Context, q StatsQuery, w io.Writer) error {
	from, until, tz, err := a.period(ctx, q)
	if err != nil {
		return err
	}
	posts, err := a.postStats(ctx, q, from, until)
	if err != nil {
		return err
	}
	c := csv.NewWriter(w)
	_ = c.Write(append([]string{"published", "network", "account", "text", "link", "engagement"}, metricOrder...))
	for _, p := range posts {
		row := []string{p.At.In(tz).Format("2006-01-02 15:04"), p.Platform, p.Username, plainCell(p.Text), p.URL, itoa(p.Engagement)}
		for _, m := range metricOrder {
			v := ""
			if n, ok := p.Stats[m]; ok {
				v = strconv.FormatInt(n, 10)
			}
			row = append(row, v)
		}
		_ = c.Write(row)
	}
	c.Flush()
	return c.Error()
}

// plainCell stops spreadsheets from running text that looks like a formula.
func plainCell(s string) string {
	if s != "" && strings.ContainsRune("=+-@\t\r", rune(s[0])) {
		return "'" + s
	}
	return s
}
