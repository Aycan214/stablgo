package analyze

import (
	"context"
	"strings"
	"testing"

	"github.com/Aycan214/stablgo/internal/pgmodel"
	"github.com/Aycan214/stablgo/internal/pgwire"
	"github.com/Aycan214/stablgo/internal/scanner"
	"github.com/Aycan214/stablgo/internal/sources"
	"github.com/Aycan214/stablgo/internal/trace"
)

func TestTraceInTheReport(t *testing.T) {
	took := func(mode pgmodel.Mode, table string, change func(*trace.Lock)) trace.Statement {
		l := trace.Lock{Object: "public." + table, Mode: mode}
		if change != nil {
			change(&l)
		}
		return trace.Statement{Ran: true, Locks: []trace.Lock{l}}
	}
	scanned := func(l *trace.Lock) { l.Scanned = true }
	rewritten := func(l *trace.Lock) { l.Rewritten = true }
	for _, c := range []struct {
		name, sql  string
		got        trace.Statement
		rule       string
		severity   scanner.Severity
		confidence scanner.Confidence
		evidence   string
	}{
		{"a lock nobody could see", "SELECT archive_orders()", took(pgmodel.AccessExclusive, "orders", rewritten), "lock.seen-on-server", scanner.SeverityHigh, scanner.ConfidenceConfirmed,
			"PostgreSQL 17.2 took ACCESS EXCLUSIVE on public.orders and rewrote the table"},
		{"a short one", "SELECT archive_orders()", took(pgmodel.AccessExclusive, "orders", nil), "lock.seen-on-server", scanner.SeverityMedium, scanner.ConfidenceConfirmed, ""},
		{"a harmless one", "SELECT archive_orders()", took(pgmodel.RowExclusive, "orders", nil), "", 0, "", ""},
		{"what was expected", "CREATE INDEX i ON orders (user_id)", took(pgmodel.Share, "orders", scanned), "lock.index-not-concurrent", scanner.SeverityHigh, scanner.ConfidenceConfirmed, ""},
		{"no rewrite after all", "ALTER TABLE orders ALTER COLUMN total TYPE bigint", took(pgmodel.AccessExclusive, "orders", nil), "lock.type-change-rewrite", scanner.SeverityHigh, scanner.ConfidenceReview,
			"PostgreSQL 17.2 didn't rewrite the table"},
		{"an error", "ALTER TABLE orders ADD FOREIGN KEY (user_id) REFERENCES users (name)", trace.Statement{Err: &pgwire.Error{Code: "42830", Message: "there is no unique constraint"}},
			"process.fails-on-server", scanner.SeverityCritical, scanner.ConfidenceConfirmed, "PostgreSQL 17.2: there is no unique constraint (SQLSTATE 42830)"},
		{"an error of the test server", "SELECT cron.schedule('x')", trace.Statement{Err: &pgwire.Error{Code: "3F000", Message: `schema "cron" does not exist`}, Unsure: true},
			"process.fails-on-server", scanner.SeverityCritical, scanner.ConfidenceReview, ""},
		{"an error after another one", "SELECT cron.schedule('x')", trace.Statement{Err: &pgwire.Error{Code: "3F000"}, Unsure: true, Follows: true}, "", 0, "", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			set := sources.Set{Files: []sources.File{{Path: "0.sql", Abs: "0.sql", SQL: base}, {Path: "1.sql", Abs: "1.sql", SQL: c.sql}}}
			rep, err := Run(context.Background(), set, Options{Base: "main", Changed: map[string]bool{"1.sql": true},
				Trace: &trace.Result{Server: "postgres:17-alpine", Version: "17.2", Major: 17, Files: map[string][]trace.Statement{"1.sql": {c.got}}}})
			if err != nil {
				t.Fatal(err)
			}
			if rep.Trace == nil || rep.Migrations[0].Statements[0].Trace == nil {
				t.Fatal("the report doesn't mention the trace")
			}
			var found *scanner.Finding
			for i, f := range rep.Findings {
				if f.RuleID == "lock.seen-on-server" || f.RuleID == "process.fails-on-server" || f.RuleID == c.rule {
					found = &rep.Findings[i]
				}
			}
			if c.rule == "" {
				if found != nil {
					t.Errorf("%+v", *found)
				}
				return
			}
			if found == nil || found.RuleID != c.rule || found.Severity != c.severity || found.Confidence != c.confidence || !strings.Contains(found.Evidence, c.evidence) {
				t.Errorf("%+v", found)
			}
		})
	}
}
