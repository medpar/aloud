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
	Email    = "ana@lumenbikes.example"
	Password = "demo-vocero"
)

var handles = []struct {
	platform, user, name string
	followers            float64
	reach                float64
}{
	{"x", "lumenbikes", "Lumen Bikes", 8420, 5200},
	{"instagram", "lumen.bikes", "Lumen Bikes", 21350, 9800},
	{"facebook", "lumenbikes", "Lumen Bikes", 6210, 1900},
	{"threads", "lumen.bikes", "Lumen Bikes", 3980, 2700},
	{"linkedin", "lumen-bikes", "Lumen Bikes", 2740, 3100},
	{"tiktok", "lumenbikes", "Lumen Bikes", 12600, 14200},
	{"youtube", "LumenBikes", "Lumen Bikes", 4150, 6100},
	{"bluesky", "lumenbikes.com", "Lumen Bikes", 1890, 1300},
}

var history = []struct {
	text string
	pic  int
	to   []int
}{
	{"Winter tyre swap days are back. Ride in, coffee while you wait, ride out with grip.", 1, []int{0, 1, 2, 3, 7}},
	{"Our new city frame weighs 9.8 kg with lights, rack and mudguards. Nothing left at home.", 2, []int{0, 1, 4}},
	{"How we build a wheel in eleven minutes, start to finish.", 3, []int{1, 5, 6}},
	{"We are hiring a mechanic who likes explaining things to people. Four days a week, tools included.", 0, []int{4, 2}},
	{"Three things that wear your chain out faster than kilometres do: rain, short gears and skipping the wipe.", 0, []int{0, 3, 7}},
	{"Saturday ride: 32 km along the river, coffee stop at the lock. All speeds, nobody dropped.", 4, []int{1, 2, 3}},
	{"The repair café fixed 41 bikes last month. Thank you to everyone who held a wheel.", 5, []int{0, 1, 2, 7}},
	{"A quiet hub is a happy hub. Here is how to hear the difference.", 3, []int{5, 6}},
	{"We measured it: 23 minutes by bike, 31 by car, 38 by metro. Same start, same café.", 6, []int{0, 3, 4, 7}},
	{"New colour, same frame. Moss green ships next week.", 2, []int{0, 1, 3}},
	{"What we learned running the shop on repairs first and sales second for five years.", 0, []int{4}},
	{"Lights on from four o'clock now. Both of them, please.", 1, []int{0, 7}},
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
	name := "Lumen Bikes"
	if _, err := a.SaveProfile(ctx, app.ProfileInput{ID: main, Name: &name}); err != nil {
		return err
	}
	if _, err := a.SaveSettings(ctx, app.SettingsInput{Name: &name}); err != nil {
		return err
	}
	pics := make([]string, 7)
	for i := 1; i < len(pics); i++ {
		m, err := a.AddMedia(ctx, fmt.Sprintf("%s.jpg", []string{"", "tyre-swap", "city-frame", "wheel-build", "river-ride", "repair-cafe", "commute"}[i]), bytes.NewReader(poster(i)))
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
	thread := []app.ThreadPart{{Text: "First, the chain. Wipe it, look for stiff links, and measure it. Over 0.5% it starts eating the cassette."},
		{Text: "Then the pads. If you cannot see the wear line, that is your answer."}, {Text: "Last, squeeze the tyres when they are cold. Most people ride one bar too low all winter."}}
	for _, p := range []struct {
		who *app.Actor
		in  app.PostInput
	}{
		{claude, app.PostInput{Text: str("Moss green is here. Ten frames, numbered, built in the shop window all week."), To: to(0, 1, 2, 3, 7), At: str("tomorrow 09:00"), Media: pic(2),
			Custom: custom("x", "Moss green is here. Ten frames, numbered, built in the window all week.")}},
		{claude, app.PostInput{Text: str("A five minute winter check anyone can do."), To: to(0, 3), At: str("tomorrow 17:30"), Thread: &thread}},
		{claude, app.PostInput{Text: str("Sunday ride: flat, slow, 24 km. Meet at the shop at ten. Bring a friend who has not been on a bike in years."), To: to(1, 2, 3), At: soon(3, "10:00"), Media: pic(4)}},
		{person, app.PostInput{Text: str("We close at two today for the team ride. The pump outside stays on."), To: to(0, 2, 3, 7), At: soon(1, "12:15")}},
		{codex, app.PostInput{Text: str("41 bikes fixed, 3 beyond saving, 0 thrown away. The repair café in numbers."), To: to(0, 1, 7), At: soon(2, "11:00"), Media: pic(5)}},
		{codex, app.PostInput{Text: str("Every commute this year, on one map. 11,204 km from the seven of us."), To: to(0, 3), At: soon(5, "18:00"), Media: pic(6)}},
		{claude, app.PostInput{Text: str("Gift cards that pay for a full service. Printed on old race numbers."), To: to(1, 2), At: soon(4, "13:30"), Media: pic(1)}},
		{claude, app.PostInput{Text: str("Ideas for January: a night ride, a wheel building evening, a swap table for kids' bikes. Which one first?"), To: to(3, 7)}},
		{person, app.PostInput{Text: str("Notes for the spring launch. Ask Mia for the photos from the bridge."), To: to(2)}},
	} {
		if _, err := a.CreatePost(app.As(ctx, p.who), p.in); err != nil {
			return fmt.Errorf("sample post %q: %w", *p.in.Text, err)
		}
	}
	ctx = app.As(ctx, person)
	words := app.Trigger{Type: "comment", Platforms: []string{"instagram"}, Keywords: []string{"guide"}}
	steps := []app.Step{{Type: "private_reply", Text: "Here is the winter check guide, {name}: https://example.com/winter-check"}, {Type: "reply", Text: "Sent it to your messages."}}
	guide, err := a.SaveAutomation(ctx, app.AutomationInput{Name: str("Send the winter guide"), Trigger: &words, Steps: &steps})
	if err != nil {
		return err
	}
	for i, p := range people[:4] {
		at := a.Now().Add(-time.Duration(7+i*29) * time.Hour)
		done := []app.RunLog{{Step: 0, Type: "private_reply", Did: "Sent a private message: Here is the winter check guide", OK: true, At: at}, {Step: 1, Type: "reply", Did: "Answered: Sent it to your messages.", OK: true, At: at}}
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
	chat("instagram", "lumen.bikes", 0, 190, "Hi! Do you have the green frame in a 52?", 174, ">Hi Noor. We have one 52 left from the first ten. Want us to hold it until Saturday?", 9, "Yes please! I can come by around noon.")
	note("instagram", "lumen.bikes", "c1", "d01", "Is the coffee good though?", 2, 26)
	note("x", "lumenbikes", "c2", "d40", "Wipe the chain after every wet ride? My arms are tired just reading this.", 1, 41)
	chat("facebook", "lumenbikes", 3, 320, "Hello, my daughter's wheel makes a clicking sound. Can I bring it in without an appointment?", 300, ">Of course. Mornings are quieter, and it usually takes ten minutes.", 61, "Perfect, see you tomorrow.")
	note("threads", "lumen.bikes", "c3", "d83", "The metro one hurts because it is true.", 4, 118)
	note("youtube", "LumenBikes", "c4", "d26", "What spoke tension do you aim for on the drive side?", 5, 240)
	note("bluesky", "lumenbikes.com", "c5", "d07", "I got the blue ones last year and they are still going strong.", 0, 400)
	note("instagram", "lumen.bikes", "c6", "d61", "You fixed my grandfather's bike there. He rides it every day now.", 3, 900)
}

// poster draws a simple picture, so the demo needs no photos.
func poster(kind int) []byte {
	const n = 1080
	white, black := rgb(0xec, 0xeb, 0xe6), rgb(0x2b, 0x2a, 0x27)
	slate, sand, moss, brick := rgb(0x3f, 0x50, 0x5c), rgb(0xd3, 0xcd, 0xc0), rgb(0x3f, 0x6b, 0x52), rgb(0xa9, 0x45, 0x2f)
	pal := [][3]color.RGBA{{}, {slate, white, sand}, {sand, black, moss}, {white, black, brick}, {rgb(0xb7, 0xc3, 0xc6), slate, brick}, {brick, white, black}, {black, rgb(0x6d, 0x77, 0x79), sand}}[kind]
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
	wheel := func(x, y, r float64) {
		ring(pal[1], x, y, r, r*0.09)
		for i := range 18 {
			a := float64(i) * math.Pi / 9
			line(pal[1], x, y, x+math.Cos(a)*r*0.93, y+math.Sin(a)*r*0.93, 4)
		}
		fill(pal[2], func(v *vector.Rasterizer) { circle(v, x, y, r*0.12, false) })
	}
	switch kind {
	case 1: // a tyre leaving the frame
		wheel(760, 700, 520)
		ring(pal[2], 760, 700, 590, 34)
	case 2: // a whole bike
		wheel(290, 690, 200)
		wheel(790, 690, 200)
		for _, l := range [][4]float64{{290, 690, 430, 420}, {430, 420, 700, 420}, {700, 420, 520, 690}, {520, 690, 290, 690}, {520, 690, 410, 370}, {700, 420, 790, 690}, {700, 420, 680, 340}} {
			line(pal[2], l[0], l[1], l[2], l[3], 24)
		}
		line(pal[1], 350, 366, 470, 366, 26)
		line(pal[1], 640, 336, 740, 326, 20)
	case 3: // a wheel, close
		wheel(540, 540, 430)
		ring(pal[2], 540, 540, 470, 12)
	case 4: // sun and river
		fill(pal[2], func(v *vector.Rasterizer) { circle(v, 700, 380, 190, false) })
		for i := range 7 {
			y := 640 + float64(i)*62
			line(pal[1], 0, y, 1080-float64(i*i)*9, y, 16)
		}
	case 5: // a cog
		for i := range 16 {
			a := float64(i) * math.Pi / 8
			line(pal[1], 540, 540, 540+math.Cos(a)*420, 540+math.Sin(a)*420, 92)
		}
		fill(pal[1], func(v *vector.Rasterizer) { circle(v, 540, 540, 350, false) })
		fill(pal[0], func(v *vector.Rasterizer) { circle(v, 540, 540, 210, false) })
		fill(pal[2], func(v *vector.Rasterizer) { circle(v, 540, 540, 90, false) })
	case 6: // streets
		for i := range 8 {
			p := float64(i)*150 - 20
			line(pal[1], p, 0, p+160, 1080, 7)
			line(pal[1], 0, p, 1080, p-90, 7)
		}
		for _, l := range [][4]float64{{120, 960, 330, 610}, {330, 610, 640, 660}, {640, 660, 760, 300}, {760, 300, 960, 150}} {
			line(pal[2], l[0], l[1], l[2], l[3], 30)
			fill(pal[2], func(v *vector.Rasterizer) { circle(v, l[2], l[3], 15, false) })
		}
		fill(pal[2], func(v *vector.Rasterizer) { circle(v, 120, 960, 44, false); circle(v, 960, 150, 44, false) })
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
