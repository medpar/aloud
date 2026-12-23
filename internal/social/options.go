package social

import (
	"encoding/json"
	"strconv"
	"strings"
)

// Options are the per-post settings of one network. Values come from JSON, so
// the getters accept what JSON and form inputs produce.
type Options map[string]any

// Str returns a string option, or def when it is absent or empty.
func (o Options) Str(key, def string) string {
	switch v := o[key].(type) {
	case string:
		if v != "" {
			return v
		}
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64)
	case bool:
		return strconv.FormatBool(v)
	}
	return def
}

// Bool returns a boolean option, or def when it is absent.
func (o Options) Bool(key string, def bool) bool {
	switch v := o[key].(type) {
	case bool:
		return v
	case string:
		if b, err := strconv.ParseBool(v); err == nil {
			return b
		}
	}
	return def
}

// Num returns a numeric option, or def when it is absent.
func (o Options) Num(key string, def float64) float64 {
	switch v := o[key].(type) {
	case float64:
		return v
	case int:
		return float64(v)
	case string:
		if f, err := strconv.ParseFloat(strings.TrimSpace(v), 64); err == nil {
			return f
		}
	}
	return def
}

// Strs returns a list option. A string is split on commas.
func (o Options) Strs(key string) []string {
	var out []string
	add := func(s string) {
		if s = strings.TrimSpace(s); s != "" {
			out = append(out, s)
		}
	}
	switch v := o[key].(type) {
	case []any:
		for _, x := range v {
			if s, ok := x.(string); ok {
				add(s)
			}
		}
	case []string:
		for _, s := range v {
			add(s)
		}
	case string:
		for _, s := range strings.Split(v, ",") {
			add(s)
		}
	}
	return out
}

// Decode copies a structured option into out.
func (o Options) Decode(key string, out any) error {
	b, err := json.Marshal(o[key])
	if err != nil {
		return err
	}
	return json.Unmarshal(b, out)
}
