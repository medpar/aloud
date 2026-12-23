package app

import (
	"context"
	"database/sql"
	"errors"
	"net/mail"
	"strings"
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/medpar/vocero/internal/store"
)

const sessionLife = 60 * 24 * time.Hour

// Fresh reports whether nobody has created the first account yet.
func (a *App) Fresh(ctx context.Context) bool {
	var n int
	_ = a.DB.R.QueryRowContext(ctx, "SELECT count(*) FROM users").Scan(&n)
	return n == 0
}

// SignupInput creates the first user, or a user with an invite.
type SignupInput struct {
	Name     string `json:"name"`
	Email    string `json:"email"`
	Password string `json:"password" doc:"At least 10 characters."`
	Invite   string `json:"invite,omitempty" doc:"The code of an invite link, or of the setup link in the server log."`
	Timezone string `json:"timezone,omitempty" doc:"Timezone of the first profile."`
}

func slowDown(what string) error {
	return &Error{Status: 429, Code: "slow_down", Message: "Too many " + what + ". Wait 15 minutes and try again."}
}

// hash protects a password. Only a few are worked on at once, so that a flood
// of them does not slow down everything else.
func (a *App) hash(ctx context.Context, password string) (string, error) {
	select {
	case a.hashing <- struct{}{}:
		defer func() { <-a.hashing }()
	case <-ctx.Done():
		return "", ctx.Err()
	}
	h, err := bcrypt.GenerateFromPassword([]byte(password), 11)
	return string(h), err
}

func (a *App) rightPassword(ctx context.Context, hash, password string) bool {
	select {
	case a.hashing <- struct{}{}:
		defer func() { <-a.hashing }()
	case <-ctx.Done():
		return false
	}
	return bcrypt.CompareHashAndPassword([]byte(hash), []byte(password)) == nil
}

// invited checks an invite. It ends with the access of whoever made it.
const invited = "hash = ? AND expires_at > ? AND maker IN (SELECT id FROM users WHERE role IN ('owner', 'admin'))"

// Signup creates a user and returns a session token. from is the client address.
func (a *App) Signup(ctx context.Context, in SignupInput, from string) (string, error) {
	if !a.tries.take("signup:"+from, 20, a.Now()) {
		return "", slowDown("tries")
	}
	in.Name, in.Email = strings.TrimSpace(in.Name), strings.TrimSpace(in.Email)
	if addr, err := mail.ParseAddress(in.Email); err != nil || addr.Address != in.Email {
		return "", bad("email", "Enter a valid email address.")
	}
	if len(in.Password) < 10 {
		return "", bad("password", "Use a password of at least 10 characters.")
	}
	if len(in.Password) > 72 {
		return "", bad("password", "Use a password of at most 72 characters.")
	}
	if in.Name == "" {
		in.Name, _, _ = strings.Cut(in.Email, "@")
	}
	if _, err := time.LoadLocation(in.Timezone); err != nil || in.Timezone == "" || in.Timezone == "Local" {
		in.Timezone = "UTC"
	}
	gone := forbidden("This invite link is not valid any more. Ask for a new one.")
	if a.Fresh(ctx) {
		if a.Setup != "" && in.Invite != a.Setup {
			return "", forbidden("This Vocero is on the internet and has no owner yet.").with("Open the setup link that is in its log.")
		}
	} else {
		var ok int
		if a.DB.R.QueryRowContext(ctx, "SELECT 1 FROM invites WHERE "+invited, store.Hash(in.Invite), a.now()).Scan(&ok) != nil {
			return "", gone
		}
	}
	hash, err := a.hash(ctx, in.Password)
	if err != nil {
		return "", err
	}
	id, role := store.ID("usr"), "owner"
	err = a.DB.Tx(ctx, func(tx *sql.Tx) error {
		var n int
		if err := tx.QueryRow("SELECT count(*) FROM users").Scan(&n); err != nil {
			return err
		}
		if n > 0 {
			err := tx.QueryRow("DELETE FROM invites WHERE "+invited+" RETURNING role", store.Hash(in.Invite), a.now()).Scan(&role)
			if errors.Is(err, sql.ErrNoRows) {
				return gone
			} else if err != nil {
				return err
			}
			if err := tx.QueryRow("SELECT count(*) FROM users WHERE email = ?", in.Email).Scan(&n); err != nil {
				return err
			}
			if n > 0 {
				return conflict("There is already a user with this email.")
			}
		} else if _, err := tx.Exec("INSERT INTO profiles VALUES (?, 'Main', ?, '', ?)", store.ID("prf"), in.Timezone, a.now()); err != nil {
			return err
		}
		_, err := tx.Exec("INSERT INTO users VALUES (?, ?, ?, ?, ?, ?, ?)", id, in.Email, in.Name, hash, role, a.now(), a.now())
		return err
	})
	if err != nil {
		return "", err
	}
	a.note(As(ctx, &Actor{Name: in.Name}), "joined", id, role)
	return a.session(ctx, id)
}

func (a *App) session(ctx context.Context, user string) (string, error) {
	token := store.Secret()
	_, err := a.DB.W.ExecContext(ctx, "INSERT INTO sessions VALUES (?, ?, ?, ?)", store.Hash(token), user, a.now()+sessionLife.Milliseconds(), a.now())
	return token, err
}

// Login checks a password and returns a session token. from is the client
// address, used to slow down guessing.
func (a *App) Login(ctx context.Context, email, password, from string) (string, error) {
	// One limit per address, and a higher one per email for guesses that come
	// from many addresses. An address that signed in before is not held to the
	// second one, so a stranger cannot lock someone out by guessing on purpose.
	who := strings.ToLower(strings.TrimSpace(email))
	if !a.tries.take("login:"+from, 10, a.Now()) {
		return "", slowDown("wrong passwords")
	}
	_, known := a.known.Load(who + " " + from)
	if !known && !a.tries.take("login:"+who, 50, a.Now()) {
		return "", slowDown("wrong passwords")
	}
	var id, hash string
	err := a.DB.R.QueryRowContext(ctx, "SELECT id, password FROM users WHERE email = ?", strings.TrimSpace(email)).Scan(&id, &hash)
	if err != nil {
		// Spend the same time as a real check, so the answer does not reveal who has an account.
		hash = "$2a$11$QR2lUhWo.yKwv1qO6BwfYe79oDGVn4vDG1YL3LCu3yYBdH7uPNOyi"
	}
	if !a.rightPassword(ctx, hash, password) || id == "" {
		return "", &Error{Status: 401, Code: "wrong_login", Message: "The email or the password is wrong."}
	}
	a.tries.forget("login:" + from)
	a.known.Store(who+" "+from, struct{}{})
	return a.session(ctx, id)
}

// Logout ends a session.
func (a *App) Logout(ctx context.Context, token string) error {
	_, err := a.DB.W.ExecContext(ctx, "DELETE FROM sessions WHERE hash = ?", store.Hash(token))
	return err
}

// BySession returns the user behind a session token, or nil.
func (a *App) BySession(ctx context.Context, token string) *Actor {
	x := &Actor{Kind: "user"}
	err := a.DB.R.QueryRowContext(ctx, `SELECT u.id, u.name, u.email, u.role FROM sessions s JOIN users u ON u.id = s.user_id
		WHERE s.hash = ? AND s.expires_at > ?`, store.Hash(token), a.now()).Scan(&x.ID, &x.Name, &x.Email, &x.Role)
	if err != nil {
		return nil
	}
	x.User = x.ID
	return x
}

// ByKey returns the agent behind an API key, or nil. A key never outlives the
// person who made it, and never has more access than they do now.
func (a *App) ByKey(ctx context.Context, key string) *Actor {
	x := &Actor{Kind: "agent"}
	var profiles, role string
	var used int64
	err := a.DB.R.QueryRowContext(ctx, `SELECT k.id, k.name, k.access, k.review, k.profiles, k.last_used, u.id, u.role FROM api_keys k JOIN users u ON u.id = k.user_id
		WHERE k.hash = ? AND (k.expires_at = 0 OR k.expires_at > ?)`, store.Hash(key), a.now()).Scan(&x.ID, &x.Name, &x.Role, &x.Review, &profiles, &used, &x.User, &role)
	if err != nil {
		return nil
	}
	if levels[role] < levels[x.Role] {
		x.Role = role
	}
	store.Into(profiles, &x.Profiles)
	if a.now()-used > 60_000 { // one write a minute at most
		_, _ = a.DB.W.ExecContext(ctx, "UPDATE api_keys SET last_used = ? WHERE id = ?", a.now(), x.ID)
	}
	return x
}

// Key is an API key as shown to people. The secret is only shown once.
type Key struct {
	ID       string     `json:"id"`
	Name     string     `json:"name"`
	Hint     string     `json:"hint" doc:"Last characters of the key."`
	Access   string     `json:"access" doc:"read, write or full."`
	Review   bool       `json:"review" doc:"Posts from this key wait for approval."`
	Profiles []string   `json:"profiles,omitempty" doc:"Profiles it can use. Empty means all."`
	Kind     string     `json:"kind" doc:"key, or app when it was granted through sign-in."`
	Created  time.Time  `json:"createdAt"`
	LastUsed *time.Time `json:"lastUsedAt,omitempty"`
	Secret   string     `json:"key,omitempty" doc:"The key itself. Returned once, on creation."`
}

// KeyInput creates or changes a key.
type KeyInput struct {
	ID       string    `path:"id" json:"-"`
	Name     *string   `json:"name,omitempty" doc:"Which agent or program uses it."`
	Access   *string   `json:"access,omitempty" enum:"read,write,full" doc:"read only reads. write also posts and replies. full also manages accounts and settings. Default write."`
	Review   *bool     `json:"review,omitempty" doc:"Hold every post from this key until a person approves it. Default false."`
	Profiles *[]string `json:"profiles,omitempty" doc:"Limit the key to these profile ids."`
}

// CreateKey makes an API key.
func (a *App) CreateKey(ctx context.Context, in KeyInput) (*Key, error) {
	k := &Key{ID: store.ID("key"), Access: "write", Kind: "key", Created: a.Now(), Secret: "voc_" + store.Secret()}
	k.Hint = k.Secret[len(k.Secret)-4:]
	if err := a.applyKey(ctx, k, in); err != nil {
		return nil, err
	}
	if k.Name == "" {
		return nil, bad("name", "Name the key after the agent or program that will use it.")
	}
	user := Who(ctx).User
	_, err := a.DB.W.ExecContext(ctx, `INSERT INTO api_keys (id, name, hint, hash, access, review, profiles, kind, user_id, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, 'key', ?, ?)`,
		k.ID, k.Name, k.Hint, store.Hash(k.Secret), k.Access, k.Review, store.JSON(k.Profiles), user, a.now())
	if err != nil {
		return nil, err
	}
	a.note(ctx, "created an API key", k.ID, k.Name)
	return k, nil
}

func (a *App) applyKey(ctx context.Context, k *Key, in KeyInput) error {
	if in.Name != nil {
		k.Name = strings.TrimSpace(*in.Name)
	}
	if in.Access != nil {
		if *in.Access != "read" && *in.Access != "write" && *in.Access != "full" {
			return bad("access", "Access must be read, write or full.")
		}
		k.Access = *in.Access
	}
	if in.Review != nil {
		k.Review = *in.Review
	}
	if in.Profiles != nil {
		k.Profiles = *in.Profiles
	}
	who := Who(ctx)
	if levels[k.Access] > who.Level() {
		return forbidden("You cannot give a key more access than you have.")
	}
	for _, id := range k.Profiles {
		if _, err := a.Profile(ctx, id); err != nil {
			return bad("profiles", "There is no profile %s.", id)
		}
	}
	return nil
}

// UpdateKey changes a key's name, access or review mode.
func (a *App) UpdateKey(ctx context.Context, in KeyInput) (*Key, error) {
	keys, err := a.ListKeys(ctx)
	if err != nil {
		return nil, err
	}
	for i := range keys {
		if k := &keys[i]; k.ID == in.ID {
			if err := a.applyKey(ctx, k, in); err != nil {
				return nil, err
			}
			_, err := a.DB.W.ExecContext(ctx, "UPDATE api_keys SET name = ?, access = ?, review = ?, profiles = ? WHERE id = ?", k.Name, k.Access, k.Review, store.JSON(k.Profiles), k.ID)
			a.note(ctx, "changed an API key", k.ID, k.Name)
			return k, err
		}
	}
	return nil, missing("API key")
}

// ListKeys returns every key, newest first.
func (a *App) ListKeys(ctx context.Context) ([]Key, error) {
	rows, err := a.DB.R.QueryContext(ctx, "SELECT id, name, hint, access, review, profiles, kind, created_at, last_used FROM api_keys ORDER BY id DESC")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Key{}
	for rows.Next() {
		var k Key
		var profiles string
		var created, used int64
		if err := rows.Scan(&k.ID, &k.Name, &k.Hint, &k.Access, &k.Review, &profiles, &k.Kind, &created, &used); err != nil {
			return nil, err
		}
		store.Into(profiles, &k.Profiles)
		k.Created = store.Time(created)
		if used > 0 {
			t := store.Time(used)
			k.LastUsed = &t
		}
		out = append(out, k)
	}
	return out, rows.Err()
}

// DeleteKey revokes a key at once.
func (a *App) DeleteKey(ctx context.Context, id string) error {
	return a.deleteRow(ctx, "api_keys", id, "API key", "revoked an API key")
}

func (a *App) deleteRow(ctx context.Context, table, id, what, action string) error {
	res, err := a.DB.W.ExecContext(ctx, "DELETE FROM "+table+" WHERE id = ?", id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return missing(what)
	}
	a.note(ctx, action, id, "")
	return nil
}

// Member is a person with access.
type Member struct {
	ID      string    `json:"id"`
	Name    string    `json:"name"`
	Email   string    `json:"email"`
	Role    string    `json:"role" doc:"owner, admin, editor or viewer."`
	Created time.Time `json:"createdAt"`
}

// ListMembers returns everyone who can sign in.
func (a *App) ListMembers(ctx context.Context) ([]Member, error) {
	rows, err := a.DB.R.QueryContext(ctx, "SELECT id, name, email, role, created_at FROM users ORDER BY created_at")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Member{}
	for rows.Next() {
		var m Member
		var at int64
		if err := rows.Scan(&m.ID, &m.Name, &m.Email, &m.Role, &at); err != nil {
			return nil, err
		}
		m.Created = store.Time(at)
		out = append(out, m)
	}
	return out, rows.Err()
}

// RoleInput changes a member's role.
type RoleInput struct {
	ID   string `path:"id" json:"-"`
	Role string `json:"role" enum:"admin,editor,viewer"`
}

// SetRole changes what a member can do.
func (a *App) SetRole(ctx context.Context, in RoleInput) error {
	if in.Role != "admin" && in.Role != "editor" && in.Role != "viewer" {
		return bad("role", "The role must be admin, editor or viewer.")
	}
	res, err := a.DB.W.ExecContext(ctx, "UPDATE users SET role = ? WHERE id = ? AND role <> 'owner'", in.Role, in.ID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return missing("member you can change")
	}
	a.note(ctx, "changed a role", in.ID, in.Role)
	return nil
}

// RemoveMember deletes a user and the keys they made. The owner cannot be removed.
func (a *App) RemoveMember(ctx context.Context, id string) error {
	res, err := a.DB.W.ExecContext(ctx, "DELETE FROM users WHERE id = ? AND role <> 'owner'", id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return missing("member you can remove")
	}
	_, _ = a.DB.W.ExecContext(ctx, "DELETE FROM api_keys WHERE user_id = ?", id)
	_, _ = a.DB.W.ExecContext(ctx, "DELETE FROM invites WHERE maker = ?", id)
	a.note(ctx, "removed a member", id, "")
	return nil
}

// InviteInput invites someone.
type InviteInput struct {
	Role string `json:"role" enum:"admin,editor,viewer" doc:"Default editor."`
}

// Link is a private link that expires.
type Link struct {
	URL     string    `json:"url"`
	Expires time.Time `json:"expiresAt"`
}

// Invite returns a link that lets one person join.
func (a *App) Invite(ctx context.Context, in InviteInput) (*Link, error) {
	if in.Role == "" {
		in.Role = "editor"
	}
	if in.Role != "admin" && in.Role != "editor" && in.Role != "viewer" {
		return nil, bad("role", "The role must be admin, editor or viewer.")
	}
	token, until := store.Secret(), a.Now().Add(7*24*time.Hour)
	_, err := a.DB.W.ExecContext(ctx, "INSERT INTO invites (hash, id, role, maker, expires_at, created_at) VALUES (?, ?, ?, ?, ?, ?)", store.Hash(token), store.ID("inv"), in.Role, Who(ctx).User, store.MS(until), a.now())
	if err != nil {
		return nil, err
	}
	a.note(ctx, "invited a member", "", in.Role)
	return &Link{URL: a.URL + "/join/" + token, Expires: until}, nil
}

// OpenInvite is an invite nobody used yet.
type OpenInvite struct {
	ID      string    `json:"id"`
	Role    string    `json:"role"`
	By      string    `json:"by"`
	Expires time.Time `json:"expiresAt"`
}

// ListInvites returns the invites that still work.
func (a *App) ListInvites(ctx context.Context) ([]OpenInvite, error) {
	rows, err := a.DB.R.QueryContext(ctx, "SELECT i.id, i.role, u.name, i.expires_at FROM invites i JOIN users u ON u.id = i.maker AND u.role IN ('owner', 'admin') WHERE i.expires_at > ? ORDER BY i.id", a.now())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []OpenInvite{}
	for rows.Next() {
		var v OpenInvite
		var until int64
		if err := rows.Scan(&v.ID, &v.Role, &v.By, &until); err != nil {
			return nil, err
		}
		v.Expires = store.Time(until)
		out = append(out, v)
	}
	return out, rows.Err()
}

// DeleteInvite cancels an invite.
func (a *App) DeleteInvite(ctx context.Context, id string) error {
	return a.deleteRow(ctx, "invites", id, "invite", "cancelled an invite")
}

// PasswordInput changes the signed-in user's password.
type PasswordInput struct {
	Current string `json:"current"`
	New     string `json:"new"`
}

// ChangePassword sets a new password and signs out every other session.
func (a *App) ChangePassword(ctx context.Context, in PasswordInput) error {
	x := Who(ctx)
	if x.Kind != "user" {
		return forbidden("Only a signed-in person can change a password.")
	}
	if len(in.New) < 10 || len(in.New) > 72 {
		return bad("new", "Use a password of 10 to 72 characters.")
	}
	var hash string
	if err := a.DB.R.QueryRowContext(ctx, "SELECT password FROM users WHERE id = ?", x.ID).Scan(&hash); err != nil {
		return err
	}
	if !a.tries.take("password:"+x.ID, 10, a.Now()) {
		return slowDown("wrong passwords")
	}
	if !a.rightPassword(ctx, hash, in.Current) {
		return bad("current", "The current password is wrong.")
	}
	fresh, err := a.hash(ctx, in.New)
	if err != nil {
		return err
	}
	return a.DB.Tx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.Exec("UPDATE users SET password = ? WHERE id = ?", fresh, x.ID); err != nil {
			return err
		}
		_, err := tx.Exec("DELETE FROM sessions WHERE user_id = ?", x.ID)
		return err
	})
}

// ResetPassword is for whoever runs the server, when someone is locked out.
func (a *App) ResetPassword(ctx context.Context, email, fresh string) error {
	if len(fresh) < 10 || len(fresh) > 72 {
		return bad("password", "Use a password of 10 to 72 characters.")
	}
	hash, err := a.hash(ctx, fresh)
	if err != nil {
		return err
	}
	return a.DB.Tx(ctx, func(tx *sql.Tx) error {
		var id string
		if tx.QueryRow("UPDATE users SET password = ? WHERE lower(email) = lower(?) RETURNING id", hash, strings.TrimSpace(email)).Scan(&id) != nil {
			return missing("member")
		}
		_, err := tx.Exec("DELETE FROM sessions WHERE user_id = ?", id)
		return err
	})
}
