// Package netguard keeps requests to addresses that people type in away from
// the server's own network. The check runs on the address being dialled, after
// DNS, so a public name that points to a private address is refused too.
package netguard

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"sync/atomic"
	"syscall"
	"time"
)

// AllowPrivate lets requests reach loopback and private addresses, for people
// who run other tools next to Vocero. VOCERO_PRIVATE_URLS turns it on.
var AllowPrivate atomic.Bool

var errPrivate = errors.New("this address is on a private network, and Vocero only goes there when VOCERO_PRIVATE_URLS=1 is set")

var shared = netip.MustParsePrefix("100.64.0.0/10")

func blocked(ip netip.Addr) bool {
	ip = ip.Unmap()
	if ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsMulticast() || ip.IsUnspecified() {
		return true // never: cloud metadata services live here
	}
	return !AllowPrivate.Load() && (ip.IsLoopback() || ip.IsPrivate() || shared.Contains(ip))
}

// Client returns an HTTP client for addresses that people type in. It follows
// a few redirects when follow is set, and returns the redirect otherwise.
func Client(follow bool) *http.Client {
	return &http.Client{
		Transport: Transport(&http.Transport{Proxy: http.ProxyFromEnvironment, TLSHandshakeTimeout: 15 * time.Second, ResponseHeaderTimeout: 30 * time.Second, DisableKeepAlives: true}),
		CheckRedirect: func(r *http.Request, via []*http.Request) error {
			switch {
			case !follow:
				return http.ErrUseLastResponse
			case len(via) > 5:
				return errors.New("too many redirects")
			case r.URL.Scheme != "https" && r.URL.Scheme != "http":
				return errors.New("redirected to an unsupported address")
			}
			return nil
		}}
}

// Transport adds the check to t.
func Transport(t *http.Transport) http.RoundTripper {
	open := t.Clone() // through a proxy, which may well be on the private network
	open.DialContext = (&net.Dialer{Timeout: 15 * time.Second}).DialContext
	t.Proxy = nil
	t.DialContext = (&net.Dialer{Timeout: 15 * time.Second, Control: func(_, address string, _ syscall.RawConn) error {
		if ap, err := netip.ParseAddrPort(address); err != nil || blocked(ap.Addr()) {
			return errPrivate
		}
		return nil
	}}).DialContext
	return guard{direct: t, proxied: open}
}

type guard struct{ direct, proxied *http.Transport }

func (g guard) RoundTrip(r *http.Request) (*http.Response, error) {
	host := r.URL.Hostname()
	ip, notIP := netip.ParseAddr(host)
	if notIP == nil && blocked(ip) {
		return nil, errPrivate
	}
	if g.proxied.Proxy == nil {
		return g.direct.RoundTrip(r)
	}
	if via, err := g.proxied.Proxy(r); err != nil || via == nil {
		return g.direct.RoundTrip(r)
	}
	if notIP == nil {
		return g.proxied.RoundTrip(r)
	}
	// The proxy resolves the name, so check it here first.
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	// A failed lookup is left to the proxy, which reports it clearly.
	ips, _ := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
	for _, ip := range ips {
		if blocked(ip) {
			return nil, errPrivate
		}
	}
	return g.proxied.RoundTrip(r)
}
