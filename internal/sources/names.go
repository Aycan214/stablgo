package sources

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/Aycan214/stablgo/internal/i18n"
)

var (
	leadingNumber  = regexp.MustCompile(`^[0-9]+`)
	flywayVersion  = regexp.MustCompile(`^V([0-9][0-9._]*)__`)
	flywayCallback = regexp.MustCompile(`^(?:(?:before|after|create)[A-Z]\w*|B[0-9][0-9._]*)(?:__.*)?\.sql$`)
	supabaseName   = regexp.MustCompile(`^[0-9]+_.+\.sql$`)
)

// VersionOf returns the version in a migration's name: "42" for
// 0042_orders.sql, "1.2" for V1.2__orders.sql, "" if there is none.
func VersionOf(f File) string {
	base := filepath.Base(f.Abs)
	switch f.Tool {
	case "prisma":
		base = filepath.Base(filepath.Dir(f.Abs))
	case "flyway":
		if m := flywayVersion.FindStringSubmatch(base); m != nil {
			return strings.Trim(strings.ReplaceAll(m[1], "_", "."), ".")
		}
		return "" // repeatable migrations have none
	}
	if v := leadingNumber.FindString(base); v != "" {
		return strings.TrimLeft(v[:len(v)-1], "0") + v[len(v)-1:]
	}
	return ""
}

// textOrder names the tools that compare versions as text, where
// 20250520123737 runs before 20250625.
var textOrder = map[string]bool{"prisma": true, "atlas": true, "dbmate": true, "supabase": true}

// CompareVersions orders two versions of a tool: 2 before 10, 1.9 before 1.10.
func CompareVersions(tool, a, b string) int {
	if textOrder[tool] {
		return strings.Compare(a, b)
	}
	return natural(a, b)
}

// Folder is where a file's siblings are: migrations of one project that share
// a version sequence.
func Folder(f File) string {
	dir := filepath.Dir(f.Abs)
	if f.Tool == "prisma" {
		dir = filepath.Dir(dir)
	}
	return dir
}

// markSkipped finds files that their migration tool will never run, or refuses
// to run, because of their name or a missing marker. Nobody notices those: the
// tool reports success.
func markSkipped(files []File, exists func(parts ...string) bool) {
	tools := map[string]string{}
	for _, f := range files {
		if f.Tool != "sql" {
			tools[filepath.Dir(f.Abs)] = f.Tool
		}
	}
	journals := map[string][]string{}
	for i := range files {
		f := &files[i]
		dir, base := filepath.Dir(f.Abs), filepath.Base(f.Abs)
		plain := f.Tool == "sql" // nothing in the file or its name fits the tool
		tool := tools[dir]
		if plain && (exists(dir, "migration_lock.toml") || exists(dir, "..", "migration_lock.toml")) {
			tool = "prisma"
		}
		switch {
		case tool == "prisma" && plain:
			f.Skip = i18n.T("Prisma only runs files named migration.sql, each in a folder of its own")
		case tool == "flyway" && plain && !flywayCallback.MatchString(base):
			f.Skip = i18n.T("Flyway only runs names like V2__add_users.sql, with a capital V and two underscores")
		case tool == "golang-migrate" && plain:
			f.Skip = i18n.T("golang-migrate only runs names like 2_add_users.up.sql")
		case tool == "goose" && plain:
			f.Skip = i18n.T("goose needs a line `-- +goose Up` in the file")
		case tool == "dbmate" && plain:
			f.Skip = i18n.T("dbmate needs a line `-- migrate:up` in the file")
		case (tool == "goose" || tool == "dbmate") && !leadingNumber.MatchString(base):
			f.Skip = i18n.Tf("%s only runs files whose name starts with a version number", tool)
		case tool == "supabase" && !supabaseName.MatchString(base):
			f.Skip = i18n.T("the Supabase CLI only runs names like 20260101120000_add_users.sql")
		case tool == "drizzle":
			tags, read := journals[dir]
			if !read {
				tags = journalTags(filepath.Join(dir, "meta", "_journal.json"))
				journals[dir] = tags
			}
			if tags != nil && !slices.Contains(tags, strings.TrimSuffix(base, ".sql")) {
				f.Skip = i18n.T("Drizzle only runs the files listed in meta/_journal.json")
			}
		}
		if f.Skip != "" {
			f.Tool = tool
		}
	}
}

// journalTags reads the migrations in Drizzle's journal, or returns nil if it
// can't be read.
func journalTags(path string) []string {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var journal struct {
		Entries []struct {
			Tag string `json:"tag"`
		} `json:"entries"`
	}
	if json.Unmarshal(data, &journal) != nil {
		return nil
	}
	tags := make([]string, 0, len(journal.Entries))
	for _, e := range journal.Entries {
		tags = append(tags, e.Tag)
	}
	return tags
}

// sortForTools puts the files of one folder into the order of its tool. Most
// tools compare numbers, which is how the files come in. Some compare the names
// as text, where 20250625_x runs after 20250520123737_y. Drizzle goes by its
// journal.
func sortForTools(files []File) {
	for from := 0; from < len(files); {
		dir, tool, to := Folder(files[from]), files[from].Tool, from+1
		for to < len(files) && files[to].Tool == tool && Folder(files[to]) == dir {
			to++
		}
		group := files[from:to]
		switch {
		case textOrder[tool]:
			slices.SortStableFunc(group, func(a, b File) int { return strings.Compare(a.Abs, b.Abs) })
		case tool == "drizzle":
			tags := journalTags(filepath.Join(dir, "meta", "_journal.json"))
			place := func(f File) int {
				if i := slices.Index(tags, strings.TrimSuffix(filepath.Base(f.Abs), ".sql")); i >= 0 {
					return i
				}
				return len(tags)
			}
			slices.SortStableFunc(group, func(a, b File) int { return place(a) - place(b) })
		}
		from = to
	}
}
