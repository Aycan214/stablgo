package sources

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestTools(t *testing.T) {
	const cic = "CREATE INDEX CONCURRENTLY i ON t (a);\n"
	for name, tc := range map[string]struct {
		files map[string]string // the first .sql file is the one checked
		tool  string
		mode  TxMode
	}{
		"plain":          {map[string]string{"1.sql": cic}, "sql", TxUnknown},
		"goose":          {map[string]string{"1.sql": "-- +goose Up\n" + cic}, "goose", TxFile},
		"goose no tx":    {map[string]string{"1.sql": "-- +goose NO TRANSACTION\n-- +goose Up\n" + cic}, "goose", TxNone},
		"dbmate":         {map[string]string{"1.sql": "-- migrate:up\n" + cic}, "dbmate", TxFile},
		"dbmate no tx":   {map[string]string{"1.sql": "-- migrate:up transaction:false\n" + cic}, "dbmate", TxNone},
		"sql-migrate":    {map[string]string{"1.sql": "-- +migrate Up notransaction\n" + cic}, "sql-migrate", TxNone},
		"atlas":          {map[string]string{"1.sql": cic, "atlas.sum": ""}, "atlas", TxFile},
		"atlas no tx":    {map[string]string{"1.sql": "-- atlas:txmode none\n" + cic, "atlas.sum": ""}, "atlas", TxNone},
		"liquibase":      {map[string]string{"1.sql": "--liquibase formatted sql\n--changeset me:1 runInTransaction:false\n" + cic}, "liquibase", TxNone},
		"prisma":         {map[string]string{"1_a/migration.sql": cic, "migration_lock.toml": ""}, "prisma", TxSingleSend},
		"drizzle":        {map[string]string{"0000_a.sql": cic, "meta/_journal.json": ""}, "drizzle", TxFile},
		"golang-migrate": {map[string]string{"1_a.up.sql": cic, "1_a.down.sql": "DROP TABLE t;"}, "golang-migrate", TxSingleSend},
		"flyway":         {map[string]string{"V1__a.sql": cic, "U1__a.sql": "DROP TABLE t;"}, "flyway", TxSingleSend},
		"supabase":       {map[string]string{"supabase/migrations/1_a.sql": cic}, "supabase", TxUnknown},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			for p, text := range tc.files {
				full := filepath.Join(dir, filepath.FromSlash(p))
				if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(full, []byte(text), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			set, err := Load(dir)
			if err != nil || len(set.Files) != 1 {
				t.Fatalf("err=%v files=%+v", err, set.Files)
			}
			f := set.Files[0]
			if mode, _ := f.ModeAt(strings.Index(f.SQL, "CREATE")); f.Tool != tc.tool || mode != tc.mode {
				t.Errorf("tool %q mode %q, want %q %q", f.Tool, mode, tc.tool, tc.mode)
			}
		})
	}
}

// The part that reverts a migration must disappear without moving the rest.
func TestDownSections(t *testing.T) {
	src := "-- +goose Up\nCREATE TABLE a (x int);\n-- +goose Down\nDROP TABLE a;\n-- +goose Up\nSELECT 1;\n"
	f := File{SQL: src}
	identify(&f, "1.sql", onDisk(), func(string) (TxMode, bool) { return TxSingleSend, true })
	if len(f.SQL) != len(src) || strings.Contains(f.SQL, "DROP") || !strings.Contains(f.SQL, "CREATE TABLE a") || strings.Index(f.SQL, "SELECT 1") != strings.Index(src, "SELECT 1") {
		t.Errorf("%q", f.SQL)
	}
}

func TestFlywayOrder(t *testing.T) {
	want := []string{"V1__a.sql", "V1.1__b.sql", "V1_2__c.sql", "V2__d.sql", "V2.1__e.sql", "V10__f.sql", "R__views.sql"}
	for i, a := range want {
		for j, b := range want {
			if got := runOrder(filepath.Join("db", a), filepath.Join("db", b)); (got < 0) != (i < j) || (got > 0) != (i > j) {
				t.Errorf("%s and %s: %d", a, b, got)
			}
		}
	}
}

func TestNaturalOrder(t *testing.T) {
	names := []string{"10_a.sql", "2_a.sql", "1/x.sql", "1_a.sql", "V1.10__a.sql", "V1.9__a.sql", "20260101000000_b.sql", "0002_z.sql"}
	slices.SortFunc(names, natural)
	if got := strings.Join(names, " "); got != "1/x.sql 1_a.sql 2_a.sql 0002_z.sql 10_a.sql 20260101000000_b.sql V1.9__a.sql V1.10__a.sql" {
		t.Error(got)
	}
}
