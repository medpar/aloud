package app

import (
	"context"
	"database/sql"
	"slices"
	"strings"
	"time"

	"github.com/medpar/vocero/internal/store"
)

// Decision approves a post or asks for changes.
type Decision struct {
	ID      string `path:"id" json:"-"`
	Approve bool   `json:"approve" doc:"false sends it back to drafts."`
	Note    string `json:"note,omitempty" doc:"What to change, or a comment."`
	// Seen makes sure that people approve what they read.
	Seen *time.Time `json:"seen,omitempty" doc:"updatedAt of the post you looked at. If it changed since then, nothing is decided."`
}

// Decide ends the review of a post.
func (a *App) Decide(ctx context.Context, in Decision) (*Post, error) {
	who := Who(ctx)
	if who.Review {
		return nil, forbidden("Your posts need approval, so a person has to decide.")
	}
	p, err := a.Post(ctx, in.ID)
	if err != nil {
		return nil, err
	}
	if p.Status != InReview {
		return nil, conflict("This post is not waiting for approval.")
	}
	changed := conflict("The post changed after you opened it.").with("Look at it again before you decide.")
	if in.Seen != nil && !in.Seen.Equal(p.Updated) {
		return nil, changed
	}
	state := ReviewState{Status: "changes", By: who.Name, At: a.Now(), Note: strings.TrimSpace(in.Note)}
	status, target, at := Draft, held, int64(0)
	if in.Approve {
		state.Status, status, target = "approved", Scheduled, waiting
		at = a.now()
		if p.At != nil && p.At.After(a.Now()) {
			at = store.MS(*p.At)
		}
	}
	err = a.DB.Tx(ctx, func(tx *sql.Tx) error {
		res, err := tx.Exec("UPDATE posts SET status = ?, review = ?, scheduled_at = iif(?1 = 'draft', scheduled_at, ?), updated_at = ? WHERE id = ? AND status = 'review' AND updated_at = ?", status, store.JSON(state), at, a.now(), p.ID, store.MS(p.Updated))
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return changed
		}
		if state.Note != "" {
			if _, err := tx.Exec("INSERT INTO notes VALUES (?, ?, ?, ?, ?)", store.ID("not"), p.ID, who.Name, state.Note, a.now()); err != nil {
				return err
			}
		}
		_, err = tx.Exec("UPDATE targets SET status = ?, due_at = ? WHERE post_id = ? AND status = 'held'", target, at, p.ID)
		return err
	})
	if err != nil {
		return nil, err
	}
	out, err := a.Post(ctx, p.ID)
	if err != nil {
		return nil, err
	}
	kind, action := "post.changes_requested", "asked for changes to a post"
	if in.Approve {
		kind, action = "post.approved", "approved a post"
	}
	a.note(ctx, action, p.ID, state.Note)
	a.changed("posts")
	a.emit(ctx, Event{Type: kind, Profile: p.ProfileID, Data: map[string]any{"post": out}})
	a.Wake()
	return out, nil
}

// Note is a comment the team left on a post.
type Note struct {
	ID     string    `json:"id"`
	Author string    `json:"author"`
	Text   string    `json:"text"`
	At     time.Time `json:"at"`
}

// NoteInput adds a note.
type NoteInput struct {
	ID   string `path:"id" json:"-"`
	Text string `json:"text"`
}

// AddNote leaves a note on a post. Notes are never published.
func (a *App) AddNote(ctx context.Context, in NoteInput) ([]Note, error) {
	if _, err := a.Post(ctx, in.ID); err != nil {
		return nil, err
	}
	if in.Text = strings.TrimSpace(in.Text); in.Text == "" {
		return nil, bad("text", "Write something.")
	}
	if _, err := a.DB.W.ExecContext(ctx, "INSERT INTO notes VALUES (?, ?, ?, ?, ?)", store.ID("not"), in.ID, Who(ctx).Name, in.Text, a.now()); err != nil {
		return nil, err
	}
	return a.Notes(ctx, in.ID)
}

// Notes returns the notes of a post, oldest first.
func (a *App) Notes(ctx context.Context, id string) ([]Note, error) {
	if _, err := a.Post(ctx, id); err != nil {
		return nil, err
	}
	rows, err := a.DB.R.QueryContext(ctx, "SELECT id, author, text, created_at FROM notes WHERE post_id = ? ORDER BY id", id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Note{}
	for rows.Next() {
		var n Note
		var at int64
		if err := rows.Scan(&n.ID, &n.Author, &n.Text, &at); err != nil {
			return nil, err
		}
		n.At = store.Time(at)
		out = append(out, n)
	}
	return out, rows.Err()
}

// ShareInput makes a public preview of a post.
type ShareInput struct {
	ID         string `path:"id" json:"-"`
	CanApprove bool   `json:"canApprove,omitempty" doc:"Whoever opens the link may approve it or ask for changes."`
	Days       int    `json:"days,omitempty" doc:"Days until the link stops working. Default 14."`
}

// SharePost returns a link that shows a post to someone without an account.
func (a *App) SharePost(ctx context.Context, in ShareInput) (*Link, error) {
	p, err := a.Post(ctx, in.ID)
	if err != nil {
		return nil, err
	}
	if in.CanApprove && Who(ctx).Review {
		return nil, forbidden("Your posts need approval, so you cannot hand out approval links.")
	}
	if in.Days <= 0 {
		in.Days = 14
	}
	token, until := store.Secret(), a.Now().Add(time.Duration(min(in.Days, 90))*24*time.Hour)
	_, err = a.DB.W.ExecContext(ctx, "INSERT INTO share_links VALUES (?, ?, ?, ?)", store.Hash(token), p.ID, in.CanApprove, store.MS(until))
	return &Link{URL: a.URL + "/p/" + token, Expires: until}, err
}

// Shared is what a share link shows.
type Shared struct {
	Post       *Post  `json:"post"`
	Notes      []Note `json:"notes"`
	CanApprove bool   `json:"canApprove"`
}

// OpenShare returns the post behind a share link.
func (a *App) OpenShare(ctx context.Context, token string) (*Shared, error) {
	var id string
	out := &Shared{}
	err := a.DB.R.QueryRowContext(ctx, "SELECT post_id, can_approve FROM share_links WHERE hash = ? AND expires_at > ?", store.Hash(token), a.now()).Scan(&id, &out.CanApprove)
	if err != nil {
		return nil, &Error{Status: 410, Code: "expired", Message: "This link does not work any more.", Fix: "Ask for a new one."}
	}
	ctx = As(ctx, system)
	if out.Post, err = a.Post(ctx, id); err != nil {
		return nil, err
	}
	out.CanApprove = out.CanApprove && out.Post.Status == InReview
	// What the team tells each other is not for whoever has the link.
	all, err := a.Notes(ctx, id)
	out.Notes = slices.DeleteFunc(all, func(n Note) bool { return !strings.HasSuffix(n.Author, byLink) })
	return out, err
}

// byLink ends the name of people who answered through a share link.
const byLink = " (by link)"

// SharedDecision is an answer given through a share link.
type SharedDecision struct {
	Name    string `json:"name"`
	Approve bool   `json:"approve"`
	Note    string `json:"note,omitempty"`

	Seen *time.Time `json:"seen" doc:"updatedAt of the post as it was shown."`
}

// DecideByLink approves or sends back a post through a share link.
func (a *App) DecideByLink(ctx context.Context, token string, in SharedDecision) (*Shared, error) {
	s, err := a.OpenShare(ctx, token)
	if err != nil {
		return nil, err
	}
	if !s.CanApprove {
		return nil, forbidden("This link cannot approve the post.")
	}
	name := strings.TrimSpace(in.Name)
	if name == "" || len(name) > 80 {
		return nil, bad("name", "Write your name.")
	}
	if in.Seen == nil {
		return nil, bad("seen", "Say which version of the post you looked at.")
	}
	guest := &Actor{Kind: "guest", ID: "guest", Name: name + byLink, Role: "write", Profiles: []string{s.Post.ProfileID}}
	if _, err := a.Decide(As(ctx, guest), Decision{ID: s.Post.ID, Approve: in.Approve, Note: in.Note, Seen: in.Seen}); err != nil {
		return nil, err
	}
	return a.OpenShare(ctx, token)
}
