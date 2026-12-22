package analyze

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/Aycan214/stablgo/internal/rules"
	"github.com/Aycan214/stablgo/internal/scanner"
	"github.com/Aycan214/stablgo/internal/sources"
)

const pk = "id bigint PRIMARY KEY"

// restCases cover security, perf, design and process; findings of the other
// categories are left out.
var restCases = map[string][]dataCase{
	"security": {
		{"CREATE ROLE app LOGIN PASSWORD 'hunter2'", "security.secret-in-migration", "PASSWORD '***'", ""},
		{"CREATE ROLE app LOGIN PASSWORD '${APP_PASSWORD}'", "", "", ""},
		{"CREATE ROLE app LOGIN", "", "", ""},
		{"ALTER TABLE users DISABLE TRIGGER audit", "security.disable-trigger", "audit", ""},
		{"ALTER TABLE users DISABLE TRIGGER ALL", "security.disable-trigger", "ALL", ""},
		{"CREATE TABLE fresh (" + pk + "); ALTER TABLE fresh DISABLE TRIGGER ALL", "", "", ""},
		{"ALTER TABLE users ENABLE TRIGGER ALL", "", "", ""},
		{"SET session_replication_role = replica", "security.disable-trigger", "", ""},
		{"SET session_replication_role = 'origin'", "", "", ""},
		{"ALTER TABLE users DISABLE ROW LEVEL SECURITY", "", "", ""}, // it was never on
		{"ALTER TABLE unknown_table DISABLE ROW LEVEL SECURITY", "security.rls-disabled", "public.unknown_table", ""},
		{"ALTER TABLE unknown_table DISABLE ROW LEVEL SECURITY; SELECT 1; ALTER TABLE unknown_table ENABLE ROW LEVEL SECURITY", "", "", ""},
		{"CREATE FUNCTION f() RETURNS int LANGUAGE sql SECURITY DEFINER AS 'SELECT 1'", "security.definer-without-search-path", "f()", ""},
		{"CREATE FUNCTION f() RETURNS int LANGUAGE sql SECURITY DEFINER SET search_path = app, pg_temp AS 'SELECT 1'", "", "", ""},
		{"CREATE FUNCTION f() RETURNS int LANGUAGE sql SECURITY DEFINER AS 'SELECT 1'; ALTER FUNCTION f() SET search_path = ''", "", "", ""},
		{"CREATE FUNCTION f() RETURNS int LANGUAGE sql SECURITY DEFINER AS 'SELECT 1'; DROP FUNCTION f()", "", "", ""},
		{"CREATE FUNCTION f() RETURNS int LANGUAGE sql SECURITY DEFINER BEGIN ATOMIC SELECT 1; END", "", "", ""},
		{"CREATE FUNCTION f() RETURNS int LANGUAGE sql SECURITY INVOKER AS 'SELECT 1'", "", "", ""},
		{"GRANT ALL ON users TO PUBLIC", "security.grant-to-public", "ALL for public.users", ""},
		{"GRANT SELECT, INSERT ON users, orders TO app, PUBLIC", "security.grant-to-public", "SELECT, INSERT for public.users, public.orders", ""},
		{"GRANT SELECT ON ALL TABLES IN SCHEMA app TO PUBLIC", "security.grant-to-public", "SELECT for app.*", ""},
		{"ALTER DEFAULT PRIVILEGES GRANT INSERT ON TABLES TO PUBLIC", "security.grant-to-public", "INSERT for every new table", ""},
		{"GRANT ALL ON users TO app", "", "", ""},
		{"GRANT EXECUTE ON FUNCTION steady() TO PUBLIC", "", "", ""},
		{"REVOKE ALL ON users FROM PUBLIC", "", "", ""},
	},
	"perf": {
		{"ALTER TABLE orders ADD CONSTRAINT f FOREIGN KEY (user_id) REFERENCES users (id) NOT VALID", "perf.fk-without-index", "public.orders (user_id) → public.users", ""},
		{"ALTER TABLE orders ADD CONSTRAINT f FOREIGN KEY (user_id) REFERENCES users (id) NOT VALID; CREATE INDEX CONCURRENTLY i ON orders (user_id, status)", "", "", ""},
		{"ALTER TABLE orders ADD CONSTRAINT f FOREIGN KEY (user_id) REFERENCES users (id) NOT VALID; CREATE INDEX CONCURRENTLY i ON orders (total, user_id)", "perf.fk-without-index", "", ""},
		{"ALTER TABLE orders ADD CONSTRAINT f FOREIGN KEY (user_id) REFERENCES users (id) NOT VALID; ALTER TABLE orders DROP CONSTRAINT f", "", "", ""},
		{"ALTER TABLE orders ADD CONSTRAINT f FOREIGN KEY (id) REFERENCES users (id) NOT VALID", "", "", ""},
		{"CREATE TABLE fresh (" + pk + ", user_id bigint REFERENCES users (id))", "perf.fk-without-index", "", ""},
		{"CREATE TABLE fresh (" + pk + ", user_id bigint UNIQUE REFERENCES users (id))", "", "", ""},
		{"CREATE INDEX CONCURRENTLY i ON orders (status)", "perf.duplicate-index", "public.i (status) is not needed next to public.orders_status_idx", ""},
		{"CREATE INDEX CONCURRENTLY i ON orders (status, total)", "perf.duplicate-index", "public.orders_status_idx (status) is not needed next to public.i", ""},
		{"CREATE INDEX CONCURRENTLY i ON orders (status, total); DROP INDEX CONCURRENTLY orders_status_idx", "", "", ""},
		{"CREATE INDEX CONCURRENTLY i ON orders (total, status)", "", "", ""},
		{"CREATE INDEX CONCURRENTLY i ON orders (id)", "perf.duplicate-index", "orders_pkey", ""},
		{"CREATE INDEX CONCURRENTLY i ON orders (status) WHERE total > 0", "", "", ""},
		{"CREATE INDEX CONCURRENTLY i ON orders (status DESC)", "", "", ""},
		{"CREATE INDEX CONCURRENTLY i ON orders USING hash (status)", "", "", ""},
		{"ALTER TABLE users ADD COLUMN a json", "perf.json-not-jsonb", "a json", ""},
		{"ALTER TABLE users ADD COLUMN a jsonb", "", "", ""},
		{"UPDATE users SET age = 1 WHERE age > 5", "perf.large-backfill-in-migration", "", ""},
		{"UPDATE users SET age = 1 WHERE id = 5", "", "", ""},
		{"CREATE TABLE fresh (" + pk + "); INSERT INTO fresh SELECT id FROM users", "perf.large-backfill-in-migration", "public.users", ""},
		{"CREATE TABLE fresh (" + pk + "); INSERT INTO fresh VALUES (1)", "", "", ""},
	},
	"design": {
		{"CREATE TABLE fresh (" + pk + ", a timestamp, b timestamp(3), c timestamptz)", "design.prefer-timestamptz", "a timestamp, b timestamp(3)", ""},
		{"ALTER TABLE users ALTER COLUMN created TYPE timestamptz", "", "", ""},
		{"CREATE TABLE fresh (id int PRIMARY KEY)", "design.prefer-bigint-pk", "integer", ""},
		{"CREATE TABLE fresh (id int, PRIMARY KEY (id))", "design.prefer-bigint-pk", "", ""},
		{"CREATE TABLE fresh (id int, n int, PRIMARY KEY (id, n))", "", "", ""},
		{"CREATE TABLE fresh (id int PRIMARY KEY REFERENCES users (id))", "", "", ""},
		{"CREATE TABLE fresh (id bigserial PRIMARY KEY)", "design.prefer-identity", "bigserial", ""},
		{"CREATE TABLE fresh (" + pk + ", a varchar(20))", "", "", ""},
		{"CREATE TABLE fresh (" + pk + ", a char(2))", "design.ban-char", "char(2)", ""},
		{"CREATE TABLE fresh (" + pk + ", a money)", "design.money-type", "", ""},
		{"CREATE TABLE fresh (a int)", "design.table-without-pk", "", ""},
		{"CREATE TABLE fresh (a int); ALTER TABLE fresh ADD PRIMARY KEY (a)", "", "", ""},
		{"CREATE TABLE fresh (a int); DROP TABLE fresh", "", "", ""},
		{"CREATE TEMP TABLE fresh (a int, b timestamp)", "", "", ""},
		{"CREATE TABLE p (" + pk + ") PARTITION BY RANGE (id); CREATE TABLE p1 PARTITION OF p FOR VALUES FROM (1) TO (9)", "", "", ""},
		{"CREATE UNLOGGED TABLE fresh (" + pk + ")", "design.unlogged-table", "", ""},
		{"CREATE TABLE fresh (" + pk + ", " + strings.Repeat("a", 63) + " int)", "", "", ""},
		{"CREATE TABLE fresh (" + pk + ", " + strings.Repeat("ş", 32) + " int)", "design.identifier-too-long", "has 64 bytes and becomes " + strings.Repeat("ş", 31), ""},
		{"CREATE TABLE fresh (" + pk + "); COMMENT ON TABLE fresh IS '" + strings.Repeat("a", 80) + "'", "", "", ""},
		{`CREATE TABLE "User" (` + pk + `, "createdAt" date, "order" int, name text)`, "design.identifier-needs-quoting", `"User", "createdAt", "order"`, ""},
		{"CREATE TABLE fresh (" + pk + ", ölçüm int, a$b int)", "", "", ""},
	},
	"process": {
		{"BEGIN; SELECT 1", "process.uncommitted-transaction", "line 1", ""},
		{"BEGIN; SELECT 1; COMMIT", "", "", ""},
		{"BEGIN; SAVEPOINT a; ROLLBACK TO a; COMMIT; BEGIN; COMMIT", "", "", ""},
		{"SELECT 1\\gexec\n", "process.psql-meta-command", `\gexec`, ""},
		{"\\i other.sql\nSELECT 1", "process.psql-meta-command", `\i other.sql`, ""},
		{"\\restrict abc\nSELECT 1", "", "", ""},
	},
}

func restOf(findings []scanner.Finding) []scanner.Finding {
	var out []scanner.Finding
	for _, f := range findings {
		switch f.Category {
		case scanner.CategorySecurity, scanner.CategoryPerf, scanner.CategoryDesign, scanner.CategoryProcess:
			out = append(out, f)
		}
	}
	return out
}

func TestRemainingRules(t *testing.T) {
	// Covered by the tests below, or in other files.
	seen := map[string]bool{"process.unanalyzable-statement": true, "process.dynamic-sql": true, "process.transaction-nesting": true,
		"process.edited-after-merge": true, "process.version-conflict": true, "process.file-will-be-skipped": true, "process.needs-newer-postgres": true, "process.fails-on-server": true, "process.missing-setting": true, "design.prefer-text": true, "security.table-without-rls": true}
	for group, cases := range restCases {
		t.Run(group, func(t *testing.T) {
			for _, c := range cases {
				findings := restOf(checkSQL(t, "sql", sources.TxUnknown, "", c.sql))
				if got := strings.Join(ruleIDs(findings), " "); got != c.want {
					t.Errorf("%s\n  got  %q\n  want %q", c.sql, got, c.want)
					continue
				}
				if c.want == "" {
					continue
				}
				if !strings.Contains(findings[0].Evidence, c.evidence) {
					t.Errorf("%s\n  evidence %q lacks %q", c.sql, findings[0].Evidence, c.evidence)
				}
				for _, f := range findings {
					seen[f.RuleID] = true
					if f.RuleID == "perf.fk-without-index" {
						if left := ruleIDs(restOf(checkSQL(t, "sql", "", "", c.sql+";"+f.Fix.SQL))); strings.Contains(strings.Join(left, " "), "fk-without-index") {
							t.Errorf("%s\n  the fix changes nothing: %s", c.sql, f.Fix.SQL)
						}
					}
				}
			}
		})
	}
	for _, r := range rules.All() {
		if !seen[r.ID] && r.Category != scanner.CategoryLock && r.Category != scanner.CategoryData && r.Category != scanner.CategoryCompat {
			t.Errorf("no case triggers %s", r.ID)
		}
	}
}

// A Supabase project serves the public schema to everyone who has its public key.
func TestSupabaseTables(t *testing.T) {
	const table = "CREATE TABLE notes (id bigint PRIMARY KEY);"
	for _, c := range []struct {
		tool, sql, want string
		conf            scanner.Confidence
	}{
		{"supabase", table, "security.table-without-rls", scanner.ConfidenceReview},
		{"supabase", table + "GRANT SELECT ON notes TO anon", "security.table-without-rls", scanner.ConfidenceLikely},
		{"supabase", table + "GRANT ALL ON ALL TABLES IN SCHEMA public TO authenticated", "security.table-without-rls", scanner.ConfidenceLikely},
		{"supabase", table + "ALTER TABLE notes ENABLE ROW LEVEL SECURITY", "", ""},
		{"supabase", table + "REVOKE ALL ON notes FROM anon, authenticated", "", ""},
		{"supabase", table + "DROP TABLE notes", "", ""},
		{"supabase", "CREATE TABLE app.notes (id bigint PRIMARY KEY)", "", ""},
		{"supabase", "GRANT SELECT ON users TO anon", "security.table-without-rls", scanner.ConfidenceLikely},
		{"supabase", "GRANT SELECT ON users TO app", "", ""},
		{"goose", table, "", ""},
	} {
		var findings []scanner.Finding
		for _, f := range checkSQL(t, c.tool, sources.TxFile, "", c.sql) {
			if f.Category == scanner.CategorySecurity {
				findings = append(findings, f)
			}
		}
		if got := strings.Join(ruleIDs(findings), " "); got != c.want || c.want != "" && findings[0].Confidence != c.conf {
			t.Errorf("%s %s: got %q %+v, want %q %s", c.tool, c.sql, got, findings, c.want, c.conf)
		}
	}
}

// Two names that are cut to the same text are worse than one long name.
func TestCutNamesThatClash(t *testing.T) {
	long := strings.Repeat("a", 63)
	for _, f := range restOf(checkSQL(t, "sql", "", "", "CREATE TABLE fresh ("+pk+", "+long+"x int, "+long+"y int)")) {
		if f.RuleID == "design.identifier-too-long" && f.Severity != scanner.SeverityHigh {
			t.Errorf("%s: severity %s", f.Evidence, f.Severity)
		}
	}
}

// Dropping an old name and adding a new one that is cut to the same text is
// how such a constraint gets replaced.
func TestCutNamesThatAreDropped(t *testing.T) {
	long := strings.Repeat("a", 63)
	drop := "ALTER TABLE users DROP CONSTRAINT IF EXISTS " + long + "x"
	add := "ALTER TABLE users ADD CONSTRAINT " + long + "y CHECK (age > 0) NOT VALID"
	var found []scanner.Finding
	for _, f := range restOf(checkSQL(t, "sql", "", "", drop+"; "+add)) {
		if f.RuleID == "design.identifier-too-long" {
			found = append(found, f)
		}
	}
	if len(found) != 1 || found[0].Statement != 2 || found[0].Severity != scanner.SeverityMedium {
		t.Errorf("%+v", found)
	}
}

// A primary key that a later migration drops is not the CREATE TABLE's fault.
func TestKeyDroppedLater(t *testing.T) {
	set := sources.Set{Files: []sources.File{
		{Path: "1.sql", SQL: "CREATE TABLE a (x bigint PRIMARY KEY);"},
		{Path: "2.sql", SQL: "ALTER TABLE a DROP CONSTRAINT a_pkey;"},
	}}
	rep, err := Run(context.Background(), set, Options{})
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range rep.Findings {
		if f.RuleID == "design.table-without-pk" || f.URL == "1.sql" {
			t.Errorf("%s in %s", f.RuleID, f.URL)
		}
	}
}

func TestTransactionNesting(t *testing.T) {
	const sql = "BEGIN; SELECT 1; COMMIT"
	for tool, want := range map[string]struct {
		mode sources.TxMode
		rule string
	}{"goose": {sources.TxFile, "process.transaction-nesting"}, "prisma": {sources.TxSingleSend, ""}, "sql": {sources.TxUnknown, ""}} {
		if got := strings.Join(ruleIDs(checkSQL(t, tool, want.mode, "", sql)), " "); got != want.rule {
			t.Errorf("%s: %q, want %q", tool, got, want.rule)
		}
	}
}

// Drizzle opens a transaction for everything, and a COMMIT is the way out of it.
func TestLeavingTheToolsTransaction(t *testing.T) {
	const index = "CREATE INDEX CONCURRENTLY i ON orders (user_id);"
	for _, c := range []struct{ tool, sql, want string }{
		{"drizzle", index, "lock.concurrent-in-transaction"},
		{"drizzle", "COMMIT;" + index, "process.transaction-nesting low"},
		{"drizzle", "BEGIN; SELECT 1; COMMIT;" + index, "process.transaction-nesting low"},
		{"drizzle", "COMMIT; BEGIN;" + index + "COMMIT", "lock.concurrent-in-transaction process.transaction-nesting low"},
		{"drizzle", "BEGIN; SELECT 1; COMMIT", "process.transaction-nesting"},
		{"drizzle", "BEGIN; SELECT 1", "process.transaction-nesting low"},
		{"diesel", "COMMIT;" + index, "lock.concurrent-in-transaction process.transaction-nesting"}, // the file is sent as a whole
	} {
		var got []string
		for _, f := range checkSQL(t, c.tool, sources.TxFile, "", c.sql) {
			if f.RuleID == "process.transaction-nesting" || f.RuleID == "lock.concurrent-in-transaction" {
				got = append(got, f.RuleID)
				if f.Severity == scanner.SeverityLow {
					got = append(got, "low")
				}
			}
		}
		if strings.Join(got, " ") != c.want {
			t.Errorf("%s: %s\n  got  %q\n  want %q", c.tool, c.sql, got, c.want)
		}
	}
}

// PostgreSQL refuses such a file always. When others came after two of them, the
// project has its own way to run them, and one more is no news.
func TestTheProjectRunsItAnotherWay(t *testing.T) {
	file := func(n int, sql string) sources.File {
		return sources.File{Path: fmt.Sprintf("%d.sql", n), Abs: fmt.Sprintf("/%d.sql", n), Tool: "drizzle", Sections: []sources.Section{{Mode: sources.TxFile}}, SQL: sql}
	}
	index := func(n int) string { return fmt.Sprintf("CREATE INDEX CONCURRENTLY i%d ON orders (c%d);", n, n) }
	severities := func(opts Options, files ...sources.File) string {
		rep, err := Run(context.Background(), sources.Set{Files: files}, opts)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, f := range rep.Findings {
			if strings.HasPrefix(f.RuleID, "lock.concurrent-in") {
				out = append(out, f.URL+" "+f.Severity.String())
			}
		}
		sort.Strings(out)
		return strings.Join(out, ", ")
	}
	all := []sources.File{file(1, index(1)), file(2, "SELECT 1;"), file(3, index(3)), file(4, index(4)), file(5, "BEGIN;"+index(5)+"COMMIT;")}
	if got := severities(Options{}, all...); got != "1.sql high, 3.sql high, 4.sql low, 5.sql high" {
		t.Errorf("whole folder: %q", got) // the last one has a transaction of its own
	}
	if got := severities(Options{Base: "main", Changed: map[string]bool{"/4.sql": true}}, all[:4]...); got != "4.sql low" {
		t.Errorf("one new file: %q", got)
	}
	if got := severities(Options{Base: "main", Changed: map[string]bool{"/1.sql": true, "/3.sql": true, "/4.sql": true}}, all[:4]...); got != "1.sql high, 3.sql high, 4.sql high" {
		t.Errorf("three new files that never ran: %q", got)
	}
}

func TestOptInRules(t *testing.T) {
	set := sources.Set{Files: []sources.File{{Path: "1.sql", SQL: "CREATE TABLE t (" + pk + ", a varchar(20));"}}}
	for _, c := range []struct {
		opts Options
		want string
	}{{Options{}, ""}, {Options{Only: []string{"design"}}, ""}, {Options{Enable: []string{"design.prefer-text"}}, "design.prefer-text"}, {Options{Only: []string{"design.prefer-text"}}, "design.prefer-text"}} {
		rep, err := Run(context.Background(), set, c.opts)
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Join(ruleIDs(rep.Findings), " "); got != c.want {
			t.Errorf("%+v: %q, want %q", c.opts, got, c.want)
		}
	}
}

// names runs a folder and returns the process findings as "file: rule".
func names(t *testing.T, files map[string]string, changed, edited []string) string {
	t.Helper()
	dir := t.TempDir()
	for p, text := range files {
		full := filepath.Join(dir, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	set, err := sources.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	opts := Options{Only: []string{"process"}}
	if changed != nil {
		opts.Base, opts.Changed, opts.Edited = "main", map[string]bool{}, map[string]bool{}
		root := filepath.Dir(set.Files[0].Abs)
		for _, c := range changed {
			opts.Changed[filepath.Join(root, c)] = true
		}
		for _, e := range edited {
			opts.Edited[filepath.Join(root, e)] = true
		}
	}
	rep, err := Run(context.Background(), set, opts)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, f := range rep.Findings {
		if f.Line != 1 || f.Statement != 0 {
			t.Errorf("%s at line %d, statement %d", f.RuleID, f.Line, f.Statement)
		}
		out = append(out, filepath.Base(f.URL)+": "+strings.TrimPrefix(f.RuleID, "process."))
	}
	return strings.Join(out, ", ")
}

func TestFileNames(t *testing.T) {
	const s = "SELECT 1;"
	const up, mig = "-- +goose Up\nSELECT 1;", "-- migrate:up\nSELECT 1;"
	for name, c := range map[string]struct {
		files           map[string]string
		changed, edited []string
		want            string
	}{
		"clean":                  {map[string]string{"1_a.sql": s, "2_b.sql": s}, nil, nil, ""},
		"same version":           {map[string]string{"1_a.up.sql": s, "2_b.up.sql": s, "2_c.up.sql": s}, nil, nil, "2_c.up.sql: version-conflict"},
		"same version, branch":   {map[string]string{"2_b.up.sql": s, "2_c.up.sql": s}, []string{"2_b.up.sql"}, nil, "2_b.up.sql: version-conflict"},
		"out of order":           {map[string]string{"1_a.sql": up, "3_c.sql": up, "2_b.sql": up}, []string{"2_b.sql"}, nil, "2_b.sql: version-conflict"},
		"in order":               {map[string]string{"9_a.sql": up, "10_b.sql": up}, []string{"10_b.sql"}, nil, ""},
		"both new":               {map[string]string{"1_a.sql": up, "3_c.sql": up, "4_b.sql": up}, []string{"3_c.sql", "4_b.sql"}, nil, ""},
		"flyway versions":        {map[string]string{"V1.9__a.sql": s, "V1.10__b.sql": s}, []string{"V1.10__b.sql"}, nil, ""},
		"edited":                 {map[string]string{"1_a.sql": up, "2_b.sql": up}, []string{"1_a.sql"}, []string{"1_a.sql"}, "1_a.sql: edited-after-merge"},
		"edited and accepted":    {map[string]string{"1_a.sql": "-- stablgo:ignore process.edited-after-merge reason=\"never deployed\"\n" + s}, []string{"1_a.sql"}, []string{"1_a.sql"}, ""},
		"flyway one underscore":  {map[string]string{"V1__a.sql": s, "V2_b.sql": s, "afterMigrate.sql": s}, nil, nil, "V2_b.sql: file-will-be-skipped"},
		"golang-migrate no up":   {map[string]string{"1_a.up.sql": s, "2_b.sql": s}, nil, nil, "2_b.sql: file-will-be-skipped"},
		"goose no marker":        {map[string]string{"1_a.sql": up, "2_b.sql": s}, nil, nil, "2_b.sql: file-will-be-skipped"},
		"dbmate no number":       {map[string]string{"1_a.sql": mig, "b.sql": mig}, nil, nil, "b.sql: file-will-be-skipped"},
		"drizzle not in journal": {map[string]string{"meta/_journal.json": `{"entries":[{"tag":"0000_a"}]}`, "0000_a.sql": s, "0001_b.sql": s}, nil, nil, "0001_b.sql: file-will-be-skipped"},
	} {
		t.Run(name, func(t *testing.T) {
			if got := names(t, c.files, c.changed, c.edited); got != c.want {
				t.Errorf("got %q, want %q", got, c.want)
			}
		})
	}
	// Prisma keeps every migration in a folder of its own.
	if got := names(t, map[string]string{"migration_lock.toml": "", "1_a/migration.sql": s, "2_b/up.sql": s}, nil, nil); got != "up.sql: file-will-be-skipped" {
		t.Errorf("prisma: %q", got)
	}
}

// A json column breaks queries that compare rows. Nobody has such a query on a
// table that is only being created.
func TestJSONInNewTable(t *testing.T) {
	for sql, want := range map[string]scanner.Severity{
		"CREATE TABLE fresh (id bigint PRIMARY KEY, a json)": scanner.SeverityLow,
		"ALTER TABLE users ADD COLUMN a json":                scanner.SeverityMedium,
	} {
		var got []scanner.Severity
		for _, f := range checkSQL(t, "sql", sources.TxFile, "17", sql) {
			if f.RuleID == "perf.json-not-jsonb" {
				got = append(got, f.Severity)
			}
		}
		if len(got) != 1 || got[0] != want {
			t.Errorf("%s: %v, want %s", sql, got, want)
		}
	}
}
