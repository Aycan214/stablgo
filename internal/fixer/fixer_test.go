package fixer

import (
	"context"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/Aycan214/stablgo/internal/analyze"
	"github.com/Aycan214/stablgo/internal/scanner"
	"github.com/Aycan214/stablgo/internal/sources"
)

const base = `CREATE TABLE users (id bigint PRIMARY KEY, email varchar(100), name text, age int);
CREATE TABLE orders (id bigint PRIMARY KEY, user_id bigint, status text, total numeric);
CREATE INDEX old_idx ON orders (status);
`

// target is the server the fixes are for; empty means nobody said.
var target scanner.Postgres

// project writes files and returns their folder.
func project(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, content := range files {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// plan fixes the files whose name contains fresh.
func plan(t testing.TB, dir, fresh string) (*Plan, sources.Set) {
	t.Helper()
	set, err := sources.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	changed := map[string]bool{}
	for _, f := range set.Files {
		if strings.Contains(filepath.ToSlash(f.Abs), fresh) {
			changed[f.Abs] = true
		}
	}
	p, err := Build(context.Background(), set, analyze.Options{Base: "main", Changed: changed, Postgres: target}, func(f sources.File) bool { return changed[f.Abs] })
	if err != nil {
		t.Fatal(err)
	}
	return p, set
}

func contents(p *Plan, dir string) map[string]string {
	out := map[string]string{}
	root, _ := filepath.EvalSymlinks(dir)
	for _, c := range p.Changes {
		rel, _ := filepath.Rel(root, c.abs)
		out[filepath.ToSlash(rel)] = c.New
	}
	return out
}

func TestToolsGetTheirOwnFiles(t *testing.T) {
	const index = "CREATE INDEX i ON users (age);\nALTER TABLE orders ADD COLUMN note text;"
	for name, c := range map[string]struct {
		files map[string]string
		want  map[string][]string // file → texts it must contain
	}{
		"goose": {map[string]string{"20260101000000_a.sql": "-- +goose Up\n" + base + "-- +goose Down\nDROP TABLE users;\n", "20260201000059_new.sql": "-- +goose Up\n" + index + "\n-- +goose Down\nDROP INDEX i;\n"},
			map[string][]string{"20260201000059_new.sql": {"-- +goose Up\nSET LOCAL lock_timeout = '2s';\nALTER TABLE orders", "-- +goose Down\nDROP INDEX i;"}, "20260201000100_new_index.sql": {"-- +goose NO TRANSACTION\n", "CREATE INDEX CONCURRENTLY i ON users (age);\n\n-- +goose Down\nSELECT 1;"}}},
		"goose, alone in the file": {map[string]string{"00001_a.sql": "-- +goose Up\n" + base, "00002_new.sql": "-- +goose Up\nCREATE INDEX i ON users (age);\n-- +goose Down\nDROP INDEX i;\n"},
			map[string][]string{"00002_new.sql": {"-- +goose NO TRANSACTION\n-- +goose Up\nCREATE INDEX CONCURRENTLY i ON users (age);\n-- +goose Down\nDROP INDEX i;"}}},
		"dbmate": {map[string]string{"20260101000000_a.sql": "-- migrate:up\n" + base + "-- migrate:down\n", "20260201000000_new.sql": "-- migrate:up\nSET lock_timeout = '1s';\nCREATE INDEX i ON users (age);\n\n-- migrate:down\nDROP INDEX i;\n"},
			map[string][]string{"20260201000000_new.sql": {"-- migrate:up transaction:false\nCREATE INDEX CONCURRENTLY i ON users (age);\n\n-- migrate:down\nDROP INDEX i;"}}},
		"sql-migrate": {map[string]string{"1-a.sql": "-- +migrate Up\n" + base, "2-new.sql": "-- +migrate Up\n" + index + "\n-- +migrate Down\nDROP INDEX i;\n"},
			map[string][]string{"3-new_index.sql": {"-- +migrate Up notransaction\n"}, "2-new.sql": {"SET LOCAL lock_timeout"}}},
		"golang-migrate": {map[string]string{"000001_a.up.sql": base, "000001_a.down.sql": "SELECT 1;", "000002_new.up.sql": index, "000002_new.down.sql": "DROP INDEX i;"},
			map[string][]string{"000002_new.up.sql": {"SET LOCAL lock_timeout"}, "000003_new_index.up.sql": {"CREATE INDEX CONCURRENTLY i"}, "000003_new_index.down.sql": {"SELECT 1;"}}},
		"flyway": {map[string]string{"V1__a.sql": base, "V2__new.sql": index, "V3__new_later.sql": "SELECT 1;"},
			map[string][]string{"V2__new.sql": {"SET LOCAL lock_timeout"}, "V2.1__new_index.sql": {"CREATE INDEX CONCURRENTLY i"}}},
		"prisma up to 7.3": {map[string]string{"package.json": `{"devDependencies":{"prisma":"6.1.0"}}`, "m/migration_lock.toml": "", "m/20260101000000_a/migration.sql": base, "m/20260201000000_new/migration.sql": "-- CreateIndex\r\nCREATE INDEX i ON users (age);\r\n\r\n-- AlterTable\r\nALTER TABLE orders ADD COLUMN note text;\r\n"},
			map[string][]string{"m/20260201000000_new/migration.sql": {"-- AlterTable\r\nSET LOCAL lock_timeout = '2s';\r\nALTER TABLE"}, "m/20260201000001_new_index/migration.sql": {"by stablgo fix.\r\nCREATE INDEX CONCURRENTLY i ON users (age);\r\n"}}},
		"prisma from 7.4": {map[string]string{"package.json": `{"devDependencies":{"prisma":"7.4.0"}}`, "m/migration_lock.toml": "", "m/20260101000000_a/migration.sql": base, "m/20260201000000_new/migration.sql": index},
			map[string][]string{"m/20260201000000_new/migration.sql": {"CREATE INDEX CONCURRENTLY i ON users (age);\nSET lock_timeout = '2s';\nALTER TABLE orders"}}},
	} {
		dir := project(t, c.files)
		p, _ := plan(t, dir, "new")
		got := contents(p, dir)
		if len(got) != len(c.want) {
			t.Errorf("%s: %d files, want %d: %v", name, len(got), len(c.want), got)
		}
		for file, texts := range c.want {
			for _, text := range texts {
				if !strings.Contains(got[file], text) {
					t.Errorf("%s: %s lacks %q:\n%s", name, file, text, got[file])
				}
			}
		}
	}
}

// What can't be done safely is left alone, with the reason.
func TestLeftForAPerson(t *testing.T) {
	for name, c := range map[string]struct {
		files map[string]string
		why   string
	}{
		"used later in the file":   {map[string]string{"1_a.sql": base, "2_new.sql": "CREATE INDEX i ON users (age);\nALTER TABLE users DROP COLUMN age;"}, "line 2 of the file"},
		"unique index used by key": {map[string]string{"1_a.sql": base, "2_new.sql": "CREATE UNIQUE INDEX i ON users (age);\nALTER TABLE orders ADD COLUMN a int REFERENCES users (age);"}, "line 2 of the file"},
		"index goes with column":   {map[string]string{"1_a.sql": base, "2_new.sql": "DROP INDEX old_idx;\nALTER TABLE orders DROP COLUMN status;"}, "line 2 of the file"},
		"index gets a comment":     {map[string]string{"1_a.sql": base, "2_new.sql": "CREATE INDEX i ON users (age);\nCOMMENT ON INDEX i IS 'x';"}, "line 2 of the file"},
		"type is renamed":          {map[string]string{"1_a.sql": base, "2_new.sql": "CREATE INDEX i ON users (age);\nALTER TYPE mood RENAME TO feeling;"}, "line 2 of the file"},
		"next number is taken":     {map[string]string{"1_a.sql": base, "2_new.sql": "CREATE INDEX i ON users (age);\nSELECT 1;", "3_b.sql": "SELECT 1;"}, "already has version 3"},
		"own transaction":          {map[string]string{"1_a.sql": base, "2_new.sql": "BEGIN;\nCREATE INDEX i ON users (age);\nCOMMIT;"}, "BEGIN and COMMIT"},
		"no version in the name":   {map[string]string{"a.sql": base, "new.sql": "CREATE INDEX i ON users (age);\nSELECT 1;"}, "no version"},
		"drizzle":                  {map[string]string{"meta/_journal.json": `{"entries":[{"tag":"0000_a"},{"tag":"0001_new"}]}`, "0000_a.sql": base, "0001_new.sql": "CREATE INDEX i ON users (age);\nSELECT 1;"}, "drizzle-kit generate --custom"},
		"needs a decision":         {map[string]string{"1_a.sql": base, "2_new.sql": "SET lock_timeout = '1s';\nALTER TABLE users ADD COLUMN k uuid DEFAULT gen_random_uuid();"}, "a person has to decide"},
		"several subcommands":      {map[string]string{"1_a.sql": base, "2_new.sql": "SET lock_timeout = '1s';\nALTER TABLE users ALTER COLUMN name SET NOT NULL, ADD COLUMN x int;"}, "several things at once"},
	} {
		dir := project(t, c.files)
		p, _ := plan(t, dir, "new")
		found := false
		for _, l := range p.Left {
			found = found || strings.Contains(l.Why, c.why)
		}
		if !found {
			t.Errorf("%s: %+v %v", name, p.Left, contents(p, dir))
		}
		for file, text := range contents(p, dir) {
			if strings.Contains(text, "CONCURRENTLY") {
				t.Errorf("%s: %s was changed:\n%s", name, file, text)
			}
		}
	}
}

// Only migrations that are new are touched, and only if nobody edited them in
// the meantime.
func TestWrite(t *testing.T) {
	dir := project(t, map[string]string{"1_a.sql": base + "CREATE INDEX x ON users (name);\n", "2_new.sql": "CREATE INDEX i ON users (age);\nSELECT 1;\n"})
	p, _ := plan(t, dir, "new")
	if err := os.WriteFile(filepath.Join(dir, "2_new.sql"), []byte("SELECT 2;"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := p.Write(); err == nil {
		t.Error("overwrote a file that changed")
	}
	if _, err := os.Stat(filepath.Join(dir, "3_new_index.sql")); err == nil {
		t.Error("wrote half of the plan")
	}
	if err := os.WriteFile(filepath.Join(dir, "2_new.sql"), []byte("CREATE INDEX i ON users (age);\nSELECT 1;\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := p.Write(); err != nil {
		t.Fatal(err)
	}
	entries, _ := os.ReadDir(dir)
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	sort.Strings(names)
	if got := strings.Join(names, " "); got != "1_a.sql 2_new.sql 3_new_index.sql" {
		t.Error(got)
	}
	old, _ := os.ReadFile(filepath.Join(dir, "1_a.sql"))
	if !strings.Contains(string(old), "CREATE INDEX x ON users (name)") {
		t.Error("a deployed migration was changed")
	}
	// What was written needs no second fix.
	again, _ := plan(t, dir, "new")
	if len(again.Changes) != 0 {
		t.Errorf("%v", contents(again, dir))
	}
	for _, l := range again.Left {
		if l.Finding.Severity >= scanner.SeverityHigh {
			t.Errorf("%s is left: %s", l.Finding.RuleID, l.Why)
		}
	}
}
