package analyze

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/Aycan214/stablgo/internal/scanner"
	"github.com/Aycan214/stablgo/internal/sources"
	"github.com/Aycan214/stablgo/internal/stats"
)

func withStats(t *testing.T, s *stats.Stats, sql string) *scanner.Report {
	t.Helper()
	rep, err := Run(context.Background(), sources.Set{Files: []sources.File{{Path: "0.sql", Abs: "0.sql", SQL: base}, {Path: "1.sql", Abs: "1.sql", SQL: sql}}},
		Options{Base: "main", Changed: map[string]bool{"1.sql": true}, Stats: s, Now: time.Date(2026, 12, 22, 0, 0, 0, 0, time.UTC)})
	if err != nil {
		t.Fatal(err)
	}
	return rep
}

func TestSizeChangesSeverity(t *testing.T) {
	const index, rewrite, queue, drop = "CREATE INDEX i ON users (age)", "ALTER TABLE users ALTER COLUMN age TYPE bigint", "ALTER TABLE users ADD COLUMN x int", "ALTER TABLE users DROP COLUMN bio"
	captured := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		sql, rule string
		rows      int64
		bytes     int64
		want      scanner.Severity
	}{
		{index, "lock.index-not-concurrent", 500, 0, scanner.SeverityLow},
		{index, "lock.index-not-concurrent", 50_000, 0, scanner.SeverityHigh},
		{index, "lock.index-not-concurrent", 5_000_000, 0, scanner.SeverityCritical},
		{rewrite, "lock.type-change-rewrite", 500, 0, scanner.SeverityLow},
		{rewrite, "lock.type-change-rewrite", 500, 6 << 30, scanner.SeverityCritical},
		{queue, "lock.missing-lock-timeout", 5, 0, scanner.SeverityMedium}, // the queue doesn't care
		{queue, "lock.missing-lock-timeout", 5e8, 0, scanner.SeverityMedium},
		{drop, "data.drop-column", 5, 0, scanner.SeverityHigh}, // lost is lost
		{"UPDATE users SET bio = 'x'", "data.unbounded-dml", 5, 0, scanner.SeverityLow},
		{"UPDATE users SET bio = 'x'", "data.unbounded-dml", 5e7, 0, scanner.SeverityHigh},
	} {
		sql := c.sql
		if c.rule != "lock.missing-lock-timeout" {
			sql = t2 + sql
		}
		rep := withStats(t, &stats.Stats{CapturedAt: captured, ServerVersion: 160004, Source: "s.json", Tables: map[string]stats.Table{
			"public.users": {Rows: c.rows, Bytes: c.bytes, WritesPerSecond: 40, NullFraction: map[string]float64{"bio": 0.75}}, "public.other": {Rows: 1e6}}}, sql)
		var f *scanner.Finding
		for i := range rep.Findings {
			if rep.Findings[i].RuleID == c.rule {
				f = &rep.Findings[i]
			}
		}
		if f == nil || f.Severity != c.want || f.Table == nil || f.Table.Rows != c.rows || !strings.Contains(f.Evidence, "rows") {
			t.Errorf("%s with %d rows: %+v, want %s", c.sql, c.rows, f, c.want)
		}
		if rep.Postgres.TargetVersion != "16" || rep.Postgres.Source != "s.json" || len(rep.Notes) != 0 {
			t.Errorf("version %+v, notes %v", rep.Postgres, rep.Notes)
		}
	}
	// 4 million rows, a quarter of them filled.
	rep := withStats(t, &stats.Stats{CapturedAt: captured, Tables: map[string]stats.Table{"public.users": {Rows: 4e6, NullFraction: map[string]float64{"bio": 0.75}}}}, t2+drop)
	if len(rep.Findings) != 1 || !strings.Contains(rep.Findings[0].Evidence, "≈ 1M filled values") {
		t.Errorf("%+v", rep.Findings)
	}
}

// Numbers from a developer's machine must not make a migration look harmless.
func TestDevelopmentStatistics(t *testing.T) {
	old := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
	rep := withStats(t, &stats.Stats{CapturedAt: old, Tables: map[string]stats.Table{"public.users": {Rows: 3}}, InvalidIndexes: []string{"public.i"}}, t2+"CREATE INDEX i ON users (age)")
	if len(rep.Findings) != 1 || rep.Findings[0].Severity != scanner.SeverityHigh {
		t.Errorf("%+v", rep.Findings)
	}
	notes := strings.Join(rep.Notes, "\n")
	for _, want := range []string{"82 days old", "development database", "public.i"} {
		if !strings.Contains(notes, want) {
			t.Errorf("notes lack %q: %s", want, notes)
		}
	}
}
