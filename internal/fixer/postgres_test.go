package fixer

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Aycan214/stablgo/internal/analyze"
	"github.com/Aycan214/stablgo/internal/pgwire"
	"github.com/Aycan214/stablgo/internal/scanner"
	"github.com/Aycan214/stablgo/internal/sources"
	"github.com/Aycan214/stablgo/internal/sqlparse"
)

// schemaSQL describes everything a migration can leave behind. Constraint
// names and definitions, index definitions and columns have to match exactly.
const schemaSQL = `SELECT 'column ' || c.oid::regclass || '.' || a.attname || ' ' || format_type(a.atttypid, a.atttypmod) || ' ' || a.attnotnull || ' ' || coalesce(pg_get_expr(d.adbin, d.adrelid), '')
FROM pg_class c JOIN pg_attribute a ON a.attrelid = c.oid LEFT JOIN pg_attrdef d ON d.adrelid = c.oid AND d.adnum = a.attnum
WHERE c.relnamespace NOT IN (SELECT oid FROM pg_namespace WHERE nspname LIKE 'pg\_%' OR nspname = 'information_schema') AND a.attnum > 0 AND NOT a.attisdropped AND c.relkind IN ('r', 'p', 'v', 'm')
UNION ALL SELECT 'constraint ' || conrelid::regclass || ' ' || conname || ' ' || pg_get_constraintdef(oid) || ' ' || convalidated FROM pg_constraint WHERE conrelid <> 0
UNION ALL SELECT 'index ' || pg_get_indexdef(i.indexrelid) || ' ' || i.indisvalid FROM pg_index i JOIN pg_class c ON c.oid = i.indexrelid WHERE c.relnamespace NOT IN (SELECT oid FROM pg_namespace WHERE nspname LIKE 'pg\_%')
ORDER BY 1`

type server struct {
	t   *testing.T
	cfg pgwire.Config
}

func (s server) run(db string, sql ...string) ([][]string, error) {
	c, err := pgwire.Connect(context.Background(), s.cfg.WithDatabase(db))
	if err != nil {
		return nil, err
	}
	defer c.Close()
	var rows [][]string
	for _, q := range sql {
		if rows, err = c.Query(q); err != nil {
			return nil, fmt.Errorf("%w\n%.300s", err, q)
		}
	}
	return rows, nil
}

func (s server) must(db string, sql ...string) [][]string {
	s.t.Helper()
	rows, err := s.run(db, sql...)
	if err != nil {
		s.t.Fatal(err)
	}
	return rows
}

// deploy runs a migration as its tool does.
func (s server) deploy(db string, f sources.File) error {
	parsed, err := sqlparse.Parse(f.SQL)
	if err != nil {
		return err
	}
	switch mode, _ := f.ModeAt(max(0, len(f.SQL)-1)); mode {
	case sources.TxNone:
		var each []string
		for _, st := range parsed.Statements {
			each = append(each, f.SQL[st.Start:st.End(f.SQL)])
		}
		_, err = s.run(db, each...)
	case sources.TxFile:
		_, err = s.run(db, "BEGIN", f.SQL, "COMMIT")
	default:
		_, err = s.run(db, f.SQL)
	}
	return err
}

func (s server) schema(db string) string {
	var b strings.Builder
	for _, r := range s.must(db, schemaSQL) {
		b.WriteString(r[0] + "\n")
	}
	return b.String()
}

func connect(t *testing.T) server {
	urls := strings.Fields(os.Getenv("STABLGO_TEST_DB"))
	if len(urls) == 0 {
		t.Skip("STABLGO_TEST_DB is not set")
	}
	cfg, err := pgwire.ParseURL(urls[len(urls)-1])
	if err != nil {
		t.Fatal(err)
	}
	return server{t, cfg}
}

// compare deploys the original and the fixed files on copies of a database and
// returns how many findings were fixed.
func (s server) compare(template string, p *Plan, set sources.Set, fresh map[string]bool) (int, error) {
	edits := map[string]string{}
	for _, c := range p.Changes {
		edits[c.abs] = c.New
	}
	if len(edits) == 0 {
		return 0, nil
	}
	var schemas [2]string
	for i, files := range [][]sources.File{set.Files, set.Edit(edits).Files} {
		db := fmt.Sprintf("%s_%d", template, i)
		s.must("postgres", "DROP DATABASE IF EXISTS "+db, "CREATE DATABASE "+db+" TEMPLATE "+template)
		for _, f := range files {
			if _, edited := edits[f.Abs]; fresh[f.Abs] || edited {
				if err := s.deploy(db, f); err != nil {
					if i == 0 {
						return 0, nil // the original doesn't run on an empty database
					}
					return 0, fmt.Errorf("the fixed %s fails: %w", f.Path, err)
				}
			}
		}
		schemas[i] = s.schema(db)
	}
	if schemas[0] != schemas[1] {
		a, b := strings.Split(schemas[0], "\n"), strings.Split(schemas[1], "\n")
		for i := range min(len(a), len(b)) {
			if a[i] != b[i] {
				return 0, fmt.Errorf("the schemas differ:\n  original %s\n  fixed    %s", a[i], b[i])
			}
		}
		return 0, fmt.Errorf("the schemas differ: %d and %d objects", len(a), len(b))
	}
	return len(p.Fixed), nil
}

// The fixed migration has to run, and end in exactly the same schema.
func TestSameSchemaOnPostgres(t *testing.T) {
	s := connect(t)
	version := s.must("postgres", "SELECT current_setting('server_version_num')::int / 10000")[0][0]
	target = scanner.Postgres{TargetVersion: version, Source: "test"}
	defer func() { target = scanner.Postgres{} }()
	fixed := 0
	for i, sql := range []string{
		"CREATE INDEX i ON users (age);\nSELECT 1;",
		"CREATE UNIQUE INDEX i ON users USING btree (lower(email) DESC NULLS LAST, age) INCLUDE (name) WHERE age > 3;\nSELECT 1;",
		`CREATE INDEX "Mixed Case" ON users USING gin (to_tsvector('simple', name)) WITH (fastupdate = off);` + "\nSELECT 1;",
		"DROP INDEX old_idx;\nALTER TABLE users ADD COLUMN z int;",
		"ALTER TABLE orders ADD CONSTRAINT fk FOREIGN KEY (user_id) REFERENCES users (id) ON DELETE CASCADE ON UPDATE SET NULL DEFERRABLE INITIALLY DEFERRED;",
		"ALTER TABLE orders ADD FOREIGN KEY (user_id) REFERENCES users;",
		"ALTER TABLE users ADD CONSTRAINT c CHECK (age > 0 AND name <> 'x');\nALTER TABLE users ADD CHECK (age < 200);",
		"ALTER TABLE users ALTER COLUMN name SET NOT NULL;\nCREATE INDEX i ON users (name);",
		"ALTER TABLE users ADD CONSTRAINT u UNIQUE (email, name);\nALTER TABLE orders ADD COLUMN z int;",
		"ALTER TABLE users ADD UNIQUE (email) INCLUDE (age);",
		"ALTER TABLE orders ADD COLUMN owner bigint DEFAULT 1 REFERENCES users (id);",
		"ALTER TABLE users ADD COLUMN level int DEFAULT 1 CHECK (level > 0);",
		"ALTER TABLE users ADD COLUMN code text UNIQUE;\nALTER TABLE orders DROP COLUMN total;",
		"ALTER TABLE users DROP CONSTRAINT users_pkey;\nALTER TABLE users ADD PRIMARY KEY (id);",
		"CREATE TABLE fresh (id bigint PRIMARY KEY, user_id bigint REFERENCES users (id));\nCREATE INDEX i ON fresh (user_id);\nCREATE INDEX j ON users (age);",
		"REINDEX TABLE users;\nSELECT 1;",
		"ALTER TABLE users ADD CHECK (age > 0);\nALTER TABLE users ADD CHECK (age < 200);\nALTER TABLE users ADD CHECK (age < length(name));",
		"ALTER TABLE orders ADD FOREIGN KEY (user_id) REFERENCES users;\nALTER TABLE orders ADD FOREIGN KEY (user_id) REFERENCES users ON DELETE CASCADE;",
		"ALTER TABLE users ADD UNIQUE (email);\nALTER TABLE users ADD UNIQUE (email);",
	} {
		for tool, files := range map[string][2]string{"sql": {"%s", "%s"}, "goose": {"-- +goose Up\n%s", "-- +goose Up\n%s\n-- +goose Down\nSELECT 1;\n"}} {
			dir := project(t, map[string]string{"001_a.sql": fmt.Sprintf(files[0], base), "002_new.sql": fmt.Sprintf(files[1], sql)})
			p, set := plan(t, dir, "new")
			template := fmt.Sprintf("stablgo_fix_%d_%s", i, tool)
			s.must("postgres", "DROP DATABASE IF EXISTS "+template, "CREATE DATABASE "+template)
			s.must(template, base)
			fresh := map[string]bool{}
			for _, f := range set.Files {
				fresh[f.Abs] = strings.Contains(f.Path, "new")
			}
			n, err := s.compare(template, p, set, fresh)
			if err != nil {
				t.Errorf("%s: %s\n%v\n%v", tool, sql, err, contents(p, dir))
			}
			fixed += n
			for _, db := range []string{template, template + "_0", template + "_1"} {
				s.must("postgres", "DROP DATABASE IF EXISTS "+db)
			}
		}
	}
	t.Logf("%d findings fixed", fixed)
	if fixed < 40 {
		t.Errorf("only %d findings were fixed", fixed)
	}
}

// TestProject replays the migrations of a real project, given in
// STABLGO_TEST_MIGRATIONS, and fixes each one as if it were new.
func TestProject(t *testing.T) {
	dir := os.Getenv("STABLGO_TEST_MIGRATIONS")
	if dir == "" {
		t.Skip("STABLGO_TEST_MIGRATIONS is not set")
	}
	s := connect(t)
	all, err := sources.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	template := "stablgo_project_" + strings.ToLower(filepath.Base(dir))
	s.must("postgres", "DROP DATABASE IF EXISTS "+template, "CREATE DATABASE "+template)
	fixed, touched, failed := 0, 0, 0
	for i, f := range all.Files {
		if i > 0 {
			set := sources.Set{Files: all.Files[:i+1]}
			p, err := Build(context.Background(), set, analyze.Options{Base: "main", Changed: map[string]bool{f.Abs: true}}, func(x sources.File) bool { return x.Abs == f.Abs })
			if err != nil {
				t.Fatal(err)
			}
			n, err := s.compare(template, p, set, map[string]bool{f.Abs: true})
			if err != nil {
				t.Errorf("%s: %v", f.Path, err)
			}
			if n > 0 {
				fixed, touched = fixed+n, touched+1
			}
		}
		if err := s.deploy(template, f); err != nil {
			failed++
		}
	}
	t.Logf("%d findings fixed in %d of %d migrations; %d migrations don't run on an empty database", fixed, touched, len(all.Files), failed)
	for _, db := range []string{template + "_0", template + "_1", template} {
		s.must("postgres", "DROP DATABASE IF EXISTS "+db)
	}
}
