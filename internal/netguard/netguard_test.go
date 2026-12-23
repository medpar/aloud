package netguard

import (
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
)

func TestPrivateAddressesAreRefused(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte("secret")) }))
	defer s.Close()
	for _, u := range []string{s.URL, strings.Replace(s.URL, "127.0.0.1", "localhost", 1), "http://169.254.169.254/latest", "http://[::1]/", "http://10.0.0.1/"} {
		if _, err := Client(true).Get(u); err == nil || !strings.Contains(err.Error(), "private network") {
			t.Errorf("%s: %v", u, err)
		}
	}
	AllowPrivate.Store(true)
	defer AllowPrivate.Store(false)
	res, err := Client(true).Get(s.URL)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if !blocked(netip.MustParseAddr("169.254.169.254")) {
		t.Error("metadata addresses must stay blocked")
	}
	AllowPrivate.Store(false)
	if !blocked(netip.MustParseAddr("::ffff:10.1.1.1")) {
		t.Error("mapped addresses must be blocked")
	}
}
