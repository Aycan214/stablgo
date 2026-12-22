package analyze

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/Aycan214/stablgo/internal/rules"
	"github.com/Aycan214/stablgo/internal/scanner"
	"github.com/Aycan214/stablgo/internal/sources"
)

// base is a schema that was deployed earlier; every case runs on top of it.
const base = `
CREATE TABLE users (id bigint PRIMARY KEY, email varchar(100), name text, age int, bio text, created timestamp);
CREATE TABLE orders (id bigint PRIMARY KEY, user_id bigint, total numeric(10,2), status varchar(20));
CREATE INDEX orders_status_idx ON orders (status);
CREATE TABLE logs (id bigint, at date NOT NULL) PARTITION BY RANGE (at);
CREATE TABLE logs_1 PARTITION OF logs FOR VALUES FROM ('2026-01-01') TO ('2026-02-01');
CREATE TABLE logs_2 (id bigint, at date NOT NULL);
CREATE UNLOGGED TABLE cache (k text PRIMARY KEY);
CREATE TABLE nokey (a int);
CREATE MATERIALIZED VIEW stats AS SELECT 1 AS a;
CREATE TYPE mood AS ENUM ('ok');
CREATE DOMAIN positive AS int CHECK (VALUE > 0);
CREATE DOMAIN plain AS int;
CREATE FUNCTION steady() RETURNS int LANGUAGE sql IMMUTABLE AS 'SELECT 1';
CREATE FUNCTION shaky() RETURNS int LANGUAGE sql AS 'SELECT 1';
`

// checkSQL runs sql as the next migration after base and returns its findings.
func checkSQL(t *testing.T, tool string, mode sources.TxMode, version, sql string) []scanner.Finding {
	t.Helper()
	return checkOn(t, base, tool, mode, version, sql)
}

// onlyLocks leaves out what the data rules say about the same statements.
func onlyLocks(findings []scanner.Finding) []scanner.Finding {
	return slices.DeleteFunc(findings, func(f scanner.Finding) bool { return f.Category != scanner.CategoryLock })
}

func checkOn(t *testing.T, schema, tool string, mode sources.TxMode, version, sql string) []scanner.Finding {
	t.Helper()
	set := sources.Set{Files: []sources.File{
		{Path: "0.sql", Abs: "0.sql", SQL: schema},
		{Path: "1.sql", Abs: "1.sql", Tool: tool, SQL: sql, Sections: []sources.Section{{Mode: mode}}},
	}}
	opts := Options{Base: "main", Changed: map[string]bool{"1.sql": true}}
	if version != "" {
		opts.Postgres = scanner.Postgres{TargetVersion: version, Source: "test"}
	}
	rep, err := Run(context.Background(), set, opts)
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Coverage.Unanalyzable) > 0 || rep.Coverage.HistoryUnanalyzed > 0 {
		t.Fatalf("not analyzed: %+v (sql: %s)", rep.Coverage, sql)
	}
	return rep.Findings
}

func ruleIDs(findings []scanner.Finding) []string {
	var out []string
	for _, f := range findings {
		out = append(out, strings.TrimPrefix(f.RuleID, "lock."))
	}
	slices.Sort(out)
	return out
}

// t2 sets the lock_timeout, so that a case shows only the rule it is about.
const t2 = "SET lock_timeout = '2s'; "

type lockCase struct {
	sql  string
	want string // rules, space-separated
}

var lockCases = map[string][]lockCase{
	"indexes": {
		{"CREATE INDEX i ON orders (user_id)", "index-not-concurrent"},
		{"CREATE INDEX i ON unknown_table (a)", "index-not-concurrent"},
		{"CREATE INDEX CONCURRENTLY i ON orders (user_id)", ""},
		{"CREATE TABLE fresh (a int); CREATE INDEX i ON fresh (a)", ""},
		{"CREATE INDEX CONCURRENTLY IF NOT EXISTS i ON orders (user_id)", "concurrent-if-not-exists"},
		{"DROP INDEX CONCURRENTLY IF EXISTS i; CREATE INDEX CONCURRENTLY IF NOT EXISTS i ON orders (user_id)", ""},
		{"DROP INDEX CONCURRENTLY IF EXISTS j; CREATE INDEX CONCURRENTLY IF NOT EXISTS i ON orders (user_id)", "concurrent-if-not-exists"},
		{"CREATE TABLE fresh (a int); CREATE INDEX CONCURRENTLY IF NOT EXISTS i ON fresh (a)", ""},
		{"CREATE TEMP TABLE tmp (a int); CREATE INDEX i ON tmp (a)", ""},
		{"CREATE INDEX i ON ONLY unknown_parent (a)", "missing-lock-timeout"},
		{"CREATE INDEX i ON ONLY orders (status)", "index-not-concurrent"}, // not partitioned, so ONLY changes nothing
		{"CREATE INDEX IF NOT EXISTS orders_status_idx ON orders (status)", ""},
		{"DROP INDEX CONCURRENTLY orders_status_idx; CREATE INDEX IF NOT EXISTS orders_status_idx ON orders (status)", "index-not-concurrent"},
		{"CREATE INDEX IF NOT EXISTS orders_other_idx ON orders (status)", "index-not-concurrent"},
		{"DROP INDEX orders_status_idx", "drop-index-not-concurrent"},
		{"DROP INDEX CONCURRENTLY orders_status_idx", ""},
		{"CREATE TABLE fresh (a int); CREATE INDEX i ON fresh (a); DROP INDEX i", ""},
		{"REINDEX TABLE orders", "reindex-not-concurrent"},
		{"REINDEX INDEX orders_status_idx", "reindex-not-concurrent"},
		{"REINDEX TABLE CONCURRENTLY orders", ""},
		{"REINDEX (CONCURRENTLY) TABLE orders", ""},
		{"REINDEX (CONCURRENTLY FALSE) TABLE orders", "reindex-not-concurrent"},
	},
	"constraints": {
		{t2 + "ALTER TABLE orders ADD CONSTRAINT f FOREIGN KEY (user_id) REFERENCES users (id)", "fk-not-valid"},
		{t2 + "ALTER TABLE orders ADD CONSTRAINT f FOREIGN KEY (user_id) REFERENCES users (id) NOT VALID", ""},
		{t2 + "ALTER TABLE orders ADD COLUMN u bigint REFERENCES users (id)", ""},
		{t2 + "ALTER TABLE orders ADD COLUMN u bigint DEFAULT 1 REFERENCES users (id)", "fk-not-valid"},
		{t2 + "ALTER TABLE orders ADD COLUMN u bigint DEFAULT NULL REFERENCES users (id)", ""},
		{t2 + "CREATE TABLE fresh (u bigint); ALTER TABLE fresh ADD FOREIGN KEY (u) REFERENCES users (id)", ""},
		{"ALTER TABLE orders VALIDATE CONSTRAINT f", ""},
		{t2 + "ALTER TABLE orders ADD CONSTRAINT c CHECK (total > 0)", "check-not-valid"},
		{t2 + "ALTER TABLE orders ADD CONSTRAINT c CHECK (total > 0) NOT VALID", ""},
		{t2 + "ALTER TABLE orders ADD COLUMN n int CHECK (n > 0)", "check-not-valid"},
		{t2 + "ALTER TABLE users ALTER COLUMN name SET NOT NULL", "set-not-null"},
		{t2 + "ALTER TABLE users ALTER COLUMN id SET NOT NULL", ""},
		{t2 + "ALTER TABLE users ADD CONSTRAINT c CHECK (name IS NOT NULL) NOT VALID; ALTER TABLE users VALIDATE CONSTRAINT c; ALTER TABLE users ALTER name SET NOT NULL", ""},
		{t2 + "ALTER TABLE users ADD CONSTRAINT c CHECK (name IS NOT NULL AND age > 1) NOT VALID; ALTER TABLE users VALIDATE CONSTRAINT c; ALTER TABLE users ALTER name SET NOT NULL", ""},
		{t2 + "ALTER TABLE users ADD CONSTRAINT c CHECK (name IS NOT NULL OR age > 1) NOT VALID; ALTER TABLE users VALIDATE CONSTRAINT c; ALTER TABLE users ALTER name SET NOT NULL", "set-not-null"},
		{t2 + "ALTER TABLE users ADD CONSTRAINT c CHECK (name IS NOT NULL) NOT VALID; ALTER TABLE users ALTER name SET NOT NULL", "set-not-null"},
		{t2 + "ALTER TABLE users ADD CONSTRAINT c CHECK (name IS NOT NULL) NOT VALID; ALTER TABLE users VALIDATE CONSTRAINT c; ALTER TABLE users ALTER name SET NOT NULL, DROP CONSTRAINT c", "set-not-null"},
		{t2 + "ALTER TABLE users ADD CONSTRAINT u UNIQUE (email)", "unique-without-index"},
		{t2 + "ALTER TABLE users ADD COLUMN code text UNIQUE", "unique-without-index"},
		{t2 + "CREATE UNIQUE INDEX CONCURRENTLY u ON users (email); ALTER TABLE users ADD CONSTRAINT u UNIQUE USING INDEX u", ""},
		{t2 + "ALTER TABLE nokey ADD PRIMARY KEY (a)", "primary-key-without-index"},
		{t2 + "CREATE UNIQUE INDEX CONCURRENTLY k ON nokey (a); ALTER TABLE nokey ADD PRIMARY KEY USING INDEX k", "primary-key-without-index"},
		{t2 + "CREATE UNIQUE INDEX CONCURRENTLY k ON logs_2 (at); ALTER TABLE logs_2 ADD PRIMARY KEY USING INDEX k", ""},
		{t2 + "ALTER TABLE orders ADD EXCLUDE USING gist (user_id WITH =)", "exclusion-constraint"},
	},
	"columns": {
		{t2 + "ALTER TABLE users ADD COLUMN a text", ""},
		{t2 + "ALTER TABLE users ADD COLUMN a timestamptz NOT NULL DEFAULT now()", ""},
		{t2 + "ALTER TABLE users ADD COLUMN a int DEFAULT 5", ""},
		{t2 + "ALTER TABLE users ADD COLUMN a uuid DEFAULT gen_random_uuid()", "volatile-default-rewrite"},
		{t2 + "ALTER TABLE users ADD COLUMN a text DEFAULT md5(random()::text)", "volatile-default-rewrite"},
		{t2 + "ALTER TABLE users ADD COLUMN a uuid NOT NULL DEFAULT gen_random_uuid()", "volatile-default-rewrite"},
		{t2 + "ALTER TABLE users ADD COLUMN a int DEFAULT steady()", ""},
		{t2 + "ALTER TABLE users ADD COLUMN a int DEFAULT shaky()", "volatile-default-rewrite"},
		{t2 + "CREATE TYPE \"Kind\" AS ENUM ('a'); ALTER TABLE users ADD COLUMN a \"Kind\" NOT NULL DEFAULT \"Kind\"('a')", ""},
		{t2 + "ALTER TABLE users ADD COLUMN a bigserial", "generated-or-identity-rewrite"},
		{t2 + "ALTER TABLE users ADD COLUMN a bigint GENERATED ALWAYS AS IDENTITY", "generated-or-identity-rewrite"},
		{t2 + "ALTER TABLE users ADD COLUMN a int GENERATED ALWAYS AS (age * 2) STORED", "generated-or-identity-rewrite"},
		{t2 + "ALTER TABLE users ADD COLUMN a positive", "generated-or-identity-rewrite"},
		{t2 + "ALTER TABLE users ADD COLUMN a plain", ""},
		{t2 + "CREATE TABLE fresh (a int); ALTER TABLE fresh ADD COLUMN b bigserial", ""},
		{t2 + "ALTER TABLE users DROP COLUMN bio", ""},
	},
	"types": {
		{t2 + "ALTER TABLE users ALTER COLUMN age TYPE bigint", "type-change-rewrite"},
		{t2 + "ALTER TABLE users ALTER COLUMN email TYPE text", ""},
		{t2 + "ALTER TABLE users ALTER COLUMN email TYPE varchar(200)", ""},
		{t2 + "ALTER TABLE users ALTER COLUMN email TYPE varchar(50)", "type-change-rewrite"},
		{t2 + "ALTER TABLE users ALTER COLUMN name TYPE varchar", ""},
		{t2 + "ALTER TABLE users ALTER COLUMN name TYPE varchar(50)", "type-change-rewrite"},
		{t2 + "ALTER TABLE users ALTER COLUMN email TYPE text USING email::text", ""},
		{t2 + "ALTER TABLE users ALTER COLUMN email TYPE text USING lower(email)", "type-change-rewrite"},
		{t2 + "ALTER TABLE orders ALTER COLUMN total TYPE numeric(12,2)", ""},
		{t2 + "ALTER TABLE orders ALTER COLUMN total TYPE numeric(12,4)", "type-change-rewrite"},
		{t2 + "ALTER TABLE orders ALTER COLUMN total TYPE numeric", ""},
		{t2 + "ALTER TABLE users ALTER COLUMN created TYPE timestamptz", "type-change-rewrite"},
		{t2 + "ALTER TABLE orders ALTER COLUMN status TYPE citext", "type-change-rewrite"},
		{t2 + "ALTER TABLE unknown_table ALTER COLUMN a TYPE text", "type-change-rewrite"},
	},
	"lock_timeout": {
		{"ALTER TABLE users ADD COLUMN a text", "missing-lock-timeout"},
		{"ALTER TABLE users ADD COLUMN a text; ALTER TABLE orders ADD COLUMN a text", "missing-lock-timeout"},
		{"SET lock_timeout = 0; ALTER TABLE users ADD COLUMN a text", "missing-lock-timeout"},
		{"SET lock_timeout = '0ms'; ALTER TABLE users ADD COLUMN a text", "missing-lock-timeout"},
		{"SET lock_timeout TO 2000; ALTER TABLE users ADD COLUMN a text", ""},
		{"SELECT set_config('lock_timeout', '2s', false); ALTER TABLE users ADD COLUMN a text", ""},
		{"SET LOCAL lock_timeout = '2s'; ALTER TABLE users ADD COLUMN a text", "missing-lock-timeout"},
		{"BEGIN; SET LOCAL lock_timeout = '2s'; ALTER TABLE users ADD COLUMN a text; COMMIT", ""},
		{"BEGIN; SET LOCAL lock_timeout = '2s'; COMMIT; ALTER TABLE users ADD COLUMN a text", "missing-lock-timeout"},
		{t2 + "RESET lock_timeout; ALTER TABLE users ADD COLUMN a text", "missing-lock-timeout"},
		{"CREATE TABLE fresh (u bigint REFERENCES users (id))", "missing-lock-timeout"},
		{"CREATE TABLE logs_9 PARTITION OF logs FOR VALUES FROM ('2027-01-01') TO ('2027-02-01')", "missing-lock-timeout"},
		{"DROP TABLE users", "missing-lock-timeout"},
		{"CREATE TRIGGER t BEFORE UPDATE ON users FOR EACH ROW EXECUTE FUNCTION f()", "missing-lock-timeout"},
		{"COMMENT ON TABLE users IS 'x'", ""},
		{"ALTER TABLE users ALTER COLUMN age SET STATISTICS 500", ""},
		{"ALTER TABLE users SET (fillfactor = 80, autovacuum_enabled = true)", ""},
		{"ALTER INDEX orders_status_idx RENAME TO x", ""},
		{"UPDATE users SET age = 1", ""},
		{"CREATE VIEW v AS SELECT 1", ""},
	},
	"transactions": {
		{"BEGIN; CREATE INDEX CONCURRENTLY i ON orders (user_id); COMMIT", "concurrent-in-transaction"},
		{"BEGIN; SELECT 1; COMMIT; CREATE INDEX CONCURRENTLY i ON orders (user_id)", ""},
		{t2 + "BEGIN; ALTER TABLE users ADD COLUMN a int; UPDATE users SET a = 1; COMMIT", "long-hold-in-transaction"},
		{t2 + "ALTER TABLE users ADD COLUMN a int; UPDATE users SET a = 1", ""},
		{t2 + "BEGIN; ALTER TABLE users ADD COLUMN a int; UPDATE users SET a = 1 WHERE id = 7; COMMIT", ""},
		{t2 + "BEGIN; ALTER TABLE users ADD COLUMN a int; COMMIT; UPDATE users SET a = 1", ""},
		{t2 + "BEGIN; ALTER TABLE orders ADD CONSTRAINT f FOREIGN KEY (user_id) REFERENCES users (id) NOT VALID; ALTER TABLE orders VALIDATE CONSTRAINT f; COMMIT", "long-hold-in-transaction"},
		{"BEGIN; ALTER TYPE mood ADD VALUE 'sad'; UPDATE users SET bio = 'sad'; COMMIT", "enum-add-value-in-transaction"},
		{"ALTER TYPE mood ADD VALUE 'sad'; UPDATE users SET bio = 'sad'", ""},
		{"BEGIN; CREATE TYPE fresh AS ENUM ('a'); ALTER TYPE fresh ADD VALUE 'b'; UPDATE users SET bio = 'b'; COMMIT", ""},
		{"SET statement_timeout = '30s'; CREATE INDEX CONCURRENTLY i ON orders (user_id)", "concurrent-short-statement-timeout"},
		{"SET statement_timeout = 300000; CREATE INDEX CONCURRENTLY i ON orders (user_id)", "concurrent-short-statement-timeout"},
		{"SET statement_timeout = 3600000; CREATE INDEX CONCURRENTLY i ON orders (user_id)", ""},
		{"SET statement_timeout = '2h'; CREATE INDEX CONCURRENTLY i ON orders (user_id)", ""},
		{"SET statement_timeout = '30s'; SET statement_timeout = 0; CREATE INDEX CONCURRENTLY i ON orders (user_id)", ""},
	},
	"whole table": {
		{"VACUUM FULL users", "vacuum-full-or-cluster"},
		{"VACUUM (FULL, ANALYZE) users", "vacuum-full-or-cluster"},
		{"VACUUM users", ""},
		{"CLUSTER users USING users_pkey", "vacuum-full-or-cluster"},
		{"REFRESH MATERIALIZED VIEW stats", "refresh-matview-not-concurrent"},
		{"REFRESH MATERIALIZED VIEW CONCURRENTLY stats", ""},
		{t2 + "ALTER TABLE users SET TABLESPACE fast", "table-rewrite-other"},
		{t2 + "ALTER TABLE users SET UNLOGGED", "table-rewrite-other"},
		{t2 + "LOCK TABLE users", "explicit-lock-table"},
		{"LOCK TABLE users IN ROW EXCLUSIVE MODE", ""},
		{t2 + "ALTER TABLE logs ATTACH PARTITION logs_2 FOR VALUES FROM ('2026-02-01') TO ('2026-03-01')", "attach-partition-scan"},
		{t2 + "CREATE TABLE p (id bigint, at date NOT NULL); ALTER TABLE logs ATTACH PARTITION p FOR VALUES FROM ('2026-02-01') TO ('2026-03-01')", ""},
		{t2 + "ALTER TABLE logs DETACH PARTITION logs_1", "detach-partition-not-concurrent"},
		{"ALTER TABLE logs DETACH PARTITION logs_1 CONCURRENTLY", ""},
	},
}

func TestLockRules(t *testing.T) {
	seen := map[string]bool{}
	for group, cases := range lockCases {
		t.Run(group, func(t *testing.T) {
			for _, c := range cases {
				findings := onlyLocks(checkSQL(t, "sql", sources.TxUnknown, "", c.sql))
				got := strings.Join(ruleIDs(findings), " ")
				if got != c.want {
					t.Errorf("%s\n  got  %q\n  want %q", c.sql, got, c.want)
				}
				for _, f := range findings {
					seen[f.RuleID] = true
					checkFix(t, base, c.sql, f)
				}
			}
		})
	}
	// Covered below, because they depend on the tool or the version.
	for _, id := range []string{"lock.concurrent-in-multi-statement", "lock.repack-not-concurrent", "lock.constraint-enforced-in-one-step", "lock.seen-on-server"} {
		seen[id] = true
	}
	for _, r := range rules.All() {
		if r.Category == scanner.CategoryLock && !seen[r.ID] {
			t.Errorf("no case triggers %s", r.ID)
		}
	}
}

// checkFix runs a suggested fix as migrations of its own, one statement each.
// It must parse, and must not cause a finding of the same rule again.
func checkFix(t *testing.T, schema, sql string, f scanner.Finding) {
	t.Helper()
	if f.Fix == nil || f.RuleID == "lock.concurrent-in-transaction" {
		return
	}
	if f.RuleID == "lock.missing-lock-timeout" {
		if strings.HasPrefix(f.Fix.SQL, "SET lock_timeout") {
			if left := ruleIDs(checkSQL(t, "sql", sources.TxUnknown, "", f.Fix.SQL+sql)); slices.Contains(left, "missing-lock-timeout") && !strings.Contains(strings.ToLower(sql), "lock_timeout") {
				t.Errorf("%s\n  the fix changes nothing: %s", sql, f.Fix.SQL)
			}
		}
		return
	}
	// Keep what comes before the statement that is replaced.
	before := strings.Join(strings.Split(sql, ";")[:f.Statement-1], ";")
	fixed := t2 + before + ";" + f.Fix.SQL
	for _, x := range checkOn(t, schema, "sql", sources.TxUnknown, "", fixed) {
		// Advice about design and indexes is not caused by the fix.
		serious := x.Category == scanner.CategoryLock || x.Category == scanner.CategoryData || x.Category == scanner.CategoryCompat
		if x.RuleID == f.RuleID || serious && !x.NeedsReview() && f.Fix.Autofix == "safe" {
			t.Errorf("%s\n  the fix for %s causes %s:\n%s", sql, f.RuleID, x.RuleID, f.Fix.SQL)
		}
	}
}

func TestLockRulesByTool(t *testing.T) {
	cic := "CREATE INDEX CONCURRENTLY i ON orders (user_id);"
	for _, c := range []struct {
		tool string
		mode sources.TxMode
		sql  string
		want string
		conf scanner.Confidence
	}{
		{"goose", sources.TxFile, cic, "concurrent-in-transaction", scanner.ConfidenceConfirmed},
		{"goose", sources.TxNone, cic, "", ""},
		{"drizzle", sources.TxFile, cic, "concurrent-in-transaction", scanner.ConfidenceLikely},
		{"prisma", sources.TxSingleSend, cic, "", ""},
		{"prisma", sources.TxSingleSend, cic + "SELECT 1;", "concurrent-in-multi-statement", scanner.ConfidenceLikely},
		{"goose", sources.TxFile, t2 + "ALTER TABLE users ADD COLUMN a int; UPDATE users SET a = 1;", "long-hold-in-transaction", scanner.ConfidenceLikely},
		{"goose", sources.TxNone, t2 + "ALTER TABLE users ADD COLUMN a int; UPDATE users SET a = 1;", "", ""},
		{"goose", sources.TxFile, "SET LOCAL lock_timeout = '2s'; ALTER TABLE users ADD COLUMN a int;", "", ""},
	} {
		findings := onlyLocks(checkSQL(t, c.tool, c.mode, "", c.sql))
		if got := strings.Join(ruleIDs(findings), " "); got != c.want || c.want != "" && findings[0].Confidence != c.conf {
			t.Errorf("%s %s: got %q %+v, want %q %s", c.tool, c.sql, got, findings, c.want, c.conf)
		}
	}
	f := checkSQL(t, "goose", sources.TxFile, "", "CREATE INDEX i ON orders (user_id)")[0]
	if !strings.Contains(f.Fix.RunnerNote, "+goose NO TRANSACTION") || f.Fix.SQL != "CREATE INDEX CONCURRENTLY i ON orders (user_id);" {
		t.Errorf("fix = %+v", f.Fix)
	}
}

func TestLockRulesByVersion(t *testing.T) {
	for _, c := range []struct{ version, sql, want, fix string }{
		{"13", t2 + "ALTER TABLE logs DETACH PARTITION logs_1", "", ""},
		{"14", t2 + "ALTER TABLE logs DETACH PARTITION logs_1", "detach-partition-not-concurrent", "CONCURRENTLY"},
		{"18", "VACUUM FULL users", "vacuum-full-or-cluster", ""},
		{"19", "VACUUM FULL users", "vacuum-full-or-cluster", "REPACK (CONCURRENTLY)"},
		{"19", "VACUUM FULL nokey", "vacuum-full-or-cluster", ""},
		{"19", "REPACK users", "repack-not-concurrent", "REPACK (CONCURRENTLY) users;"},
		{"19", "REPACK (CONCURRENTLY) users", "", ""},
		{"19", "REPACK (CONCURRENTLY, VERBOSE) public.users USING INDEX users_pkey", "", ""},
		{"19", "REPACK (CONCURRENTLY) nokey", "repack-not-concurrent", ""},
		{"19", "REPACK (CONCURRENTLY) cache", "repack-not-concurrent", ""},
		{"19", "REPACK (CONCURRENTLY) logs", "repack-not-concurrent", ""},
		{"19", "BEGIN; REPACK (CONCURRENTLY) users; COMMIT", "concurrent-in-transaction", "REPACK (CONCURRENTLY) users;"},
		{"18", "REPACK (CONCURRENTLY) users", "repack-not-concurrent", ""},
		{"", "REPACK (CONCURRENTLY) users", "", ""},
	} {
		findings := checkSQL(t, "sql", sources.TxUnknown, c.version, c.sql)
		if got := strings.Join(ruleIDs(findings), " "); got != c.want {
			t.Errorf("PostgreSQL %s: %s\n  got  %q\n  want %q", c.version, c.sql, got, c.want)
			continue
		}
		if c.want != "" {
			fix := ""
			if findings[0].Fix != nil {
				fix = findings[0].Fix.SQL
			}
			if (fix == "") != (c.fix == "") || !strings.Contains(fix, c.fix) {
				t.Errorf("PostgreSQL %s: %s\n  fix %q, want %q", c.version, c.sql, fix, c.fix)
			}
		}
	}
}

// What stablgo can't see must not pass silently.
func TestDynamicSQL(t *testing.T) {
	for sql, want := range map[string]bool{
		"DO $$ BEGIN ALTER TABLE users ADD COLUMN a int; ALTER TABLE users ADD COLUMN b int; END $$":      true,
		"DO $$ BEGIN IF a THEN ALTER TABLE users ADD COLUMN a int; ELSE DROP TABLE users; END IF; END $$": true,
		"DO $$ DECLARE a int; BEGIN ALTER TABLE users ADD COLUMN a int; END $$":                           true,
		"DO $$ BEGIN CREATE INDEX CONCURRENTLY i ON users (age); END $$":                                  true,
		"DO $$ BEGIN DROP TABLE users; EXCEPTION WHEN others THEN DROP TABLE orders; END $$":              true,
		"DO $$ BEGIN EXECUTE format('drop table %I', 'users'); END $$ LANGUAGE plpgsql":                   true,
		"DO $$ BEGIN PERFORM 1; END $$": false,
		"CREATE FUNCTION g() RETURNS int LANGUAGE plpgsql AS $$ BEGIN DROP TABLE x; END $$": false,
	} {
		f := checkSQL(t, "sql", "", "", sql)
		if (len(f) == 1 && f[0].RuleID == "process.dynamic-sql" && f[0].NeedsReview()) != want || !want && len(f) > 0 {
			t.Errorf("%s: %+v", sql, f)
		}
	}
}

// A new partition makes PostgreSQL read the whole default partition.
func TestNewPartitionScansDefault(t *testing.T) {
	schema := base + "CREATE TABLE logs_rest PARTITION OF logs DEFAULT;"
	f := onlyLocks(checkOn(t, schema, "sql", "", "", t2+"CREATE TABLE logs_9 PARTITION OF logs FOR VALUES FROM ('2027-01-01') TO ('2027-02-01')"))
	if len(f) != 1 || f[0].RuleID != "lock.attach-partition-scan" || f[0].Object != "public.logs_rest" || f[0].NeedsReview() {
		t.Errorf("%+v", f)
	}
	// Without a default partition nothing is read.
	if f := onlyLocks(checkSQL(t, "sql", "", "", t2+"CREATE TABLE logs_9 PARTITION OF logs FOR VALUES FROM ('2027-01-01') TO ('2027-02-01')")); len(f) != 0 {
		t.Errorf("%+v", f)
	}
}

// A DO block with one fixed command is checked like the command itself.
func TestSingleCommandBlock(t *testing.T) {
	const fk = "ALTER TABLE orders ADD CONSTRAINT c FOREIGN KEY (user_id) REFERENCES users (id)"
	for _, sql := range []string{
		"DO $$ BEGIN\n" + fk + ";\nEND $$",
		"DO $$ BEGIN\n" + fk + ";\nEXCEPTION\n WHEN duplicate_object THEN null;\nEND $$;",
		"DO $x$ BEGIN -- once; only\n" + fk + "; EXCEPTION WHEN duplicate_object THEN NULL; WHEN others THEN RAISE NOTICE 'no; %', SQLERRM; END; $x$ LANGUAGE plpgsql",
		"DO $$ BEGIN IF NOT EXISTS (SELECT 1 FROM pg_constraint WHERE conname = 'then') THEN\n" + fk + "; END IF; END $$",
	} {
		f := onlyLocks(checkSQL(t, "sql", "", "", t2+"\n"+sql))
		if len(f) != 1 || f[0].RuleID != "lock.fk-not-valid" || f[0].Line != 2+strings.Count(sql[:strings.Index(sql, "ALTER")], "\n") {
			t.Errorf("%s\n  %+v", sql, f)
		}
	}
}

// 'x' can't be used as a value of the enum yet, but it can be compared as text.
func TestNewEnumValueAsText(t *testing.T) {
	for check, want := range map[string]string{
		"(feeling = 'sad')":                                 "lock.enum-add-value-in-transaction",
		"(feeling::text = 'sad')":                           "",
		"(('sad'::text = feeling::text) = (age IS NULL))":   "",
		"(feeling::text IN ('ok', 'sad'))":                  "",
		"(feeling::text = 'ok' OR feeling IN ('sad'))":      "lock.enum-add-value-in-transaction",
		"(feeling::text = 'sad' AND feeling = 'sad'::mood)": "lock.enum-add-value-in-transaction",
	} {
		sql := t2 + "BEGIN; ALTER TYPE mood ADD VALUE 'sad'; ALTER TABLE users ADD CONSTRAINT c CHECK " + check + " NOT VALID; COMMIT"
		got := ""
		for _, f := range onlyLocks(checkSQL(t, "sql", "", "", sql)) {
			if f.RuleID == "lock.enum-add-value-in-transaction" {
				got = f.RuleID
			}
		}
		if got != want {
			t.Errorf("%s: %q, want %q", check, got, want)
		}
	}
}

// Doubts must show as "review", so they don't fail anyone's gate.
func TestUnsureFindingsNeedReview(t *testing.T) {
	for sql, want := range map[string]scanner.Confidence{
		"ALTER TABLE users ALTER COLUMN age TYPE bigint":          scanner.ConfidenceLikely,
		"ALTER TABLE unknown_table ALTER COLUMN a TYPE text":      scanner.ConfidenceReview,
		"ALTER TABLE users ALTER COLUMN created TYPE timestamptz": scanner.ConfidenceReview,
		"ALTER TABLE users ADD COLUMN a int DEFAULT mystery()":    scanner.ConfidenceReview,
		"DROP INDEX IF EXISTS never_heard_of":                     scanner.ConfidenceReview,
		"ALTER TABLE users ADD COLUMN a uuid DEFAULT uuidv7()":    scanner.ConfidenceLikely,
	} {
		if f := onlyLocks(checkSQL(t, "sql", "", "", t2+sql)); len(f) != 1 || f[0].Confidence != want {
			t.Errorf("%s: %+v, want one finding with confidence %s", sql, f, want)
		}
	}
}

// Without a base branch every file is a deploy of its own: a table from an
// earlier file is in use, one from the same file is not.
func TestWithoutBase(t *testing.T) {
	set := sources.Set{Files: []sources.File{
		{Path: "1.sql", SQL: "CREATE TABLE a (x int); CREATE INDEX i ON a (x);"},
		{Path: "2.sql", SQL: "CREATE INDEX j ON a (x);"},
	}}
	rep, err := Run(context.Background(), set, Options{})
	if found := onlyLocks(rep.Findings); err != nil || len(found) != 1 || found[0].URL != "2.sql" {
		t.Fatalf("err=%v findings=%+v", err, rep.Findings)
	}
	// In one pull request the table is new in both files.
	set.Files[0].Abs, set.Files[1].Abs = "1", "2"
	rep, err = Run(context.Background(), set, Options{Base: "main", Changed: map[string]bool{"1": true, "2": true}})
	if err != nil || len(onlyLocks(rep.Findings)) != 0 || rep.Coverage.ChangedFiles != 2 {
		t.Fatalf("err=%v findings=%+v", err, rep.Findings)
	}
	// Nothing changed is a pass.
	rep, err = Run(context.Background(), set, Options{Base: "main"})
	if err != nil || scanner.ComputeReadiness(rep).Verdict != scanner.VerdictReady || !scanner.MinCoverage(rep, 100).Passed {
		t.Fatalf("err=%v readiness=%+v", err, scanner.ComputeReadiness(rep))
	}
}
