// Package netguard fetches user-supplied URLs without letting them reach the
// server's own network. The check runs on the address being dialled, after
// DNS, so a public name that points to a private address is refused too.
package netguard

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"os"
	"syscall"
	"time"
)

var errPrivate = errors.New("this address is on a private network")

var shared = netip.MustParsePrefix("100.64.0.0/10")

func blocked(ip netip.Addr, private bool) bool {
	ip = ip.Unmap()
	if ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsMulticast() || ip.IsUnspecified() {
		return true // never: cloud metadata services live here
	}
	return !private && (ip.IsLoopback() || ip.IsPrivate() || shared.Contains(ip))
}

// Client returns an HTTP client for URLs that people type in. private allows
// loopback and private addresses.
func Client(private bool) *http.Client {
	d := &net.Dialer{Timeout: 15 * time.Second, Control: func(_, address string, _ syscall.RawConn) error {
		ap, err := netip.ParseAddrPort(address)
		if err != nil || blocked(ap.Addr(), private) {
			return errPrivate
		}
		return nil
	}}
	t := &http.Transport{DialContext: d.DialContext, TLSHandshakeTimeout: 15 * time.Second, ResponseHeaderTimeout: 30 * time.Second, DisableKeepAlives: true}
	if os.Getenv("HTTPS_PROXY") != "" || os.Getenv("https_proxy") != "" {
		// Behind a proxy the proxy resolves names, so check them here first.
		t.Proxy = http.ProxyFromEnvironment
		t.DialContext = (&net.Dialer{Timeout: 15 * time.Second}).DialContext
	}
	c := &http.Client{Transport: check{t, private}, CheckRedirect: func(r *http.Request, via []*http.Request) error {
		if len(via) > 5 {
			return errors.New("too many redirects")
		}
		if r.URL.Scheme != "https" && r.URL.Scheme != "http" {
			return errors.New("redirected to an unsupported address")
		}
		return nil
	}}
	return c
}

// check resolves the host before the request, which covers proxied requests.
type check struct {
	next    http.RoundTripper
	private bool
}

func (c check) RoundTrip(r *http.Request) (*http.Response, error) {
	host := r.URL.Hostname()
	if ip, err := netip.ParseAddr(host); err == nil {
		if blocked(ip, c.private) {
			return nil, errPrivate
		}
		return c.next.RoundTrip(r)
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	// A failed lookup is left to the dialer, which reports it clearly.
	ips, _ := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
	for _, ip := range ips {
		if blocked(ip, c.private) {
			return nil, errPrivate
		}
	}
	return c.next.RoundTrip(r)
}
