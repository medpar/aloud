package app

import (
	"bytes"
	"cmp"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	"image/draw"
	_ "image/gif" // decoders register themselves
	"image/jpeg"
	_ "image/png"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"time"

	xdraw "golang.org/x/image/draw"
	_ "golang.org/x/image/webp"

	"github.com/medpar/vocero/internal/netguard"
	"github.com/medpar/vocero/internal/probe"
	"github.com/medpar/vocero/internal/social"
	"github.com/medpar/vocero/internal/store"
)

// MaxUpload is the largest file accepted.
const MaxUpload = 4 << 30

// Media is a file in the library.
type Media struct {
	ID      string    `json:"id"`
	Kind    string    `json:"kind" doc:"image, video or document."`
	Name    string    `json:"name"`
	Mime    string    `json:"mime"`
	Size    int64     `json:"size"`
	Width   int       `json:"width,omitempty"`
	Height  int       `json:"height,omitempty"`
	Seconds float64   `json:"seconds,omitempty"`
	Alt     string    `json:"alt,omitempty"`
	URL     string    `json:"url,omitempty" doc:"Link to the file. It stops working after a day."`
	Purged  bool      `json:"purged,omitempty" doc:"The file was removed to save disk space."`
	Created time.Time `json:"createdAt"`
}

var mimes = map[string]string{ // sniffed type -> kind
	"image/jpeg": social.Image, "image/png": social.Image, "image/gif": social.Image, "image/webp": social.Image,
	"video/mp4": social.Video, "video/webm": social.Video, "video/quicktime": social.Video,
	"application/pdf": social.Document,
}

func (a *App) mediaPath(id string) string { return filepath.Join(a.DB.Dir, "media", id) }

// AddMedia stores a file read from r. The same file uploaded twice is kept once.
func (a *App) AddMedia(ctx context.Context, name string, r io.Reader) (*Media, error) {
	tmp, err := os.CreateTemp(filepath.Join(a.DB.Dir, "media"), "upload-*")
	if err != nil {
		return nil, err
	}
	defer os.Remove(tmp.Name())
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(tmp, h), io.LimitReader(r, MaxUpload+1))
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	switch {
	case err != nil:
		return nil, fmt.Errorf("the upload was interrupted: %w", err)
	case n > MaxUpload:
		return nil, &Error{Status: 413, Code: "too_large", Message: "The file is larger than 4 GB."}
	case n == 0:
		return nil, bad("file", "The file is empty.")
	}
	sum := hex.EncodeToString(h.Sum(nil))
	name = filepath.Base(strings.ReplaceAll(name, "\\", "/"))
	if got, err := a.scanMedia(a.DB.R.QueryRowContext(ctx, "SELECT "+mediaColumns+" FROM media WHERE sha = ? AND owner = ? AND purged = 0", sum, owner(ctx))); err == nil {
		return got, nil
	}
	m := &Media{ID: store.ID("med"), Name: name, Size: n, Created: a.Now()}
	info, err := probe.File(tmp.Name())
	if err != nil {
		return nil, bad("file", "Vocero could not read this file: %v.", err)
	}
	m.Mime, m.Width, m.Height, m.Seconds = info.Mime, info.Width, info.Height, info.Seconds
	if m.Kind = mimes[m.Mime]; m.Kind == "" {
		return nil, bad("file", "%s files are not supported.", info.Mime).with("Use JPEG, PNG, WebP, GIF, MP4, MOV, WebM or PDF.")
	}
	if err := os.Rename(tmp.Name(), a.mediaPath(m.ID)); err != nil {
		return nil, err
	}
	_, err = a.DB.W.ExecContext(ctx, "INSERT INTO media (id, kind, name, mime, size, width, height, seconds, sha, owner, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)",
		m.ID, m.Kind, m.Name, m.Mime, m.Size, m.Width, m.Height, m.Seconds, sum, owner(ctx), a.now())
	m.URL = a.MediaURL(m.ID)
	return m, err
}

func (e *Error) with(fix string) *Error { e.Fix = fix; return e }

// FetchMedia downloads a file from a public URL into the library.
func (a *App) FetchMedia(ctx context.Context, link string) (*Media, error) {
	u, err := url.Parse(link)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return nil, bad("media", "%q is not a web address.", link)
	}
	// Our own signed links point at a file we already have.
	if id, ok := a.signedMedia(link); ok {
		return a.GetMedia(As(ctx, system), id)
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, link, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", social.UserAgent)
	res, err := netguard.Client(true).Do(req)
	if err != nil {
		return nil, bad("media", "Could not download %s: %v.", link, err)
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return nil, bad("media", "Could not download %s: the server answered %d.", link, res.StatusCode)
	}
	return a.AddMedia(ctx, filepath.Base(u.Path), res.Body)
}

const mediaColumns = "id, kind, name, mime, size, width, height, seconds, alt, purged, created_at"

type scanner interface{ Scan(...any) error }

func (a *App) scanMedia(row scanner) (*Media, error) {
	var m Media
	var at int64
	if err := row.Scan(&m.ID, &m.Kind, &m.Name, &m.Mime, &m.Size, &m.Width, &m.Height, &m.Seconds, &m.Alt, &m.Purged, &at); err != nil {
		return nil, err
	}
	m.Created = store.Time(at)
	if !m.Purged {
		m.URL = a.MediaURL(m.ID)
	}
	return &m, nil
}

// owner says whose file it is: the key's when it is limited to some profiles,
// and everyone's otherwise.
func owner(ctx context.Context) string {
	if x := Who(ctx); x.Limited() {
		return x.ID
	}
	return ""
}

// GetMedia returns one library entry. A limited key sees the files it added
// and those in the posts it can see.
func (a *App) GetMedia(ctx context.Context, id string) (*Media, error) {
	where, args := "id = ?", []any{id}
	if Who(ctx).Limited() {
		in, profiles := scope(ctx, "p.profile_id")
		where += " AND (owner = ? OR EXISTS (SELECT 1 FROM posts p WHERE " + in + " AND (instr(p.media, media.id) OR instr(p.thread, media.id) OR EXISTS (SELECT 1 FROM targets t WHERE t.post_id = p.id AND instr(t.custom, media.id)))))"
		args = append(append(args, owner(ctx)), profiles...)
	}
	m, err := a.scanMedia(a.DB.R.QueryRowContext(ctx, "SELECT "+mediaColumns+" FROM media WHERE "+where, args...))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, missing("media file")
	}
	return m, err
}

// MediaQuery filters the library.
type MediaQuery struct {
	Kind   string `query:"kind" doc:"image, video or document."`
	Search string `query:"q"`
	Cursor string `query:"cursor"`
	Limit  int    `query:"limit"`
}

// ListMedia returns the library, newest first.
func (a *App) ListMedia(ctx context.Context, q MediaQuery) (*List[Media], error) {
	limit := page(q.Limit, 60)
	if err := among("kind", q.Kind, "image", "video", "document"); err != nil {
		return nil, err
	}
	where, args := "purged = 0", []any{}
	if x := Who(ctx); x.Limited() { // files of other profiles are not theirs to see
		where, args = where+" AND owner = ?", append(args, x.ID)
	}
	if q.Kind != "" {
		where, args = where+" AND kind = ?", append(args, q.Kind)
	}
	if q.Search != "" {
		where, args = where+" AND (instr(lower(name), lower(?)) OR instr(lower(alt), lower(?)))", append(args, q.Search, q.Search)
	}
	if q.Cursor != "" {
		where, args = where+" AND id < ?", append(args, q.Cursor)
	}
	rows, err := a.DB.R.QueryContext(ctx, "SELECT "+mediaColumns+" FROM media WHERE "+where+" ORDER BY id DESC LIMIT ?", append(args, limit+1)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := &List[Media]{Data: []Media{}}
	for rows.Next() {
		m, err := a.scanMedia(rows)
		if err != nil {
			return nil, err
		}
		out.Data = append(out.Data, *m)
	}
	if len(out.Data) > limit {
		out.Data = out.Data[:limit]
		out.Next = out.Data[limit-1].ID
	}
	return out, rows.Err()
}

// MediaInput changes a library entry.
type MediaInput struct {
	ID  string `path:"id" json:"-"`
	Alt string `json:"alt" doc:"Describes the image for people who cannot see it."`
}

// SetAlt saves the alt text of a file.
func (a *App) SetAlt(ctx context.Context, in MediaInput) (*Media, error) {
	m, err := a.ownMedia(ctx, in.ID)
	if err != nil {
		return nil, err
	}
	if in.Alt = strings.TrimSpace(in.Alt); in.Alt == m.Alt {
		return m, nil
	}
	if Who(ctx).Review && a.mediaUses(ctx, in.ID, "'scheduled', 'publishing'") > 0 {
		return nil, forbidden("An approved post uses this file, so its description cannot change without a person.")
	}
	err = a.DB.Tx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.Exec("UPDATE media SET alt = ? WHERE id = ?", in.Alt, in.ID); err != nil {
			return err
		}
		// The description is published too, so posts in review count as changed.
		_, err := tx.Exec("UPDATE posts SET updated_at = max(?, updated_at + 1) WHERE status = 'review' AND "+usesMedia, a.now(), in.ID)
		return err
	})
	if err != nil {
		return nil, err
	}
	m.Alt = in.Alt
	return m, nil
}

// ownMedia returns a file that the actor may change.
func (a *App) ownMedia(ctx context.Context, id string) (*Media, error) {
	m, err := a.GetMedia(ctx, id)
	if err != nil || !Who(ctx).Limited() {
		return m, err
	}
	var whose string
	if err := a.DB.R.QueryRowContext(ctx, "SELECT owner FROM media WHERE id = ?", id).Scan(&whose); err != nil || whose != owner(ctx) {
		return nil, forbidden("This key did not add the file, so it cannot change it.")
	}
	return m, nil
}

// DeleteMedia removes a file that no waiting post needs.
func (a *App) DeleteMedia(ctx context.Context, id string) error {
	if _, err := a.ownMedia(ctx, id); err != nil {
		return err
	}
	if n := a.mediaUses(ctx, id, waitingPosts); n > 0 {
		return conflict("%d posts that are not published yet use this file.", n)
	}
	a.dropFiles(id)
	_, err := a.DB.W.ExecContext(ctx, "DELETE FROM media WHERE id = ?", id)
	return err
}

const (
	waitingPosts = "'draft', 'review', 'scheduled', 'publishing', 'partial', 'failed'"
	usesMedia    = "(instr(media, ?2) OR instr(thread, ?2) OR EXISTS (SELECT 1 FROM targets t WHERE t.post_id = posts.id AND instr(t.custom, ?2)))"
)

// mediaUses counts the posts with one of these statuses that use a file.
func (a *App) mediaUses(ctx context.Context, id, statuses string) (n int) {
	_ = a.DB.R.QueryRowContext(ctx, "SELECT count(*) + ?1 FROM posts WHERE status IN ("+statuses+") AND "+usesMedia, 0, id).Scan(&n)
	return
}

func (a *App) dropFiles(id string) {
	files, _ := filepath.Glob(a.mediaPath(id) + "*")
	for _, f := range files {
		os.Remove(f)
	}
}

// purgeMedia deletes old files of published posts when the owner asked for it.
func (a *App) purgeMedia(ctx context.Context) {
	days, _ := strconv.Atoi(a.Setting("media_days", "0"))
	if days <= 0 {
		return
	}
	rows, err := a.DB.R.QueryContext(ctx, "SELECT id FROM media WHERE purged = 0 AND created_at < ?", a.now()-int64(days)*86_400_000)
	if err != nil {
		return
	}
	var ids []string
	for rows.Next() {
		var id string
		if rows.Scan(&id) == nil {
			ids = append(ids, id)
		}
	}
	rows.Close()
	for _, id := range ids {
		if a.mediaUses(ctx, id, waitingPosts) == 0 {
			a.dropFiles(id)
			_, _ = a.DB.W.ExecContext(ctx, "UPDATE media SET purged = 1 WHERE id = ?", id)
		}
	}
}

// MediaURL returns a signed link that works for one to two days.
func (a *App) MediaURL(file string) string {
	day := a.Now().Unix()/86400 + 2
	return fmt.Sprintf("%s/m/%d/%s/%s", a.URL, day, a.sign(file, day), file)
}

func (a *App) sign(file string, day int64) string {
	mac := hmac.New(sha256.New, []byte(a.signingKey()))
	fmt.Fprintf(mac, "%s.%d", file, day)
	return hex.EncodeToString(mac.Sum(nil))[:24]
}

func (a *App) signingKey() string {
	k := a.Setting("signing_key", "")
	if k == "" {
		k = store.Secret()
		_ = a.SetSetting(context.Background(), "signing_key", k)
	}
	return k
}

func (a *App) signedMedia(link string) (string, bool) {
	rest, ok := strings.CutPrefix(link, a.URL+"/m/")
	p := strings.Split(rest, "/")
	if !ok || len(p) != 3 {
		return "", false
	}
	_, err := a.OpenMedia(p[0], p[1], p[2])
	return strings.SplitN(p[2], ".", 2)[0], err == nil
}

// OpenMedia checks a signed link and returns the path and type of its file.
func (a *App) OpenMedia(day, sig, file string) (path string, err error) {
	d, err := strconv.ParseInt(day, 10, 64)
	if err != nil || d < a.Now().Unix()/86400 || !hmac.Equal([]byte(a.sign(file, d)), []byte(sig)) || strings.ContainsAny(file, "/\\") {
		return "", missing("file")
	}
	path = a.mediaPath(file)
	if _, err := os.Stat(path); err != nil {
		return "", missing("file")
	}
	return path, nil
}

// MediaType is the type of a stored file or of a version made from it.
func (a *App) MediaType(ctx context.Context, file string) string {
	if strings.HasSuffix(file, ".jpg") {
		return "image/jpeg"
	}
	m, err := a.GetMedia(ctx, file)
	if err != nil {
		return "application/octet-stream"
	}
	return m.Mime
}

// Thumb returns the path of a small JPEG of an image, making it on first use.
func (a *App) Thumb(ctx context.Context, id string) (string, error) {
	out := a.mediaPath(id) + ".thumb.jpg"
	if _, err := os.Stat(out); err == nil {
		return out, nil
	}
	m, err := a.GetMedia(ctx, id)
	if err != nil {
		return "", err
	}
	if m.Kind != social.Image || m.Purged {
		return "", missing("thumbnail")
	}
	return out, a.convert(ctx, a.mediaPath(id), out, 480, 0)
}

// convert re-encodes an image as JPEG with its longest side at most px and,
// when maxBytes is set, small enough. One at a time: decoded images are big.
// probe refuses files that would need more than probe.MaxDecoded in memory.
func (a *App) convert(ctx context.Context, in, out string, px int, maxBytes int64) error {
	select {
	case a.images <- struct{}{}:
		defer func() { <-a.images }()
	case <-ctx.Done():
		return ctx.Err()
	}
	defer debug.FreeOSMemory()
	img, err := shrink(in, min(cmp.Or(px, 4096), 4096))
	if err != nil {
		return err
	}
	for quality := 90; ; {
		var buf bytes.Buffer
		if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: quality}); err != nil {
			return err
		}
		if maxBytes == 0 || int64(buf.Len()) <= maxBytes {
			return os.WriteFile(out, buf.Bytes(), 0o600)
		}
		b := img.Bounds()
		if quality > 60 {
			quality -= 10
		} else if px = max(b.Dx(), b.Dy()) * 3 / 4; px < 320 {
			return errors.New("the image cannot be made small enough")
		} else {
			img = scaled(img, px)
		}
	}
}

// shrink reads an image and returns it upright and at most px long. The
// original is let go before the copy is turned, which keeps the peak low.
func shrink(path string, px int) (image.Image, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	src, _, err := image.Decode(f)
	f.Close()
	if err != nil {
		return nil, fmt.Errorf("the image cannot be read: %w", err)
	}
	dst := scaled(src, px)
	src = nil
	turn := probe.Orientation(path)
	if turn > 1 {
		debug.FreeOSMemory()
	}
	return probe.Turn(dst, turn), nil
}

func scaled(src image.Image, px int) *image.RGBA {
	b := src.Bounds()
	w, h := b.Dx(), b.Dy()
	if long := max(w, h); long > px {
		w, h = max(w*px/long, 1), max(h*px/long, 1)
	}
	dst := image.NewRGBA(image.Rect(0, 0, w, h))
	draw.Draw(dst, dst.Bounds(), image.White, image.Point{}, draw.Src) // JPEG has no transparency
	if w == b.Dx() {
		draw.Draw(dst, dst.Bounds(), src, b.Min, draw.Over)
	} else {
		xdraw.ApproxBiLinear.Scale(dst, dst.Bounds(), src, b, draw.Over, nil)
	}
	return dst
}

// prepare turns library files into what a network accepts.
func (a *App) prepare(ctx context.Context, items []string, lim social.Limits) ([]social.Media, error) {
	out := make([]social.Media, 0, len(items))
	for _, id := range items {
		m, err := a.GetMedia(ctx, id)
		if err != nil {
			return nil, social.Errf(social.Invalid, "The media file %s is not in the library any more.", id)
		}
		if m.Purged {
			return nil, social.Errf(social.Invalid, "The file %s was removed to save disk space.", m.Name).WithFix("Upload it again.")
		}
		s := social.Media{ID: m.ID, Kind: m.Kind, Path: a.mediaPath(m.ID), Name: m.Name, Mime: m.Mime, Size: m.Size, Width: m.Width, Height: m.Height, Seconds: m.Seconds, Alt: m.Alt}
		file := m.ID
		if m.Kind == social.Image && needsConvert(m, lim) {
			px := longest(m, lim)
			variant := fmt.Sprintf("%s.%d-%d.jpg", m.ID, px, lim.ImageBytes)
			path := a.mediaPath(variant)
			if _, err := os.Stat(path); err != nil {
				if err := a.convert(ctx, s.Path, path, px, lim.ImageBytes); err != nil {
					return nil, social.Errf(social.Invalid, "%s: %v.", m.Name, err)
				}
			}
			info, err := probe.File(path)
			if err != nil {
				return nil, err
			}
			st, err := os.Stat(path)
			if err != nil {
				return nil, err
			}
			s.Path, s.Mime, s.Size, s.Width, s.Height = path, "image/jpeg", st.Size(), info.Width, info.Height
			s.Name = strings.TrimSuffix(m.Name, filepath.Ext(m.Name)) + ".jpg"
			file = variant
		}
		if a.Public() {
			s.URL = a.MediaURL(file)
		}
		out = append(out, s)
	}
	return out, nil
}

// longest is how long the longest side of an image may be on a network.
func longest(m *Media, lim social.Limits) int {
	px, short := lim.ImagePixels, min(m.Width, m.Height)
	if lim.ImageShort > 0 && short > lim.ImageShort {
		px = min(px, max(m.Width, m.Height)*lim.ImageShort/short)
	}
	return px
}

func needsConvert(m *Media, lim social.Limits) bool {
	if m.Mime == "image/gif" && (len(lim.ImageTypes) == 0 || slices.Contains(lim.ImageTypes, m.Mime)) {
		return false // converting would drop the animation
	}
	return len(lim.ImageTypes) > 0 && !slices.Contains(lim.ImageTypes, m.Mime) ||
		lim.ImageBytes > 0 && m.Size > lim.ImageBytes ||
		lim.ImagePixels > 0 && max(m.Width, m.Height) > longest(m, lim)
}

// UploadLink lets a person send files to an agent that cannot read their disk.
func (a *App) UploadLink(ctx context.Context) (*UploadTicket, error) {
	token, until := store.Secret(), a.Now().Add(24*time.Hour)
	_, err := a.DB.W.ExecContext(ctx, "INSERT INTO upload_links (hash, owner, expires_at) VALUES (?, ?, ?)", store.Hash(token), owner(ctx), store.MS(until))
	return &UploadTicket{Token: token, URL: a.URL + "/u/" + token, Expires: until, Media: []Media{}}, err
}

// UploadTicket is an upload link and what arrived through it.
type UploadTicket struct {
	Token   string    `json:"token" doc:"Ask for it again with this token to see what was uploaded."`
	URL     string    `json:"url" doc:"A person opens this page and drops files on it."`
	Expires time.Time `json:"expiresAt"`
	Media   []Media   `json:"media" doc:"Files uploaded so far. Use their ids in a post."`
}

// UploadStatus returns what was uploaded through a link.
func (a *App) UploadStatus(ctx context.Context, token string) (*UploadTicket, error) {
	var list string
	var until int64
	err := a.DB.R.QueryRowContext(ctx, "SELECT media, expires_at FROM upload_links WHERE hash = ? AND expires_at > ?", store.Hash(token), a.now()).Scan(&list, &until)
	if err != nil {
		return nil, &Error{Status: 410, Code: "expired", Message: "This upload link does not work any more.", Fix: "Create a new one."}
	}
	t := &UploadTicket{Token: token, URL: a.URL + "/u/" + token, Expires: store.Time(until), Media: []Media{}}
	var ids []string
	store.Into(list, &ids)
	for _, id := range ids { // the link itself is the permission
		if m, err := a.GetMedia(As(ctx, system), id); err == nil {
			t.Media = append(t.Media, *m)
		}
	}
	return t, nil
}

// AddByLink stores a file sent through an upload link.
func (a *App) AddByLink(ctx context.Context, token, name string, r io.Reader) (*Media, error) {
	if _, err := a.UploadStatus(ctx, token); err != nil {
		return nil, err
	}
	x := &Actor{Kind: "guest", Name: "Upload link", Role: "write"}
	_ = a.DB.R.QueryRowContext(ctx, "SELECT owner FROM upload_links WHERE hash = ?", store.Hash(token)).Scan(&x.ID)
	if x.ID != "" {
		x.Profiles = []string{"none"}
	}
	m, err := a.AddMedia(As(ctx, x), name, r)
	if err != nil {
		return nil, err
	}
	return m, a.DB.Tx(ctx, func(tx *sql.Tx) error {
		var list string
		if err := tx.QueryRow("SELECT media FROM upload_links WHERE hash = ?", store.Hash(token)).Scan(&list); err != nil {
			return err
		}
		var ids []string
		store.Into(list, &ids)
		_, err := tx.Exec("UPDATE upload_links SET media = ? WHERE hash = ?", store.JSON(append(ids, m.ID)), store.Hash(token))
		return err
	})
}
