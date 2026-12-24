// Package store owns the SQLite database: opening it, migrating it and
// encrypting the secrets in it. Queries live next to the code that uses them.
package store

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	_ "embed"
	"encoding/base32"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite" // pure Go, so the binary stays static
)

//go:embed schema.sql
var schema string

// DB has one writer, because SQLite has one, and a few readers.
type DB struct {
	W, R *sql.DB
	Dir  string
	seal cipher.AEAD
	root []byte
	lock *os.File
}

// Open opens or creates the database in dir. key protects tokens; when empty,
// a key is generated once and kept in dir/secret.key.
func Open(dir, key string) (*DB, error) {
	if err := os.MkdirAll(filepath.Join(dir, "media"), 0o700); err != nil {
		return nil, fmt.Errorf("cannot create the data folder: %w", err)
	}
	seal, root, err := sealer(dir, key)
	if err != nil {
		return nil, err
	}
	path := filepath.Join(dir, "aloud.db")
	// A small page cache keeps memory low; the operating system caches the rest.
	pragma := "?_pragma=busy_timeout(10000)&_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)" +
		"&_pragma=foreign_keys(ON)&_pragma=cache_size(-1024)&_pragma=temp_store(MEMORY)&_pragma=journal_size_limit(8388608)&_time_format=sqlite"
	w, err := sql.Open("sqlite", "file:"+path+pragma+"&_txlock=immediate")
	if err != nil {
		return nil, err
	}
	w.SetMaxOpenConns(1)
	r, err := sql.Open("sqlite", "file:"+path+pragma+"&_pragma=query_only(ON)")
	if err != nil {
		return nil, err
	}
	r.SetMaxOpenConns(3)
	r.SetMaxIdleConns(1)
	db := &DB{W: w, R: r, Dir: dir, seal: seal, root: root}
	if err := db.migrate(); err != nil {
		w.Close()
		r.Close()
		return nil, err
	}
	return db, nil
}

// Own makes this program the only one that works with the data folder. Two at
// once would publish everything twice. The one before may need a moment to stop.
func (d *DB) Own(ctx context.Context) error {
	f, err := os.OpenFile(filepath.Join(d.Dir, "lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	for range 40 {
		if err = lock(f); err == nil {
			d.lock = f // held until the program ends
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
	f.Close()
	return fmt.Errorf("another Aloud is using %s. Stop it first, because both would publish the same posts", d.Dir)
}

// Close checkpoints and closes the database.
func (d *DB) Close() error {
	d.R.Close()
	if d.lock != nil {
		defer d.lock.Close()
	}
	_, _ = d.W.Exec("PRAGMA wal_checkpoint(TRUNCATE)")
	return d.W.Close()
}

// migrate applies schema.sql sections in order. Each "-- version N" section
// runs once; sections are never edited after release, only added.
func (d *DB) migrate() error {
	var have int
	if err := d.W.QueryRow("PRAGMA user_version").Scan(&have); err != nil {
		return fmt.Errorf("cannot read the database: %w", err)
	}
	parts := strings.Split(schema, "-- version ")
	for _, p := range parts[1:] {
		num, body, _ := strings.Cut(p, "\n")
		var v int
		if _, err := fmt.Sscan(num, &v); err != nil {
			return fmt.Errorf("bad schema section %q", num)
		}
		if v <= have {
			continue
		}
		tx, err := d.W.Begin()
		if err != nil {
			return err
		}
		if _, err = tx.Exec(body); err == nil {
			_, err = tx.Exec(fmt.Sprintf("PRAGMA user_version = %d", v))
		}
		if err != nil {
			tx.Rollback()
			return fmt.Errorf("database update %d failed: %w", v, err)
		}
		if err := tx.Commit(); err != nil {
			return err
		}
	}
	return nil
}

// Tx runs fn in a write transaction.
func (d *DB) Tx(ctx context.Context, fn func(*sql.Tx) error) error {
	tx, err := d.W.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}

// Backup writes a consistent copy of the database to path while running.
func (d *DB) Backup(ctx context.Context, path string) error {
	if _, err := os.Stat(path); err == nil {
		return fmt.Errorf("%s already exists", path)
	}
	if _, err := d.W.ExecContext(ctx, "VACUUM INTO ?", path); err != nil {
		return err
	}
	return os.Chmod(path, 0o600)
}

// Derive returns a secret for one purpose. It is always the same for the same
// key, so it does not have to be stored.
func (d *DB) Derive(purpose string) string {
	h := hmac.New(sha256.New, d.root)
	h.Write([]byte(purpose))
	return b32.EncodeToString(h.Sum(nil)[:20])
}

func sealer(dir, key string) (cipher.AEAD, []byte, error) {
	if key == "" {
		file := filepath.Join(dir, "secret.key")
		b, err := os.ReadFile(file)
		if errors.Is(err, os.ErrNotExist) {
			if _, statErr := os.Stat(filepath.Join(dir, "aloud.db")); statErr == nil {
				return nil, nil, fmt.Errorf("%s is missing. Restore it from a backup, or set ALOUD_SECRET, because the saved accounts cannot be read without it", file)
			}
			raw := make([]byte, 32)
			if _, err := rand.Read(raw); err != nil {
				return nil, nil, err
			}
			b = []byte(hex.EncodeToString(raw))
			if err := os.WriteFile(file, b, 0o600); err != nil {
				return nil, nil, err
			}
		} else if err != nil {
			return nil, nil, err
		}
		key = strings.TrimSpace(string(b))
	}
	// The first name of this program. It is part of the keys, so saved tokens can
	// only be read while it stays.
	sum := sha256.Sum256([]byte("vocero/seal/" + key))
	block, err := aes.NewCipher(sum[:])
	if err != nil {
		return nil, nil, err
	}
	seal, err := cipher.NewGCM(block)
	root := sha256.Sum256([]byte("vocero/derive/" + key))
	return seal, root[:], err
}

// Seal encrypts v as JSON.
func (d *DB) Seal(v any) []byte {
	plain, _ := json.Marshal(v)
	nonce := make([]byte, d.seal.NonceSize())
	rand.Read(nonce)
	return d.seal.Seal(nonce, nonce, plain, nil)
}

// Unseal decrypts what Seal made.
func (d *DB) Unseal(b []byte, out any) error {
	if len(b) == 0 {
		return nil
	}
	n := d.seal.NonceSize()
	if len(b) < n {
		return errors.New("damaged secret")
	}
	plain, err := d.seal.Open(nil, b[:n], b[n:], nil)
	if err != nil {
		return errors.New("a saved secret cannot be read: the encryption key changed. Restore secret.key or ALOUD_SECRET")
	}
	return json.Unmarshal(plain, out)
}

var b32 = base32.NewEncoding("0123456789abcdefghjkmnpqrstvwxyz").WithPadding(base32.NoPadding)

var lastID struct {
	sync.Mutex
	b [12]byte
}

// ID returns a unique id such as post_01k2m3n4p5q6r7s8. Ids sort in the order
// they were made, even within the same millisecond.
func ID(prefix string) string {
	var b [12]byte
	rand.Read(b[6:])
	ms := uint64(time.Now().UnixMilli())
	for i := 5; i >= 0; i-- {
		b[i] = byte(ms)
		ms >>= 8
	}
	lastID.Lock()
	if bytes.Compare(b[:], lastID.b[:]) <= 0 {
		b = lastID.b
		// Step over a random gap, so the next id cannot be guessed.
		add := uint32(1 + rand32()>>8)
		for i := 11; i >= 0 && add > 0; i-- {
			add += uint32(b[i])
			b[i] = byte(add)
			add >>= 8
		}
	}
	lastID.b = b
	lastID.Unlock()
	return prefix + "_" + b32.EncodeToString(b[:])
}

func rand32() uint32 {
	var b [4]byte
	rand.Read(b[:])
	return binary.BigEndian.Uint32(b[:])
}

// Secret returns a random URL-safe string with 160 bits of entropy.
func Secret() string {
	b := make([]byte, 20)
	rand.Read(b)
	return b32.EncodeToString(b)
}

// Hash is for secrets that are already random, such as API keys.
func Hash(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

// MS converts a time for storage. The zero time becomes 0.
func MS(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.UnixMilli()
}

// Time reads a stored time.
func Time(ms int64) time.Time {
	if ms == 0 {
		return time.Time{}
	}
	return time.UnixMilli(ms).UTC()
}

// JSON encodes v for a text column.
func JSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil || string(b) == "null" {
		return ""
	}
	return string(b)
}

// Into decodes a text column written by JSON. Empty columns leave out alone.
func Into(s string, out any) {
	if s != "" {
		_ = json.Unmarshal([]byte(s), out)
	}
}
