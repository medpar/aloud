package social

import (
	"regexp"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/rivo/uniseg"
)

// Text units for Limits.TextUnit: how each network counts characters.
const (
	UTF16     = "utf16"     // JavaScript length: Instagram, Facebook, LinkedIn, TikTok
	Runes     = "runes"     // Unicode code points: YouTube, Telegram, Slack
	Graphemes = "graphemes" // what a person sees as one character: Bluesky
	Bytes     = "bytes"     // UTF-8 bytes
	XWeighted = "x"         // X: links count 23, CJK and emoji count 2
	Mastodon  = "mastodon"  // code points, links count 23, remote mentions drop the server
)

// URLPattern finds web links in text.
var URLPattern = regexp.MustCompile(`https?://[^\s<>"']+`)

// remoteMention matches @user@server on Mastodon.
var remoteMention = regexp.MustCompile(`(@[\w.-]+)@[\w.-]+\.\w+`)

// Count measures text the way a network does.
func Count(s, unit string) int {
	switch unit {
	case Runes:
		return utf8.RuneCountInString(s)
	case Bytes:
		return len(s)
	case Graphemes:
		return uniseg.GraphemeClusterCount(s)
	case XWeighted:
		return countX(s)
	case Mastodon:
		n := 0
		s = URLPattern.ReplaceAllStringFunc(s, func(string) string { n += 23; return "" })
		return n + utf8.RuneCountInString(remoteMention.ReplaceAllString(s, "$1"))
	default:
		n := 0
		for _, r := range s {
			n += max(utf16.RuneLen(r), 1)
		}
		return n
	}
}

// countX follows twitter-text v3: weights are out of 100 with a default of
// 200, ranges below weigh 100, an emoji sequence weighs 200, a URL 23 units.
func countX(s string) int {
	total := 0
	s = URLPattern.ReplaceAllStringFunc(s, func(string) string { total += 2300; return "" })
	g := uniseg.NewGraphemes(s)
	for g.Next() {
		rs := g.Runes()
		if isEmoji(rs) {
			total += 200
			continue
		}
		for _, r := range rs {
			if r <= 0x10FF || (r >= 0x2000 && r <= 0x200D) || (r >= 0x2010 && r <= 0x201F) || (r >= 0x2032 && r <= 0x2037) {
				total += 100
			} else {
				total += 200
			}
		}
	}
	return total / 100
}

func isEmoji(rs []rune) bool {
	for _, r := range rs {
		if r == 0xFE0F || r == 0x20E3 || (r >= 0x1F000 && r <= 0x1FAFF) || (r >= 0x2600 && r <= 0x27BF) {
			return true
		}
	}
	return false
}

// HasLink reports whether text contains a web link.
func HasLink(s string) bool { return URLPattern.MatchString(s) }

// Truncate shortens s to at most n runes and adds an ellipsis when it cuts.
func Truncate(s string, n int) string {
	s = strings.TrimSpace(s)
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return strings.TrimSpace(string([]rune(s)[:n-1])) + "…"
}

// Hashtags returns the hashtags in s without the leading #.
func Hashtags(s string) []string {
	var out []string
	for _, m := range hashtag.FindAllStringSubmatch(s, -1) {
		out = append(out, m[1])
	}
	return out
}

var hashtag = regexp.MustCompile(`(?:^|\s)#([\p{L}\p{N}_]+)`)

// Dollars writes a price the short way: $0.20, $0.015.
func Dollars(v float64) string {
	return "$" + strings.TrimSuffix(strconv.FormatFloat(v, 'f', 3, 64), "0")
}
