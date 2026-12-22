package fixer

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	pg "github.com/pganalyze/pg_query_go/v18"
	"google.golang.org/protobuf/proto"

	"github.com/Aycan214/stablgo/internal/i18n"
	"github.com/Aycan214/stablgo/internal/sources"
	"github.com/Aycan214/stablgo/internal/sqlparse"
)

// relations lists the tables a statement names.
func relations(n *pg.Node) []string {
	var out []string
	sqlparse.Walk(n, func(m proto.Message) {
		if rv, ok := m.(*pg.RangeVar); ok {
			out = append(out, rv.GetRelname())
		}
	})
	return out
}

// split sorts the steps of a fix into migrations: a command that can't run in
// a transaction is alone, and VALIDATE CONSTRAINT waits until the lock of the
// step before is gone.
func split(sql string) ([]step, error) {
	parsed, err := sqlparse.Parse(sql)
	if err != nil {
		return nil, err
	}
	var out []step
	for _, s := range parsed.Statements {
		if s.Err != nil {
			return nil, s.Err
		}
		alone, validates := false, false
		name := "step"
		switch n := s.Node.GetNode().(type) {
		case *pg.Node_IndexStmt:
			alone, name = n.IndexStmt.GetConcurrent(), "index"
		case *pg.Node_DropStmt:
			alone, name = n.DropStmt.GetConcurrent(), "drop_index"
		case *pg.Node_ReindexStmt:
			alone, name = true, "reindex"
		case *pg.Node_AlterTableStmt:
			name = "constraint"
			for _, c := range n.AlterTableStmt.GetCmds() {
				cmd := c.GetAlterTableCmd()
				validates = validates || cmd.GetSubtype() == pg.AlterTableType_AT_ValidateConstraint
				alone = alone || cmd.GetDef().GetPartitionCmd().GetConcurrent()
			}
			if validates {
				name = "validate"
			} else if alone {
				name = "detach"
			}
		case nil:
			alone = true // REPACK
			name = "repack"
		}
		if last := len(out) - 1; last >= 0 && !alone && !validates && !out[last].alone {
			out[last].sql += "\n" + s.Text + ";"
			continue
		}
		out = append(out, step{sql: s.Text + ";", alone: alone, name: name})
	}
	if len(out) == 0 {
		return nil, errors.New("the fix is empty")
	}
	return out, nil
}

var (
	upMark       = regexp.MustCompile(`(?im)^([ \t]*--[ \t]*migrate:up)\b(.*)$`)
	sqlMigUpMark = regexp.MustCompile(`(?im)^([ \t]*--[ \t]*\+migrate[ \t]+Up)\b(.*)$`)
)

// withoutTransaction adds the tool's marker to the file. Tools without one run
// a file with a single statement outside a transaction anyway.
func (d *document) withoutTransaction() {
	mark := func(re *regexp.Regexp, word string) {
		if m := re.FindStringSubmatchIndex(d.raw); m != nil && !strings.Contains(d.raw[m[4]:m[5]], word) {
			d.cuts = append(d.cuts, cut{m[3], m[3], " " + word})
		}
	}
	switch d.file.Tool {
	case "goose":
		if !regexp.MustCompile(`(?i)\+goose[ \t]+NO[ \t]+TRANSACTION`).MatchString(d.raw) {
			d.cuts = append(d.cuts, cut{0, 0, d.lines("-- +goose NO TRANSACTION\n")})
		}
	case "dbmate":
		mark(upMark, "transaction:false")
	case "sql-migrate":
		mark(sqlMigUpMark, "notransaction")
	case "atlas":
		d.cuts = append(d.cuts, cut{0, 0, d.lines("-- atlas:txmode none\n\n")})
	}
}

var (
	prismaDir   = regexp.MustCompile(`^(\d{14})_(.+)$`)
	numbered    = regexp.MustCompile(`(?i)^(\d+)([_.-]+)(.+?)((?:\.up)?\.sql)$`)
	flywayParts = regexp.MustCompile(`^V(\d+(?:[._]\d+)*)__(.+)\.sql$`)
)

// newFiles names and fills the migrations that follow file. The set has
// everything that exists already, so no version is used twice.
func newFiles(set sources.Set, file sources.File, steps []step, raw string) (map[string]string, error) {
	switch file.Tool {
	case "drizzle":
		return nil, errors.New(i18n.T("Drizzle keeps a journal of its migrations: create an empty one with drizzle-kit generate --custom and put the step there"))
	case "atlas":
		return nil, errors.New(i18n.T("Atlas keeps a checksum of the folder: create an empty migration with atlas migrate new and put the step there"))
	case "liquibase":
		return nil, errors.New(i18n.T("add the step as a changeset of its own with runInTransaction:false"))
	}
	dir, base := filepath.Dir(file.Abs), filepath.Base(file.Abs)
	out := map[string]string{}
	after := file.Abs
	for _, s := range steps {
		var path, name string
		switch {
		case file.Tool == "prisma":
			m := prismaDir.FindStringSubmatch(filepath.Base(dir))
			if m == nil {
				return nil, errNaming(filepath.Base(dir))
			}
			name = m[2]
			version, err := next(set, out, filepath.Dir(dir), prismaVersion(after), true)
			if err != nil {
				return nil, err
			}
			path = filepath.Join(filepath.Dir(dir), version+"_"+slug(name, s.name), "migration.sql")
		case file.Tool == "flyway":
			m := flywayParts.FindStringSubmatch(base)
			if m == nil {
				return nil, errNaming(base)
			}
			for n := 1; ; n++ { // V2.1 comes between V2 and V3
				path = filepath.Join(dir, fmt.Sprintf("V%s.%d__%s.sql", m[1], n, slug(m[2], s.name)))
				used := slices.ContainsFunc(set.Files, func(f sources.File) bool {
					return strings.HasPrefix(filepath.Base(f.Abs), fmt.Sprintf("V%s.%d__", m[1], n)) && filepath.Dir(f.Abs) == dir
				})
				for p := range out {
					used = used || strings.HasPrefix(filepath.Base(p), fmt.Sprintf("V%s.%d__", m[1], n))
				}
				if !used {
					break
				}
			}
		default:
			m := numbered.FindStringSubmatch(base)
			if m == nil {
				return nil, errNaming(base)
			}
			current := numbered.FindStringSubmatch(filepath.Base(after))
			version, err := next(set, out, dir, current[1], false)
			if err != nil {
				return nil, err
			}
			path = filepath.Join(dir, version+m[2]+slug(m[3], s.name)+m[4])
		}
		content, undo := template(file.Tool, s, file.Path)
		if strings.Contains(raw, "\r\n") {
			content, undo = strings.ReplaceAll(content, "\n", "\r\n"), strings.ReplaceAll(undo, "\n", "\r\n")
		}
		out[path] = content
		if up, ok := strings.CutSuffix(path, ".up.sql"); ok {
			original, _ := strings.CutSuffix(file.Abs, ".up.sql")
			if _, err := os.Stat(original + ".down.sql"); err == nil {
				out[up+".down.sql"] = undo
			}
		}
		after = path
	}
	return out, nil
}

func errNaming(name string) error {
	return errors.New(i18n.Tf("the name %s has no version that a new migration could follow", name))
}

func prismaVersion(path string) string {
	if m := prismaDir.FindStringSubmatch(filepath.Base(filepath.Dir(path))); m != nil {
		return m[1]
	}
	return ""
}

func slug(name, what string) string { return strings.TrimSuffix(name, "_"+what) + "_" + what }

// next returns the version after current. A later migration must not already
// have it, or stand between them.
func next(set sources.Set, created map[string]string, dir, current string, prisma bool) (string, error) {
	var version string
	if at, err := time.Parse("20060102150405", current); err == nil && len(current) == 14 {
		version = at.Add(time.Second).Format("20060102150405")
	} else {
		n, err := strconv.ParseUint(current, 10, 63)
		if err != nil {
			return "", errNaming(current)
		}
		version = fmt.Sprintf("%0*d", len(current), n+1)
	}
	value, _ := strconv.ParseUint(version, 10, 63)
	check := func(path string) bool {
		var v string
		if prisma {
			v = prismaVersion(path)
			path = filepath.Dir(path)
		} else if m := numbered.FindStringSubmatch(filepath.Base(path)); m != nil {
			v = m[1]
		}
		n, err := strconv.ParseUint(v, 10, 63)
		return err == nil && n == value && filepath.Dir(path) == dir
	}
	taken := slices.ContainsFunc(set.Files, func(f sources.File) bool { return check(f.Abs) })
	for p := range created {
		taken = taken || check(p)
	}
	if taken {
		return "", errors.New(i18n.Tf("a later migration already has version %s; renumber the later ones first", version))
	}
	return version, nil
}

// template writes a migration for one step. Its down part does nothing: the
// original migration, which is undone right after, still takes everything back.
func template(tool string, s step, original string) (content, undo string) {
	about := "-- Split from " + filepath.Base(filepath.Dir(original)) + "/" + filepath.Base(original) + " by stablgo fix.\n"
	nothing := "SELECT 1; -- undoing " + filepath.Base(original) + " takes this back as well\n"
	mark := func(with, without string) string {
		if s.alone {
			return with
		}
		return without
	}
	switch tool {
	case "goose":
		return mark("-- +goose NO TRANSACTION\n", "") + about + "-- +goose Up\n" + s.sql + "\n\n-- +goose Down\n" + nothing, nothing
	case "dbmate":
		return "-- migrate:up" + mark(" transaction:false", "") + "\n" + about + s.sql + "\n\n-- migrate:down\n" + nothing, nothing
	case "sql-migrate":
		return "-- +migrate Up" + mark(" notransaction", "") + "\n" + about + s.sql + "\n\n-- +migrate Down\n" + nothing, nothing
	}
	return about + s.sql + "\n", nothing
}

// Write puts the changes on disk. It stops before the first write if a file
// is not what it was when the plan was made.
func (p *Plan) Write() error {
	for _, c := range p.Changes {
		data, err := os.ReadFile(c.abs)
		switch {
		case c.Created() && err == nil:
			return fmt.Errorf("%s exists already", c.Path)
		case c.Created():
		case err != nil:
			return err
		case string(data) != c.Old:
			return fmt.Errorf("%s has changed in the meantime; run stablgo fix again", c.Path)
		}
	}
	for _, c := range p.Changes {
		if c.Created() {
			if err := os.MkdirAll(filepath.Dir(c.abs), 0o755); err != nil {
				return err
			}
		}
		if err := os.WriteFile(c.abs, []byte(c.New), 0o644); err != nil {
			return err
		}
	}
	return nil
}
