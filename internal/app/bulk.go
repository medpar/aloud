package app

import (
	"context"
	"encoding/csv"
	"errors"
	"io"
	"strings"

	"github.com/medpar/vocero/internal/social"
)

// BulkInput creates many posts at once.
type BulkInput struct {
	Posts  []PostInput `json:"posts" doc:"Up to 200 posts."`
	DryRun bool        `json:"dryRun,omitempty" doc:"Check them all without saving."`
}

// BulkResult is what happened to one of the posts.
type BulkResult struct {
	Index int    `json:"index" doc:"Position in the request, from 0."`
	Post  *Post  `json:"post,omitempty"`
	Error *Error `json:"error,omitempty"`
}

// CreatePosts creates each post on its own, so one bad post does not stop the others.
func (a *App) CreatePosts(ctx context.Context, in BulkInput) ([]BulkResult, error) {
	if len(in.Posts) == 0 || len(in.Posts) > 200 {
		return nil, bad("posts", "Send 1 to 200 posts at a time.")
	}
	out := make([]BulkResult, len(in.Posts))
	for i, p := range in.Posts {
		if in.DryRun {
			p.DryRun = true
		}
		out[i].Index = i
		post, err := a.CreatePost(ctx, p)
		if err != nil {
			var e *Error
			if !errors.As(err, &e) {
				a.Log.Error("creating a post", "err", err)
				e = &Error{Code: "internal", Message: "Something went wrong with this post."}
			}
			out[i].Error = e
			continue
		}
		out[i].Post = post
	}
	return out, nil
}

// ReadCSV turns a spreadsheet into posts. Columns: text, to, at, media, tags,
// firstComment, title. Lists inside a cell are separated by spaces or commas.
func ReadCSV(r io.Reader) ([]PostInput, error) {
	c := csv.NewReader(io.LimitReader(r, 8<<20))
	c.FieldsPerRecord = -1
	c.TrimLeadingSpace = true
	rows, err := c.ReadAll()
	if err != nil {
		return nil, bad("file", "This file is not valid CSV: %v.", err)
	}
	if len(rows) < 2 {
		return nil, bad("file", "The file needs a row of column names and at least one post.")
	}
	column := map[string]int{}
	for i, name := range rows[0] {
		name = strings.ToLower(strings.TrimSpace(strings.TrimPrefix(name, "\ufeff")))
		column[strings.NewReplacer(" ", "", "_", "", "-", "").Replace(name)] = i
	}
	if _, ok := column["text"]; !ok {
		return nil, bad("file", "The first row must name the columns, and one of them must be text.").with("Use: text, to, at, media, tags, firstComment, title.")
	}
	split := func(s string) *Strings {
		list := Strings(strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == ' ' || r == '\n' || r == ';' }))
		return &list
	}
	var out []PostInput
	for _, row := range rows[1:] {
		get := func(name string) string {
			if i, ok := column[name]; ok && i < len(row) {
				return strings.TrimSpace(row[i])
			}
			return ""
		}
		text, at := get("text"), get("at")
		if text == "" && get("media") == "" {
			continue
		}
		in := PostInput{Text: &text, To: split(get("to")), At: &at, Media: split(get("media"))}
		if v := get("tags"); v != "" {
			in.Tags = split(v)
		}
		if v := get("firstcomment"); v != "" {
			in.FirstComment = &v
		}
		if v := get("title"); v != "" {
			options := map[string]social.Options{}
			for _, info := range social.All() {
				for _, f := range info.Options {
					if f.Key == "title" {
						options[info.ID] = social.Options{"title": v}
					}
				}
			}
			in.Options = &options
		}
		out = append(out, in)
	}
	if len(out) == 0 {
		return nil, bad("file", "No row has text or media.")
	}
	return out, nil
}
