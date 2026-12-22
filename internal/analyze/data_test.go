package analyze

import (
	"strings"
	"testing"

	"github.com/Aycan214/stablgo/internal/rules"
	"github.com/Aycan214/stablgo/internal/scanner"
	"github.com/Aycan214/stablgo/internal/sources"
)

const dataBase = base + `
CREATE TABLE items (id bigint PRIMARY KEY, order_id bigint REFERENCES orders (id), qty bigint NOT NULL DEFAULT 1, note text DEFAULT 'x',
	price numeric(12,4), sku text UNIQUE, seen timestamptz, score float8, feeling mood, CONSTRAINT qty_ok CHECK (qty > 0));
CREATE TABLE seats (a int, b int, c int REFERENCES orders (id), note text, UNIQUE (a, b));
CREATE VIEW order_list AS SELECT o.id FROM orders o;
CREATE SCHEMA app;
CREATE TABLE app.a (x int);
`

type dataCase struct {
	sql  string
	want string // rules, space-separated
	// evidence and check must appear in the first finding.
	evidence, check string
}

var dataCases = map[string][]dataCase{
	"drop": {
		{"DROP TABLE users", "data.drop-table", "public.users", ""},
		{"DROP TABLE users, orders", "data.drop-table data.drop-table", "", ""},
		{"DROP TABLE orders CASCADE", "data.cascade-drop data.drop-table", "", ""},
		{"CREATE TABLE fresh (a int); DROP TABLE fresh", "", "", ""},
		{"DROP MATERIALIZED VIEW stats", "compat.drop-breaks-running-app", "public.stats", ""},
		{"ALTER TABLE users DROP COLUMN bio", "data.drop-column", "public.users.bio", ""},
		{"ALTER TABLE users ADD COLUMN a int; ALTER TABLE users DROP COLUMN a", "", "", ""},
		{"ALTER TABLE users DROP COLUMN id", "data.drop-column data.drop-column-drops-key", "", ""},
		{"ALTER TABLE items DROP COLUMN sku", "data.drop-column", "", ""}, // nothing is left to be unique
		{"ALTER TABLE seats DROP COLUMN b", "data.drop-column data.drop-column-drops-key", "", ""},
		{"ALTER TABLE users DROP CONSTRAINT users_pkey, DROP COLUMN id, ADD CONSTRAINT users_pkey PRIMARY KEY (email)", "data.drop-column data.unique-on-existing-data", "", ""},
		{"ALTER TABLE users DROP COLUMN id; ALTER TABLE users ADD PRIMARY KEY (email)", "data.drop-column data.unique-on-existing-data", "", ""},
		{"DROP SCHEMA app CASCADE", "data.drop-schema-cascade", "app.a", ""},
		{"DROP SCHEMA app", "", "", ""},
		{"DROP TYPE mood CASCADE", "data.cascade-drop", "public.items.feeling", ""},
		{"DROP TYPE mood", "", "", ""},
		{"DROP FUNCTION steady() CASCADE", "compat.drop-breaks-running-app data.cascade-drop", "steady", ""},
		{"DROP EXTENSION hstore CASCADE", "data.cascade-drop", "hstore", ""},
		{"TRUNCATE users", "data.truncate", "", ""},
		{"TRUNCATE orders CASCADE", "data.truncate", "CASCADE also empties public.items", ""},
		{"CREATE TABLE fresh (a int); TRUNCATE fresh", "", "", ""},
	},
	"rename as drop and add": {
		{`ALTER TABLE users DROP COLUMN name, ADD COLUMN full_name text`, "data.rename-as-drop-add", "full_name", ""},
		{`ALTER TABLE users DROP COLUMN created; ALTER TABLE users ADD COLUMN created_at timestamp`, "data.rename-as-drop-add", "created_at", ""},
		{`ALTER TABLE users ADD COLUMN created_at timestamp; ALTER TABLE users DROP COLUMN created`, "data.rename-as-drop-add", "created_at", ""},
		{`ALTER TABLE users DROP COLUMN bio; ALTER TABLE users ADD COLUMN headline text`, "data.rename-as-drop-add", "headline", ""},
		{`ALTER TABLE users DROP COLUMN bio; ALTER TABLE users ADD COLUMN bio text`, "data.drop-column", "public.users.bio", ""},
		{`ALTER TABLE users DROP COLUMN bio; ALTER TABLE users ADD COLUMN headline int`, "data.drop-column", "", ""},
		{`ALTER TABLE users ADD COLUMN headline text; UPDATE users SET headline = bio WHERE id = 1; ALTER TABLE users DROP COLUMN bio`, "data.drop-column", "", ""},
		{`ALTER TABLE users DROP COLUMN bio; ALTER TABLE orders ADD COLUMN bio2 text`, "data.drop-column", "", ""},
	},
	"narrowing": {
		{"ALTER TABLE items ALTER COLUMN qty TYPE int", "data.narrowing-type-change", "bigint → integer", "BETWEEN -2147483648 AND 2147483647"},
		{"ALTER TABLE users ALTER COLUMN age TYPE bigint", "", "", ""},
		{"ALTER TABLE users ALTER COLUMN email TYPE varchar(50)", "data.narrowing-type-change", "makes the migration fail", "length(email) <= 50"},
		{"ALTER TABLE users ALTER COLUMN email TYPE varchar(50) USING email::varchar(50)", "data.narrowing-type-change", "silently lost", "length(email) <= 50"},
		{"ALTER TABLE users ALTER COLUMN email TYPE varchar(50) USING left(email, 50)", "", "", ""},
		{"ALTER TABLE users ALTER COLUMN email TYPE text", "", "", ""},
		{"ALTER TABLE items ALTER COLUMN price TYPE numeric(12,2)", "data.narrowing-type-change", "silently lost", "round(price, 2)"},
		{"ALTER TABLE items ALTER COLUMN price TYPE numeric(14,4)", "", "", ""},
		{"ALTER TABLE items ALTER COLUMN price TYPE numeric(10,4)", "data.narrowing-type-change", "makes the migration fail", "abs(price) < 1e6"},
		{"ALTER TABLE items ALTER COLUMN score TYPE int", "data.narrowing-type-change", "silently lost", "trunc(score)"},
		{"ALTER TABLE items ALTER COLUMN seen TYPE date", "data.narrowing-type-change", "silently lost", "date_trunc('day', seen)"},
		{"ALTER TABLE items ALTER COLUMN sku TYPE uuid USING sku::uuid", "data.narrowing-type-change", "isn't valid", "pg_input_is_valid(sku, 'uuid')"},
		{"ALTER TABLE unknown_table ALTER COLUMN a TYPE int", "", "", ""},
	},
	"required columns": {
		{"ALTER TABLE users ADD COLUMN a int NOT NULL", "data.not-null-without-default", "public.users", ""},
		{"ALTER TABLE users ADD COLUMN a int NOT NULL DEFAULT NULL", "data.not-null-without-default", "", ""},
		{"ALTER TABLE users ADD COLUMN a int NOT NULL DEFAULT 0", "", "", ""},
		{"ALTER TABLE users ADD COLUMN a int", "", "", ""},
		{"ALTER TABLE users ADD COLUMN a bigserial NOT NULL", "", "", ""},
		{"ALTER TABLE users ADD COLUMN a int NOT NULL GENERATED ALWAYS AS IDENTITY", "", "", ""},
		{"CREATE TABLE fresh (a int); ALTER TABLE fresh ADD COLUMN b int NOT NULL", "", "", ""},
	},
	"rows": {
		{"UPDATE users SET age = 1", "data.unbounded-dml", "updated", ""},
		{"UPDATE users SET age = 1 WHERE age > 5", "", "", ""},
		{"ALTER TABLE users ADD COLUMN a int; UPDATE users SET a = 1 WHERE a IS NULL", "data.unbounded-dml", "", ""},
		{"UPDATE users SET age = 1 WHERE age IS NULL", "", "", ""},
		{"DELETE FROM users", "data.unbounded-dml", "deleted", ""},
		{"DELETE FROM users WHERE id < 100", "", "", ""},
		{"CREATE TABLE fresh (a int); UPDATE fresh SET a = 1; DELETE FROM fresh", "", "", ""},
	},
	"constraints": {
		{"ALTER TABLE items DROP CONSTRAINT qty_ok", "data.drop-constraint", "CHECK qty_ok", ""},
		{"ALTER TABLE items DROP CONSTRAINT items_order_id_fkey", "data.drop-constraint", "FOREIGN KEY", ""},
		{"ALTER TABLE items DROP CONSTRAINT items_order_id_fkey; ALTER TABLE items ADD CONSTRAINT other FOREIGN KEY (order_id) REFERENCES orders (id) ON DELETE CASCADE NOT VALID", "", "", ""},
		{"ALTER TABLE seats DROP CONSTRAINT seats_c_fkey; ALTER TABLE seats DROP COLUMN c", "data.drop-column", "", ""},
		{"ALTER TABLE seats DROP CONSTRAINT seats_c_fkey; DROP TABLE seats", "data.drop-table", "", ""},
		{"ALTER TABLE seats DROP CONSTRAINT seats_c_fkey; DROP TABLE orders", "data.drop-table", "", ""},
		{"ALTER TABLE seats DROP CONSTRAINT seats_c_fkey; ALTER TABLE seats DROP COLUMN note", "data.drop-column data.drop-constraint", "", ""},
		{"ALTER TABLE items DROP CONSTRAINT qty_ok, ADD CONSTRAINT qty_ok CHECK (qty > 1) NOT VALID", "", "", ""},
		{"ALTER TABLE users ADD CONSTRAINT c CHECK (name IS NOT NULL) NOT VALID; ALTER TABLE users VALIDATE CONSTRAINT c; ALTER TABLE users ALTER name SET NOT NULL; ALTER TABLE users DROP CONSTRAINT c", "", "", ""},
		{"CREATE UNIQUE INDEX CONCURRENTLY u ON users (email)", "data.unique-on-existing-data", "public.users", "GROUP BY email HAVING count(*) > 1"},
		{"CREATE UNIQUE INDEX CONCURRENTLY u ON users (lower(email)) WHERE age > 1", "data.unique-on-existing-data", "an expression", "SELECT lower(email), count(*) FROM users WHERE age > 1 GROUP BY lower(email)"},
		{"CREATE UNIQUE INDEX CONCURRENTLY u ON users (id, email)", "", "", ""},
		{"ALTER TABLE users ADD COLUMN a text; CREATE UNIQUE INDEX CONCURRENTLY u ON users (a)", "", "", ""},
		{"ALTER TABLE users ADD CONSTRAINT u UNIQUE (email, name)", "data.unique-on-existing-data", "", "GROUP BY email, name"},
		{"CREATE INDEX CONCURRENTLY u ON users (email)", "", "", ""},
	},
	"compat": {
		{"ALTER TABLE users RENAME COLUMN bio TO about", "compat.rename-breaks-running-app", "public.users.bio → about", ""},
		{"ALTER TABLE users RENAME TO people", "compat.rename-breaks-running-app", "public.users → people", ""},
		{"ALTER TABLE users RENAME TO people; CREATE VIEW users AS SELECT * FROM people", "", "", ""},
		{"ALTER TABLE users ADD COLUMN a int; ALTER TABLE users RENAME COLUMN a TO b", "", "", ""},
		{"ALTER VIEW order_list RENAME TO orders_v", "compat.rename-breaks-running-app", "", ""},
		{"ALTER INDEX orders_status_idx RENAME TO x", "", "", ""},
		{"ALTER TABLE items RENAME CONSTRAINT qty_ok TO qty_positive", "", "", ""},
		{"ALTER TABLE users SET SCHEMA app", "compat.rename-breaks-running-app", "app.users", ""},
		{"ALTER TYPE mood RENAME VALUE 'ok' TO 'fine'", "compat.rename-breaks-running-app", "'ok' → 'fine'", ""},
		{"ALTER TABLE items ALTER COLUMN qty DROP DEFAULT", "compat.drop-default-breaks-inserts", "NOT NULL", ""},
		{"ALTER TABLE items ALTER COLUMN note DROP DEFAULT", "compat.drop-default-breaks-inserts", "store NULL", ""},
		{"ALTER TABLE items ALTER COLUMN note SET DEFAULT 'y'", "", "", ""},
		{"ALTER TABLE items ALTER COLUMN sku DROP DEFAULT", "", "", ""}, // it has none
		{"ALTER TABLE items ALTER COLUMN sku SET DEFAULT 'a'; ALTER TABLE items ALTER COLUMN sku DROP DEFAULT", "compat.drop-default-breaks-inserts", "store NULL", ""},
		{"ALTER TABLE unknown_table ALTER COLUMN c DROP DEFAULT", "compat.drop-default-breaks-inserts", "lose their value", ""},
		{"DROP VIEW order_list", "compat.drop-breaks-running-app", "public.order_list", ""},
		{"DROP VIEW order_list; CREATE VIEW order_list AS SELECT id FROM orders", "", "", ""},
		{"CREATE VIEW fresh AS SELECT 1 AS a; DROP VIEW fresh", "", "", ""},
		{"DROP FUNCTION price(bigint)", "compat.drop-breaks-running-app", "price()", ""},
		{"DROP FUNCTION price(bigint); CREATE FUNCTION price(bigint, int) RETURNS int LANGUAGE sql AS 'SELECT 1'", "", "", ""},
		{"CREATE FUNCTION trg() RETURNS trigger LANGUAGE plpgsql AS 'BEGIN RETURN NEW; END'; DROP FUNCTION trg()", "", "", ""},
		{"ALTER TABLE users ENABLE ROW LEVEL SECURITY", "compat.rls-without-policy", "public.users has no policy", ""},
		{"ALTER TABLE users ENABLE ROW LEVEL SECURITY; CREATE POLICY p ON users USING (true)", "", "", ""},
		{"CREATE POLICY p ON users USING (true); DROP POLICY p ON users; ALTER TABLE users ENABLE ROW LEVEL SECURITY", "compat.rls-without-policy", "", ""},
		{"CREATE TABLE fresh (id bigint PRIMARY KEY); ALTER TABLE fresh ENABLE ROW LEVEL SECURITY", "", "", ""},
		{"ALTER SCHEMA app RENAME TO app2", "compat.rename-breaks-running-app", "app → app2", ""},
		{"ALTER SCHEMA app RENAME TO app2; DROP TABLE app2.a", "compat.rename-breaks-running-app data.drop-table", "app → app2", ""},
		{"CREATE SCHEMA fresh; ALTER SCHEMA fresh RENAME TO fresh2", "", "", ""},
		{"ALTER TABLE items ALTER COLUMN qty DROP DEFAULT; ALTER TABLE items ALTER COLUMN qty SET DEFAULT 2", "", "", ""},
		{"ALTER TABLE items ALTER COLUMN qty DROP DEFAULT, ALTER COLUMN qty TYPE bigint, ALTER COLUMN qty SET DEFAULT 2", "", "", ""},
		{"ALTER TABLE items ALTER COLUMN qty DROP NOT NULL, ALTER COLUMN qty DROP DEFAULT", "compat.drop-default-breaks-inserts", "store NULL", ""},
		{"ALTER TABLE users ADD COLUMN a int NOT NULL DEFAULT 0; ALTER TABLE users ALTER COLUMN a DROP DEFAULT", "compat.drop-default-breaks-inserts", "doesn't know", ""},
		{"ALTER TABLE users ADD COLUMN a int DEFAULT 0; ALTER TABLE users ALTER COLUMN a DROP DEFAULT", "", "", ""},
	},
}

func TestDataRules(t *testing.T) {
	seen := map[string]bool{}
	for group, cases := range dataCases {
		t.Run(group, func(t *testing.T) {
			for _, c := range cases {
				var findings []scanner.Finding
				for _, f := range checkOn(t, dataBase, "sql", sources.TxUnknown, "", t2+c.sql) {
					if f.Category == scanner.CategoryData || f.Category == scanner.CategoryCompat {
						findings = append(findings, f)
						seen[f.RuleID] = true
					}
				}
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
				if !strings.Contains(findings[0].CheckSQL, c.check) || c.check == "" && findings[0].CheckSQL != "" {
					t.Errorf("%s\n  check %q, want %q", c.sql, findings[0].CheckSQL, c.check)
				}
				for _, f := range findings {
					checkFix(t, dataBase, t2+c.sql, f)
				}
			}
		})
	}
	for _, r := range rules.All() {
		if (r.Category == scanner.CategoryData || r.Category == scanner.CategoryCompat) && !seen[r.ID] {
			t.Errorf("no case triggers %s", r.ID)
		}
	}
}

// Whether the rename is a guess decides if it can fail someone's gate.
func TestRenameConfidence(t *testing.T) {
	for sql, want := range map[string]scanner.Confidence{
		"ALTER TABLE users DROP COLUMN name, ADD COLUMN full_name text": scanner.ConfidenceLikely,
		"ALTER TABLE users DROP COLUMN bio, ADD COLUMN headline text":   scanner.ConfidenceReview,
	} {
		for _, f := range checkSQL(t, "sql", "", "", t2+sql) {
			if f.RuleID == "data.rename-as-drop-add" && f.Confidence != want {
				t.Errorf("%s: confidence %s, want %s", sql, f.Confidence, want)
			}
		}
	}
}

// PostgreSQL 16 added pg_input_is_valid; older servers must not get it.
func TestCheckQueryFitsVersion(t *testing.T) {
	f := checkOn(t, dataBase, "sql", "", "15", t2+"ALTER TABLE items ALTER COLUMN sku TYPE uuid USING sku::uuid")
	for _, x := range f {
		if x.CheckSQL != "" {
			t.Errorf("PostgreSQL 15 got %q", x.CheckSQL)
		}
	}
}
