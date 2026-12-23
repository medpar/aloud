package app

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"hash/crc32"
	"image"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/medpar/vocero/internal/netguard"
	"github.com/medpar/vocero/internal/social"
)

func init() { netguard.AllowPrivate.Store(true) } // the test servers are on this machine

// callNet publishes through social.Call, as real adapters do.
type callNet struct {
	*fakeNet
	url string
}

func (c *callNet) Publish(ctx context.Context, _ *social.Account, p *social.Post) (*social.Published, error) {
	var out struct{ ID string }
	if _, err := social.Call(ctx, social.Request{URL: c.url, JSON: map[string]string{"text": p.Text}, Publishes: true}, &out, nil); err != nil {
		return nil, err
	}
	return &social.Published{ID: out.ID, URL: "https://x/" + out.ID}, nil
}

func (w *world) target(post string) (status, state, problem string) {
	_ = w.DB.R.QueryRow("SELECT status, state, error FROM targets WHERE post_id = ?", post).Scan(&status, &state, &problem)
	return
}

// A result that cannot be saved must not lead to a second post.
func TestLostResultIsNotSentAgain(t *testing.T) {
	w := newWorld(t)
	var got atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		fmt.Fprintf(rw, `{"ID":"n%d"}`, got.Add(1))
	}))
	defer srv.Close()
	social.Register(&callNet{w.net, srv.URL})
	exec := func(q string) {
		if _, err := w.DB.W.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	exec("CREATE TRIGGER full BEFORE UPDATE OF remote_id ON targets BEGIN SELECT RAISE(ABORT, 'disk full'); END")
	w.run()
	p := w.post(PostInput{Text: str("hello"), To: to("fake"), At: str("now")})
	w.until("sent", func() bool { return got.Load() == 1 })
	w.until("marked", func() bool { _, state, _ := w.target(p.ID); return strings.Contains(state, inFlight) })
	exec("DROP TRIGGER full")
	// What a kill at this moment leaves behind.
	status, state, _ := w.target(p.ID)
	w.stop()
	w.open()
	exec("UPDATE targets SET status = '" + status + "', state = '" + state + "', remote_id = '' WHERE post_id = '" + p.ID + "'")
	w.run()
	w.until("reported", func() bool { return w.status(p.ID) == Failed })
	if _, _, problem := w.target(p.ID); got.Load() != 1 || !strings.Contains(problem, "uncertain") {
		t.Fatal(got.Load(), problem)
	}
}

// Without a note that a post is on its way, it does not go.
func TestNothingIsSentWithoutAMark(t *testing.T) {
	w := newWorld(t)
	var got atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { got.Add(1) }))
	defer srv.Close()
	social.Register(&callNet{w.net, srv.URL})
	if _, err := w.DB.W.Exec("CREATE TRIGGER full BEFORE UPDATE OF state ON targets WHEN new.state LIKE '%inflight%' BEGIN SELECT RAISE(ABORT, 'disk full'); END"); err != nil {
		t.Fatal(err)
	}
	w.run()
	p := w.post(PostInput{Text: str("hello"), To: to("fake"), At: str("now")})
	w.until("refused", func() bool { _, _, problem := w.target(p.ID); return strings.Contains(problem, "disk") })
	if got.Load() != 0 {
		t.Fatal("sent anyway")
	}
}

func TestOnlyOneProgramPerFolder(t *testing.T) {
	w := newWorld(t)
	if err := w.DB.Own(w.ctx); err != nil {
		t.Fatal(err)
	}
	first := w.App
	w.open() // the same folder again
	ctx, cancel := context.WithTimeout(w.ctx, 100*time.Millisecond)
	defer cancel()
	if err := w.DB.Own(ctx); err == nil {
		t.Fatal("two programs own the folder")
	}
	first.DB.Close()
	if err := w.DB.Own(w.ctx); err != nil {
		t.Fatal(err)
	}
}

func TestMovedPostWaits(t *testing.T) {
	w := newWorld(t)
	p := w.post(PostInput{Text: str("later"), To: to("fake"), At: str("tomorrow 09:00")})
	w.publish(context.Background(), p.Targets[0].ID)
	if s := w.status(p.ID); s != Scheduled || len(w.net.sent()) != 0 {
		t.Fatal(s, w.net.sent())
	}
}

func TestInterruptedWorkGoesOn(t *testing.T) {
	w := newWorld(t)
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer srv.Close()
	if _, err := w.SaveWebhook(w.ctx, WebhookInput{URL: &srv.URL}); err != nil {
		t.Fatal(err)
	}
	au, err := w.SaveAutomation(w.ctx, AutomationInput{Trigger: &Trigger{Type: "manual"}, Steps: &[]Step{{Type: "post", Text: "hi", To: Strings{"fake"}}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := w.RunAutomation(w.ctx, ManualRun{ID: au.ID}); err != nil {
		t.Fatal(err)
	}
	if err := w.queueWebhooks(w.ctx, Event{Type: "post.published", Data: map[string]any{}}); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{"UPDATE runs SET status = 'running'", "UPDATE deliveries SET status = 'sending'"} {
		if _, err := w.DB.W.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	w.stop()
	w.open()
	w.run()
	w.until("both done", func() bool {
		r, _ := w.ListRuns(w.ctx, RunQuery{ID: au.ID})
		d, _ := w.ListDeliveries(w.ctx, DeliveryQuery{})
		return r.Data[0].Status == "done" && d.Data[len(d.Data)-1].Status == "delivered"
	})
}

func TestOneAccountDoesNotHoldUpOthers(t *testing.T) {
	w := newWorld(t)
	other := w.connect("other", "acme")
	list, _ := w.ListAccounts(w.ctx, AccountQuery{Platform: "fake"})
	for i := range 210 {
		w.post(PostInput{Text: str(fmt.Sprint("b", i)), To: to("fake"), At: str("now"), AllowDuplicate: true})
	}
	if _, err := w.DB.W.Exec("UPDATE accounts SET cooldown = ? WHERE id = ?", w.now()+3_600_000, list[0].ID); err != nil {
		t.Fatal(err)
	}
	p := w.post(PostInput{Text: str("mine"), To: to(other.ID), At: str("now")})
	w.run()
	w.until("published", func() bool { return w.status(p.ID) == Published })
}

func TestQueueSlots(t *testing.T) {
	w := newWorld(t)
	var slots []Slot
	for d := range 7 {
		slots = append(slots, Slot{d, "09:00"}, Slot{d, "18:00"})
	}
	q, err := w.SaveQueue(w.ctx, QueueInput{Slots: &slots})
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	var taken sync.Map
	var n atomic.Int32
	for i := range 6 {
		wg.Go(func() {
			p, err := w.CreatePost(w.ctx, PostInput{Text: str(fmt.Sprint("q", i)), To: to("fake"), At: str("queue")})
			if err != nil {
				t.Error(err)
			} else if _, twice := taken.LoadOrStore(p.At.Unix(), i); !twice {
				n.Add(1)
			}
		})
	}
	wg.Wait()
	if n.Load() != 6 {
		t.Errorf("6 posts share %d times", n.Load())
	}
	// Chile skips midnight when summer time starts.
	w.Now = func() time.Time { return time.Date(2026, 9, 5, 12, 0, 0, 0, time.UTC) }
	zone := "America/Santiago"
	if q, err = w.SaveQueue(w.ctx, QueueInput{Name: &zone, Timezone: &zone, Slots: &slots}); err != nil {
		t.Fatal(err)
	}
	got, _ := w.UpcomingSlots(w.ctx, QueuePreview{ID: q.ID, Count: 5})
	days := ""
	for _, g := range got {
		days += g.In(time.FixedZone("", -3*3600)).Format("2 ")
	}
	if days != "5 5 6 6 7 " {
		t.Error(days)
	}
}

// rotating forgets the old refresh token as soon as it is asked for a new one.
type rotating struct {
	*fakeNet
	valid string
}

func (r *rotating) Refresh(ctx context.Context, a *social.Account) (social.Token, error) {
	if a.Token.Refresh != r.valid {
		return social.Token{}, social.Errf(social.Auth, "invalid refresh token")
	}
	r.valid = "r2"
	select {
	case <-ctx.Done():
		return social.Token{}, social.Errf(social.Transient, "cancelled")
	case <-time.After(60 * time.Millisecond):
	}
	return social.Token{Access: "new", Refresh: "r2", ExpiresAt: time.Now().Add(time.Hour)}, nil
}

func TestRenewingSurvivesAnImpatientCaller(t *testing.T) {
	w := newWorld(t)
	social.Register(&rotating{w.net, "r1"})
	old := social.Token{Access: "old", Refresh: "r1", ExpiresAt: time.Now().Add(-time.Minute)}
	if _, err := w.DB.W.Exec("UPDATE accounts SET token = ?, token_expires = 1", w.DB.Seal(old)); err != nil {
		t.Fatal(err)
	}
	list, _ := w.ListAccounts(w.ctx, AccountQuery{})
	ctx, cancel := context.WithTimeout(w.ctx, 20*time.Millisecond)
	defer cancel()
	_, _ = w.ready(ctx, &list[0])
	if _, err := w.ready(w.ctx, &list[0]); err != nil {
		t.Fatal(err)
	}
}

func TestShareLinksHideTeamNotes(t *testing.T) {
	w := newWorld(t)
	p := w.post(PostInput{Text: str("hi"), To: to("fake"), At: str("in 1h")})
	if _, err := w.AddNote(w.ctx, NoteInput{ID: p.ID, Text: "only for us"}); err != nil {
		t.Fatal(err)
	}
	l, err := w.SharePost(w.ctx, ShareInput{ID: p.ID})
	if err != nil {
		t.Fatal(err)
	}
	s, err := w.OpenShare(context.Background(), l.URL[strings.LastIndex(l.URL, "/")+1:])
	if err != nil || len(s.Notes) != 0 {
		t.Fatal(s, err)
	}
}

func TestPrivateAddressesNeedPermission(t *testing.T) {
	w := newWorld(t)
	inside := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(rw, "secret") }))
	defer inside.Close()
	hop := httptest.NewServer(http.RedirectHandler(inside.URL, http.StatusFound))
	defer hop.Close()
	try := func(url string) *Delivery {
		h, err := w.SaveWebhook(w.ctx, WebhookInput{URL: &url})
		if err != nil {
			t.Fatal(err)
		}
		d, err := w.TestWebhook(w.ctx, h.ID)
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	if d := try(hop.URL); d.Code != http.StatusFound || strings.Contains(d.Answer, "secret") {
		t.Errorf("followed a redirect: %+v", d)
	}
	netguard.AllowPrivate.Store(false)
	defer netguard.AllowPrivate.Store(true)
	if d := try(inside.URL); !strings.Contains(d.Answer, "VOCERO_PRIVATE_URLS") {
		t.Errorf("%+v", d)
	}
	// Networks where people type in the server use this client.
	if _, err := social.Call(w.ctx, social.Request{URL: inside.URL}, nil, nil); err == nil {
		t.Error("an adapter reached this machine")
	}
}

func TestSetupLink(t *testing.T) {
	w := &world{t: t, dir: t.TempDir()}
	w.open()
	w.Setup = "code"
	in := SignupInput{Email: "me@example.com", Password: "correct horse battery"}
	if _, err := w.Signup(context.Background(), in, "x"); err == nil {
		t.Fatal("a stranger became the owner")
	}
	in.Invite = "code"
	if _, err := w.Signup(context.Background(), in, "x"); err != nil {
		t.Fatal(err)
	}
}

func TestHugeImagesAreRefused(t *testing.T) {
	w := newWorld(t)
	var b bytes.Buffer
	if err := png.Encode(&b, image.NewGray(image.Rect(0, 0, 60, 60))); err != nil {
		t.Fatal(err)
	}
	small := b.Bytes()
	if _, err := w.AddMedia(w.ctx, "a.png", bytes.NewReader(small)); err != nil {
		t.Fatal(err)
	}
	// The same file, claiming 7,000 by 7,000 pixels of 16 bits with transparency.
	big := bytes.Clone(small)
	copy(big[16:], []byte{0, 0, 0x1b, 0x58, 0, 0, 0x1b, 0x58, 16, 6})
	binary.BigEndian.PutUint32(big[29:], crc32.ChecksumIEEE(big[12:29]))
	if _, err := w.AddMedia(w.ctx, "b.png", bytes.NewReader(big)); err == nil || !strings.Contains(err.Error(), "49 megapixels") {
		t.Fatal(err)
	}
}
