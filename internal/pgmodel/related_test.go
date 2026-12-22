package pgmodel

import (
	"testing"

	"github.com/Aycan214/stablgo/internal/catalog"
)

// Locks on other tables that the documentation doesn't name, measured on
// PostgreSQL 12 to 18 (postgres_test.go). This test needs no server.
func TestLocksOnRelatedTables(t *testing.T) {
	base := parse(t, liveSchema)
	for _, c := range []struct {
		sql, object string
		lock        Mode
		work        Work
	}{
		{"DROP TABLE lines", "public.orders", AccessExclusive, Instant},         // its foreign key's triggers
		{"DROP TABLE orders CASCADE", "public.lines", AccessExclusive, Instant}, // the foreign key that goes
		{"ALTER TABLE orders DROP COLUMN user_id", "public.users", AccessExclusive, Instant},
		{"TRUNCATE orders CASCADE", "public.lines", AccessExclusive, Instant},
		{"CREATE TABLE x PARTITION OF logs FOR VALUES FROM ('2026-05-01') TO ('2026-06-01')", "public.logs_rest", AccessExclusive, Scan},
		{"DROP TABLE logs_1", "public.logs_rest", AccessExclusive, Instant},
		{"ALTER TABLE logs DETACH PARTITION logs_1", "public.logs_rest", AccessExclusive, Instant},
		{"ALTER TABLE logs ATTACH PARTITION logs_3 FOR VALUES FROM ('2026-03-01') TO ('2026-04-01')", "public.logs_rest", AccessExclusive, Scan},
		{"ALTER INDEX orders_status_idx SET (fillfactor = 70)", "public.orders_status_idx", ShareUpdateExclusive, Instant},
	} {
		cat := catalog.New()
		for _, s := range base.Statements {
			cat.Apply(s.Node, "0.sql")
		}
		found := false
		for _, a := range Actions(parse(t, c.sql).Statements[0], cat, 17) {
			for _, e := range a.Effects {
				if e.Object == c.object {
					found = true
					if e.Lock != c.lock || e.Work != c.work {
						t.Errorf("%s\n  %s: %s, %s; want %s, %s", c.sql, c.object, e.Lock, e.Work, c.lock, c.work)
					}
				}
			}
		}
		if !found {
			t.Errorf("%s: nothing about %s", c.sql, c.object)
		}
	}
	// Before PostgreSQL 14 DETACH PARTITION takes a weaker lock on the partition.
	cat := catalog.New()
	for _, s := range base.Statements {
		cat.Apply(s.Node, "0.sql")
	}
	for _, a := range Actions(parse(t, "ALTER TABLE logs DETACH PARTITION logs_1").Statements[0], cat, 13) {
		for _, e := range a.Effects {
			if e.Object == "public.logs_1" && e.Lock != ShareUpdateExclusive {
				t.Errorf("PostgreSQL 13: logs_1 gets %s", e.Lock)
			}
		}
	}
}
