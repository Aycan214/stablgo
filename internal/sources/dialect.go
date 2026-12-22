package sources

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// Foreign is a migration for another database. It is not checked: PostgreSQL's
// rules would give wrong advice about it.
type Foreign struct {
	Path     string
	Database string // "SQLite"
	Why      string // what says so
}

// databases maps the names that tools use to the product's name. PostgreSQL's
// own names are missing on purpose.
var databases = map[string]string{
	"sqlite": "SQLite", "sqlite3": "SQLite", "turso": "SQLite", "libsql": "SQLite", "d1": "SQLite",
	"mysql": "MySQL", "mariadb": "MariaDB", "singlestore": "SingleStore", "sqlserver": "SQL Server", "mssql": "SQL Server",
	"cockroachdb": "CockroachDB", "clickhouse": "ClickHouse", "oracle": "Oracle", "gel": "Gel",
}

// folderNames are the names that projects give to the folder or the files of one
// database: migrations/mysql/1.sql, 1_users.sqlite3.up.sql.
var folderNames = map[string]string{
	"sqlite": "SQLite", "sqlite3": "SQLite", "mysql": "MySQL", "mariadb": "MariaDB", "sqlserver": "SQL Server", "mssql": "SQL Server",
	"cockroach": "CockroachDB", "cockroachdb": "CockroachDB", "clickhouse": "ClickHouse", "oracle": "Oracle", "singlestore": "SingleStore",
}

// namedDatabase looks at the names in a path below the folder that is checked.
func namedDatabase(path string) (name, part string) {
	dir, base := filepath.Split(path)
	parts := strings.Split(base, ".")
	for _, p := range append(parts[1:max(1, len(parts)-1)], strings.Split(filepath.ToSlash(dir), "/")...) {
		if name = folderNames[strings.ToLower(p)]; name != "" {
			return name, p
		}
	}
	return "", ""
}

var (
	lockProvider   = regexp.MustCompile(`(?m)^[ \t]*provider[ \t]*=[ \t]*"(\w+)"`)
	journalDialect = regexp.MustCompile(`"dialect"\s*:\s*"(\w+)"`)
)

// declaredDatabase reads what the migration tool wrote down about a folder.
// known is true for PostgreSQL as well, with an empty name.
func declaredDatabase(folder string) (name, file string, known bool) {
	for _, d := range []struct {
		file string
		re   *regexp.Regexp
	}{{"migration_lock.toml", lockProvider}, {filepath.Join("meta", "_journal.json"), journalDialect}} {
		path := filepath.Join(folder, d.file)
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		if m := d.re.FindSubmatch(data); m != nil {
			return databases[strings.ToLower(string(m[1]))], Display(path), true
		}
	}
	return "", "", false
}

// signs are words that PostgreSQL rejects and one other database needs. They
// are looked for outside strings and comments.
var signs = []struct {
	database string
	re       *regexp.Regexp
}{
	{"SQLite", regexp.MustCompile(`(?i)\bAUTOINCREMENT\b|(?:^|;)\s*PRAGMA\s+\w+|\bWITHOUT\s+ROWID\b|\)\s*STRICT\s*(?:;|$)|\bCREATE\s+VIRTUAL\s+TABLE\b`)},
	{"MySQL", regexp.MustCompile("(?i)\\bAUTO_INCREMENT\\b|\\bENGINE\\s*=\\s*\\w+|\\b(?:DEFAULT\\s+)?(?:CHARSET|CHARACTER\\s+SET)\\s*=?\\s*utf8|\\bUNSIGNED\\b|\\bMODIFY\\s+(?:COLUMN\\s+)?`|\\b(?:TINY|MEDIUM|LONG)(?:TEXT|BLOB|INT)\\b|\\bLOCK\\s+TABLES\\b|(?m:^\\s*DELIMITER\\s)")},
	{"SQL Server", regexp.MustCompile(`(?i)\[dbo\]\.|\bNVARCHAR\s*\(|\bIDENTITY\s*\(\s*\d+\s*,\s*\d+\s*\)|(?m:^\s*GO\s*$)|\bUNIQUEIDENTIFIER\b`)},
	{"Oracle", regexp.MustCompile(`(?i)\bVARCHAR2\s*\(|\bNUMBER\s*\(\s*\d+`)},
	{"MySQL or SQLite", regexp.MustCompile("`\\w+`")},
}

// ours are words that only PostgreSQL knows.
var ours = regexp.MustCompile(`(?i)::|\b(?:BIG|SMALL)?SERIAL\b|\bJSONB\b|\bTIMESTAMPTZ\b|\bWITH\s+TIME\s+ZONE\b|\bBYTEA\b|\bCREATE\s+(?:EXTENSION|TYPE|DOMAIN)\b|\bCONCURRENTLY\b|\bNOT\s+VALID\b|\bUSING\s+(?:btree|gin|gist|brin)\b|\bLANGUAGE\s+'?(?:plpgsql|sql)\b|\$\$|\bcharacter\s+varying\b|\bgen_random_uuid\b|\block_timeout\b`)

// writtenFor tells which database a script is written for, judging by its
// words: "" for PostgreSQL or if nothing says it.
func writtenFor(sql string) (database, sign string, postgres bool) {
	code := codeOnly(sql)
	if ours.MatchString(code) {
		return "", "", true
	}
	for _, s := range signs {
		if m := s.re.FindString(code); m != "" {
			return s.database, strings.Join(strings.Fields(strings.Trim(m, "; \r\n\t")), " "), false
		}
	}
	return "", "", false
}

// codeOnly blanks strings and comments. Quotes in MySQL and PostgreSQL work the
// same way as far as finding their end goes.
func codeOnly(sql string) string {
	b := []byte(sql)
	blank := func(from, to int) {
		for i := from; i < min(to, len(b)); i++ {
			if b[i] != '\n' {
				b[i] = ' '
			}
		}
	}
	end := func(from int, mark string) int {
		if i := strings.Index(sql[from:], mark); i >= 0 {
			return from + i + len(mark)
		}
		return len(sql)
	}
	for i := 0; i < len(sql); {
		next := i + 1
		switch {
		case strings.HasPrefix(sql[i:], "--"):
			next = end(i, "\n")
			blank(i, next)
		case strings.HasPrefix(sql[i:], "/*") && !strings.HasPrefix(sql[i:], "/*!"):
			next = end(i+2, "*/")
			blank(i, next)
		case sql[i] == '\'':
			next = end(i+1, "'")
			blank(i+1, next-1)
		case sql[i] == '"':
			next = end(i+1, `"`)
			blank(i+1, next-1)
		}
		i = next
	}
	return string(b)
}

// setApart moves the migrations of other databases out of the set. Names and
// what a tool wrote down decide; without that a folder has to look foreign as a whole. One
// odd file between PostgreSQL migrations stays, and is reported as a syntax
// error, which it is.
func (s *Set) setApart(root string) {
	above := filepath.Dir(filepath.Dir(root)) // the names of root and its parent count as well
	type folder struct {
		name, why         string
		declared          bool
		foreign, postgres int
	}
	kept := s.Files[:0:0]
	for _, f := range s.Files {
		if rel, err := filepath.Rel(above, f.Abs); err == nil {
			if name, part := namedDatabase(rel); name != "" {
				s.Foreign = append(s.Foreign, Foreign{Path: f.Path, Database: name, Why: part})
				continue
			}
		}
		kept = append(kept, f)
	}
	s.Files = kept
	// What is left has no name that tells. The others must not speak for it.
	folders := map[string]*folder{}
	of := func(f File) *folder {
		dir := Folder(f)
		if f.Tool == "sql" && onDiskNow(filepath.Join(dir, "..", "migration_lock.toml")) {
			dir = filepath.Dir(dir) // Prisma's folder, with a wrong file name
		}
		x := folders[dir]
		if x == nil {
			x = &folder{}
			x.name, x.why, x.declared = declaredDatabase(dir)
			if f.Code != nil {
				// The SQL of a query builder is what stablgo wrote for PostgreSQL.
				if name, file, driver, known := driverOf(dir); known {
					x.name, x.why, x.declared = name, file+": "+driver, true
				}
			}
			folders[dir] = x
		}
		return x
	}
	for _, f := range s.Files {
		x := of(f)
		if x.declared {
			continue
		}
		switch database, sign, postgres := writtenFor(f.SQL); {
		case postgres:
			x.postgres++
		case database != "":
			x.foreign++
			// "MySQL or SQLite" gives way to a file that is clearer.
			if x.name == "" || strings.Contains(x.name, " or ") && !strings.Contains(database, " or ") {
				x.name, x.why = database, sign
			}
		}
	}
	kept = s.Files[:0:0]
	for _, f := range s.Files {
		x := of(f)
		if x.name == "" || !x.declared && x.postgres > 0 {
			kept = append(kept, f)
			continue
		}
		s.Foreign = append(s.Foreign, Foreign{Path: f.Path, Database: x.name, Why: x.why})
	}
	s.Files = kept
}
