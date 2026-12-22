package sources

import (
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	pg "github.com/pganalyze/pg_query_go/v18"
	"google.golang.org/protobuf/proto"

	"github.com/Aycan214/stablgo/internal/i18n"
	"github.com/Aycan214/stablgo/internal/script"
	"github.com/Aycan214/stablgo/internal/sqlparse"
)

// Code is a migration written in TypeScript or JavaScript.
type Code struct {
	Source string
	calls  []script.Call
	starts []int // offset of each call in File.SQL
	notes  []script.Comment
}

var (
	migrationFolder = regexp.MustCompile(`(?i)migrat`)
	timestampName   = regexp.MustCompile(`^\d{8,}`)
	exportsUp       = regexp.MustCompile(`\bexport\s+(?:const|let|(?:async\s+)?function)\s+up\b|\bexports\.up\b|\basync\s+up\s*\(|\bup\s*[:=]\s*(?:async\b|function\b)`)
	// skipCode are folders with compiled copies and tests of the migrations.
	skipCode = map[string]bool{"dist": true, "build": true, "out": true, "coverage": true, "__tests__": true, "test": true, "tests": true}
)

// isCode reports whether a file may be a migration in TypeScript or JavaScript.
func isCode(path string) bool { return script.Extensions[strings.ToLower(filepath.Ext(path))] }

// IsMigration reports whether a path is that of a file, not of a folder.
func IsMigration(path string) bool {
	return strings.EqualFold(filepath.Ext(path), ".sql") || isCode(path)
}

// likelyCode narrows that down by the name, so that not every file of an app is
// read.
func likelyCode(path string) bool {
	return isCode(path) && (timestampName.MatchString(filepath.Base(path)) || migrationFolder.MatchString(filepath.ToSlash(filepath.Dir(path))))
}

// runCode finds out what the migrations in TypeScript or JavaScript do. files
// have their source as SQL, and the ones that are no migration are dropped.
func (s *Set) runCode(root string, files []File) []File {
	texts := map[string]string{}
	var out []File
	for _, f := range files {
		if script.Tool(f.Abs, f.SQL) != "" {
			texts[f.Abs] = f.SQL
		} else if exportsUp.MatchString(f.SQL) {
			s.Unread = append(s.Unread, f.Path)
		}
	}
	if len(texts) == 0 {
		return nil
	}
	results := script.Run(repository(root), texts)
	for _, f := range files {
		m := results[f.Abs]
		if m == nil || m.Tool == "" {
			continue
		}
		f.Tool, f.Code = m.Tool, &Code{Source: f.SQL, calls: m.Calls, notes: m.Comments}
		f.fromCalls()
		out = append(out, f)
	}
	return out
}

// repository returns the folder that imports may come from.
func repository(dir string) string {
	pack := ""
	for d := dir; ; d = filepath.Dir(d) {
		if onDiskNow(filepath.Join(d, ".git")) {
			return d
		}
		if pack == "" && onDiskNow(filepath.Join(d, "package.json")) {
			pack = d
		}
		if filepath.Dir(d) == d {
			break
		}
	}
	if pack != "" {
		return pack
	}
	return dir
}

// fromCalls writes what the migration sends as one script.
func (f *File) fromCalls() {
	var b strings.Builder
	f.Sections = nil
	for _, c := range f.Code.calls {
		mode, text := TxNone, strings.TrimSpace(c.SQL)
		if c.Problem != "" {
			text = f.Code.line(c.Offset)
		}
		switch {
		case c.Transaction:
			mode = TxFile
		case strings.Contains(strings.TrimRight(text, "; \t\r\n"), ";"):
			mode = TxSingleSend
		}
		if n := len(f.Sections); n == 0 || f.Sections[n-1].Mode != mode || mode == TxSingleSend {
			f.Sections = append(f.Sections, Section{Start: b.Len(), Mode: mode})
		}
		f.Code.starts = append(f.Code.starts, b.Len())
		b.WriteString(text)
		if !strings.HasSuffix(text, ";") {
			b.WriteString("\n;") // the text may end with a comment
		}
		b.WriteString("\n")
	}
	f.SQL = b.String()
}

// line returns the line of the source at an offset.
func (c *Code) line(offset int) string {
	offset = min(max(offset, 0), len(c.Source))
	from := strings.LastIndexByte(c.Source[:offset], '\n') + 1
	line, _, _ := strings.Cut(c.Source[from:], "\n")
	return strings.TrimSpace(line)
}

// Parse returns the file's statements, with the lines that they have in the
// file.
func (f File) Parse() (*sqlparse.File, error) {
	if f.Code == nil {
		return sqlparse.Parse(f.SQL)
	}
	out := &sqlparse.File{}
	for i, c := range f.Code.calls {
		start, line := f.Code.starts[i], script.Line(f.Code.Source, c.Offset)
		if c.Problem != "" {
			out.Statements = append(out.Statements, sqlparse.Statement{Text: f.Code.line(c.Offset), Start: start, Line: line, Err: errors.New(c.Problem), ErrLine: line})
			continue
		}
		sql := strings.TrimSpace(c.SQL)
		parsed, err := sqlparse.Parse(sql)
		if err != nil {
			return nil, err
		}
		at := func(n int) int { // the line in the source for a line of the SQL
			if !c.Literal {
				return line
			}
			return min(line+strings.Count(c.SQL[:strings.Index(c.SQL, sql)], "\n")+n-1, line+c.Lines)
		}
		for _, s := range parsed.Statements {
			if s.Err == nil && unknownTable(s) {
				s.Node, s.Err = nil, errors.New(i18n.T("the table is only known when the migration runs"))
				s.ErrLine = s.Line
			}
			s.Start, s.Line, s.ErrLine = s.Start+start, at(s.Line), at(max(s.ErrLine, 1))
			out.Statements = append(out.Statements, s)
		}
		for _, n := range parsed.Comments {
			n.Start, n.Line = n.Start+start, at(n.Line)
			out.Comments = append(out.Comments, n)
		}
	}
	for _, n := range f.Code.notes {
		// It is about the next SQL in the source.
		start, next := len(f.SQL), len(f.Code.Source)+1
		for i, c := range f.Code.calls {
			if c.Offset > n.Offset && c.Offset < next {
				start, next = f.Code.starts[i], c.Offset
			}
		}
		text := n.Text
		if rest, ok := strings.CutPrefix(text, "//"); ok {
			text = "--" + rest
		}
		out.Comments = append(out.Comments, sqlparse.Comment{Text: text, Start: start, Line: script.Line(f.Code.Source, n.Offset)})
	}
	slices.SortStableFunc(out.Comments, func(a, b sqlparse.Comment) int { return a.Start - b.Start })
	return out, nil
}

// unknownTable reports whether a statement names a table by a value that only
// the running migration has. script writes those as «name».
func unknownTable(s sqlparse.Statement) bool {
	if !strings.Contains(s.Text, "«") {
		return false
	}
	unknown := false
	sqlparse.Walk(s.Node, func(m proto.Message) {
		switch m := m.(type) {
		case *pg.RangeVar:
			unknown = unknown || strings.Contains(m.GetRelname()+m.GetSchemaname(), "«")
		case *pg.DropStmt:
			// The name of an index doesn't matter, as its table isn't known
			// either way.
			if m.GetRemoveType() == pg.ObjectType_OBJECT_TABLE {
				unknown = unknown || strings.Contains(s.Text, "«")
			}
		}
	})
	return unknown
}

// InSource returns where a statement stands in the file itself.
func (f File) InSource(s sqlparse.Statement) (from, to int) {
	if f.Code == nil {
		return s.Start, s.End(f.SQL)
	}
	i := 0
	for i+1 < len(f.Code.starts) && f.Code.starts[i+1] <= s.Start {
		i++
	}
	src := f.Code.Source
	lines := strings.SplitAfter(src, "\n")
	line := script.Line(src, f.Code.calls[i].Offset)
	if f.Code.calls[i].Literal {
		line = s.Line
	}
	for _, l := range lines[:min(line-1, len(lines))] {
		from += len(l)
	}
	last := min(line+strings.Count(s.Text, "\n"), len(lines))
	if !f.Code.calls[i].Literal {
		last = line
	}
	to = from
	for _, l := range lines[min(line-1, len(lines)):last] {
		to += len(l)
	}
	from += len(src[from:to]) - len(strings.TrimLeft(src[from:to], " \t"))
	return from, max(from, from+len(strings.TrimRight(src[from:to], " \t\r\n")))
}

// drivers tell from a package.json which database an app uses.
var drivers = map[string]string{
	"pg": "", "postgres": "", "pg-promise": "", "pg-native": "", "slonik": "", "@neondatabase/serverless": "", "@vercel/postgres": "", "@electric-sql/pglite": "", "@mikro-orm/postgresql": "", "@medusajs/framework": "",
	"mysql": "MySQL", "mysql2": "MySQL", "mariadb": "MariaDB", "@mikro-orm/mysql": "MySQL", "@mikro-orm/mariadb": "MariaDB",
	"sqlite3": "SQLite", "better-sqlite3": "SQLite", "@libsql/client": "SQLite", "@mikro-orm/sqlite": "SQLite",
	"tedious": "SQL Server", "mssql": "SQL Server", "oracledb": "Oracle",
}

// driverOf returns the database whose driver the nearest package.json with one
// lists. PostgreSQL wins, as others are often there for tests. known is false
// if no driver is listed.
func driverOf(dir string) (database, file, driver string, known bool) {
	for d := dir; ; d = filepath.Dir(d) {
		path := filepath.Join(d, "package.json")
		if data, err := os.ReadFile(path); err == nil {
			var p struct {
				Dependencies    map[string]string `json:"dependencies"`
				DevDependencies map[string]string `json:"devDependencies"`
			}
			if json.Unmarshal(data, &p) == nil {
				all := maps.Clone(p.DevDependencies)
				if all == nil {
					all = map[string]string{}
				}
				maps.Copy(all, p.Dependencies)
				for _, name := range slices.Sorted(maps.Keys(all)) {
					switch db, ok := drivers[name]; {
					case !ok:
					case db == "":
						return "", Display(path), name, true
					case !known:
						database, file, driver, known = db, Display(path), name, true
					}
				}
			}
		}
		if known || filepath.Dir(d) == d || onDiskNow(filepath.Join(d, ".git")) {
			return database, file, driver, known
		}
	}
}
