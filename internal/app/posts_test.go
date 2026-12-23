package app

import (
	"strings"
	"testing"
)

// Lists stay fast because an index has the same order.
func TestPostOrderUsesIndex(t *testing.T) {
	w := newWorld(t)
	rows, err := w.DB.R.QueryContext(w.ctx, "EXPLAIN QUERY PLAN SELECT id FROM posts ORDER BY "+postTime+" DESC, id DESC LIMIT 50")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var id, parent, x int
		var plan string
		if err := rows.Scan(&id, &parent, &x, &plan); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(plan, "posts_order") {
			t.Fatalf("the list does not use the index: %s", plan)
		}
	}
}

// An agent must not read a typo in a filter as "there is nothing".
func TestUnknownFilters(t *testing.T) {
	w := newWorld(t)
	for _, q := range []PostQuery{{Status: "in_review"}, {Status: "draft,sheduled"}, {Platform: "twiter"}} {
		if _, err := w.ListPosts(w.ctx, q); err == nil || !strings.Contains(err.Error(), "There is no") {
			t.Errorf("%+v gave %v", q, err)
		}
	}
	if _, err := w.ListPosts(w.ctx, PostQuery{Status: "draft,review", Platform: "fake"}); err != nil {
		t.Error(err)
	}
	if _, err := w.ListThreads(w.ctx, ThreadQuery{Status: "closed"}); err == nil {
		t.Error("an unknown inbox status was accepted")
	}
}
