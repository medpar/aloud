package store

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestOpenTwiceAndSeal(t *testing.T) {
	dir := t.TempDir()
	db, err := Open(dir, "")
	if err != nil {
		t.Fatal(err)
	}
	sealed := db.Seal(map[string]string{"access": "hunter2"})
	if strings.Contains(string(sealed), "hunter2") {
		t.Fatal("secret stored in the clear")
	}
	db.Close()

	db, err = Open(dir, "") // migrations must not run again, the key must be reused
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]string
	if err := db.Unseal(sealed, &got); err != nil || got["access"] != "hunter2" {
		t.Fatalf("got %v, %v", got, err)
	}
	db.Close()

	os.Remove(filepath.Join(dir, "secret.key"))
	if _, err := Open(dir, ""); err == nil {
		t.Fatal("a lost key must be an error, not a silent new key")
	}
}

func TestIDsSort(t *testing.T) {
	seen := map[string]bool{}
	for range 1000 {
		id := ID("post")
		if seen[id] {
			t.Fatal("duplicate id")
		}
		seen[id] = true
	}
}

func TestIDsSortInOrder(t *testing.T) {
	seen, last := map[string]bool{}, ""
	for range 20000 {
		id := ID("x")
		if id <= last || seen[id] {
			t.Fatalf("%s came after %s", id, last)
		}
		seen[id], last = true, id
	}
}
