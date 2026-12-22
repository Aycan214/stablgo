package sources

import (
	"path/filepath"
	"regexp"
	"strings"
)

// TxMode is how a migration tool runs a file's statements.
type TxMode string

const (
	// TxUnknown: a plain .sql file; the migrations don't say who runs it.
	TxUnknown TxMode = ""
	// TxNone: every statement on its own.
	TxNone TxMode = "none"
	// TxFile: the tool wraps the file in one transaction.
	TxFile TxMode = "file"
	// TxSingleSend: the tool sends the whole file as one query. PostgreSQL
	// then runs several statements as one implicit transaction, while a
	// statement that is alone in its file runs without one.
	TxSingleSend TxMode = "single-send"
)

// Section is a part of a file with its own transaction behavior; it lasts
// until the next section starts.
type Section struct {
	Start int // byte offset
	Mode  TxMode
}

var (
	gooseMark     = regexp.MustCompile(`(?im)^[ \t]*--[ \t]*\+goose[ \t]+(Up|Down|NO[ \t]+TRANSACTION)\b.*$`)
	dbmateMark    = regexp.MustCompile(`(?im)^[ \t]*--[ \t]*migrate:(up|down)\b(.*)$`)
	sqlMigMark    = regexp.MustCompile(`(?im)^[ \t]*--[ \t]*\+migrate[ \t]+(Up|Down)\b(.*)$`)
	atlasNoTx     = regexp.MustCompile(`(?im)^[ \t]*--[ \t]*atlas:txmode[ \t]+none\b`)
	liquibaseHead = regexp.MustCompile(`(?i)^\s*--[ \t]*liquibase formatted sql`)
	changesetMark = regexp.MustCompile(`(?im)^[ \t]*--[ \t]*changeset[ \t]+\S+(.*)$`)
	flywayName    = regexp.MustCompile(`^(?:V[0-9][0-9._]*|R)__.+\.sql$`)
	flywayUndo    = regexp.MustCompile(`^U[0-9][0-9._]*__.+\.sql$`)
)

// identify sets the file's tool, blanks out the part that undoes the
// migration and notes how the tool runs it. Markers in the file come first,
// then the names and files that only one tool uses.
func identify(f *File, path string, exists func(parts ...string) bool, prisma func(dir string) (TxMode, bool)) {
	one := func(tool string, mode TxMode) {
		f.Tool, f.Sections = tool, []Section{{Mode: mode}}
	}
	dir, base := filepath.Dir(path), filepath.Base(path)
	switch {
	case gooseMark.MatchString(f.SQL):
		one("goose", TxFile)
		for _, m := range gooseMark.FindAllStringSubmatch(f.SQL, -1) {
			if strings.HasPrefix(strings.ToUpper(m[1]), "NO") {
				f.Sections[0].Mode = TxNone
			}
		}
		f.keepUp(gooseMark)
	case dbmateMark.MatchString(f.SQL):
		one("dbmate", TxFile)
		if m := dbmateMark.FindStringSubmatch(f.SQL); strings.Contains(strings.ReplaceAll(m[2], " ", ""), "transaction:false") {
			f.Sections[0].Mode = TxNone
		}
		f.keepUp(dbmateMark)
	case sqlMigMark.MatchString(f.SQL):
		one("sql-migrate", TxFile)
		if m := sqlMigMark.FindStringSubmatch(f.SQL); strings.Contains(m[2], "notransaction") {
			f.Sections[0].Mode = TxNone
		}
		f.keepUp(sqlMigMark)
	case liquibaseHead.MatchString(f.SQL):
		f.Tool = "liquibase"
		for _, m := range changesetMark.FindAllStringSubmatchIndex(f.SQL, -1) {
			s := Section{Start: m[0], Mode: TxFile}
			if strings.Contains(strings.ToLower(f.SQL[m[2]:m[3]]), "runintransaction:false") {
				s.Mode = TxNone
			}
			f.Sections = append(f.Sections, s)
		}
	case atlasNoTx.MatchString(f.SQL):
		one("atlas", TxNone)
	case exists(dir, "atlas.sum"):
		one("atlas", TxFile)
	case base == "migration.sql" && exists(dir, "..", "migration_lock.toml"):
		mode, known := prisma(filepath.Dir(dir))
		one("prisma", mode)
		f.TxUnsure = !known
	case exists(dir, "meta", "_journal.json"):
		one("drizzle", TxFile)
	case strings.HasSuffix(strings.ToLower(base), ".up.sql"):
		one("golang-migrate", TxSingleSend)
	case flywayName.MatchString(base):
		// Flyway runs a script without a transaction when its statement needs
		// that, but refuses to mix such a statement with others.
		one("flyway", TxSingleSend)
	case strings.HasSuffix(filepath.ToSlash(dir), "supabase/migrations"):
		one("supabase", TxUnknown)
	default:
		one("sql", TxUnknown)
	}
}

// ToolName returns a tool's name the way it writes it itself.
func ToolName(tool string) string {
	switch tool {
	case "atlas", "drizzle", "flyway", "knex", "kysely", "liquibase", "prisma", "sequelize", "supabase":
		return strings.ToUpper(tool[:1]) + tool[1:]
	case "typeorm":
		return "TypeORM"
	case "mikro-orm":
		return "MikroORM"
	}
	return tool // goose, dbmate, sql-migrate, golang-migrate, node-pg-migrate
}

// keepUp blanks everything outside the "up" sections. Offsets and line numbers
// stay as they are in the file.
func (f *File) keepUp(mark *regexp.Regexp) {
	b := []byte(f.SQL)
	blank := func(from, to int) {
		for i := from; i < to; i++ {
			if b[i] != '\n' && b[i] != '\r' {
				b[i] = ' '
			}
		}
	}
	up, from := false, 0
	for _, m := range mark.FindAllStringSubmatchIndex(f.SQL, -1) {
		word := strings.ToLower(f.SQL[m[2]:m[3]])
		if word != "up" && word != "down" {
			continue
		}
		if !up {
			blank(from, m[0])
		}
		up, from = word == "up", m[1]
	}
	if !up {
		blank(from, len(b))
	}
	f.SQL = string(b)
}

// undoes reports whether a file only reverts another one, so it is not part
// of a deploy.
func undoes(path string, all map[string]bool) bool {
	dir, base := filepath.Split(path)
	lower := strings.ToLower(base)
	switch {
	case strings.HasSuffix(lower, ".down.sql"):
		return true
	case lower == "down.sql":
		return all[dir+"up.sql"]
	}
	return flywayUndo.MatchString(base)
}

// runOrder says which of two files runs first.
func runOrder(a, b string) int {
	dirA, nameA := filepath.Split(a)
	dirB, nameB := filepath.Split(b)
	if dirA != dirB || !flywayName.MatchString(nameA) || !flywayName.MatchString(nameB) {
		return natural(a, b)
	}
	// Flyway: V2 before V2.1 before V10, and the repeatable ones at the end.
	if nameA[0] != nameB[0] {
		return int(nameB[0]) - int(nameA[0])
	}
	split := func(name string) []string {
		version, _, _ := strings.Cut(name[1:], "__")
		return strings.FieldsFunc(version, func(r rune) bool { return r == '.' || r == '_' })
	}
	x, y := split(nameA), split(nameB)
	for i := range min(len(x), len(y)) {
		if c := natural(x[i], y[i]); c != 0 {
			return c
		}
	}
	return len(x) - len(y)
}

// natural orders names the way migration tools do: 2_x before 10_y.
func natural(a, b string) int {
	for a != "" && b != "" {
		da, db := digits(a), digits(b)
		if da > 0 && db > 0 {
			na, nb := strings.TrimLeft(a[:da], "0"), strings.TrimLeft(b[:db], "0")
			if len(na) != len(nb) {
				return len(na) - len(nb)
			}
			if c := strings.Compare(na, nb); c != 0 {
				return c
			}
			a, b = a[da:], b[db:]
			continue
		}
		if a[0] != b[0] {
			// A folder separator sorts first, so a/1.sql comes before a_b/1.sql.
			if a[0] == '/' || a[0] == '\\' {
				return -1
			}
			if b[0] == '/' || b[0] == '\\' {
				return 1
			}
			return int(a[0]) - int(b[0])
		}
		a, b = a[1:], b[1:]
	}
	return len(a) - len(b)
}

func digits(s string) int {
	n := 0
	for n < len(s) && s[n] >= '0' && s[n] <= '9' {
		n++
	}
	return n
}
