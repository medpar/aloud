package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/medpar/vocero/internal/social"
	"github.com/medpar/vocero/internal/store"
)

// fakeNet is a network that does what a test tells it to.
type fakeNet struct {
	mu        sync.Mutex
	id        string
	posts     []string // texts published, as account:text
	steps     int      // container uploads
	fail      []error  // answers of the next publishes
	hang      chan struct{}
	comments  []social.Comment
	replies   []string
	privates  []string
	stats     map[string]social.Metrics
	price     float64
	running   map[string]int
	maxInRow  int
	refreshes int
	reads     int // that cost money
}

func (f *fakeNet) Info() social.Info {
	return social.Info{ID: f.id, Name: strings.ToUpper(f.id[:1]) + f.id[1:], Auth: "credentials",
		Limits:  social.Limits{Text: 50, TextUnit: social.Runes, Images: 4, Videos: 1, Thread: 5},
		Options: []social.Field{{Key: "title", Label: "Title", Type: "string"}, {Key: "mode", Label: "Mode", Type: "select", Values: []social.Choice{{Value: "a"}, {Value: "b"}}}}}
}

func (f *fakeNet) Login(_ context.Context, fields map[string]string) ([]social.Account, error) {
	var out []social.Account
	for _, n := range strings.Split(fields["user"], ",") {
		out = append(out, social.Account{ExternalID: "ext-" + n, Username: n, Token: social.Token{Access: "secret"}})
	}
	return out, nil
}

func (f *fakeNet) Publish(ctx context.Context, a *social.Account, p *social.Post) (*social.Published, error) {
	f.mu.Lock()
	f.running[a.ID]++
	f.maxInRow = max(f.maxInRow, f.running[a.ID])
	if p.State["container"] == "" {
		f.steps++
		if err := p.Save("container", "c1"); err != nil {
			f.mu.Unlock()
			return nil, err
		}
	}
	var err error
	if len(f.fail) > 0 {
		err, f.fail = f.fail[0], f.fail[1:]
	}
	hang := f.hang
	f.mu.Unlock()
	if hang != nil {
		<-hang
	}
	time.Sleep(2 * time.Millisecond)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.running[a.ID]--
	if err != nil {
		return nil, err
	}
	f.posts = append(f.posts, a.Username+":"+p.Text)
	id := fmt.Sprintf("%s-%d", f.id, len(f.posts))
	return &social.Published{ID: id, URL: "https://example.com/" + id}, nil
}

func (f *fakeNet) Comments(_ context.Context, a *social.Account, _ social.CommentQuery) ([]social.Comment, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.price > 0 {
		f.reads++
		a.Charge(fmt.Sprint("read ", f.reads), 0.1)
	}
	return f.comments, nil
}

func (f *fakeNet) Reply(_ context.Context, _ *social.Account, c social.Comment, text string) (*social.Comment, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.replies = append(f.replies, c.ID+":"+text)
	return &social.Comment{ID: "r" + c.ID}, nil
}

func (f *fakeNet) PrivateReply(_ context.Context, _ *social.Account, c social.Comment, text string) (*social.Message, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.privates = append(f.privates, c.Author.ID+":"+text)
	return &social.Message{ID: "p" + c.ID}, nil
}

func (f *fakeNet) PostMetrics(_ context.Context, _ *social.Account, ids []string) (map[string]social.Metrics, error) {
	return f.stats, nil
}

func (f *fakeNet) AccountMetrics(context.Context, *social.Account) (social.Metrics, error) {
	return social.Metrics{social.Followers: 120}, nil
}

func (f *fakeNet) Refresh(_ context.Context, a *social.Account) (social.Token, error) {
	f.mu.Lock()
	f.refreshes++
	f.mu.Unlock()
	time.Sleep(20 * time.Millisecond)
	return social.Token{Access: "new", ExpiresAt: time.Now().Add(time.Hour)}, nil
}

func (f *fakeNet) Cost(_ *social.Account, _ *social.Post) (float64, string) {
	return f.price, "because it does."
}

func (f *fakeNet) sent() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string{}, f.posts...)
}

type world struct {
	*App
	t    *testing.T
	ctx  context.Context
	net  *fakeNet
	dir  string
	run  func()
	stop func()
}

// newWorld starts a signed-in Vocero with one account on each of two fake networks.
func newWorld(t *testing.T) *world {
	t.Helper()
	w := &world{t: t, dir: t.TempDir(), net: &fakeNet{id: "fake", running: map[string]int{}, stats: map[string]social.Metrics{}}}
	social.Register(w.net)
	social.Register(&fakeNet{id: "other", running: map[string]int{}})
	w.open()
	if _, err := w.Signup(context.Background(), SignupInput{Email: "me@example.com", Password: "correct horse battery", Name: "Ana", Timezone: "Europe/Madrid"}, "test"); err != nil {
		t.Fatal(err)
	}
	w.connect("fake", "acme")
	return w
}

func (w *world) open() {
	db, err := store.Open(w.dir, "")
	if err != nil {
		w.t.Fatal(err)
	}
	w.App = New(db, "https://vocero.example", slog.New(slog.NewTextHandler(io.Discard, nil)))
	w.ctx = As(context.Background(), &Actor{Kind: "user", ID: "u", User: "u", Name: "Ana", Role: "owner"})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	running := false
	w.stop = func() {
		cancel()
		if running {
			<-done
		}
		db.Close()
	}
	w.t.Cleanup(func() { w.stop() })
	w.run = func() {
		running = true
		go func() { w.App.Run(ctx); close(done) }()
	}
}

func (w *world) connect(platform, user string) *Account {
	w.t.Helper()
	res, err := w.Connect(w.ctx, ConnectInput{Platform: platform, Fields: map[string]string{"user": user}})
	if err != nil {
		w.t.Fatal(err)
	}
	return &res.Accounts[0]
}

func (w *world) post(in PostInput) *Post {
	w.t.Helper()
	p, err := w.CreatePost(w.ctx, in)
	if err != nil {
		w.t.Fatal(err)
	}
	return p
}

func (w *world) until(what string, ok func() bool) {
	w.t.Helper()
	for range 400 {
		if ok() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	w.t.Fatalf("never happened: %s", what)
}

func (w *world) status(id string) string {
	p, err := w.Post(w.ctx, id)
	if err != nil {
		return err.Error()
	}
	return p.Status
}

func str(s string) *string { return &s }

func to(s ...string) *Strings { l := Strings(s); return &l }

func TestPublishNowAndInOrder(t *testing.T) {
	w := newWorld(t)
	w.connect("other", "acme")
	w.run()
	a := w.post(PostInput{Text: str("one"), To: to("fake"), At: str("now")})
	b := w.post(PostInput{Text: str("two"), To: to("fake", "other"), At: str("now")})
	w.until("both published", func() bool { return w.status(a.ID) == Published && w.status(b.ID) == Published })
	if got := w.net.sent(); len(got) != 2 {
		t.Fatalf("published %v", got)
	}
	if w.net.maxInRow > 1 {
		t.Fatal("two posts went to one account at the same time")
	}
	p, _ := w.Post(w.ctx, b.ID)
	if len(p.Targets) != 2 || p.Targets[0].URL == "" {
		t.Fatalf("targets %+v", p.Targets)
	}
}

func TestScheduledPostWaitsForItsTime(t *testing.T) {
	w := newWorld(t)
	w.run()
	at := time.Now().Add(400 * time.Millisecond)
	p := w.post(PostInput{Text: str("later"), To: to("fake"), At: str(at.Format(time.RFC3339Nano))})
	time.Sleep(150 * time.Millisecond)
	if w.status(p.ID) != Scheduled {
		t.Fatal("went out early")
	}
	w.until("published", func() bool { return w.status(p.ID) == Published })
	got, _ := w.Post(w.ctx, p.ID)
	if late := got.PublishedAt.Sub(at); late < 0 || late > 300*time.Millisecond {
		t.Fatalf("published %v after its time", late)
	}
}

func TestRetriesResumeInsteadOfRepeating(t *testing.T) {
	w := newWorld(t)
	w.net.fail = []error{social.Errf(social.Transient, "busy")}
	w.run()
	p := w.post(PostInput{Text: str("hello"), To: to("fake"), At: str("now")})
	w.until("first try", func() bool { got, _ := w.Post(w.ctx, p.ID); return got.Targets[0].RetryAt != nil })
	if _, err := w.RetryPost(w.ctx, PostAccounts{ID: p.ID}); err != nil {
		t.Fatal(err)
	}
	w.until("published", func() bool { return w.status(p.ID) == Published })
	if w.net.steps != 1 {
		t.Fatalf("the first step ran %d times", w.net.steps)
	}
}

func TestUncertainIsNeverRetried(t *testing.T) {
	w := newWorld(t)
	w.net.fail = []error{social.Errf(social.Uncertain, "no answer")}
	w.run()
	p := w.post(PostInput{Text: str("hello"), To: to("fake"), At: str("now")})
	w.until("failed", func() bool { return w.status(p.ID) == Failed })
	if got := w.net.sent(); len(got) != 0 {
		t.Fatal(got)
	}
	got, err := w.ConfirmPublished(w.ctx, ConfirmInput{ID: p.ID, Account: p.Targets[0].Account})
	if err != nil || got.Status != Published {
		t.Fatal(got, err)
	}
}

func TestCrash(t *testing.T) {
	for _, c := range []struct{ name, state, want string }{
		{"before sending", `{"container":"c1"}`, Published},
		{"while sending", `{"container":"c1","_inflight":"1"}`, Failed},
		{"after sending finished", `{"container":"c1","_inflight":""}`, Published},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := newWorld(t)
			p := w.post(PostInput{Text: str("hello"), To: to("fake"), At: str("now")})
			if _, err := w.DB.W.Exec("UPDATE targets SET status = 'publishing', state = ?; UPDATE posts SET status = 'publishing'", c.state); err != nil {
				t.Fatal(err)
			}
			w.stop()
			w.open()
			w.run()
			w.until(c.want, func() bool { return w.status(p.ID) == c.want })
			if c.want == Failed {
				got, _ := w.Post(w.ctx, p.ID)
				if got.Targets[0].Error.Kind != "uncertain" || len(w.net.sent()) != 0 {
					t.Fatalf("%+v", got.Targets[0])
				}
			} else if w.net.steps != 0 {
				t.Fatal("a finished step ran again")
			}
		})
	}
}

func TestPartialAndAuth(t *testing.T) {
	w := newWorld(t)
	w.connect("other", "acme")
	w.net.fail = []error{social.Errf(social.Auth, "The permission was removed.")}
	w.run()
	p := w.post(PostInput{Text: str("hello"), To: to("fake", "other"), At: str("now")})
	w.until("partial", func() bool { return w.status(p.ID) == Partial })
	list, _ := w.ListAccounts(w.ctx, AccountQuery{Platform: "fake"})
	if list[0].Status != "reconnect" {
		t.Fatal("the account is not marked")
	}
	// Scheduling to it says so, reconnecting clears it and keeps the id.
	if _, err := w.CreatePost(w.ctx, PostInput{Text: str("again"), To: to("fake"), At: str("now")}); err == nil {
		t.Fatal("accepted a post for a disconnected account")
	}
	if x := w.connect("fake", "acme"); x.ID != list[0].ID || x.Status != "ok" {
		t.Fatalf("%+v", x)
	}
	if _, err := w.RetryPost(w.ctx, PostAccounts{ID: p.ID}); err != nil {
		t.Fatal(err)
	}
	w.until("published", func() bool { return w.status(p.ID) == Published })
}

func TestApproval(t *testing.T) {
	w := newWorld(t)
	w.run()
	agent := As(w.ctx, &Actor{Kind: "agent", ID: "key", Name: "Claude", Role: "write", Review: true})
	p, err := w.CreatePost(agent, PostInput{Text: str("hello"), To: to("fake"), At: str("now")})
	if err != nil || p.Status != InReview {
		t.Fatal(p, err)
	}
	if _, err := w.Decide(agent, Decision{ID: p.ID, Approve: true}); err == nil {
		t.Fatal("an agent approved its own post")
	}
	if _, err := w.UpdatePost(agent, PostInput{ID: p.ID, Review: new(bool)}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond)
	if w.status(p.ID) != InReview || len(w.net.sent()) != 0 {
		t.Fatal("went out without approval")
	}
	link, err := w.SharePost(w.ctx, ShareInput{ID: p.ID, CanApprove: true})
	if err != nil {
		t.Fatal(err)
	}
	token := link.URL[strings.LastIndex(link.URL, "/")+1:]
	seen, err := w.OpenShare(context.Background(), token)
	if err != nil {
		t.Fatal(err)
	}
	// What people approve is what they read, not what it became meanwhile.
	time.Sleep(2 * time.Millisecond)
	if _, err := w.UpdatePost(agent, PostInput{ID: p.ID, Text: str("other words")}); err != nil {
		t.Fatal(err)
	}
	if _, err := w.DecideByLink(context.Background(), token, SharedDecision{Name: "Luis", Approve: true, Seen: &seen.Post.Updated}); err == nil {
		t.Fatal("approved words that nobody read")
	}
	if seen, err = w.OpenShare(context.Background(), token); err != nil || seen.Post.Text != "other words" {
		t.Fatal(seen, err)
	}
	if _, err := w.DecideByLink(context.Background(), token, SharedDecision{Name: "Luis", Approve: true, Seen: &seen.Post.Updated}); err != nil {
		t.Fatal(err)
	}
	w.until("published", func() bool { return w.status(p.ID) == Published })

	// Changing an approved post sends it back to review.
	q := w.post(PostInput{Text: str("tomorrow"), To: to("fake"), At: str("tomorrow 09:00")})
	got, err := w.UpdatePost(agent, PostInput{ID: q.ID, Text: str("changed")})
	if err != nil || got.Status != InReview {
		t.Fatal(got, err)
	}
}

func TestIdempotencyAndDuplicates(t *testing.T) {
	w := newWorld(t)
	in := PostInput{Text: str("hello"), To: to("fake"), At: str("in 2h"), IdempotencyKey: "k1"}
	var wg sync.WaitGroup
	ids := make([]string, 8)
	for i := range ids {
		wg.Go(func() {
			p, err := w.CreatePost(w.ctx, in)
			if err == nil {
				ids[i] = p.ID
			}
		})
	}
	wg.Wait()
	for _, id := range ids {
		if id == "" || id != ids[0] {
			t.Fatalf("got %v", ids)
		}
	}
	in.Text = str("other words")
	if _, err := w.CreatePost(w.ctx, in); err == nil {
		t.Fatal("reused a key for another post")
	}
	in = PostInput{Text: str("hello"), To: to("fake"), At: str("in 3h")}
	_, err := w.CreatePost(w.ctx, in)
	var e *Error
	if !errors.As(err, &e) || len(e.Issues) != 1 {
		t.Fatalf("the same text was accepted twice: %v", err)
	}
	in.AllowDuplicate = true
	w.post(in)
}

func TestValidation(t *testing.T) {
	w := newWorld(t)
	w.connect("fake", "second")
	long := strings.Repeat("a", 51)
	for name, in := range map[string]PostInput{
		"too long":          {Text: &long, To: to("fake:acme"), At: str("now")},
		"empty":             {To: to("fake:acme"), At: str("now")},
		"ambiguous account": {Text: str("x"), To: to("fake"), At: str("now")},
		"unknown account":   {Text: str("x"), To: to("nobody"), At: str("now")},
		"no account":        {Text: str("x"), At: str("now")},
		"past":              {Text: str("x"), To: to("fake:acme"), At: str("2020-01-01T10:00")},
		"bad time":          {Text: str("x"), To: to("fake:acme"), At: str("someday")},
		"bad option":        {Text: str("x"), To: to("fake:acme"), At: str("now"), Options: &map[string]social.Options{"fake": {"colour": "red"}}},
		"bad value":         {Text: str("x"), To: to("fake:acme"), At: str("now"), Options: &map[string]social.Options{"fake": {"mode": "z"}}},
		"bad media":         {Text: str("x"), To: to("fake:acme"), At: str("now"), Media: to("med_nope")},
		"long thread part":  {Text: str("x"), To: to("fake:acme"), At: str("now"), Thread: &[]ThreadPart{{Text: long}}},
	} {
		if _, err := w.CreatePost(w.ctx, in); err == nil {
			t.Errorf("%s: accepted", name)
		} else if e := new(Error); !errors.As(err, &e) || e.Status == 0 {
			t.Errorf("%s: %v", name, err)
		}
	}
	// A shorter text for one account makes the post valid.
	w.post(PostInput{Text: &long, To: to("fake:acme"), At: str("in 1h"), Custom: &map[string]Custom{"fake": {Text: str("short")}}})
	// Drafts may be incomplete, and say what is missing.
	d := w.post(PostInput{Text: &long, To: to("all")})
	if d.Status != Draft || len(d.Issues) != 2 {
		t.Fatalf("%+v", d.Issues)
	}
}

func TestQueueAndRepeat(t *testing.T) {
	w := newWorld(t)
	now := time.Date(2026, 3, 27, 10, 0, 0, 0, time.UTC) // Friday, two days before clocks change
	w.Now = func() time.Time { return now }
	name, slots := "Mornings", []Slot{{5, "09:00"}, {6, "09:00"}, {0, "09:00"}}
	if _, err := w.SaveQueue(w.ctx, QueueInput{Name: &name, Slots: &slots}); err != nil {
		t.Fatal(err)
	}
	a := w.post(PostInput{Text: str("a"), To: to("fake"), At: str("queue")})
	b := w.post(PostInput{Text: str("b"), To: to("fake"), At: str("queue")})
	if a.At.Format("Mon 15:04") != "Sat 08:00" || b.At.Format("Mon 15:04") != "Sun 07:00" { // 09:00 in Madrid, before and after
		t.Fatal(a.At, b.At)
	}

	r := w.post(PostInput{Text: str("r1"), To: to("fake"), At: str("2026-03-28T10:00"), Repeat: &Repeat{Unit: "day", Count: 3, Variations: []string{"r1", "r2"}}})
	var texts []string
	id := r.ID
	for id != "" {
		p, err := w.Post(w.ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		texts = append(texts, p.Text+" "+p.At.Format("02 15:04"))
		now = p.At.Add(time.Second)
		if err := w.repeatPost(w.ctx, id); err != nil {
			t.Fatal(err)
		}
		next := ""
		_ = w.DB.R.QueryRow("SELECT id FROM posts WHERE parent_id = ? AND id > ? ORDER BY id DESC LIMIT 1", r.ID, id).Scan(&next)
		id = next
	}
	if got := strings.Join(texts, ", "); got != "r1 28 09:00, r2 29 08:00, r1 30 08:00" {
		t.Fatal(got)
	}
}

func TestRepeatsCountFromTheFirst(t *testing.T) {
	ny, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		from time.Time
		unit string
		want string
	}{
		{time.Date(2027, 1, 31, 9, 0, 0, 0, time.UTC), "month", "2027-02-28 09:00, 2027-03-31 09:00, 2027-04-30 09:00"},
		{time.Date(2027, 3, 13, 2, 30, 0, 0, ny), "day", "2027-03-14 03:30, 2027-03-15 02:30, 2027-03-16 02:30"}, // 02:30 does not exist on the 14th
	} {
		var got []string
		at := c.from
		for range 3 {
			at = nextRepeat(c.from, Repeat{Unit: c.unit}, at)
			got = append(got, at.Format("2006-01-02 15:04"))
		}
		if s := strings.Join(got, ", "); s != c.want && s != strings.Replace(c.want, "03:30", "01:30", 1) {
			t.Errorf("%s: %s", c.unit, s)
		}
	}
}

func TestMonthlyCap(t *testing.T) {
	w := newWorld(t)
	w.net.price = 0.2
	list, _ := w.ListAccounts(w.ctx, AccountQuery{})
	most := 0.3
	if _, err := w.UpdateAccount(w.ctx, AccountInput{ID: list[0].ID, Settings: &AccountSettings{MonthlyCap: &most}}); err != nil {
		t.Fatal(err)
	}
	w.run()
	p := w.post(PostInput{Text: str("one"), To: to("fake"), At: str("now")})
	if p.Cost != 0.2 {
		t.Fatal(p.Cost)
	}
	q := w.post(PostInput{Text: str("two"), To: to("fake"), At: str(time.Now().Add(time.Second).Format(time.RFC3339Nano))})
	w.until("second refused", func() bool { return w.status(q.ID) == Failed })
	if got := w.net.sent(); len(got) != 1 {
		t.Fatal(got)
	}
	// Deleting the post does not give the money back.
	if err := w.DeletePost(w.ctx, p.ID); err != nil {
		t.Fatal(err)
	}
	if usd := w.spent(w.ctx, list[0].ID); usd != 0.2 {
		t.Fatal(usd)
	}
}

// The limit is for everything the network charges, not only for posts.
func TestMonthlyCapStopsReading(t *testing.T) {
	w := newWorld(t)
	w.net.price = 0.2
	list, _ := w.ListAccounts(w.ctx, AccountQuery{})
	most, on := 0.15, true
	if _, err := w.UpdateAccount(w.ctx, AccountInput{ID: list[0].ID, Settings: &AccountSettings{MonthlyCap: &most, Inbox: &on}}); err != nil {
		t.Fatal(err)
	}
	w.run()
	again := func() {
		if _, err := w.DB.W.Exec("UPDATE accounts SET inbox_at = 0"); err != nil {
			t.Fatal(err)
		}
		w.Wake()
		time.Sleep(60 * time.Millisecond)
	}
	for range 5 {
		again()
	}
	w.net.mu.Lock()
	reads := w.net.reads
	w.net.mu.Unlock()
	if usd := w.spent(w.ctx, list[0].ID); reads != 2 || usd != 0.2 {
		t.Fatal(reads, usd)
	}
	if err := w.commentOn(w.ctx, list[0].ID, "fake-1", "hi"); err == nil || !strings.Contains(err.Error(), "for this month") {
		t.Fatal(err)
	}
}

func TestWebhookSignatureAndRetry(t *testing.T) {
	w := newWorld(t)
	var mu sync.Mutex
	var got []string
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		got = append(got, r.Header.Get("webhook-signature")+string(b))
		mu.Unlock()
	}))
	defer srv.Close()
	h, err := w.SaveWebhook(w.ctx, WebhookInput{URL: &srv.URL, Events: &[]string{"post.published"}})
	if err != nil || !strings.HasPrefix(h.Secret, "whsec_") {
		t.Fatal(h, err)
	}
	w.run()
	w.post(PostInput{Text: str("one"), To: to("fake"), At: str("now")})
	w.until("delivered", func() bool { mu.Lock(); defer mu.Unlock(); return len(got) == 1 })
	if !strings.HasPrefix(got[0], "v1,") || !strings.Contains(got[0], `"type":"post.published"`) {
		t.Fatal(got[0])
	}
	d, err := w.TestWebhook(w.ctx, h.ID)
	if err != nil || d.Status != "delivered" {
		t.Fatal(d, err)
	}
}

func TestInboxAndAutomation(t *testing.T) {
	w := newWorld(t)
	steps := []Step{
		{Type: "reply", Text: "Sent you a message, {name}!"},
		{Type: "private_reply", Text: "Here it is: https://example.com"},
		{Type: "tag", Tag: "lead"},
		{Type: "hide", If: &Condition{"text", "contains", "nothing"}},
	}
	au, err := w.SaveAutomation(w.ctx, AutomationInput{Trigger: &Trigger{Type: "comment", Keywords: []string{"guide"}}, Steps: &steps})
	if err != nil {
		t.Fatal(err)
	}
	ana := social.Person{ID: "p1", Name: "Ana Ruiz", Username: "ana"}
	soon := time.Now().Add(time.Second)
	w.net.comments = []social.Comment{
		{ID: "c0", PostID: "x", Text: "guide", Author: ana, At: time.Now().Add(-48 * time.Hour)}, // before connecting
		{ID: "c1", PostID: "x", Text: "The GUIDE please", Author: ana, At: soon},
		{ID: "c2", PostID: "x", Text: "guide again", Author: ana, At: soon},
		{ID: "c3", PostID: "x", Text: "misguided", Author: social.Person{ID: "p2"}, At: soon},
		{ID: "c4", PostID: "x", ParentID: "c1", Text: "thanks", Author: ana, At: soon.Add(time.Second)},
		{ID: "c5", PostID: "x", Text: "guide", Author: social.Person{ID: "ext-acme"}, At: soon}, // our own account
	}
	w.run()
	w.until("run done", func() bool { r, _ := w.ListRuns(w.ctx, RunQuery{ID: au.ID, Status: "done"}); return len(r.Data) == 1 })
	time.Sleep(50 * time.Millisecond)
	w.net.mu.Lock()
	if len(w.net.replies) != 1 || w.net.replies[0] != "c1:Sent you a message, Ana!" || len(w.net.privates) != 1 {
		t.Fatal(w.net.replies, w.net.privates)
	}
	w.net.mu.Unlock()
	list, err := w.ListThreads(w.ctx, ThreadQuery{})
	if err != nil || len(list.Data) != 5 {
		t.Fatalf("%d threads, %v", len(list.Data), err)
	}
	people, _ := w.ListContacts(w.ctx, ContactQuery{Tag: "lead"})
	if len(people.Data) != 1 {
		t.Fatal(people.Data)
	}
	n, _ := w.Unread(w.ctx, "")
	if n[kindComment] != 3 { // c0 is history and c1 was answered
		t.Fatal(n)
	}
}

func TestRenewOnceForManyCallers(t *testing.T) {
	w := newWorld(t)
	list, _ := w.ListAccounts(w.ctx, AccountQuery{})
	x := &list[0]
	if _, err := w.DB.W.Exec("UPDATE accounts SET token = ?, token_expires = 1", w.DB.Seal(social.Token{Access: "old", ExpiresAt: time.Now().Add(-time.Minute)})); err != nil {
		t.Fatal(err)
	}
	x, _ = w.Account(w.ctx, x.ID)
	var wg sync.WaitGroup
	for range 10 {
		wg.Go(func() {
			sa, err := w.ready(w.ctx, x)
			if err != nil || sa.Token.Access != "new" {
				t.Error(sa, err)
			}
		})
	}
	wg.Wait()
	if w.net.refreshes != 1 {
		t.Fatalf("renewed %d times", w.net.refreshes)
	}
}

func TestStats(t *testing.T) {
	w := newWorld(t)
	w.net.stats = map[string]social.Metrics{"fake-1": {social.Likes: 10, social.Comments: 2, social.Impressions: 100}}
	w.run()
	p := w.post(PostInput{Text: str("one"), To: to("fake"), At: str("now")})
	w.until("published", func() bool { return w.status(p.ID) == Published })
	if _, err := w.RefreshMetrics(w.ctx, p.Targets[0].Account); err != nil {
		t.Fatal(err)
	}
	r, err := w.Stats(w.ctx, StatsQuery{})
	if err != nil {
		t.Fatal(err)
	}
	if r.Now.Posts != 1 || r.Now.Engagement != 12 || *r.Now.Rate != 0.12 || *r.Followers != 120 || r.Posts[0].PostID != p.ID {
		t.Fatalf("%+v", r)
	}
	if _, reported := r.Now.Stats[social.Shares]; reported {
		t.Fatal("made up a metric the network did not report")
	}
}

func TestProfilesAreSeparate(t *testing.T) {
	w := newWorld(t)
	name := "Client"
	prof, err := w.SaveProfile(w.ctx, ProfileInput{Name: &name})
	if err != nil {
		t.Fatal(err)
	}
	p := w.post(PostInput{Text: str("secret"), To: to("fake"), At: str("in 1h")})
	limited := As(w.ctx, &Actor{Kind: "agent", ID: "k", Name: "Client's agent", Role: "full", Profiles: []string{prof.ID}})
	if _, err := w.Post(limited, p.ID); err == nil {
		t.Fatal("read a post of another profile")
	}
	if err := w.DeletePost(limited, p.ID); err == nil {
		t.Fatal("deleted a post of another profile")
	}
	if _, err := w.CreatePost(limited, PostInput{Text: str("x"), To: to(p.Targets[0].Account), At: str("now")}); err == nil {
		t.Fatal("posted to an account of another profile")
	}
	if l, _ := w.ListPosts(limited, PostQuery{}); len(l.Data) != 0 {
		t.Fatal(l.Data)
	}
	if _, err := w.SaveAutomation(limited, AutomationInput{Trigger: &Trigger{Type: "manual"}, Steps: &[]Step{{Type: "stop"}}}); err == nil {
		t.Fatal("created an automation for everyone")
	}
}

func TestParseWhen(t *testing.T) {
	madrid, _ := time.LoadLocation("Europe/Madrid")
	now := time.Date(2027, 1, 13, 11, 30, 0, 0, time.UTC) // Wednesday 12:30 in Madrid
	for in, want := range map[string]string{
		"now": "2027-01-13T11:30:00Z", "in 2h": "2027-01-13T13:30:00Z", "+30m": "2027-01-13T12:00:00Z", "in 1 week": "2027-01-20T11:30:00Z",
		"tomorrow 09:00": "2027-01-14T08:00:00Z", "friday 6pm": "2027-01-15T17:00:00Z", "Wednesday at 9": "2027-01-20T08:00:00Z", "wed 13:00": "2027-01-13T12:00:00Z",
		"2027-02-01T10:00": "2027-02-01T09:00:00Z", "2027-02-01 10:00": "2027-02-01T09:00:00Z", "2027-02-01T10:00:00-05:00": "2027-02-01T15:00:00Z", "today 12am": "2027-01-12T23:00:00Z",
	} {
		got, err := ParseWhen(in, now, madrid)
		if err != nil || got.UTC().Format(time.RFC3339) != want {
			t.Errorf("%q = %v, %v, want %s", in, got.UTC().Format(time.RFC3339), err, want)
		}
	}
	for _, in := range []string{"", "soon", "tomorrow 25:00", "friday 13pm", "2027-13-01"} {
		if got, err := ParseWhen(in, now, madrid); err == nil {
			t.Errorf("%q = %v", in, got)
		}
	}
}

func TestFeeds(t *testing.T) {
	rss := `<?xml version="1.0"?><rss><channel><title>Blog</title><item><title>New &amp; good</title><link>https://b.example/1</link><guid>1</guid><description>&lt;p&gt;Hi &lt;b&gt;you&lt;/b&gt;&lt;/p&gt;</description><enclosure url="https://b.example/1.jpg" type="image/jpeg"/></item></channel></rss>`
	atom := `<feed xmlns="http://www.w3.org/2005/Atom"><title>Notes</title><entry><title>One</title><id>a1</id><link rel="alternate" href="https://n.example/1"/><summary>Text</summary></entry></feed>`
	e, title, err := parseFeed(strings.NewReader(rss))
	if err != nil || title != "Blog" || e[0]["title"] != "New & good" || e[0]["text"] != "Hi you" || e[0]["image"] == "" || e[0]["link"] != "https://b.example/1" {
		t.Fatal(e, title, err)
	}
	e, title, err = parseFeed(strings.NewReader(atom))
	if err != nil || title != "Notes" || e[0]["link"] != "https://n.example/1" {
		t.Fatal(e, title, err)
	}
	if _, _, err := parseFeed(strings.NewReader("<html><body>no")); err == nil {
		t.Fatal("read a web page as a feed")
	}
}

func TestCSV(t *testing.T) {
	got, err := ReadCSV(strings.NewReader("\ufeffText,To,At,First comment\n\"Hello, you\",\"fake, other\",tomorrow 09:00,Nice\n,,,\n"))
	if err != nil || len(got) != 1 || *got[0].Text != "Hello, you" || len(*got[0].To) != 2 || *got[0].FirstComment != "Nice" {
		t.Fatal(got, err)
	}
}
