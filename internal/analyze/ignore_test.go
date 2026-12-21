package analyze

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/Aycan214/stablgo/internal/ignore"
	"github.com/Aycan214/stablgo/internal/scanner"
	"github.com/Aycan214/stablgo/internal/sources"
)

func runIgnore(t *testing.T, sql string, opts ignore.Options) *scanner.Report {
	t.Helper()
	opts.Now = time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	rep, err := Run(context.Background(), sources.Set{Files: []sources.File{{Path: "1.sql", SQL: sql}}}, Options{Ignore: opts})
	if err != nil {
		t.Fatal(err)
	}
	return rep
}

func TestIgnoreComments(t *testing.T) {
	const drop = "DROP TABLE users;"
	for name, c := range map[string]struct {
		sql  string
		left string // findings that stay
		tool string // of the first accepted finding, "" for none
		note string
	}{
		"next statement":    {"SET lock_timeout='1s';\n-- stablgo:ignore data.drop-table reason=\"moved to people\"\n" + drop + "\nDROP TABLE orders;", "data.drop-table", "stablgo", ""},
		"same line":         {"SET lock_timeout='1s';\n" + drop + " -- stablgo:ignore data.drop-table\nDROP TABLE orders;", "data.drop-table", "stablgo", ""},
		"inside":            {"SET lock_timeout='1s';\nDROP TABLE -- stablgo:ignore data.drop-table\n users;", "", "stablgo", ""},
		"block comment":     {"SET lock_timeout='1s';\n/* stablgo:ignore data.drop-table */\n" + drop, "", "stablgo", ""},
		"several and glob":  {"-- stablgo:ignore data.*, lock.missing-lock-timeout\n" + drop, "", "stablgo", ""},
		"whole file":        {"SET lock_timeout='1s';\n" + drop + "\nDROP TABLE orders;\n-- stablgo:ignore-file data.drop-table", "", "stablgo", ""},
		"valid today":       {"SET lock_timeout='1s';\n-- stablgo:ignore data.drop-table until=2026-12-21\n" + drop, "", "stablgo", ""},
		"expired":           {"SET lock_timeout='1s';\n-- stablgo:ignore data.drop-table until=2026-12-20\n" + drop, "data.drop-table", "", "expired"},
		"bad date":          {"SET lock_timeout='1s';\n-- stablgo:ignore data.drop-table until=2026-99\n" + drop, "data.drop-table", "", "until must be a date"},
		"typo":              {"SET lock_timeout='1s';\n-- stablgo:ignore data.drop-tabel\n" + drop, "data.drop-table", "", "unknown rule"},
		"no rule":           {"SET lock_timeout='1s';\n-- stablgo:ignore\n" + drop, "data.drop-table", "", "names no rule"},
		"unused":            {"-- stablgo:ignore data.drop-table\nSELECT 1;", "", "", "matches no finding"},
		"squawk":            {"SET lock_timeout='1s';\n-- squawk-ignore ban-drop-table, prefer-text-field\n" + drop, "", "squawk", ""},
		"squawk other rule": {"SET lock_timeout='1s';\n-- squawk-ignore prefer-text-field\n" + drop, "data.drop-table", "", ""},
		"squawk file":       {"-- squawk-ignore-file\n" + drop, "", "squawk", ""},
		"eugene":            {"-- eugene: ignore E9\nALTER TABLE users ADD COLUMN a int;", "", "eugene", ""},
		"pgm-lint":          {"SET lock_timeout='1s';\n-- pgm-lint:suppress PGM201\n" + drop, "", "pg-migration-lint", ""},
	} {
		t.Run(name, func(t *testing.T) {
			rep := runIgnore(t, c.sql, ignore.Options{})
			if got := strings.Join(ruleIDs(rep.Findings), " "); got != c.left {
				t.Errorf("left %q, want %q", got, c.left)
			}
			tool := ""
			if len(rep.Accepted) > 0 {
				tool = rep.Accepted[0].Source
			}
			if tool != c.tool {
				t.Errorf("accepted %+v, want by %q", rep.Accepted, c.tool)
			}
			if notes := strings.Join(rep.Notes, "\n"); !strings.Contains(notes, c.note) || c.note == "" && notes != "" {
				t.Errorf("notes %q, want %q", notes, c.note)
			}
		})
	}
}

func TestIgnoreOptions(t *testing.T) {
	const sql = "SET lock_timeout='1s';\n-- stablgo:ignore data.drop-table\nDROP TABLE users;"
	if rep := runIgnore(t, sql, ignore.Options{RequireReason: true}); len(rep.Findings) != 1 || !strings.Contains(rep.Notes[0], "no reason") {
		t.Errorf("findings=%v notes=%v", rep.Findings, rep.Notes)
	}
	squawk := strings.Replace(sql, "stablgo:ignore data.drop-table", "squawk-ignore ban-drop-table", 1)
	if rep := runIgnore(t, squawk, ignore.Options{OwnOnly: true}); len(rep.Findings) != 1 {
		t.Errorf("findings=%v", rep.Findings)
	}
	rep := runIgnore(t, "SET lock_timeout='1s';\n-- stablgo:ignore data.drop-table reason=\"moved, see #12\"\nDROP TABLE users;", ignore.Options{RequireReason: true})
	if len(rep.Accepted) != 1 || rep.Accepted[0].Reason != "moved, see #12" || rep.Accepted[0].Line != 3 {
		t.Errorf("accepted = %+v", rep.Accepted)
	}
}
