package app

import (
	"context"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/medpar/vocero/internal/store"
)

var (
	relative = regexp.MustCompile(`^(?:\+|in )\s*(\d+)\s*(m|min|minutes?|h|hours?|d|days?|w|weeks?)$`)
	dayTime  = regexp.MustCompile(`^(today|tomorrow|mon(?:day)?|tue(?:sday)?|wed(?:nesday)?|thu(?:rsday)?|fri(?:day)?|sat(?:urday)?|sun(?:day)?)(?: at)?\s+(\d{1,2})(?::(\d{2}))?\s*(am|pm)?$`)
	weekdays = map[string]time.Weekday{"sun": 0, "mon": 1, "tue": 2, "wed": 3, "thu": 4, "fri": 5, "sat": 6}
	layouts  = []string{"2006-01-02T15:04:05", "2006-01-02T15:04", "2006-01-02 15:04:05", "2006-01-02 15:04"}
)

// ParseWhen reads a time as people and agents write it: ISO 8601, a local
// time, "in 2h", "tomorrow 09:00" or "friday 6pm". Local times are in tz.
func ParseWhen(s string, now time.Time, tz *time.Location) (time.Time, error) {
	s = strings.TrimSpace(s)
	low := strings.ToLower(s)
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t.UTC(), nil
	}
	if low == "now" {
		return now, nil
	}
	for _, l := range layouts {
		if t, err := time.ParseInLocation(l, s, tz); err == nil {
			return t.UTC(), nil
		}
	}
	if m := relative.FindStringSubmatch(low); m != nil {
		n, err := strconv.Atoi(m[1])
		if err == nil && n < 100_000 {
			unit := map[byte]time.Duration{'m': time.Minute, 'h': time.Hour, 'd': 24 * time.Hour, 'w': 7 * 24 * time.Hour}[m[2][0]]
			return now.Add(time.Duration(n) * unit), nil
		}
	}
	if m := dayTime.FindStringSubmatch(low); m != nil {
		h, _ := strconv.Atoi(m[2])
		mi, _ := strconv.Atoi(m[3])
		if m[4] != "" {
			switch {
			case h < 1 || h > 12:
				h = 99
			case m[4] == "am":
				h %= 12
			default:
				h = h%12 + 12
			}
		}
		if h < 24 && mi < 60 {
			local := now.In(tz)
			add := 0
			switch m[1] {
			case "today":
			case "tomorrow":
				add = 1
			default:
				add = (int(weekdays[m[1][:3]]) - int(local.Weekday()) + 7) % 7
			}
			t := time.Date(local.Year(), local.Month(), local.Day()+add, h, mi, 0, 0, tz)
			if m[1] != "today" && !t.After(now) {
				t = time.Date(local.Year(), local.Month(), local.Day()+add+7, h, mi, 0, 0, tz)
			}
			return t.UTC(), nil
		}
	}
	return time.Time{}, bad("at", "Vocero does not understand the time %q.", s).with(`Use ISO 8601 such as 2027-01-15T09:00:00, or "now", "queue", "in 2h", "tomorrow 09:00", "friday 6pm".`)
}

// Slot is one weekly posting time.
type Slot struct {
	Day  int    `json:"day" doc:"0 is Sunday, 6 is Saturday."`
	Time string `json:"time" doc:"24-hour time such as 09:00."`
}

// Queue is a set of weekly posting times that posts fill in order.
type Queue struct {
	ID        string     `json:"id"`
	ProfileID string     `json:"profileId"`
	Name      string     `json:"name"`
	Timezone  string     `json:"timezone"`
	Slots     []Slot     `json:"slots"`
	Next      *time.Time `json:"next,omitempty" doc:"The next free slot."`
}

// QueueInput creates or changes a queue.
type QueueInput struct {
	ID       string  `path:"id" json:"-"`
	Profile  string  `json:"profileId,omitempty"`
	Name     *string `json:"name,omitempty"`
	Timezone *string `json:"timezone,omitempty"`
	Slots    *[]Slot `json:"slots,omitempty"`
}

// ListQueues returns queues with their next free slot. The first queue of a
// profile is its default.
func (a *App) ListQueues(ctx context.Context, profile string) ([]Queue, error) {
	cond, args := scope(ctx, "profile_id")
	if profile != "" {
		cond, args = cond+" AND profile_id = ?", append(args, profile)
	}
	rows, err := a.DB.R.QueryContext(ctx, "SELECT id, profile_id, name, timezone, slots FROM queues WHERE "+cond+" ORDER BY id", args...)
	if err != nil {
		return nil, err
	}
	out := []Queue{}
	for rows.Next() {
		var q Queue
		var slots string
		if err := rows.Scan(&q.ID, &q.ProfileID, &q.Name, &q.Timezone, &slots); err != nil {
			rows.Close()
			return nil, err
		}
		q.Slots = []Slot{}
		store.Into(slots, &q.Slots)
		out = append(out, q)
	}
	rows.Close()
	for i := range out {
		if next, err := a.freeSlots(ctx, &out[i], 1); err == nil && len(next) > 0 {
			out[i].Next = &next[0]
		}
	}
	return out, rows.Err()
}

func (a *App) queue(ctx context.Context, id, profile string) (*Queue, error) {
	all, err := a.ListQueues(ctx, profile)
	if err != nil {
		return nil, err
	}
	for i := range all {
		if id == "" || all[i].ID == id || strings.EqualFold(all[i].Name, id) {
			return &all[i], nil
		}
	}
	if id == "" {
		return nil, bad("at", "This profile has no queue yet.").with("Create one with posting times first, or give the post a time.")
	}
	return nil, missing("queue")
}

// SaveQueue creates or changes a queue. Posts already in it keep their times.
func (a *App) SaveQueue(ctx context.Context, in QueueInput) (*Queue, error) {
	var q *Queue
	if in.ID != "" {
		var err error
		if q, err = a.queue(ctx, in.ID, ""); err != nil {
			return nil, err
		}
	} else {
		p, err := a.Profile(ctx, in.Profile)
		if err != nil {
			return nil, err
		}
		q = &Queue{ID: store.ID("que"), ProfileID: p.ID, Name: "Queue", Timezone: p.Timezone, Slots: []Slot{}}
	}
	if in.Name != nil && strings.TrimSpace(*in.Name) != "" {
		q.Name = strings.TrimSpace(*in.Name)
	}
	if in.Timezone != nil {
		q.Timezone = *in.Timezone
	}
	if _, err := time.LoadLocation(q.Timezone); err != nil {
		return nil, bad("timezone", "%q is not a timezone. Use a name such as Europe/Madrid.", q.Timezone)
	}
	if in.Slots != nil {
		q.Slots = *in.Slots
	}
	for i, s := range q.Slots {
		t, err := time.Parse("15:04", s.Time)
		if err != nil || s.Day < 0 || s.Day > 6 {
			return nil, bad("slots", "A slot needs a day from 0 (Sunday) to 6 and a time such as 09:00.")
		}
		q.Slots[i].Time = t.Format("15:04")
	}
	slices.SortFunc(q.Slots, func(x, y Slot) int { return (x.Day-y.Day)*10 + strings.Compare(x.Time, y.Time) })
	q.Slots = slices.Compact(q.Slots)
	_, err := a.DB.W.ExecContext(ctx, "INSERT INTO queues VALUES (?, ?, ?, ?, ?, ?) ON CONFLICT DO UPDATE SET name = excluded.name, timezone = excluded.timezone, slots = excluded.slots",
		q.ID, q.ProfileID, q.Name, q.Timezone, store.JSON(q.Slots), a.now())
	if err != nil {
		return nil, err
	}
	return a.queue(ctx, q.ID, "")
}

// DeleteQueue removes a queue. Its posts stay scheduled.
func (a *App) DeleteQueue(ctx context.Context, id string) error {
	if _, err := a.queue(ctx, id, ""); err != nil {
		return err
	}
	return a.deleteRow(ctx, "queues", id, "queue", "deleted a queue")
}

// QueuePreview asks for upcoming slots.
type QueuePreview struct {
	ID    string `path:"id"`
	Count int    `query:"count" doc:"1 to 50. Default 10."`
}

// UpcomingSlots returns the next free times of a queue.
func (a *App) UpcomingSlots(ctx context.Context, in QueuePreview) ([]time.Time, error) {
	q, err := a.queue(ctx, in.ID, "")
	if err != nil {
		return nil, err
	}
	n := in.Count
	if n <= 0 || n > 50 {
		n = 10
	}
	return a.freeSlots(ctx, q, n)
}

// freeSlots finds the next n slots that no post of the queue occupies.
func (a *App) freeSlots(ctx context.Context, q *Queue, n int) ([]time.Time, error) {
	if len(q.Slots) == 0 {
		return []time.Time{}, nil
	}
	taken := map[int64]bool{}
	rows, err := a.DB.R.QueryContext(ctx, "SELECT scheduled_at FROM posts WHERE queue_id = ? AND scheduled_at > ? AND status IN ('scheduled', 'review', 'publishing')", q.ID, a.now())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var at int64
		if err := rows.Scan(&at); err != nil {
			return nil, err
		}
		taken[at] = true
	}
	tz, err := time.LoadLocation(q.Timezone)
	if err != nil {
		return nil, err
	}
	out := []time.Time{}
	start := a.Now().In(tz)
	for d := 0; d < 7*200 && len(out) < n; d++ {
		// Noon, because some countries skip midnight when clocks change.
		day := time.Date(start.Year(), start.Month(), start.Day()+d, 12, 0, 0, 0, tz)
		for _, s := range q.Slots {
			if s.Day != int(day.Weekday()) {
				continue
			}
			t, _ := time.Parse("15:04", s.Time)
			at := time.Date(day.Year(), day.Month(), day.Day(), t.Hour(), t.Minute(), 0, 0, tz).UTC()
			if at.Sub(a.Now()) < time.Minute || taken[at.UnixMilli()] {
				continue
			}
			if out = append(out, at); len(out) == n {
				break
			}
		}
	}
	return out, rows.Err()
}
