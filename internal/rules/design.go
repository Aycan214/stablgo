package rules

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	pg "github.com/pganalyze/pg_query_go/v18"

	"github.com/Aycan214/stablgo/internal/catalog"
	"github.com/Aycan214/stablgo/internal/i18n"
	"github.com/Aycan214/stablgo/internal/scanner"
	"github.com/Aycan214/stablgo/internal/sqlparse"
)

// newColumn is a column the statement creates or gives a new type.
type newColumn struct {
	table, name string
	def         *pg.ColumnDef
	typ         catalog.Type
}

func (c newColumn) String() string { return c.table + "." + c.name }

func (f *File) newColumns() []newColumn {
	var out []newColumn
	add := func(table string, name string, d *pg.ColumnDef) {
		if d != nil {
			out = append(out, newColumn{table, name, d, catalog.ParseType(d.GetTypeName())})
		}
	}
	switch n := f.stmt.Node.GetNode().(type) {
	case *pg.Node_CreateStmt:
		if n.CreateStmt.GetRelation().GetRelpersistence() == "t" {
			return nil
		}
		for _, e := range n.CreateStmt.GetTableElts() {
			add(f.cat.Name(n.CreateStmt.GetRelation()), e.GetColumnDef().GetColname(), e.GetColumnDef())
		}
	case *pg.Node_AlterTableStmt:
		for _, c := range n.AlterTableStmt.GetCmds() {
			switch cmd := c.GetAlterTableCmd(); cmd.GetSubtype() {
			case pg.AlterTableType_AT_AddColumn:
				add(f.cat.Name(n.AlterTableStmt.GetRelation()), cmd.GetDef().GetColumnDef().GetColname(), cmd.GetDef().GetColumnDef())
			case pg.AlterTableType_AT_AlterColumnType:
				add(f.cat.Name(n.AlterTableStmt.GetRelation()), cmd.GetName(), cmd.GetDef().GetColumnDef())
			}
		}
	}
	return out
}

func (f *File) checkDesign() {
	columns := f.newColumns()
	// One finding per statement and rule, however many columns it is about.
	group := func(rule scanner.Rule, match func(newColumn) bool, change ...func(*scanner.Finding)) {
		var hits []string
		for _, c := range columns {
			if match(c) {
				hits = append(hits, c.name+" "+c.typ.String())
			}
		}
		if len(hits) > 0 {
			f.about(rule, columns[0].table, strings.Join(hits, ", "), columns[0].table+": "+some(hits), func(x *scanner.Finding) {
				for _, c := range change {
					c(x)
				}
			})
		}
	}
	group(preferTimestamptz, func(c newColumn) bool { return c.typ.Name == "timestamp" })
	group(preferIdentity, func(c newColumn) bool { return c.typ.Serial() })
	group(preferText, func(c newColumn) bool { return c.typ.Name == "varchar" && len(c.typ.Mods) > 0 })
	group(banChar, func(c newColumn) bool { return c.typ.Name == "bpchar" })
	group(moneyType, func(c newColumn) bool { return c.typ.Name == "money" })
	group(jsonNotJsonb, func(c newColumn) bool { return c.typ.Name == "json" }, func(x *scanner.Finding) {
		if f.stmt.Node.GetCreateStmt() != nil {
			x.Severity = scanner.SeverityLow // no query that could fail reads a new table
		}
	})
	f.checkKeyType(columns)
	f.checkNames()

	switch n := f.stmt.Node.GetNode().(type) {
	case *pg.Node_CreateStmt:
		s := n.CreateStmt
		table := f.cat.Name(s.GetRelation())
		if s.GetIfNotExists() && f.cat.TableNamed(table).Known || s.GetRelation().GetRelpersistence() == "t" {
			return
		}
		if s.GetRelation().GetRelpersistence() == "u" {
			f.about(unloggedTable, table, "", table, nil)
		}
		if hasPrimaryKey(s) {
			return // if it is dropped later, that is where the finding belongs
		}
		// The key may follow in an ALTER TABLE, so ask at the end.
		f.later(func() bool {
			t := f.cat.TableNamed(table)
			return t.Known && !t.HasPrimaryKey && !f.cat.TableNamed(t.Parent).HasPrimaryKey
		}, func() { f.about(tableWithoutPK, table, "", table, nil) })
	case *pg.Node_AlterTableStmt:
		for _, c := range n.AlterTableStmt.GetCmds() {
			if c.GetAlterTableCmd().GetSubtype() == pg.AlterTableType_AT_SetUnLogged {
				table := f.cat.Name(n.AlterTableStmt.GetRelation())
				f.about(unloggedTable, table, "", table, nil)
			}
		}
	}
}

func hasPrimaryKey(s *pg.CreateStmt) bool {
	return slices.ContainsFunc(s.GetTableElts(), func(e *pg.Node) bool {
		return e.GetConstraint().GetContype() == pg.ConstrType_CONSTR_PRIMARY ||
			slices.ContainsFunc(e.GetColumnDef().GetConstraints(), func(k *pg.Node) bool {
				return k.GetConstraint().GetContype() == pg.ConstrType_CONSTR_PRIMARY
			})
	})
}

// checkKeyType finds new primary keys that are too small. A key that is also a
// foreign key has to have the type of the column it references.
func (f *File) checkKeyType(columns []newColumn) {
	constraint := func(d *pg.ColumnDef, kind pg.ConstrType) bool {
		return slices.ContainsFunc(d.GetConstraints(), func(n *pg.Node) bool { return n.GetConstraint().GetContype() == kind })
	}
	var key, foreign []string
	for _, e := range f.stmt.Node.GetCreateStmt().GetTableElts() {
		switch k := e.GetConstraint(); k.GetContype() {
		case pg.ConstrType_CONSTR_PRIMARY:
			key = catalog.Strings(k.GetKeys())
		case pg.ConstrType_CONSTR_FOREIGN:
			foreign = append(foreign, catalog.Strings(k.GetFkAttrs())...)
		}
	}
	for _, c := range columns {
		small := slices.Contains([]string{"int2", "int4", "serial", "smallserial"}, c.typ.Name)
		primary := constraint(c.def, pg.ConstrType_CONSTR_PRIMARY) || len(key) == 1 && key[0] == c.name
		if small && primary && !slices.Contains(foreign, c.name) && !constraint(c.def, pg.ConstrType_CONSTR_FOREIGN) {
			f.about(preferBigintPK, c.table, c.name, c.String()+" "+c.typ.String(), func(x *scanner.Finding) {
				if strings.HasPrefix(c.typ.Name, "small") || c.typ.Name == "int2" {
					x.Severity = scanner.SeverityMedium // 32,767 rows are soon there
				}
			})
		}
	}
}

// ---- names ----

const maxName = 63 // bytes, NAMEDATALEN - 1

func (f *File) checkNames() {
	if !strings.HasPrefix(f.stmt.Kind, "CREATE ") && !strings.HasPrefix(f.stmt.Kind, "ALTER ") {
		return
	}
	// The parser has already cut long names, so they come from the text.
	for _, name := range sqlparse.LongNames(f.stmt.Text, maxName) {
		short := cut(name, maxName)
		if onlyDrops(f.stmt.Node, short) {
			continue // PostgreSQL cuts it the same way and finds it
		}
		evidence := i18n.Tf("%s has %d bytes and becomes %s", name, len(name), short)
		clash := slices.ContainsFunc(f.parsed.Statements, func(s sqlparse.Statement) bool {
			return !onlyDrops(s.Node, short) &&
				slices.ContainsFunc(sqlparse.LongNames(s.Text, maxName), func(o string) bool { return o != name && cut(o, maxName) == short })
		})
		f.about(identifierTooLong, short, "", evidence, func(x *scanner.Finding) {
			if clash {
				x.Severity = scanner.SeverityHigh
				x.Evidence = scanner.SanitizeEvidence(evidence + "; " + i18n.T("another name in this file is cut to the same"))
			}
		})
	}

	var quoted []string
	for _, name := range newNames(f.stmt.Node) {
		if name != "" && needsQuotes(name) && !slices.Contains(quoted, quote(name)) {
			quoted = append(quoted, quote(name))
		}
	}
	// Once per file: a project that uses such names uses them everywhere.
	if len(quoted) > 0 && !f.reportedQuotes {
		f.reportedQuotes = true
		f.about(identifierNeedsQuotes, strings.Join(quoted, ", "), "", some(quoted), nil)
	}
}

// onlyDrops reports whether a statement drops the constraint or column of that
// name, and doesn't add one.
func onlyDrops(n *pg.Node, name string) bool {
	drops := n.GetDropStmt() != nil
	for _, c := range n.GetAlterTableStmt().GetCmds() {
		cmd := c.GetAlterTableCmd()
		if t := cmd.GetSubtype(); (t == pg.AlterTableType_AT_DropConstraint || t == pg.AlterTableType_AT_DropColumn) && cmd.GetName() == name {
			drops = true
		}
	}
	return drops && !slices.Contains(newNames(n), name)
}

// cut shortens a name the way PostgreSQL does, never in the middle of a
// letter.
func cut(name string, n int) string {
	if len(name) <= n {
		return name
	}
	for n > 0 && !utf8.RuneStart(name[n]) {
		n--
	}
	return name[:n]
}

// newNames lists the names a statement introduces.
func newNames(node *pg.Node) []string {
	var out []string
	constraints := func(d *pg.ColumnDef) {
		for _, n := range d.GetConstraints() {
			out = append(out, n.GetConstraint().GetConname())
		}
	}
	switch n := node.GetNode().(type) {
	case *pg.Node_CreateStmt:
		out = append(out, n.CreateStmt.GetRelation().GetRelname())
		for _, e := range n.CreateStmt.GetTableElts() {
			out = append(out, e.GetColumnDef().GetColname(), e.GetConstraint().GetConname())
			constraints(e.GetColumnDef())
		}
	case *pg.Node_AlterTableStmt:
		for _, c := range n.AlterTableStmt.GetCmds() {
			d := c.GetAlterTableCmd().GetDef()
			if c.GetAlterTableCmd().GetSubtype() == pg.AlterTableType_AT_AddColumn {
				out = append(out, d.GetColumnDef().GetColname())
				constraints(d.GetColumnDef())
			}
			out = append(out, d.GetConstraint().GetConname())
		}
	case *pg.Node_IndexStmt:
		out = append(out, n.IndexStmt.GetIdxname())
	case *pg.Node_ViewStmt:
		out = append(out, n.ViewStmt.GetView().GetRelname())
	case *pg.Node_RenameStmt:
		out = append(out, n.RenameStmt.GetNewname())
	case *pg.Node_CreateEnumStmt:
		out = append(out, catalog.Strings(n.CreateEnumStmt.GetTypeName())...)
	case *pg.Node_CreateSchemaStmt:
		out = append(out, n.CreateSchemaStmt.GetSchemaname())
	}
	return out
}

var plainName = regexp.MustCompile(`^[a-z_\x{80}-\x{10FFFF}][a-z0-9_$\x{80}-\x{10FFFF}]*$`)

func needsQuotes(name string) bool { return !plainName.MatchString(name) || reserved[name] }

// reserved holds the words that PostgreSQL doesn't accept as a table or column
// name without quotes (appendix "SQL Key Words").
var reserved = func() map[string]bool {
	out := map[string]bool{}
	for _, w := range strings.Fields(`all analyse analyze and any array as asc asymmetric both case cast check collate column constraint create
		current_catalog current_date current_role current_time current_timestamp current_user default deferrable desc distinct do else end
		except false fetch for foreign from grant group having in initially intersect into lateral leading limit localtime localtimestamp
		not null offset on only or order placing primary references returning select session_user some symmetric system_user table then to
		trailing true union unique user using variadic when where window with`) {
		out[w] = true
	}
	return out
}()

// ---- performance ----

func (f *File) checkPerf() {
	switch n := f.stmt.Node.GetNode().(type) {
	case *pg.Node_IndexStmt:
		f.checkDuplicateIndex(n.IndexStmt)
	case *pg.Node_CreateStmt:
		if n.CreateStmt.GetRelation().GetRelpersistence() == "t" {
			return
		}
		table := f.cat.Name(n.CreateStmt.GetRelation())
		for _, e := range n.CreateStmt.GetTableElts() {
			f.checkForeignKeyIndex(table, e.GetConstraint(), nil)
			for _, k := range e.GetColumnDef().GetConstraints() {
				f.checkForeignKeyIndex(table, k.GetConstraint(), []string{e.GetColumnDef().GetColname()})
			}
		}
	case *pg.Node_AlterTableStmt:
		table := f.cat.Name(n.AlterTableStmt.GetRelation())
		for _, c := range n.AlterTableStmt.GetCmds() {
			d := c.GetAlterTableCmd().GetDef()
			f.checkForeignKeyIndex(table, d.GetConstraint(), nil)
			if c.GetAlterTableCmd().GetSubtype() == pg.AlterTableType_AT_AddColumn {
				for _, k := range d.GetColumnDef().GetConstraints() {
					f.checkForeignKeyIndex(table, k.GetConstraint(), []string{d.GetColumnDef().GetColname()})
				}
			}
		}
	case *pg.Node_UpdateStmt, *pg.Node_DeleteStmt, *pg.Node_InsertStmt, *pg.Node_MergeStmt:
		f.checkBackfill()
	}
}

func (f *File) checkForeignKeyIndex(table string, k *pg.Constraint, column []string) {
	if k.GetContype() != pg.ConstrType_CONSTR_FOREIGN {
		return
	}
	cols := catalog.ConstraintColumns(k, column)
	name, other := catalog.ConstraintName(table, cols, k), f.cat.Name(k.GetPktable())
	// The index may come later, even in another migration.
	f.later(func() bool {
		return f.cat.TableNamed(table).Constraints[name] != nil && !f.cat.Covers(table, cols)
	}, func() {
		f.about(fkWithoutIndex, table, strings.Join(cols, ", "), i18n.Tf("%s (%s) → %s", table, strings.Join(cols, ", "), other), func(x *scanner.Finding) {
			concurrently, note := " CONCURRENTLY", f.outside()
			if !f.busy(table) {
				concurrently, note = "", ""
			}
			quoted := make([]string, len(cols))
			for i, c := range cols {
				quoted[i] = quote(c)
			}
			x.Fix = f.fix("safe", concurrently != "", note, fmt.Sprintf("CREATE INDEX%s ON %s (%s)", concurrently, plain(table), strings.Join(quoted, ", ")))
			if x.Fix != nil {
				x.Fix.Apply = "" // it comes on top, and an ORM's schema has to know about it
			}
		})
	})
}

func (f *File) checkDuplicateIndex(s *pg.IndexStmt) {
	table := f.cat.Name(s.GetRelation())
	before := f.cat.Indexes(table)
	// Compare when everything has run: the old index may be dropped later.
	f.later(func() bool { return true }, func() {
		after := f.cat.Indexes(table)
		var created *catalog.Index
		for _, i := range after {
			if i.CreatedIn == f.src.Path && !slices.Contains(before, i) && (s.GetIdxname() == "" || strings.HasSuffix(i.Name, "."+s.GetIdxname())) {
				created = i
				break
			}
		}
		if created == nil || !created.Plain {
			return
		}
		for _, old := range before {
			if !old.Plain || !slices.Contains(after, old) {
				continue
			}
			same := slices.Equal(old.Columns, created.Columns)
			switch {
			case same || !created.Unique && prefix(created.Columns, old.Columns):
				if same && created.Unique && !old.Unique {
					f.duplicate(table, old, created) // the new one does more
				} else {
					f.duplicate(table, created, old)
				}
				return
			case !old.Unique && prefix(old.Columns, created.Columns):
				f.duplicate(table, old, created)
				return
			}
		}
	})
}

func prefix(short, long []string) bool {
	return len(short) <= len(long) && slices.Equal(short, long[:len(short)])
}

func (f *File) duplicate(table string, needless, by *catalog.Index) {
	name := func(i *catalog.Index) string { return i.Name + " (" + strings.Join(i.Columns, ", ") + ")" }
	f.about(duplicateIndex, table, needless.Name, i18n.Tf("%s is not needed next to %s", name(needless), name(by)), nil)
}

// checkBackfill finds data moved by a migration, unless another rule has
// already said more about the statement.
func (f *File) checkBackfill() {
	if len(f.actions) == 0 || slices.ContainsFunc(f.findings, func(x scanner.Finding) bool { return x.RuleID == unboundedDML.ID }) || !f.changesManyRows() {
		return
	}
	target := f.actions[0].Object()
	if s := f.stmt.Node.GetInsertStmt(); s != nil {
		// What counts is the table the rows come from.
		target = ""
		for _, from := range s.GetSelectStmt().GetSelectStmt().GetFromClause() {
			if rv := from.GetRangeVar(); rv != nil && f.busy(f.cat.Name(rv)) {
				target = f.cat.Name(rv)
			}
		}
	}
	if target == "" || !f.busy(target) {
		return
	}
	f.about(largeBackfill, target, "", i18n.Tf("how many rows depends on %s", target), review)
}
