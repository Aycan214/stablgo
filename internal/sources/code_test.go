package sources

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Aycan214/stablgo/internal/sqlparse"
)

func put(t *testing.T, files map[string]string) {
	t.Helper()
	t.Chdir(t.TempDir())
	for name, text := range files {
		if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(name, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

const typeorm = `import { MigrationInterface, QueryRunner } from 'typeorm'
export class A implements MigrationInterface {
  async up(q: QueryRunner) {
    await q.query('ALTER TABLE a ADD b int')
    // stablgo:ignore data.drop-table
    await q.query(` + "`\n      DROP TABLE a;\n      DROP TABLE b`" + `)
    const { table } = await q.query('SELECT 1')
    await q.query('DROP TABLE "' + table + '"')
    await q.commitTransaction()
    await q.query('CREATE INDEX CONCURRENTLY i ON c (d)')
  }
}
`

func TestLoadCode(t *testing.T) {
	const up = "exports.up = knex => knex.schema.dropTable('a')"
	put(t, map[string]string{
		"package.json":                "{}",
		"migrations/20260101_a.js":    up,
		"migrations/20260102_b.ts":    "export async function up(knex: Knex) { await knex.raw('DROP TABLE b') }",
		"migrations/20260102_b.js":    up, // compiled
		"migrations/20260102_b.d.ts":  "export declare function up(knex: Knex): Promise<void>",
		"migrations/20260103_c.sql":   "DROP TABLE c;",
		"migrations/20260104_d.ts":    "export const up = async (thing) => { await thing.go() }",
		"migrations/helpers.ts":       "export const add = 1",
		"dist/migrations/20260101.js": up,
		"src/app.ts":                  up,
		"src/20260105_e.js":           up,
	})
	set, err := Load(".")
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, f := range set.Files {
		got = append(got, f.Path+" "+f.Tool)
	}
	if s := strings.Join(got, ", "); s != "migrations/20260101_a.js knex, migrations/20260102_b.ts knex, migrations/20260103_c.sql sql, src/20260105_e.js knex" {
		t.Errorf("files: %s", s)
	}
	if len(set.Unread) != 1 || set.Unread[0] != "migrations/20260104_d.ts" {
		t.Errorf("unread: %v", set.Unread)
	}
	// A file that somebody names is a migration, wherever it is.
	if set, err := Load("src/app.ts"); err != nil || len(set.Files) != 1 {
		t.Errorf("%v, %v", set.Files, err)
	}
}

func TestParseCode(t *testing.T) {
	put(t, map[string]string{"migrations/1_a.ts": typeorm})
	set, err := Load("migrations")
	if err != nil {
		t.Fatal(err)
	}
	f := set.Files[0]
	parsed, err := f.Parse()
	if err != nil {
		t.Fatal(err)
	}
	want := []struct {
		text string
		line int
		mode TxMode
	}{
		{"ALTER TABLE a ADD b int", 4, TxFile},
		{"DROP TABLE a", 7, TxFile},
		{"DROP TABLE b", 8, TxFile},
		{"SELECT 1", 9, TxFile},
		{`DROP TABLE "«table»"`, 10, TxFile},
		{"CREATE INDEX CONCURRENTLY i ON c (d)", 12, TxNone},
	}
	if len(parsed.Statements) != len(want) {
		t.Fatalf("statements = %+v", parsed.Statements)
	}
	for i, w := range want {
		s := parsed.Statements[i]
		mode, _ := f.ModeAt(s.Start)
		if strings.TrimSpace(s.Text) != w.text || s.Line != w.line || mode != w.mode {
			t.Errorf("statement %d = %q, line %d, mode %v; want %q, line %d, mode %v", i, s.Text, s.Line, mode, w.text, w.line, w.mode)
		}
		if !strings.HasPrefix(f.SQL[s.Start:], s.Text) {
			t.Errorf("statement %d starts at %q", i, f.SQL[s.Start:min(s.Start+20, len(f.SQL))])
		}
		if (s.Err != nil) != (i == 4) {
			t.Errorf("statement %d: err = %v", i, s.Err)
		}
	}
	first := func(s sqlparse.Statement) string {
		from, to := f.InSource(s)
		return typeorm[from:to]
	}
	if s := first(parsed.Statements[1]); s != "DROP TABLE a;" {
		t.Errorf("in the source it is %q", s)
	}
	// The comment is about the statement after it.
	if n := parsed.Comments; len(n) != 1 || n[0].Text != "-- stablgo:ignore data.drop-table" || n[0].Line != 5 || n[0].Start > parsed.Statements[1].Start || n[0].Start <= parsed.Statements[0].Start {
		t.Errorf("comments = %+v", n)
	}
}

func TestEditCode(t *testing.T) {
	put(t, map[string]string{"migrations/1_a.ts": typeorm, "migrations/2_b.sql": "DROP TABLE x;"})
	set, err := Load("migrations")
	if err != nil {
		t.Fatal(err)
	}
	abs := Resolve("migrations/1_a.ts")
	edited := set.Edit(map[string]string{abs: strings.Replace(typeorm, "ADD b int", "ADD c int", 1)})
	if len(edited.Files) != 2 || !strings.HasPrefix(edited.Files[0].SQL, "ALTER TABLE a ADD c int") || edited.Files[1].SQL != "DROP TABLE x;" {
		t.Errorf("files = %+v", edited.Files)
	}
	// While somebody types, it may not be a migration for a moment.
	if edited = set.Edit(map[string]string{abs: "import"}); len(edited.Files) != 1 {
		t.Errorf("files = %+v", edited.Files)
	}
}

func TestDatabaseOfCode(t *testing.T) {
	for deps, foreign := range map[string]bool{
		`"mysql2": "3"`:            true,
		`"mysql2": "3", "pg": "8"`: false,
		`"knex": "3"`:              false,
	} {
		put(t, map[string]string{"package.json": `{"dependencies": {` + deps + `}}`, "migrations/20260101_a.js": "exports.up = knex => knex.schema.dropTable('a')"})
		set, err := Load("migrations")
		if (err != nil || len(set.Foreign) > 0) != foreign {
			t.Errorf("%s: foreign = %+v, err = %v", deps, set.Foreign, err)
		}
	}
}
