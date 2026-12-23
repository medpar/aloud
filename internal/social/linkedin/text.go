package linkedin

import (
	"regexp"
	"strings"

	"github.com/medpar/vocero/internal/social"
)

// LinkedIn reads post text in its "little" format, where many ordinary
// characters are markup. One that is not escaped cuts the post short.

var (
	reserved = regexp.MustCompile(`[|{}@\[\]()<>#\\*_~]`)
	// A mention is written as LinkedIn wants it; everything else is escaped.
	// A hashtag needs a letter, and a # inside a word or a link is not one.
	markup   = regexp.MustCompile(`@\[([^\]]+)\]\((urn:li:(?:organization|person):[\w-]+)\)|(^|[\s(])#([\p{L}\p{N}_]*\p{L}[\p{L}\p{N}_]*)`)
	template = regexp.MustCompile(`\{hashtag\|\\?([#＃])\|([^}]*)\}|@\[((?:\\.|[^\]\\])*)\]\(urn:li:[^)]*\)`)
	escaped  = regexp.MustCompile(`\\([|{}@\[\]()<>#\\*_~])`)
)

func escape(s string) string { return reserved.ReplaceAllString(s, `\$0`) }

// format turns plain text into little text.
func format(s string) string {
	var b strings.Builder
	at := 0
	for _, m := range markup.FindAllStringSubmatchIndex(s, -1) {
		b.WriteString(escape(s[at:m[0]]))
		if m[2] >= 0 {
			b.WriteString("@[" + escape(s[m[2]:m[3]]) + "](" + s[m[4]:m[5]] + ")")
		} else {
			b.WriteString(escape(s[m[6]:m[7]]) + `{hashtag|\#|` + escape(s[m[8]:m[9]]) + "}")
		}
		at = m[1]
	}
	b.WriteString(escape(s[at:]))
	return b.String()
}

// message writes a comment. Comments are plain text, and their mentions go in a
// list of positions.
func message(s string) map[string]any {
	var b strings.Builder
	var attributes []any
	at := 0
	for _, m := range markup.FindAllStringSubmatchIndex(s, -1) {
		if m[2] < 0 {
			continue // hashtags need nothing here
		}
		b.WriteString(s[at:m[0]])
		name, urn := s[m[2]:m[3]], s[m[4]:m[5]]
		kind := strings.Split(urn, ":")[2]
		attributes = append(attributes, map[string]any{"start": social.Count(b.String(), social.UTF16), "length": social.Count(name, social.UTF16),
			"value": map[string]any{kind: map[string]string{kind: urn}}})
		b.WriteString(name)
		at = m[1]
	}
	b.WriteString(s[at:])
	out := map[string]any{"text": b.String()}
	if attributes != nil {
		out["attributes"] = attributes
	}
	return out
}

// plain turns little text back into what people read.
func plain(s string) string {
	s = template.ReplaceAllStringFunc(s, func(t string) string {
		m := template.FindStringSubmatch(t)
		if m[1] != "" {
			return m[1] + m[2]
		}
		return "@" + m[3]
	})
	return escaped.ReplaceAllString(s, "$1")
}
