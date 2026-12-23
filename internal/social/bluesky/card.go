package bluesky

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"html"
	"image"
	_ "image/gif" // preview images come in any of these formats
	"image/jpeg"
	_ "image/png"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/medpar/vocero/internal/social"
)

const (
	maxPage   = 2 << 20  // HTML read while looking for the preview tags
	maxPicked = 10 << 20 // preview image download
	maxThumb  = 1_000_000
)

type external struct {
	URI         string `json:"uri"`
	Title       string `json:"title"`
	Description string `json:"description"`
	Thumb       any    `json:"thumb,omitempty"`
}

// pages downloads the web pages people link to. Anyone who can write a post
// chooses the address, so it refuses to connect to anything but public hosts.
// The check runs on the address actually dialled, after DNS and on every
// redirect. It never uses the proxy from the environment, because then the
// proxy would do the dialling and the check would see only the proxy.
var pages = &http.Client{
	Timeout: 10 * time.Second,
	Transport: &http.Transport{
		DialContext:           (&net.Dialer{Timeout: 5 * time.Second, Control: publicOnly}).DialContext,
		TLSHandshakeTimeout:   5 * time.Second,
		ResponseHeaderTimeout: 8 * time.Second,
		DisableKeepAlives:     true,
	},
	CheckRedirect: func(r *http.Request, via []*http.Request) error {
		if len(via) > 5 {
			return errors.New("too many redirects")
		}
		return checkURL(r.URL)
	},
}

func checkURL(u *url.URL) error {
	if u.Scheme != "https" && u.Scheme != "http" {
		return errors.New("not a web address")
	}
	if p := u.Port(); p != "" && p != "80" && p != "443" {
		return errors.New("unusual port")
	}
	return nil
}

func publicOnly(_, address string, _ syscall.RawConn) error {
	ap, err := netip.ParseAddrPort(address)
	if err != nil || !isPublic(ap.Addr()) {
		return fmt.Errorf("%s is not a public address", address)
	}
	return nil
}

// reserved ranges that Go's own predicates count as ordinary unicast.
var reserved = func() (out []netip.Prefix) {
	for _, s := range []string{
		"0.0.0.0/8", "100.64.0.0/10", "192.0.0.0/24", "192.0.2.0/24", "198.18.0.0/15", "198.51.100.0/24",
		"203.0.113.0/24", "240.0.0.0/4", "64:ff9b::/96", "64:ff9b:1::/48", "100::/64", "2001:db8::/32", "2002::/16",
	} {
		out = append(out, netip.MustParsePrefix(s))
	}
	return
}()

func isPublic(ip netip.Addr) bool {
	ip = ip.Unmap()
	if !ip.IsGlobalUnicast() || ip.IsPrivate() {
		return false
	}
	for _, p := range reserved {
		if p.Contains(ip) {
			return false
		}
	}
	return true
}

func download(ctx context.Context, raw string, limit int64) (body []byte, final *url.URL, err error) {
	u, err := url.Parse(raw)
	if err != nil {
		return nil, nil, err
	}
	if err := checkURL(u); err != nil {
		return nil, nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, raw, nil)
	if err != nil {
		return nil, nil, err
	}
	req.Header.Set("User-Agent", social.UserAgent)
	req.Header.Set("Accept", "text/html,image/*;q=0.9,*/*;q=0.1")
	res, err := pages.Do(req)
	if err != nil {
		return nil, nil, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, nil, fmt.Errorf("status %d", res.StatusCode)
	}
	body, err = io.ReadAll(io.LimitReader(res.Body, limit))
	return body, res.Request.URL, err
}

// card builds the preview of a web page from its OpenGraph tags. thumb is nil
// when the page has no usable image.
func card(ctx context.Context, link string) (*external, []byte, error) {
	page, final, err := download(ctx, link, maxPage)
	if err != nil {
		return nil, nil, err
	}
	tags := metaTags(page)
	c := &external{
		URI:         link,
		Title:       first(tags["og:title"], tags["twitter:title"], tags["title"]),
		Description: first(tags["og:description"], tags["twitter:description"], tags["description"]),
	}
	if c.Title == "" {
		return nil, nil, errors.New("the page has no title")
	}
	c.Title, c.Description = social.Truncate(c.Title, 300), social.Truncate(c.Description, 1000)
	img := first(tags["og:image"], tags["og:image:url"], tags["twitter:image"])
	if img == "" {
		return c, nil, nil
	}
	at, err := final.Parse(img)
	if err != nil {
		return c, nil, nil
	}
	pic, _, err := download(ctx, at.String(), maxPicked)
	if err != nil {
		return c, nil, nil
	}
	return c, fitThumb(pic), nil
}

// fitThumb recompresses pictures over the 1 MB a card allows. It returns nil
// for anything that is not a picture.
func fitThumb(b []byte) []byte {
	if !strings.HasPrefix(http.DetectContentType(b), "image/") {
		return nil
	}
	if len(b) <= maxThumb {
		return b
	}
	if c, _, err := image.DecodeConfig(bytes.NewReader(b)); err != nil || c.Width*c.Height > 16_000_000 {
		return nil
	}
	img, _, err := image.Decode(bytes.NewReader(b))
	if err != nil {
		return nil
	}
	var out bytes.Buffer
	if jpeg.Encode(&out, img, &jpeg.Options{Quality: 80}) != nil || out.Len() > maxThumb {
		return nil
	}
	return out.Bytes()
}

var (
	metaPattern  = regexp.MustCompile(`(?is)<meta\s[^>]*>`)
	attrPattern  = regexp.MustCompile(`(?is)([\w:-]+)\s*=\s*("[^"]*"|'[^']*'|[^\s"'>]+)`)
	titlePattern = regexp.MustCompile(`(?is)<title[^>]*>(.*?)</title>`)
)

// metaTags reads <meta property|name content> pairs and the title. The first
// value of each name wins.
func metaTags(page []byte) map[string]string {
	tags := map[string]string{}
	set := func(k, v string) {
		v = strings.Join(strings.Fields(html.UnescapeString(strings.ToValidUTF8(v, ""))), " ")
		if k != "" && v != "" && tags[k] == "" {
			tags[k] = v
		}
	}
	for _, m := range metaPattern.FindAll(page, -1) {
		at := map[string]string{}
		for _, kv := range attrPattern.FindAllSubmatch(m, -1) {
			at[strings.ToLower(string(kv[1]))] = strings.Trim(string(kv[2]), `"'`)
		}
		set(strings.ToLower(first(at["property"], at["name"])), at["content"])
	}
	if m := titlePattern.FindSubmatch(page); m != nil {
		set("title", string(m[1]))
	}
	return tags
}

func first(s ...string) string {
	for _, v := range s {
		if v != "" {
			return v
		}
	}
	return ""
}
