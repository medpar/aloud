package demo

import (
	"bytes"
	"context"
	"database/sql"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	"math"
	"math/rand/v2"
	"time"

	"golang.org/x/image/vector"

	"github.com/medpar/vocero/internal/app"
	"github.com/medpar/vocero/internal/social"
	"github.com/medpar/vocero/internal/store"
)

// How to sign in to the demo.
const (
	Email    = "ana@huso.example"
	Password = "demo-vocero"
)

var handles = []struct {
	platform, user, name string
	followers            float64
	reach                float64
}{
	{"x", "husoapp", "Huso", 8420, 5200},
	{"instagram", "huso.app", "Huso", 21350, 9800},
	{"facebook", "husoapp", "Huso", 6210, 1900},
	{"threads", "huso.app", "Huso", 3980, 2700},
	{"linkedin", "huso-app", "Huso", 2740, 3100},
	{"tiktok", "husoapp", "Huso", 12600, 14200},
	{"youtube", "HusoApp", "Huso", 4150, 6100},
	{"bluesky", "huso.example", "Huso", 1890, 1300},
}

// Huso is a made-up calendar app for teams in different time zones.
var history = []struct {
	text string
	pic  int
	to   []int
}{
	{"Your whole team on one line. Drag it, and see who is asleep before you send the invite.", 1, []int{0, 1, 2, 3, 7}},
	{"Focus time now moves by itself when a meeting lands on it. You keep the two hours, whatever happens.", 2, []int{0, 1, 4}},
	{"Plan a call between Lisbon, Lagos and Seoul in eleven seconds, start to finish.", 3, []int{1, 5, 6}},
	{"We are hiring a designer who likes explaining things to people. Four days a week, from anywhere.", 0, []int{4, 2}},
	{"Three things that make a meeting longer than it should be: no agenda, no end time and one person too many.", 0, []int{0, 3, 7}},
	{"Huso 2.4 is out: a shared week view, faster search, and public holidays for 60 countries.", 4, []int{1, 2, 3}},
	{"You gave back 41,000 hours of meetings last month. Thank you to everyone who pressed Decline.", 5, []int{0, 1, 2, 7}},
	{"Clocks change on different days in different countries. Here is what that does to your Monday call.", 3, []int{5, 6}},
	{"We measured it: 23 emails to agree on a time, or one link. Same people, same week.", 6, []int{0, 3, 4, 7}},
	{"One week, everyone in it. The shared week view ships on Tuesday.", 2, []int{0, 1, 3}},
	{"What we learned running a company with no meetings on Wednesdays for five years.", 0, []int{4}},
	{"Dark mode follows the sun now. Wherever you are.", 1, []int{0, 7}},
}

// Fill writes a workspace with two months of history.
func Fill(ctx context.Context, a *app.App) error {
	if _, err := a.Signup(ctx, app.SignupInput{Name: "Ana Ruiz", Email: Email, Password: Password, Timezone: "Europe/Madrid"}, "demo"); err != nil {
		return err
	}
	profiles, err := a.ListProfiles(ctx)
	if err != nil {
		return err
	}
	main := profiles[0].ID
	name := "Huso"
	if _, err := a.SaveProfile(ctx, app.ProfileInput{ID: main, Name: &name}); err != nil {
		return err
	}
	if _, err := a.SaveSettings(ctx, app.SettingsInput{Name: &name}); err != nil {
		return err
	}
	pics := make([]string, 7)
	for i := 1; i < len(pics); i++ {
		m, err := a.AddMedia(ctx, fmt.Sprintf("%s.jpg", []string{"", "team-line", "week-view", "clock", "globe", "hours-saved", "one-link"}[i]), bytes.NewReader(poster(i)))
		if err != nil {
			return err
		}
		pics[i] = m.ID
	}
	accounts := make([]string, len(handles))
	now := time.Now().UTC().Truncate(time.Minute)
	for i, h := range handles {
		accounts[i] = store.ID("acc")
		_, err := a.DB.W.ExecContext(ctx, `INSERT INTO accounts (id, profile_id, platform, external_id, username, name, token, settings, created_at, inbox_since, metrics_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, accounts[i], main, h.platform, h.user, h.user, h.name, a.DB.Seal(social.Token{Access: "demo"}),
			`{"inbox":true}`, store.MS(now.AddDate(0, 0, -64)), store.MS(now), store.MS(now.AddDate(0, 0, 30)))
		if err != nil {
			return err
		}
	}
	if err := past(ctx, a, main, accounts, pics, now); err != nil {
		return err
	}
	if err := future(ctx, a, main, accounts, pics); err != nil {
		return err
	}
	talks(now)
	return nil
}

func past(ctx context.Context, a *app.App, profile string, accounts, pics []string, now time.Time) error {
	r := rand.New(rand.NewPCG(7, 11)) // the same demo every time
	hours := []int{8, 9, 12, 17, 18}
	return a.DB.Tx(ctx, func(tx *sql.Tx) error {
		run := func(q string, args ...any) error { _, err := tx.Exec(q, args...); return err }
		for i, h := range handles {
			n := h.followers
			for d := range 63 {
				day := now.AddDate(0, 0, -d)
				if err := run("INSERT INTO account_days VALUES (?, ?, ?)", accounts[i], day.Format(time.DateOnly), store.JSON(social.Metrics{social.Followers: int64(n)})); err != nil {
					return err
				}
				n -= h.followers * (0.0004 + 0.0022*r.Float64())
			}
		}
		for k := range 46 {
			p := history[k%len(history)]
			day := now.AddDate(0, 0, -(k*4/3 + 1))
			at := time.Date(day.Year(), day.Month(), day.Day(), hours[r.IntN(len(hours))]-1, r.IntN(12)*5, 0, 0, time.UTC)
			id, author, kind := store.ID("post"), "Claude Code", "agent"
			switch k % 5 {
			case 2:
				author = "Codex"
			case 4:
				author, kind = "Ana Ruiz", "user"
			}
			media := ""
			if p.pic > 0 {
				media = store.JSON([]string{pics[p.pic]})
			}
			failed := k == 1
			status := "published"
			if failed {
				status = "partial"
			}
			if err := run(`INSERT INTO posts (id, profile_id, status, text, media, timezone, scheduled_at, author, author_kind, created_at, updated_at, published_at) VALUES (?, ?, ?, ?, ?, 'Europe/Madrid', ?, ?, ?, ?, ?, ?)`,
				id, profile, status, p.text, media, store.MS(at), author, kind, store.MS(at.Add(-20*time.Hour)), store.MS(at), store.MS(at)); err != nil {
				return err
			}
			for n, i := range p.to {
				h, target := handles[i], store.ID("tgt")
				remote := fmt.Sprintf("d%d%d", k, i)
				if failed && n == len(p.to)-1 {
					if err := run(`INSERT INTO targets (id, post_id, account_id, platform, status, attempts, error) VALUES (?, ?, ?, ?, 'failed', 3, ?)`, target, id, accounts[i], h.platform,
						store.JSON(app.TargetError{Kind: "auth", Message: "LinkedIn no longer accepts this connection.", Fix: "Reconnect the account, then retry."})); err != nil {
						return err
					}
					continue
				}
				if err := run(`INSERT INTO targets (id, post_id, account_id, platform, status, attempts, remote_id, url, cost, published_at) VALUES (?, ?, ?, ?, 'published', 1, ?, ?, ?, ?)`,
					target, id, accounts[i], h.platform, remote, link(h.platform, h.user, remote), map[bool]float64{true: 0.015}[h.platform == "x"], store.MS(at.Add(4*time.Second))); err != nil {
					return err
				}
				if err := run("INSERT INTO spending SELECT account_id, id, cost, published_at FROM targets WHERE id = ? AND cost > 0", target); err != nil {
					return err
				}
				boost := (0.45 + 0.9*r.Float64()) * (1 + 0.35*float64(at.Hour()/16)) * (1.25 - float64(k)*0.009)
				views := h.reach * boost
				likes := views * (0.018 + 0.03*r.Float64())
				stats := social.Metrics{social.Likes: int64(likes), social.Comments: int64(likes * 0.09), social.Shares: int64(likes * 0.12)}
				switch h.platform {
				case "youtube", "tiktok", "threads":
					stats[social.Views] = int64(views)
				case "bluesky": // reports no views
				default:
					stats[social.Impressions] = int64(views)
				}
				if h.platform == "instagram" {
					stats[social.Reach], stats[social.Saves] = int64(views*0.82), int64(likes*0.2)
				}
				eng := stats[social.Likes] + stats[social.Comments] + stats[social.Shares] + stats[social.Saves]
				rp := store.ID("rp")
				if err := run("INSERT INTO remote_posts (id, account_id, remote_id, target_id, url, text, at, stats, engagement, stats_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)",
					rp, accounts[i], remote, target, link(h.platform, h.user, remote), p.text, store.MS(at), store.JSON(stats), eng, store.MS(now)); err != nil {
					return err
				}
				for d := range min(k*4/3+1, 10) { // how each post grew
					part := social.Metrics{}
					for m, v := range stats {
						part[m] = int64(float64(v) * (1 - math.Exp(-float64(d+1)*0.9)))
					}
					if err := run("INSERT INTO post_days VALUES (?, ?, ?)", rp, at.AddDate(0, 0, d).Format(time.DateOnly), store.JSON(part)); err != nil {
						return err
					}
				}
			}
		}
		return run("UPDATE accounts SET status = 'reconnect', problem = 'LinkedIn access lasts 60 days and this one ended. Reconnect the account.' WHERE platform = 'linkedin'")
	})
}

func future(ctx context.Context, a *app.App, profile string, accounts, pics []string) error {
	owner, err := a.ListMembers(ctx)
	if err != nil {
		return err
	}
	person := &app.Actor{Kind: "user", ID: owner[0].ID, User: owner[0].ID, Name: "Ana Ruiz", Role: "owner"}
	key := func(name string, review bool) *app.Actor {
		k, err := a.CreateKey(app.As(ctx, person), app.KeyInput{Name: &name, Review: &review})
		if err != nil {
			return person
		}
		return &app.Actor{Kind: "agent", ID: k.ID, User: person.ID, Name: name, Role: "write", Review: review}
	}
	claude, codex := key("Claude Code", false), key("Codex", true)
	for i, k := range []*app.Actor{claude, codex} {
		if _, err := a.DB.W.ExecContext(ctx, "UPDATE api_keys SET last_used = ? WHERE id = ?", store.MS(a.Now().Add(-time.Duration(12+i*170)*time.Minute)), k.ID); err != nil {
			return err
		}
	}

	days, hour := []app.Slot{}, "09:00"
	for d := 1; d <= 5; d++ {
		days = append(days, app.Slot{Day: d, Time: hour}, app.Slot{Day: d, Time: "17:30"})
	}
	days = append(days, app.Slot{Day: 6, Time: "11:00"})
	name := "Weekdays"
	if _, err := a.SaveQueue(ctx, app.QueueInput{Profile: profile, Name: &name, Slots: &days}); err != nil {
		return err
	}
	str := func(s string) *string { return &s }
	soon := func(days int, clock string) *string {
		return str(a.Now().AddDate(0, 0, days).Format(time.DateOnly) + " " + clock)
	}
	to := func(i ...int) *app.Strings {
		var out app.Strings
		for _, v := range i {
			out = append(out, accounts[v])
		}
		return &out
	}
	pic := func(i int) *app.Strings { return &app.Strings{pics[i]} }
	custom := func(platform, text string) *map[string]app.Custom {
		return &map[string]app.Custom{platform: {Text: &text}}
	}
	thread := []app.ThreadPart{{Text: "First, delete the meetings nobody would miss. If you have to ask what it is for, that is one."},
		{Text: "Then make the rest shorter. Twenty-five minutes instead of thirty, and people arrive on time."}, {Text: "Last, block two hours for yourself before anyone else does. Same time every day works best."}}
	for _, p := range []struct {
		who *app.Actor
		in  app.PostInput
	}{
		{claude, app.PostInput{Text: str("The shared week view is here. Everyone on one page, each in their own time."), To: to(0, 1, 2, 3, 7), At: str("tomorrow 09:00"), Media: pic(2),
			Custom: custom("x", "The shared week view is here. Everyone on one page, each in their own hours.")}},
		{claude, app.PostInput{Text: str("Clean up your calendar for January in five minutes."), To: to(0, 3), At: str("tomorrow 17:30"), Thread: &thread}},
		{claude, app.PostInput{Text: str("Huso for Android opens to everyone on Tuesday. Thank you to the 2,400 people who tested it."), To: to(1, 2, 3), At: soon(3, "10:00"), Media: pic(4)}},
		{person, app.PostInput{Text: str("Support closes at two today for the holidays. Status updates stay on."), To: to(0, 2, 3, 7), At: soon(1, "12:15")}},
		{codex, app.PostInput{Text: str("41 updates, 312 bugs fixed, 0 meetings on Wednesdays. Our year in numbers."), To: to(0, 1, 7), At: soon(2, "11:00"), Media: pic(5)}},
		{codex, app.PostInput{Text: str("One link instead of 23 emails. How a studio in four countries books its calls."), To: to(0, 3), At: soon(5, "18:00"), Media: pic(6)}},
		{claude, app.PostInput{Text: str("Give your team its Fridays back. The yearly plan is 30% off until Sunday."), To: to(1, 2), At: soon(4, "13:30"), Media: pic(1)}},
		{claude, app.PostInput{Text: str("Ideas for January: room booking, a widget for the lock screen, a quieter Monday summary. Which one first?"), To: to(3, 7)}},
		{person, app.PostInput{Text: str("Notes for the spring launch. Ask Mia for the video of the new onboarding."), To: to(2)}},
	} {
		if _, err := a.CreatePost(app.As(ctx, p.who), p.in); err != nil {
			return fmt.Errorf("sample post %q: %w", *p.in.Text, err)
		}
	}
	ctx = app.As(ctx, person)
	words := app.Trigger{Type: "comment", Platforms: []string{"instagram"}, Keywords: []string{"guide"}}
	steps := []app.Step{{Type: "private_reply", Text: "Here is the setup guide, {name}: https://example.com/setup-guide"}, {Type: "reply", Text: "Sent it to your messages."}}
	guide, err := a.SaveAutomation(ctx, app.AutomationInput{Name: str("Send the setup guide"), Trigger: &words, Steps: &steps})
	if err != nil {
		return err
	}
	for i, p := range people[:4] {
		at := a.Now().Add(-time.Duration(7+i*29) * time.Hour)
		done := []app.RunLog{{Step: 0, Type: "private_reply", Did: "Sent a private message: Here is the setup guide", OK: true, At: at}, {Step: 1, Type: "reply", Did: "Answered: Sent it to your messages.", OK: true, At: at}}
		if _, err := a.DB.W.ExecContext(ctx, "INSERT INTO runs VALUES (?, ?, ?, 'done', 2, ?, ?, ?, ?)", store.ID("run"), guide.ID, p.ID, store.MS(at),
			store.JSON(map[string]string{"name": p.Name, "text": "Guide please"}), store.JSON(done), store.MS(at)); err != nil {
			return err
		}
	}
	low := app.Trigger{Type: "post_failed"}
	warn := []app.Step{{Type: "webhook", URL: "https://example.com/hooks/alerts"}}
	off := false
	if _, err := a.SaveAutomation(ctx, app.AutomationInput{Name: str("Tell the team when a post fails"), Trigger: &low, Steps: &warn, Enabled: &off}); err != nil {
		return err
	}
	return nil
}

// talks prepares what people wrote. It arrives through the normal inbox.
func talks(now time.Time) {
	ago := func(min int) time.Time { return now.Add(-time.Duration(min) * time.Minute) }
	note := func(platform, user, id, post, text string, who, min int) {
		key := platform + "/" + user
		world.threads[key] = append(world.threads[key], talk{comment: &social.Comment{ID: id, PostID: post, Text: text, Author: people[who], At: ago(min), Likes: min % 5}})
	}
	chat := func(platform, user string, who int, lines ...any) {
		t := talk{conv: social.Conversation{ID: "dm" + people[who].ID, Person: people[who]}}
		for i := 0; i < len(lines); i += 2 {
			at, text := ago(lines[i].(int)), lines[i+1].(string)
			mine := text[0] == '>'
			if mine {
				text = text[1:]
			}
			t.msgs = append(t.msgs, social.Message{ID: fmt.Sprintf("%s%d", t.conv.ID, i), ConversationID: t.conv.ID, Text: text, Mine: mine, From: people[who], At: at})
			t.conv.At = at
		}
		if platform == "instagram" || platform == "facebook" {
			t.conv.Until = t.conv.At.Add(24 * time.Hour)
		}
		world.threads[platform+"/"+user] = append(world.threads[platform+"/"+user], t)
	}
	world.Lock()
	defer world.Unlock()
	world.threads = map[string][]talk{}
	chat("instagram", "huso.app", 0, 190, "Hi! Can I move my team of 40 over without losing our old events?", 174, ">Hi Noor. Yes, the import brings everything over in a few minutes. Want us to do it with you on Monday?", 9, "Yes please! Monday around noon works for us.")
	note("instagram", "huso.app", "c1", "d01", "Does the week view work on a phone too?", 2, 26)
	note("x", "husoapp", "c2", "d40", "One person too many? My whole Thursday is one person too many.", 1, 41)
	chat("facebook", "husoapp", 3, 320, "Hello, can we pay yearly by invoice? Our finance team does not do cards.", 300, ">Of course. Send us your company details and you will have it today.", 61, "Perfect, sending them now.")
	note("threads", "huso.app", "c3", "d83", "The one about 23 emails hurts because it is true.", 4, 118)
	note("youtube", "HusoApp", "c4", "d26", "Which countries change their clocks first in spring?", 5, 240)
	note("bluesky", "huso.example", "c5", "d07", "I turned this on last week and forgot what a bright screen looks like.", 0, 400)
	note("instagram", "huso.app", "c6", "d61", "My sister in Seoul and I finally call each other every week because of this.", 3, 900)
}

// poster draws a simple picture, so the demo needs no photos.
func poster(kind int) []byte {
	const n = 1080
	white, black := rgb(0xf6, 0xf6, 0xf4), rgb(0x19, 0x1a, 0x1f)
	blue, lilac, mint, coral := rgb(0x2f, 0x4d, 0xe0), rgb(0xcd, 0xc8, 0xf6), rgb(0xbd, 0xe5, 0xd3), rgb(0xf2, 0x6b, 0x4f)
	pal := [][3]color.RGBA{{}, {blue, white, mint}, {lilac, white, blue}, {mint, black, coral}, {black, lilac, coral}, {coral, white, black}, {white, black, blue}}[kind]
	img := image.NewRGBA(image.Rect(0, 0, n, n))
	draw.Draw(img, img.Bounds(), image.NewUniform(pal[0]), image.Point{}, draw.Src)
	fill := func(c color.RGBA, shape func(v *vector.Rasterizer)) {
		v := vector.NewRasterizer(n, n)
		shape(v)
		v.Draw(img, img.Bounds(), image.NewUniform(c), image.Point{})
	}
	ring := func(c color.RGBA, x, y, r, w float64) {
		fill(c, func(v *vector.Rasterizer) { circle(v, x, y, r, false); circle(v, x, y, r-w, true) })
	}
	line := func(c color.RGBA, x1, y1, x2, y2, w float64) {
		d := math.Hypot(x2-x1, y2-y1)
		ox, oy := (y1-y2)/d*w/2, (x2-x1)/d*w/2
		fill(c, func(v *vector.Rasterizer) {
			v.MoveTo(float32(x1+ox), float32(y1+oy))
			v.LineTo(float32(x2+ox), float32(y2+oy))
			v.LineTo(float32(x2-ox), float32(y2-oy))
			v.LineTo(float32(x1-ox), float32(y1-oy))
			v.ClosePath()
		})
	}
	dot := func(c color.RGBA, x, y, r float64) { fill(c, func(v *vector.Rasterizer) { circle(v, x, y, r, false) }) }
	pill := func(c color.RGBA, x1, x2, y, w float64) {
		line(c, x1, y, x2, y, w)
		dot(c, x1, y, w/2)
		dot(c, x2, y, w/2)
	}
	switch kind {
	case 1: // everyone's day, and the hour they share
		for i, x := range []float64{150, 330, 230, 480, 400} {
			pill(pal[1], x, x+450, 220+float64(i)*160, 84)
		}
		line(pal[2], 540, 90, 540, 990, 20)
		dot(pal[2], 540, 90, 34)
	case 2: // a week
		for d := range 5 {
			x := 172 + float64(d)*184
			line(pal[1], x, 130, x, 950, 152)
		}
		for _, e := range [][3]float64{{0, 230, 390}, {1, 420, 700}, {2, 200, 320}, {2, 560, 860}, {3, 340, 560}, {4, 640, 800}} {
			x := 172 + e[0]*184
			line(pal[2], x, e[1], x, e[2], 112)
		}
	case 3: // a clock
		ring(pal[1], 540, 540, 420, 30)
		for i := range 12 {
			a := float64(i) * math.Pi / 6
			dot(pal[1], 540+math.Cos(a)*330, 540+math.Sin(a)*330, 14)
		}
		line(pal[1], 540, 540, 540, 290, 34)
		line(pal[2], 540, 540, 730, 650, 34)
		dot(pal[2], 540, 540, 40)
	case 4: // the world, with someone awake
		ring(pal[1], 540, 540, 400, 12)
		for i := range 7 {
			y := 240 + float64(i)*100
			half := math.Sqrt(400*400 - (y-540)*(y-540))
			line(pal[1], 540-half, y, 540+half, y, 6)
		}
		line(pal[1], 540, 140, 540, 940, 6)
		ring(pal[1], 540, 540, 220, 6)
		dot(pal[2], 700, 390, 74)
		dot(pal[2], 380, 690, 40)
	case 5: // hours given back
		for i, h := range []float64{190, 300, 260, 430, 560, 740} {
			x := 165 + float64(i)*150
			c := pal[1]
			if i == 5 {
				c = pal[2]
			}
			line(c, x, 920-h, x, 920, 104)
		}
	case 6: // many messages, one link
		for i := range 7 {
			y := 150 + float64(i)*130
			line(pal[1], 150, y, 640, 540, 8)
			dot(pal[1], 150, y, 32)
		}
		line(pal[2], 640, 540, 900, 540, 34)
		dot(pal[2], 640, 540, 62)
		dot(pal[2], 900, 540, 104)
	}
	var b bytes.Buffer
	_ = jpeg.Encode(&b, img, &jpeg.Options{Quality: 88})
	return b.Bytes()
}

func rgb(r, g, b uint8) color.RGBA { return color.RGBA{r, g, b, 255} }

// circle adds a circle. Drawn backwards it cuts a hole.
func circle(v *vector.Rasterizer, x, y, r float64, back bool) {
	const steps = 96
	for i := range steps + 1 {
		a := float64(i) * 2 * math.Pi / steps
		if back {
			a = -a
		}
		px, py := float32(x+math.Cos(a)*r), float32(y+math.Sin(a)*r)
		if i == 0 {
			v.MoveTo(px, py)
		} else {
			v.LineTo(px, py)
		}
	}
	v.ClosePath()
}
