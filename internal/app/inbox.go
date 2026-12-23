package app

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/medpar/vocero/internal/social"
	"github.com/medpar/vocero/internal/store"
)

// Inbox kinds.
const (
	kindDM      = "dm"
	kindComment = "comment"
	kindMention = "mention"
	kindReview  = "review"
)

// Item is one message, comment, mention or review.
type Item struct {
	ID          string              `json:"id"`
	Thread      string              `json:"threadId"`
	Account     string              `json:"accountId"`
	Kind        string              `json:"kind" doc:"dm, comment, mention or review."`
	Text        string              `json:"text"`
	Mine        bool                `json:"mine" doc:"Written by your account."`
	SentBy      string              `json:"sentBy,omitempty" doc:"Who wrote it in Vocero."`
	Author      *Contact            `json:"author,omitempty"`
	ParentID    string              `json:"parentId,omitempty"`
	Attachments []social.Attachment `json:"attachments,omitempty"`
	Likes       int                 `json:"likes,omitempty"`
	Liked       bool                `json:"liked,omitempty"`
	Hidden      bool                `json:"hidden,omitempty"`
	URL         string              `json:"url,omitempty"`
	At          time.Time           `json:"at"`
	remote      string
	parent      string
	extra       map[string]string
}

// Thread is one conversation in the inbox.
type Thread struct {
	ID       string     `json:"id"`
	Account  string     `json:"accountId"`
	Platform string     `json:"platform"`
	Username string     `json:"username" doc:"Your account."`
	Kind     string     `json:"kind"`
	Contact  *Contact   `json:"contact,omitempty"`
	Snippet  string     `json:"snippet"`
	Rating   int        `json:"rating,omitempty" doc:"Stars, on reviews."`
	Status   string     `json:"status" doc:"open or done."`
	Unread   int        `json:"unread"`
	Until    *time.Time `json:"replyUntil,omitempty" doc:"The network refuses replies after this time."`
	Post     *PostRef   `json:"post,omitempty" doc:"The post people are commenting on."`
	Can      []string   `json:"can" doc:"What you can do: reply, private_reply, hide, like, delete."`
	Last     time.Time  `json:"lastAt"`
	Items    []Item     `json:"items,omitempty"`
	remote   string
	postID   string
	extra    map[string]string
}

// PostRef identifies the post a comment belongs to.
type PostRef struct {
	ID    string `json:"id,omitempty" doc:"Vocero's post id, when it was made here."`
	Text  string `json:"text,omitempty"`
	Image string `json:"image,omitempty"`
	URL   string `json:"url,omitempty"`
}

// ThreadQuery filters the inbox.
type ThreadQuery struct {
	Kind     string `query:"kind" doc:"dm, comment, mention or review."`
	Status   string `query:"status" doc:"open (default), done or all."`
	Unread   bool   `query:"unread" doc:"Only threads with something new."`
	Profile  string `query:"profileId"`
	Account  string `query:"accountId"`
	Platform string `query:"platform"`
	Contact  string `query:"contactId"`
	Search   string `query:"q"`
	Cursor   string `query:"cursor"`
	Limit    int    `query:"limit" doc:"1 to 200. Default 50."`
}

const threadQuery = `SELECT t.id, t.account_id, a.platform, a.username, a.name, t.kind, t.remote_id, t.post_id, t.snippet, t.rating, t.status, t.unread, t.last_at, t.until, t.extra,
	coalesce(c.id, ''), coalesce(c.name, ''), coalesce(c.username, ''), coalesce(c.avatar, ''), coalesce(c.url, ''), coalesce(c.tags, ''), coalesce(c.remote_id, ''),
	coalesce(r.url, ''), coalesce(r.text, ''), coalesce(r.image, ''), coalesce(g.post_id, '')
	FROM threads t JOIN accounts a ON a.id = t.account_id LEFT JOIN contacts c ON c.id = t.contact_id
	LEFT JOIN remote_posts r ON r.account_id = t.account_id AND r.remote_id = t.post_id AND t.post_id <> '' LEFT JOIN targets g ON g.id = r.target_id `

func (a *App) readThreads(ctx context.Context, tail string, args ...any) ([]Thread, error) {
	rows, err := a.DB.R.QueryContext(ctx, threadQuery+tail, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Thread{}
	for rows.Next() {
		var t Thread
		var c Contact
		var ref PostRef
		var name, extra, tags string
		var last, until int64
		if err := rows.Scan(&t.ID, &t.Account, &t.Platform, &t.Username, &name, &t.Kind, &t.remote, &t.postID, &t.Snippet, &t.Rating, &t.Status, &t.Unread, &last, &until, &extra,
			&c.ID, &c.Name, &c.Username, &c.Avatar, &c.URL, &tags, &c.remote, &ref.URL, &ref.Text, &ref.Image, &ref.ID); err != nil {
			return nil, err
		}
		t.Username = cmp.Or(t.Username, name)
		t.Last, t.Until = store.Time(last), when2(until)
		store.Into(extra, &t.extra)
		if c.ID != "" {
			c.Platform = t.Platform
			store.Into(tags, &c.Tags)
			t.Contact = &c
		}
		if ref != (PostRef{}) {
			t.Post = &ref
		}
		t.Can = abilities(t.Platform, t.Kind)
		if t.Until != nil && t.Until.Before(a.Now()) {
			t.Can = []string{}
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

func abilities(platform, kind string) []string {
	p := social.Get(platform)
	can := []string{}
	add := func(ok bool, what string) {
		if ok {
			can = append(can, what)
		}
	}
	switch kind {
	case kindDM:
		_, ok := p.(social.Messenger)
		add(ok, "reply")
	case kindReview:
		_, ok := p.(social.Reviewer)
		add(ok, "reply")
	default:
		_, ok := p.(social.Commenter)
		add(ok, "reply")
		if kind == kindComment {
			_, ok = p.(social.PrivateReplier)
			add(ok, "private_reply")
			_, ok = p.(social.CommentHider)
			add(ok, "hide")
			_, ok = p.(social.CommentDeleter)
			add(ok, "delete")
		}
		_, ok = p.(social.CommentLiker)
		add(ok, "like")
	}
	return can
}

// ListThreads returns the inbox, newest first.
func (a *App) ListThreads(ctx context.Context, q ThreadQuery) (*List[Thread], error) {
	limit := page(q.Limit, 50)
	if err := cmp.Or(among("kind", q.Kind, "dm", "comment", "mention", "review"), among("status", q.Status, "open", "done", "all"), network(q.Platform)); err != nil {
		return nil, err
	}
	where, args := scope(ctx, "a.profile_id")
	and := func(cond string, v ...any) { where, args = where+" AND "+cond, append(args, v...) }
	for _, f := range [][2]string{{"t.kind = ?", q.Kind}, {"a.profile_id = ?", q.Profile}, {"t.account_id = ?", q.Account}, {"a.platform = ?", q.Platform}, {"t.contact_id = ?", q.Contact}} {
		if f[1] != "" {
			and(f[0], f[1])
		}
	}
	if s := cmp.Or(q.Status, "open"); s != "all" {
		and("t.status = ?", s)
	}
	if q.Unread {
		and("t.unread > 0")
	}
	if q.Search != "" {
		and("(instr(lower(c.name || ' ' || c.username), lower(?)) OR EXISTS (SELECT 1 FROM messages m WHERE m.thread_id = t.id AND instr(lower(m.text), lower(?))))", q.Search, q.Search)
	}
	if q.Cursor != "" {
		at, id, ok := strings.Cut(q.Cursor, ".")
		if !ok {
			return nil, bad("cursor", "This cursor is not valid.")
		}
		and("(t.last_at, t.id) < (CAST(? AS INTEGER), ?)", at, id)
	}
	got, err := a.readThreads(ctx, "WHERE "+where+" ORDER BY t.last_at DESC, t.id DESC LIMIT ?", append(args, limit+1)...)
	if err != nil {
		return nil, err
	}
	out := &List[Thread]{Data: got}
	if len(got) > limit {
		out.Data = got[:limit]
		out.Next = itoa(store.MS(got[limit-1].Last)) + "." + got[limit-1].ID
	}
	return out, nil
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

// Unread counts open threads with something new, by kind.
func (a *App) Unread(ctx context.Context, profile string) (map[string]int, error) {
	where, args := scope(ctx, "a.profile_id")
	if profile != "" {
		where, args = where+" AND a.profile_id = ?", append(args, profile)
	}
	rows, err := a.DB.R.QueryContext(ctx, "SELECT t.kind, count(*) FROM threads t JOIN accounts a ON a.id = t.account_id WHERE t.status = 'open' AND t.unread > 0 AND "+where+" GROUP BY t.kind", args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var k string
		var n int
		if err := rows.Scan(&k, &n); err != nil {
			return nil, err
		}
		out[k] = n
	}
	return out, rows.Err()
}

const itemColumns = `m.id, m.thread_id, m.account_id, m.kind, m.remote_id, m.parent, m.mine, m.text, m.attachments, m.at, m.likes, m.liked, m.hidden, m.url, m.extra, m.sent_by,
	coalesce(c.id, ''), coalesce(c.platform, ''), coalesce(c.name, ''), coalesce(c.username, ''), coalesce(c.avatar, ''), coalesce(c.url, ''), coalesce(c.remote_id, '')`

func (a *App) readItems(ctx context.Context, tail string, args ...any) ([]Item, error) {
	rows, err := a.DB.R.QueryContext(ctx, "SELECT "+itemColumns+" FROM messages m LEFT JOIN contacts c ON c.id = m.contact_id "+tail, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Item{}
	for rows.Next() {
		var m Item
		var c Contact
		var files, extra string
		var at int64
		if err := rows.Scan(&m.ID, &m.Thread, &m.Account, &m.Kind, &m.remote, &m.parent, &m.Mine, &m.Text, &files, &at, &m.Likes, &m.Liked, &m.Hidden, &m.URL, &extra, &m.SentBy,
			&c.ID, &c.Platform, &c.Name, &c.Username, &c.Avatar, &c.URL, &c.remote); err != nil {
			return nil, err
		}
		store.Into(files, &m.Attachments)
		store.Into(extra, &m.extra)
		m.At = store.Time(at)
		if c.ID != "" {
			m.Author = &c
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// GetThread returns a conversation with its messages.
func (a *App) GetThread(ctx context.Context, id string) (*Thread, error) {
	where, args := scope(ctx, "a.profile_id")
	if strings.HasPrefix(id, "msg_") {
		where, args = where+" AND t.id = (SELECT thread_id FROM messages WHERE id = ?)", append(args, id)
	} else {
		where, args = where+" AND t.id = ?", append(args, id)
	}
	got, err := a.readThreads(ctx, "WHERE "+where, args...)
	if err != nil {
		return nil, err
	}
	if len(got) == 0 {
		return nil, missing("conversation")
	}
	t := &got[0]
	t.Items, err = a.readItems(ctx, "WHERE m.thread_id = ? ORDER BY m.at DESC, m.id DESC LIMIT 300", t.ID)
	slices.Reverse(t.Items)
	ids := map[string]string{}
	for _, m := range t.Items {
		ids[m.remote] = m.ID
	}
	for i := range t.Items {
		t.Items[i].ParentID = ids[t.Items[i].parent]
	}
	return t, err
}

// ThreadInput changes the state of a conversation.
type ThreadInput struct {
	ID     string  `path:"id" json:"-"`
	Status *string `json:"status,omitempty" doc:"open or done."`
	Read   *bool   `json:"read,omitempty"`
}

// UpdateThread marks a conversation read, done or open.
func (a *App) UpdateThread(ctx context.Context, in ThreadInput) (*Thread, error) {
	t, err := a.GetThread(ctx, in.ID)
	if err != nil {
		return nil, err
	}
	if in.Status != nil {
		if *in.Status != "open" && *in.Status != "done" {
			return nil, bad("status", "The status is open or done.")
		}
		t.Status = *in.Status
	}
	if in.Read != nil {
		t.Unread = boolInt(!*in.Read)
	}
	_, err = a.DB.W.ExecContext(ctx, "UPDATE threads SET status = ?, unread = ? WHERE id = ?", t.Status, t.Unread, t.ID)
	return t, err
}

// ReplyInput answers something in the inbox.
type ReplyInput struct {
	ID      string  `path:"id" json:"-"`
	Text    string  `json:"text"`
	Media   Strings `json:"media,omitempty" doc:"Media ids or public URLs, in private messages on networks that allow them."`
	Private bool    `json:"private,omitempty" doc:"Answer a public comment with a private message."`
}

// Reply answers a thread, or one message of it when in.ID is a message id.
func (a *App) Reply(ctx context.Context, in ReplyInput) (*Item, error) {
	if Who(ctx).Review {
		return nil, forbidden("What you publish needs approval, so you cannot reply directly.")
	}
	in.Text = strings.TrimSpace(in.Text)
	if in.Text == "" && len(in.Media) == 0 {
		return nil, bad("text", "Write a reply.")
	}
	t, err := a.GetThread(ctx, in.ID)
	if err != nil {
		return nil, err
	}
	var to *Item
	for i := range t.Items {
		if m := &t.Items[i]; m.ID == in.ID || !strings.HasPrefix(in.ID, "msg_") && !m.Mine {
			to = m
		}
	}
	if t.Until != nil && t.Until.Before(a.Now()) {
		return nil, conflict("%s stopped accepting replies in this conversation at %s.", social.Get(t.Platform).Info().Name, t.Until.Format("2 Jan 15:04 MST")).
			with("It opens again when they write to you.")
	}
	x, err := a.Account(ctx, t.Account)
	if err != nil {
		return nil, err
	}
	if err := a.afford(ctx, x); err != nil {
		return nil, err
	}
	sa, err := a.ready(ctx, x)
	if err != nil {
		return nil, a.explainFor(ctx, x, err)
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	p := social.Get(t.Platform)
	name := p.Info().Name
	sent := &Item{Thread: t.ID, Account: t.Account, Kind: t.Kind, Text: in.Text, Mine: true, SentBy: Who(ctx).Name, At: a.Now()}
	switch {
	case t.Kind == kindDM:
		ids, err := a.keep(ctx, in.Media, "media")
		if err != nil {
			return nil, err
		}
		files, err := a.prepare(ctx, ids, p.Info().Limits)
		if err != nil {
			return nil, explain(err)
		}
		m, ok := p.(social.Messenger)
		if !ok {
			return nil, bad("", "%s does not let apps send messages.", name)
		}
		got, err := m.Send(ctx, sa, t.conversation(), in.Text, files)
		if err != nil {
			return nil, a.explainFor(ctx, x, err)
		}
		if got != nil {
			sent.remote, sent.Attachments = got.ID, got.Attachments
		}
	case t.Kind == kindReview:
		r, ok := p.(social.Reviewer)
		if !ok {
			return nil, bad("", "%s does not let apps answer reviews.", name)
		}
		if err := r.ReplyReview(ctx, sa, t.remote, in.Text); err != nil {
			return nil, a.explainFor(ctx, x, err)
		}
		// A review has one answer: a new one replaces it.
		sent.remote = t.remote + "/reply"
		_, _ = a.DB.W.ExecContext(ctx, "DELETE FROM messages WHERE account_id = ? AND kind = 'review' AND remote_id = ?", t.Account, sent.remote)
	case to == nil:
		return nil, conflict("There is nothing to answer in this thread.")
	case in.Private:
		r, ok := p.(social.PrivateReplier)
		if !ok {
			return nil, bad("private", "%s does not allow private answers to comments.", name)
		}
		if _, err := r.PrivateReply(ctx, sa, t.comment(to), in.Text); err != nil {
			return nil, a.explainFor(ctx, x, err)
		}
		// It shows up as its own private conversation with the next read.
		_, err := a.DB.W.ExecContext(ctx, "UPDATE accounts SET inbox_at = 0 WHERE id = ?", x.ID)
		a.note(ctx, "answered a comment privately", t.ID, in.Text)
		a.Wake()
		return sent, err
	default:
		c, ok := p.(social.Commenter)
		if !ok {
			return nil, bad("", "%s does not let apps answer comments.", name)
		}
		got, err := c.Reply(ctx, sa, t.comment(to), in.Text)
		if err != nil {
			return nil, a.explainFor(ctx, x, err)
		}
		if got != nil {
			sent.remote, sent.URL, sent.extra = got.ID, got.URL, got.Extra
		}
		sent.parent, sent.ParentID = to.remote, to.ID
	}
	if sent.remote == "" {
		sent.remote = "sent/" + store.ID("")
	}
	sent.ID = store.ID("msg")
	err = a.DB.Tx(context.WithoutCancel(ctx), func(tx *sql.Tx) error {
		// The network may have pushed our own message to us already.
		if _, err := tx.Exec("DELETE FROM messages WHERE account_id = ? AND kind = ? AND remote_id = ?", sent.Account, sent.Kind, sent.remote); err != nil {
			return err
		}
		if _, err := tx.Exec("INSERT INTO messages (id, thread_id, account_id, kind, remote_id, parent, mine, text, attachments, at, url, extra, sent_by) VALUES (?, ?, ?, ?, ?, ?, 1, ?, ?, ?, ?, ?, ?)",
			sent.ID, sent.Thread, sent.Account, sent.Kind, sent.remote, sent.parent, sent.Text, store.JSON(sent.Attachments), store.MS(sent.At), sent.URL, store.JSON(sent.extra), sent.SentBy); err != nil {
			return err
		}
		_, err := tx.Exec("UPDATE threads SET unread = 0, snippet = ?, last_at = max(last_at, ?) WHERE id = ?", snippet(sent.Text, sent.Attachments), store.MS(sent.At), t.ID)
		return err
	})
	a.note(ctx, "replied", t.ID, social.Truncate(in.Text, 120))
	return sent, err
}

func (t *Thread) conversation() social.Conversation {
	c := social.Conversation{ID: t.remote, At: t.Last, Extra: t.extra}
	if t.Until != nil {
		c.Until = *t.Until
	}
	if t.Contact != nil {
		c.Person = social.Person{ID: t.Contact.remote, Name: t.Contact.Name, Username: t.Contact.Username}
	}
	return c
}

func (t *Thread) comment(m *Item) social.Comment {
	c := social.Comment{ID: m.remote, PostID: t.postID, ParentID: m.parent, Text: m.Text, At: m.At, Mention: t.Kind == kindMention, Mine: m.Mine, URL: m.URL, Extra: m.extra}
	if m.Author != nil {
		c.Author = social.Person{ID: m.Author.remote, Name: m.Author.Name, Username: m.Author.Username}
	}
	return c
}

func snippet(text string, files []social.Attachment) string {
	if text = strings.Join(strings.Fields(text), " "); text != "" {
		return social.Truncate(text, 140)
	}
	if len(files) > 0 {
		return "Sent " + map[string]string{"image": "an image", "video": "a video", "audio": "a voice message"}[files[0].Kind]
	}
	return ""
}

// ModerateInput acts on one comment.
type ModerateInput struct {
	ID     string `path:"id" json:"-"`
	Action string `json:"action" doc:"like, unlike, hide, unhide or delete."`
}

// Moderate likes, hides or deletes a comment.
func (a *App) Moderate(ctx context.Context, in ModerateInput) (*Thread, error) {
	if Who(ctx).Review {
		return nil, forbidden("What you publish needs approval, so you cannot moderate comments.")
	}
	t, err := a.GetThread(ctx, in.ID)
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(t.Items, func(m Item) bool { return m.ID == in.ID })
	if i < 0 {
		return nil, bad("id", "Give the id of a message, not of a thread.")
	}
	m := &t.Items[i]
	x, err := a.Account(ctx, t.Account)
	if err != nil {
		return nil, err
	}
	sa, err := a.ready(ctx, x)
	if err != nil {
		return nil, a.explainFor(ctx, x, err)
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	p := social.Get(t.Platform)
	name := p.Info().Name
	column := ""
	switch in.Action {
	case "like", "unlike":
		l, ok := p.(social.CommentLiker)
		if !ok {
			return nil, bad("action", "%s does not let apps like comments.", name)
		}
		column, err = "liked", l.LikeComment(ctx, sa, t.comment(m), in.Action == "like")
	case "hide", "unhide":
		h, ok := p.(social.CommentHider)
		if !ok {
			return nil, bad("action", "%s does not let apps hide comments.", name)
		}
		column, err = "hidden", h.HideComment(ctx, sa, t.comment(m), in.Action == "hide")
	case "delete":
		d, ok := p.(social.CommentDeleter)
		if !ok {
			return nil, bad("action", "%s does not let apps delete comments.", name)
		}
		err = d.DeleteComment(ctx, sa, t.comment(m))
	default:
		return nil, bad("action", "The action is like, unlike, hide, unhide or delete.")
	}
	if err != nil {
		return nil, a.explainFor(ctx, x, err)
	}
	if column == "" {
		_, err = a.DB.W.ExecContext(ctx, "DELETE FROM messages WHERE id = ?", m.ID)
		if len(t.Items) == 1 {
			_, err = a.DB.W.ExecContext(ctx, "DELETE FROM threads WHERE id = ?", t.ID)
			t.Items = []Item{}
			return t, err
		}
	} else {
		_, err = a.DB.W.ExecContext(ctx, "UPDATE messages SET "+column+" = ? WHERE id = ?", !strings.HasPrefix(in.Action, "un"), m.ID)
	}
	if err != nil {
		return nil, err
	}
	a.note(ctx, map[string]string{"like": "liked a comment", "unlike": "unliked a comment", "hide": "hid a comment", "unhide": "unhid a comment", "delete": "deleted a comment"}[in.Action], t.ID, social.Truncate(m.Text, 120))
	return a.GetThread(ctx, t.ID)
}

// EngageInput acts on someone else's post or profile.
type EngageInput struct {
	Account string `json:"accountId" doc:"Account id, or network:username."`
	Action  string `json:"action" doc:"like, unlike, repost, unrepost, bookmark, unbookmark, follow or unfollow. Each network supports some."`
	Target  string `json:"target" doc:"Link or id of the post, or the username to follow."`
}

// Engage likes, reposts or follows as one of your accounts.
func (a *App) Engage(ctx context.Context, in EngageInput) error {
	if Who(ctx).Review {
		return forbidden("What you publish needs approval, so you cannot act on other posts.")
	}
	got, err := a.resolve(ctx, []string{in.Account}, "")
	if err != nil {
		return err
	}
	if len(got) != 1 || in.Target == "" {
		return bad("target", "Give one account and what to act on.")
	}
	x := got[0]
	e, ok := social.Get(x.Platform).(social.Engager)
	if !ok {
		return bad("accountId", "%s does not let apps like, repost or follow.", social.Get(x.Platform).Info().Name)
	}
	if !slices.Contains(e.Actions(), in.Action) {
		return bad("action", "%s supports: %s.", social.Get(x.Platform).Info().Name, strings.Join(e.Actions(), ", "))
	}
	if err := a.afford(ctx, x); err != nil {
		return err
	}
	sa, err := a.ready(ctx, x)
	if err != nil {
		return a.explainFor(ctx, x, err)
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	if err := e.Engage(ctx, sa, in.Action, in.Target); err != nil {
		return a.explainFor(ctx, x, err)
	}
	a.note(ctx, in.Action, x.ID, in.Target)
	return nil
}

// arrived is something read from a network, ready to store.
type arrived struct {
	kind, remote, parent, thread, post string
	person                             social.Person
	text                               string
	files                              []social.Attachment
	mine, hidden                       bool
	likes, rating                      int
	at                                 time.Time
	url                                string
	extra, threadExtra                 map[string]string
	until                              time.Time
}

func fromComment(c social.Comment) arrived {
	r := arrived{kind: kindComment, remote: c.ID, parent: c.ParentID, thread: cmp.Or(c.ParentID, c.ID), post: c.PostID, person: c.Author, text: c.Text, mine: c.Mine, hidden: c.Hidden, likes: c.Likes, at: c.At, url: c.URL, extra: c.Extra}
	if c.Mention {
		r.kind = kindMention
	}
	return r
}

func fromMessage(c social.Conversation, m social.Message) arrived {
	r := arrived{kind: kindDM, remote: m.ID, thread: c.ID, person: m.From, text: m.Text, files: m.Attachments, mine: m.Mine, at: m.At, until: c.Until, threadExtra: c.Extra}
	if m.Mine || r.person.ID == "" {
		r.person = c.Person
	}
	return r
}

func fromReview(v social.Review) []arrived {
	out := []arrived{{kind: kindReview, remote: v.ID, thread: v.ID, person: v.Author, text: v.Text, rating: v.Rating, at: v.At, url: v.URL}}
	if v.Reply != "" {
		out = append(out, arrived{kind: kindReview, remote: v.ID + "/reply", thread: v.ID, text: v.Reply, mine: true, at: v.At.Add(time.Second)})
	}
	return out
}

// receive saves what arrived and announces what is new. It returns how much was new.
func (a *App) receive(ctx context.Context, x *Account, list []arrived) (int, error) {
	if len(list) == 0 {
		return 0, nil
	}
	slices.SortStableFunc(list, func(p, q arrived) int { return p.at.Compare(q.at) })
	var fresh []string
	n := 0
	err := a.DB.Tx(ctx, func(tx *sql.Tx) error {
		for _, r := range list {
			if r.remote == "" {
				continue
			}
			if r.at.IsZero() {
				r.at = a.Now()
			}
			res, err := tx.Exec("UPDATE messages SET text = ?, likes = max(likes, ?), hidden = ? WHERE account_id = ? AND kind = ? AND remote_id = ?", r.text, r.likes, r.hidden, x.ID, r.kind, r.remote)
			if err != nil {
				return err
			}
			if seen, _ := res.RowsAffected(); seen > 0 {
				continue
			}
			contact, muted, err := a.meet(tx, x.Platform, r)
			if err != nil {
				return err
			}
			// Old messages from before the account was connected are history, not news.
			isNew := !r.mine && r.at.After(x.Created)
			news := isNew && !muted
			// An answer belongs to the thread of what it answers, however deep.
			thread := ""
			if r.parent != "" {
				_ = tx.QueryRow("SELECT thread_id FROM messages WHERE account_id = ? AND kind = ? AND remote_id = ?", x.ID, r.kind, r.parent).Scan(&thread)
			}
			if thread == "" {
				_ = tx.QueryRow("SELECT id FROM threads WHERE account_id = ? AND kind = ? AND remote_id = ?", x.ID, r.kind, r.thread).Scan(&thread)
			}
			if thread == "" {
				thread = store.ID("thr")
				if r.post != "" { // a Telegram album is one post with several ids
					_ = tx.QueryRow("SELECT remote_id FROM targets WHERE account_id = ? AND instr(',' || remote_id || ',', ',' || ? || ',') LIMIT 1", x.ID, r.post).Scan(&r.post)
				}
				if _, err := tx.Exec("INSERT INTO threads (id, account_id, kind, remote_id, contact_id, post_id, rating, last_at) VALUES (?, ?, ?, ?, '', ?, ?, 0)", thread, x.ID, r.kind, r.thread, r.post, r.rating); err != nil {
					return err
				}
			}
			id := store.ID("msg")
			if _, err := tx.Exec("INSERT INTO messages (id, thread_id, account_id, kind, remote_id, parent, mine, contact_id, text, attachments, at, likes, hidden, url, extra) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)",
				id, thread, x.ID, r.kind, r.remote, r.parent, r.mine, iff(r.mine, "", contact), r.text, store.JSON(r.files), store.MS(r.at), r.likes, r.hidden, r.url, store.JSON(r.extra)); err != nil {
				return err
			}
			if _, err := tx.Exec(`UPDATE threads SET snippet = iif(?1 >= last_at, ?2, snippet), last_at = max(last_at, ?1), until = max(until, ?3), extra = iif(?4 = '', extra, ?4),
				contact_id = iif(contact_id = '', ?5, contact_id), unread = iif(?6, unread + 1, iif(?7, 0, unread)), status = iif(?6, 'open', status) WHERE id = ?8`,
				store.MS(r.at), snippet(r.text, r.files), store.MS(r.until), store.JSON(r.threadExtra), contact, news, r.mine, thread); err != nil {
				return err
			}
			if isNew {
				n++
				if !muted {
					fresh = append(fresh, id)
				}
			}
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	if n > 0 {
		a.changed("inbox")
	}
	for _, id := range fresh {
		t, err := a.GetThread(As(ctx, system), id)
		if err != nil {
			continue
		}
		i := slices.IndexFunc(t.Items, func(m Item) bool { return m.ID == id })
		if i < 0 {
			continue
		}
		m := t.Items[i]
		t.Items = nil
		name := map[string]string{kindDM: "message.received", kindComment: "comment.received", kindMention: "mention.received", kindReview: "review.received"}[m.Kind]
		a.emit(ctx, Event{Type: name, Profile: x.ProfileID, Key: id, Account: x, Item: &m, Thread: t, Data: map[string]any{"item": m, "thread": t}})
	}
	return n, nil
}

func iff[T any](ok bool, x, y T) T {
	if ok {
		return x
	}
	return y
}

// meet finds or adds the contact behind something that arrived.
func (a *App) meet(tx *sql.Tx, platform string, r arrived) (id string, muted bool, err error) {
	p := r.person
	if p.ID == "" {
		return "", false, nil
	}
	err = tx.QueryRow(`INSERT INTO contacts (id, platform, remote_id, name, username, avatar, url, created_at, last_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (platform, remote_id) DO UPDATE SET name = iif(excluded.name = '', name, excluded.name), username = iif(excluded.username = '', username, excluded.username),
			avatar = iif(excluded.avatar = '', avatar, excluded.avatar), url = iif(excluded.url = '', url, excluded.url), last_at = max(last_at, excluded.last_at)
		RETURNING id, muted`, store.ID("con"), platform, p.ID, p.Name, p.Username, p.Avatar, p.URL, a.now(), store.MS(r.at)).Scan(&id, &muted)
	return
}

// TakesHooks reports whether a network has any reason to call this server.
func (a *App) TakesHooks(ctx context.Context, platform string) bool {
	if _, ok := social.Get(platform).(social.Webhooker); !ok {
		return false
	}
	var n int
	_ = a.DB.R.QueryRowContext(ctx, "SELECT (SELECT count(*) FROM apps WHERE platform = ?1) + EXISTS (SELECT 1 FROM accounts WHERE platform = ?1)", platform).Scan(&n)
	return n > 0
}

// Inbound handles a webhook call from a network.
func (a *App) Inbound(r *http.Request, platform string, body []byte) (status int, answer []byte, err error) {
	h, ok := social.Get(platform).(social.Webhooker)
	if !ok {
		return 0, nil, missing("webhook")
	}
	app := a.appValues(r.Context(), platform)
	if status, answer, handled := h.Challenge(r, body, app); handled {
		return status, answer, nil
	}
	events, err := h.Receive(r, body, app)
	if err != nil {
		return 0, nil, explain(err)
	}
	ctx := As(context.WithoutCancel(r.Context()), system)
	all, err := a.ListAccounts(ctx, AccountQuery{Platform: platform})
	if err != nil {
		return 0, nil, err
	}
	for i := range all {
		x := &all[i]
		if x.Settings.Inbox != nil && !*x.Settings.Inbox {
			continue
		}
		var list []arrived
		for _, e := range events {
			if e.AccountExternalID != x.external {
				continue
			}
			switch {
			case e.Comment != nil:
				list = append(list, fromComment(*e.Comment))
			case e.Message != nil && e.Conversation != nil:
				list = append(list, fromMessage(*e.Conversation, *e.Message))
			case e.Review != nil:
				list = append(list, fromReview(*e.Review)...)
			}
		}
		if _, err := a.receive(ctx, x, list); err != nil {
			return 0, nil, err
		}
	}
	return http.StatusOK, nil, nil
}

const (
	pollFast = 2 * time.Minute
	pollSlow = 20 * time.Minute
)

func (a *App) readsInbox(x *Account) bool {
	p := social.Get(x.Platform)
	_, c := p.(social.Commenter)
	_, m := p.(social.Messenger)
	_, r := p.(social.Reviewer)
	if !c && !m && !r {
		return false
	}
	if x.Settings.Inbox != nil {
		return *x.Settings.Inbox
	}
	return !a.charges(x) // never spend money without being asked to
}

// dueInboxes reads comments and messages of the accounts whose turn it is.
func (a *App) dueInboxes(ctx context.Context) time.Time {
	var id string
	var at int64
	for {
		if a.DB.R.QueryRowContext(ctx, "SELECT id, inbox_at FROM accounts WHERE status = 'ok' ORDER BY inbox_at LIMIT 1").Scan(&id, &at) != nil {
			return time.Time{}
		}
		if at > a.now() {
			return store.Time(at)
		}
		x, err := a.Account(As(ctx, system), id)
		if err != nil {
			return a.Now().Add(time.Minute)
		}
		if !a.readsInbox(x) {
			_, _ = a.DB.W.ExecContext(ctx, "UPDATE accounts SET inbox_at = ? WHERE id = ?", a.now()+86_400_000, id)
			continue
		}
		if a.afford(ctx, x) != nil {
			n := a.Now()
			_, _ = a.DB.W.ExecContext(ctx, "UPDATE accounts SET inbox_at = ? WHERE id = ?", store.MS(time.Date(n.Year(), n.Month()+1, 1, 0, 0, 0, 0, time.UTC)), id)
			continue
		}
		// Reserve the turn before starting, so nothing reads it twice.
		_, _ = a.DB.W.ExecContext(ctx, "UPDATE accounts SET inbox_at = ? WHERE id = ?", a.now()+pollSlow.Milliseconds(), id)
		if !a.spawn(a.chores, func() { a.poll(ctx, x) }) {
			_, _ = a.DB.W.ExecContext(ctx, "UPDATE accounts SET inbox_at = ? WHERE id = ?", at, id)
			return time.Time{}
		}
	}
}

// poll reads one account's inbox and decides when to look again.
func (a *App) poll(ctx context.Context, x *Account) {
	var since, quiet int64
	_ = a.DB.R.QueryRowContext(ctx, "SELECT inbox_since, inbox_quiet FROM accounts WHERE id = ?", x.ID).Scan(&since, &quiet)
	start := a.now()
	ctx, cancel := context.WithTimeout(As(ctx, system), 5*time.Minute)
	defer cancel()
	list, err := a.fetchInbox(ctx, x, store.Time(since).Add(-10*time.Minute), quiet)
	n, saveErr := a.receive(ctx, x, list)
	if err == nil {
		err = saveErr
	}
	wait := min(pollFast<<min(quiet, 5), pollSlow)
	if _, live := social.Get(x.Platform).(social.Webhooker); live && a.Public() {
		wait = 30 * time.Minute // the network tells us right away; this only catches what it missed
	}
	quiet++
	if n > 0 {
		quiet, wait = 0, min(wait, pollFast)
	}
	wait = max(wait, social.Get(x.Platform).Info().Every)
	if err != nil {
		var se *social.Error
		switch social.KindOf(err) {
		case social.Auth:
			a.problem(ctx, x, err.Error())
		case social.RateLimit:
			if errors.As(err, &se) {
				wait = max(wait, se.RetryAfter)
			}
		}
		a.Log.Warn("reading the inbox", "platform", x.Platform, "account", x.Username, "err", err)
		start = since
	}
	_, _ = a.DB.W.ExecContext(context.WithoutCancel(ctx), "UPDATE accounts SET inbox_at = ?, inbox_since = max(inbox_since, ?), inbox_quiet = ? WHERE id = ?", a.now()+wait.Milliseconds(), start, quiet, x.ID)
}

// fetchInbox asks the network for everything new. It returns what it got even
// when one of the kinds fails.
func (a *App) fetchInbox(ctx context.Context, x *Account, since time.Time, quiet int64) (list []arrived, err error) {
	sa, err := a.ready(ctx, x)
	if err != nil {
		return nil, err
	}
	p := social.Get(x.Platform)
	keep := func(e error) {
		if e != nil && social.KindOf(e) != social.Unsupported && err == nil {
			err = e
		}
	}
	if c, ok := p.(social.Commenter); ok {
		// People comment on new posts. Older ones get a look now and then.
		days := int64(3)
		if quiet%8 == 0 {
			days = 30
		}
		ids := a.recentIDs(ctx, x.ID, days, 40)
		got, e := c.Comments(ctx, sa, social.CommentQuery{PostIDs: ids, Since: since})
		keep(e)
		for _, v := range got {
			list = append(list, fromComment(v))
		}
	}
	if m, ok := p.(social.Messenger); ok {
		convs, e := m.Conversations(ctx, sa, since)
		keep(e)
		for _, c := range convs {
			got, e := m.Messages(ctx, sa, c, since)
			keep(e)
			for _, v := range got {
				list = append(list, fromMessage(c, v))
			}
		}
	}
	if r, ok := p.(social.Reviewer); ok {
		got, e := r.Reviews(ctx, sa, since)
		keep(e)
		for _, v := range got {
			list = append(list, fromReview(v)...)
		}
	}
	return list, err
}

func (a *App) recentIDs(ctx context.Context, account string, days, most int64) (ids []string) {
	rows, err := a.DB.R.QueryContext(ctx, "SELECT remote_id FROM remote_posts WHERE account_id = ? AND at > ? ORDER BY at DESC LIMIT ?", account, a.now()-days*86_400_000, most)
	if err != nil {
		return nil
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if rows.Scan(&id) == nil {
			ids = append(ids, id)
		}
	}
	return
}

// Contact is someone who wrote to one of your accounts.
type Contact struct {
	ID       string            `json:"id"`
	Platform string            `json:"platform"`
	Name     string            `json:"name,omitempty"`
	Username string            `json:"username,omitempty"`
	Avatar   string            `json:"avatar,omitempty"`
	URL      string            `json:"url,omitempty"`
	Tags     []string          `json:"tags,omitempty"`
	Fields   map[string]string `json:"fields,omitempty"`
	Note     string            `json:"note,omitempty"`
	Muted    bool              `json:"muted,omitempty" doc:"Messages from them stay read and start no automations."`
	Last     *time.Time        `json:"lastAt,omitempty"`
	remote   string
}

// ContactQuery filters contacts.
type ContactQuery struct {
	Platform string `query:"platform"`
	Tag      string `query:"tag"`
	Search   string `query:"q"`
	Cursor   string `query:"cursor"`
	Limit    int    `query:"limit"`
}

// ListContacts returns contacts, most recently active first.
func (a *App) ListContacts(ctx context.Context, q ContactQuery) (*List[Contact], error) {
	limit := page(q.Limit, 50)
	if err := network(q.Platform); err != nil {
		return nil, err
	}
	where, args := "1=1", []any{}
	and := func(cond string, v ...any) { where, args = where+" AND "+cond, append(args, v...) }
	if x := Who(ctx); len(x.Profiles) > 0 {
		and("id IN (SELECT t.contact_id FROM threads t JOIN accounts a ON a.id = t.account_id WHERE a.profile_id IN ("+marks(len(x.Profiles))+"))", anys(x.Profiles)...)
	}
	if q.Platform != "" {
		and("platform = ?", q.Platform)
	}
	if q.Tag != "" {
		and("EXISTS (SELECT 1 FROM json_each(iif(contacts.tags = '', '[]', contacts.tags)) WHERE value = ?)", q.Tag)
	}
	if q.Search != "" {
		and("instr(lower(name || ' ' || username || ' ' || note), lower(?))", q.Search)
	}
	if at, id, ok := strings.Cut(q.Cursor, "."); ok {
		and("(last_at, id) < (CAST(? AS INTEGER), ?)", at, id)
	}
	rows, err := a.DB.R.QueryContext(ctx, "SELECT id, platform, name, username, avatar, url, tags, fields, note, muted, last_at FROM contacts WHERE "+where+" ORDER BY last_at DESC, id DESC LIMIT ?", append(args, limit+1)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := &List[Contact]{Data: []Contact{}}
	for rows.Next() {
		var c Contact
		var tags, fields string
		var at int64
		if err := rows.Scan(&c.ID, &c.Platform, &c.Name, &c.Username, &c.Avatar, &c.URL, &tags, &fields, &c.Note, &c.Muted, &at); err != nil {
			return nil, err
		}
		store.Into(tags, &c.Tags)
		store.Into(fields, &c.Fields)
		c.Last = when2(at)
		out.Data = append(out.Data, c)
	}
	if len(out.Data) > limit {
		out.Data = out.Data[:limit]
		last := out.Data[limit-1]
		out.Next = itoa(store.MS(*last.Last)) + "." + last.ID
	}
	return out, rows.Err()
}

// ContactInput changes what you know about a contact.
type ContactInput struct {
	ID     string             `path:"id" json:"-"`
	Tags   *Strings           `json:"tags,omitempty"`
	Fields *map[string]string `json:"fields,omitempty" doc:"Your own data about them. Replaces the current fields."`
	Note   *string            `json:"note,omitempty"`
	Muted  *bool              `json:"muted,omitempty"`
}

// Contact returns one contact.
func (a *App) Contact(ctx context.Context, id string) (*Contact, error) {
	var c Contact
	var tags, fields string
	var at int64
	where, args := "id = ?", []any{id}
	if x := Who(ctx); len(x.Profiles) > 0 {
		where += " AND id IN (SELECT t.contact_id FROM threads t JOIN accounts a ON a.id = t.account_id WHERE a.profile_id IN (" + marks(len(x.Profiles)) + "))"
		args = append(args, anys(x.Profiles)...)
	}
	err := a.DB.R.QueryRowContext(ctx, "SELECT id, platform, name, username, avatar, url, tags, fields, note, muted, last_at FROM contacts WHERE "+where, args...).
		Scan(&c.ID, &c.Platform, &c.Name, &c.Username, &c.Avatar, &c.URL, &tags, &fields, &c.Note, &c.Muted, &at)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, missing("contact")
	}
	store.Into(tags, &c.Tags)
	store.Into(fields, &c.Fields)
	c.Last = when2(at)
	return &c, err
}

// UpdateContact tags, annotates or mutes a contact.
func (a *App) UpdateContact(ctx context.Context, in ContactInput) (*Contact, error) {
	c, err := a.Contact(ctx, in.ID)
	if err != nil {
		return nil, err
	}
	if in.Tags != nil {
		c.Tags = *in.Tags
	}
	if in.Fields != nil {
		c.Fields = *in.Fields
	}
	if in.Note != nil {
		c.Note = *in.Note
	}
	if in.Muted != nil {
		c.Muted = *in.Muted
	}
	_, err = a.DB.W.ExecContext(ctx, "UPDATE contacts SET tags = ?, fields = ?, note = ?, muted = ? WHERE id = ?", store.JSON(c.Tags), store.JSON(c.Fields), c.Note, c.Muted, c.ID)
	return c, err
}
