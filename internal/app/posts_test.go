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
