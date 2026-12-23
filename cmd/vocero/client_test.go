package main

import (
	"os"
	"path/filepath"
	"testing"
)

// A saved key must not travel to another server because of one variable.
func TestSavedKeyStaysWithItsServer(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	t.Setenv("HOME", dir)
	t.Setenv("AppData", dir)
	t.Setenv("VOCERO_URL", "")
	t.Setenv("VOCERO_KEY", "")
	if err := os.MkdirAll(filepath.Dir(configFile()), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(configFile(), []byte(`{"url":"https://mine.example","key":"saved"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, x := range []struct{ url, key, wantURL, wantKey string }{
		{"", "", "https://mine.example", "saved"},
		{"https://mine.example/", "", "https://mine.example", "saved"},
		{"https://other.example", "", "https://other.example", ""},
		{"https://other.example", "given", "https://other.example", "given"},
		{"", "given", "https://mine.example", "given"},
	} {
		t.Setenv("VOCERO_URL", x.url)
		t.Setenv("VOCERO_KEY", x.key)
		if c := load(); c.URL != x.wantURL || c.Key != x.wantKey {
			t.Errorf("with URL %q and key %q: got %q and %q", x.url, x.key, c.URL, c.Key)
		}
	}
}

func TestLineCannotControlTheTerminal(t *testing.T) {
	if got := line("hi\x1b]0;owned\x07 there\u009b2J\r\n👩‍🔧 ok", 60); got != "hi]0;owned there2J 👩‍🔧 ok" {
		t.Errorf("got %q", got)
	}
}
