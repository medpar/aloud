package bluesky

import (
	"context"
	"regexp"
	"sort"
	"strings"
	"unicode"

	"github.com/medpar/vocero/internal/social"
)

// facet marks a range of the text as a link, mention or hashtag. Offsets count
// UTF-8 bytes, which is also how Go indexes strings.
type facet struct {
	Index    byteSlice           `json:"index"`
	Features []map[string]string `json:"features"`
}

type byteSlice struct {
	Start int `json:"byteStart"`
	End   int `json:"byteEnd"`
}

var (
	mentionPattern = regexp.MustCompile(`(?:^|[\s(])(@(?:[a-zA-Z0-9](?:[a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?\.)+[a-zA-Z](?:[a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?)`)
	tagPattern     = regexp.MustCompile(`(?:^|\s)([#＃][^\s#＃]+)`)
)

func newFacet(start, end int, kind, key, value string) facet {
	return facet{byteSlice{start, end}, []map[string]string{{"$type": "app.bsky.richtext.facet#" + kind, key: value}}}
}

// facets finds what should be clickable in text. A mention of a handle that
// does not exist stays plain text.
func facets(ctx context.Context, a *social.Account, text string) ([]facet, error) {
	var out []facet
	for _, l := range links(text) {
		out = append(out, newFacet(l.Start, l.End, "link", "uri", text[l.Start:l.End]))
	}
	for _, m := range mentionPattern.FindAllStringSubmatchIndex(text, -1) {
		did, err := resolveHandle(ctx, a.Meta["pds"], a.Token.Access, text[m[2]+1:m[3]])
		if err != nil {
			if social.KindOf(err) == social.Invalid {
				continue
			}
			return nil, err
		}
		out = append(out, newFacet(m[2], m[3], "mention", "did", did))
	}
	for _, m := range tagPattern.FindAllStringSubmatchIndex(text, -1) {
		full := strings.TrimRightFunc(text[m[2]:m[3]], unicode.IsPunct)
		tag := strings.TrimLeft(full, "#＃")
		if strings.IndexFunc(tag, func(r rune) bool { return !unicode.IsDigit(r) && !unicode.IsPunct(r) }) < 0 || social.Count(tag, social.Graphemes) > 64 {
			continue // "#1" is a number, not a hashtag
		}
		out = append(out, newFacet(m[2], m[2]+len(full), "tag", "tag", tag))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Index.Start < out[j].Index.Start })
	kept := out[:0]
	end := 0
	for _, f := range out { // facets may not overlap
		if f.Index.Start >= end {
			kept, end = append(kept, f), f.Index.End
		}
	}
	return kept, nil
}

// links returns where the web links are, without the punctuation that ends the
// sentence around them.
func links(text string) []byteSlice {
	var out []byteSlice
	for _, m := range social.URLPattern.FindAllStringIndex(text, -1) {
		u := strings.TrimRight(text[m[0]:m[1]], ".,;:!?…")
		if strings.HasSuffix(u, ")") && !strings.Contains(u, "(") {
			u = strings.TrimRight(strings.TrimSuffix(u, ")"), ".,;:!?…")
		}
		out = append(out, byteSlice{m[0], m[0] + len(u)})
	}
	return out
}
