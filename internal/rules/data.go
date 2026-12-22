package rules

import (
	"slices"
	"strings"

	pg "github.com/pganalyze/pg_query_go/v18"

	"github.com/Aycan214/stablgo/internal/catalog"
	"github.com/Aycan214/stablgo/internal/i18n"
	"github.com/Aycan214/stablgo/internal/pgmodel"
	"github.com/Aycan214/stablgo/internal/scanner"
	"github.com/Aycan214/stablgo/internal/secrets"
)

// about adds a finding that is not about a lock. name is the column or
// constraint, "" for the object itself.
func (f *File) about(rule scanner.Rule, object, name, evidence string, change func(*scanner.Finding)) {
	x := scanner.NewFinding(rule, f.src.Path, f.stmt.Line, f.index+1, secrets.Redact(f.stmt.Text), strings.TrimSpace(object+" "+name), evidence)
	x.Object = object
	if change != nil {
		change(&x)
	}
	f.findings = append(f.findings, x)
}

func review(x *scanner.Finding) { x.Confidence = scanner.ConfidenceReview }

// some lists names, and says how many more there are.
func some(names []string) string {
	const most = 5
	if len(names) > most {
		return strings.Join(names[:most], ", ") + i18n.Tf(" and %d more", len(names)-most)
	}
	return strings.Join(names, ", ")
}

// fullName returns the full name for the parts of a dotted name.
func (f *File) fullName(parts []string) string {
	rv := &pg.RangeVar{}
	if len(parts) > 0 {
		rv.Relname = parts[len(parts)-1]
	}
	if len(parts) > 1 {
		rv.Schemaname = parts[len(parts)-2]
	}
	return f.cat.Name(rv)
}

func (f *File) checkData() {
	switch n := f.stmt.Node.GetNode().(type) {
	case *pg.Node_DropStmt:
		f.checkDrop(n.DropStmt)
	case *pg.Node_TruncateStmt:
		f.checkTruncate(n.TruncateStmt)
	case *pg.Node_UpdateStmt:
		if table := f.cat.Name(n.UpdateStmt.GetRelation()); f.busy(table) && f.everyRow(table, n.UpdateStmt.GetWhereClause()) {
			f.about(unboundedDML, table, "", i18n.Tf("every row of %s is updated", table), nil)
		}
	case *pg.Node_DeleteStmt:
		s := n.DeleteStmt
		if table := f.cat.Name(s.GetRelation()); f.busy(table) && s.GetWhereClause() == nil && len(s.GetUsingClause()) == 0 {
			f.about(unboundedDML, table, "", i18n.Tf("every row of %s is deleted", table), func(x *scanner.Finding) { x.Severity = scanner.SeverityHigh })
		}
	case *pg.Node_IndexStmt:
		f.checkUniqueIndex(n.IndexStmt)
	case *pg.Node_AlterTableStmt:
		table := f.cat.Name(n.AlterTableStmt.GetRelation())
		if n.AlterTableStmt.GetObjtype() != pg.ObjectType_OBJECT_TABLE || !f.busy(table) {
			return
		}
		for _, c := range n.AlterTableStmt.GetCmds() {
			f.checkAlter(table, c.GetAlterTableCmd())
		}
	}
}

func (f *File) checkDrop(s *pg.DropStmt) {
	cascade := s.GetBehavior() == pg.DropBehavior_DROP_CASCADE
	for _, o := range s.GetObjects() {
		switch s.GetRemoveType() {
		case pg.ObjectType_OBJECT_SCHEMA:
			if schema := o.GetString_().GetSval(); cascade && !f.thisDeploy(f.cat.SchemaCreatedIn(schema)) {
				evidence := i18n.Tf("everything in schema %s is deleted", schema)
				if tables := f.cat.TablesIn(schema); len(tables) > 0 {
					evidence += ": " + some(tables)
				}
				f.about(dropSchemaCascade, schema, "", evidence, nil)
			}
		case pg.ObjectType_OBJECT_TABLE:
			f.checkDropTable(f.fullName(catalog.Strings(o.GetList().GetItems())), s.GetMissingOk(), cascade)
		case pg.ObjectType_OBJECT_VIEW, pg.ObjectType_OBJECT_MATVIEW:
			name := f.fullName(catalog.Strings(o.GetList().GetItems()))
			if cascade && !f.thisDeploy(f.cat.ViewCreatedIn(name)) {
				f.checkCascade(name, f.cat.ViewsOn(name))
			}
		case pg.ObjectType_OBJECT_TYPE, pg.ObjectType_OBJECT_DOMAIN:
			if name := f.fullName(catalog.Strings(o.GetTypeName().GetNames())); cascade {
				f.checkCascade(name, f.cat.ColumnsOfType(name))
			}
		default:
			if !cascade {
				continue
			}
			parts := catalog.Strings(o.GetList().GetItems())
			if len(parts) == 0 {
				parts = catalog.Strings(o.GetObjectWithArgs().GetObjname()) // functions
			}
			if len(parts) == 0 {
				parts = []string{o.GetString_().GetSval()} // extensions
			}
			f.checkCascade(strings.Join(parts, "."), nil)
		}
	}
}

func (f *File) checkDropTable(name string, ifExists, cascade bool) {
	if !f.busy(name) {
		return
	}
	evidence, change := i18n.Tf("%s and all its rows are deleted", name)+f.lost(name, ""), (func(*scanner.Finding))(nil)
	if ifExists && !f.cat.TableNamed(name).Known {
		evidence += " (" + i18n.T("to check: ") + i18n.T("no migration creates this table, so it may not exist") + ")"
		change = review
	}
	f.about(dropTable, name, "", evidence, change)
	if cascade {
		f.checkCascade(name, slices.Concat(f.cat.ViewsOn(name), foreignKeys(f.cat.ReferencedBy(name))))
	}
}

func foreignKeys(tables []string) []string {
	out := make([]string, len(tables))
	for i, t := range tables {
		out[i] = i18n.Tf("foreign key of %s", t)
	}
	return out
}

// checkCascade names what goes with an object, as far as the migrations know.
func (f *File) checkCascade(object string, dependents []string) {
	if len(dependents) > 0 {
		f.about(cascadeDrop, object, "", i18n.Tf("also deleted with %s: %s", object, some(dependents)), nil)
		return
	}
	f.about(cascadeDrop, object, "", i18n.Tf("the migrations show nothing that depends on %s, but the database may have more", object), review)
}

func (f *File) checkTruncate(s *pg.TruncateStmt) {
	for _, r := range s.GetRelations() {
		table := f.cat.Name(r.GetRangeVar())
		if !f.busy(table) {
			continue
		}
		evidence := i18n.Tf("every row of %s is deleted", table) + f.lost(table, "")
		if others := f.cat.ReferencedBy(table); s.GetBehavior() == pg.DropBehavior_DROP_CASCADE && len(others) > 0 {
			evidence += "; " + i18n.Tf("CASCADE also empties %s", some(others))
		}
		f.about(truncate, table, "", evidence, nil)
	}
}

// everyRow reports whether a WHERE clause leaves no row out: there is none, or
// it asks for NULLs in a column that this deploy adds, which every row has.
func (f *File) everyRow(table string, where *pg.Node) bool {
	if where == nil {
		return true
	}
	t := where.GetNullTest()
	cols := catalog.Strings(t.GetArg().GetColumnRef().GetFields())
	if t.GetNulltesttype() != pg.NullTestType_IS_NULL || len(cols) == 0 {
		return false
	}
	col := f.cat.TableNamed(table).Columns[cols[len(cols)-1]]
	return col != nil && !col.Default && f.thisDeploy(col.AddedIn)
}

func (f *File) checkAlter(table string, cmd *pg.AlterTableCmd) {
	t, name := f.cat.TableNamed(table), cmd.GetName()
	col := t.Columns[name]
	added := col != nil && f.thisDeploy(col.AddedIn) // it holds nothing yet
	cascade := cmd.GetBehavior() == pg.DropBehavior_DROP_CASCADE
	switch cmd.GetSubtype() {
	case pg.AlterTableType_AT_DropColumn:
		if added {
			return
		}
		if !f.checkRename(table, name, col) {
			f.about(dropColumn, table, name, i18n.Tf("%s and its values are deleted", table+"."+name)+f.lost(table, name), nil)
		}
		for _, i := range f.cat.Indexes(table) {
			if i.Unique && slices.Contains(i.Columns, name) && f.losesKey(t, i) {
				f.about(dropColumnDropsKey, table, name, i18n.Tf("%s is dropped with %s", i.Name, name), nil)
				break
			}
		}
		if cascade {
			f.checkCascade(table+"."+name, slices.Concat(f.cat.ViewsOn(table), foreignKeys(f.cat.ReferencedBy(table))))
		}
	case pg.AlterTableType_AT_AddColumn:
		f.checkRequired(table, cmd)
	case pg.AlterTableType_AT_AlterColumnType:
		if col != nil && !added {
			f.checkNarrowing(table, name, col.Type, cmd.GetDef().GetColumnDef())
		}
	case pg.AlterTableType_AT_DropConstraint:
		f.checkDropConstraint(t, name)
		if cascade {
			f.checkCascade(name, foreignKeys(f.cat.ReferencedBy(table)))
		}
	case pg.AlterTableType_AT_AddConstraint:
		k := cmd.GetDef().GetConstraint()
		if unique := k.GetContype() == pg.ConstrType_CONSTR_UNIQUE || k.GetContype() == pg.ConstrType_CONSTR_PRIMARY; unique && k.GetIndexname() == "" {
			names := catalog.Strings(k.GetKeys())
			exprs := make([]string, len(names))
			for i, n := range names {
				exprs[i] = quote(n)
			}
			if !k.GetWithoutOverlaps() { // equal keys are fine there, overlaps are not
				f.checkDuplicates(table, names, exprs, "")
			}
		}
	}
}

// checkRequired finds a new column that needs a value and has none.
func (f *File) checkRequired(table string, cmd *pg.AlterTableCmd) {
	d := cmd.GetDef().GetColumnDef()
	required, primary, filled := d.GetIsNotNull(), false, catalog.ParseType(d.GetTypeName()).Serial()
	for _, n := range d.GetConstraints() {
		k := n.GetConstraint()
		switch k.GetContype() {
		case pg.ConstrType_CONSTR_NOTNULL:
			required = true
		case pg.ConstrType_CONSTR_PRIMARY:
			required, primary = true, true
		case pg.ConstrType_CONSTR_DEFAULT:
			filled = filled || !k.GetRawExpr().GetAConst().GetIsnull()
		case pg.ConstrType_CONSTR_IDENTITY, pg.ConstrType_CONSTR_GENERATED:
			filled = true
		}
	}
	if !required || filled {
		return
	}
	f.about(requiredColumn, table, d.GetColname(), i18n.Tf("existing rows of %s have no value for %s", table, d.GetColname()), func(x *scanner.Finding) {
		if primary {
			return
		}
		x.Fix = f.fix("review", true, i18n.T("After the first step, fill the existing rows in batches. Run the remaining steps in later migrations"),
			append([]any{f.columnWithout(pgmodel.Action{Cmd: cmd}, pg.ConstrType_CONSTR_NOTNULL)}, f.notNullSteps(d.GetColname())...)...)
	})
}

// losesKey reports whether a table is worse off without an index that goes
// with one of its columns. A unique column that is dropped needs no unique
// index any more, and a key that is dropped by name or replaced is no surprise.
func (f *File) losesKey(t *catalog.Table, i *catalog.Index) bool {
	for name, k := range t.Constraints {
		if k.Index != i.Name {
			continue
		}
		dropped := slices.ContainsFunc(f.stmt.Node.GetAlterTableStmt().GetCmds(), func(c *pg.Node) bool {
			cmd := c.GetAlterTableCmd()
			return cmd.GetSubtype() == pg.AlterTableType_AT_DropConstraint && cmd.GetName() == name
		})
		if dropped || f.replacesConstraint(t.Name, name, k) {
			return false
		}
		if k.Kind == pg.ConstrType_CONSTR_PRIMARY {
			return true
		}
	}
	return len(i.Columns) > 1
}

// goesAnyway reports whether the file also drops what a constraint is on: its
// table, one of its columns, or the table a foreign key points to.
func (f *File) goesAnyway(table string, k *catalog.Constraint) bool {
	for _, s := range f.parsed.Statements {
		if d := s.Node.GetDropStmt(); d.GetRemoveType() == pg.ObjectType_OBJECT_TABLE {
			for _, o := range d.GetObjects() {
				if name := f.fullName(catalog.Strings(o.GetList().GetItems())); name == table || k != nil && name == k.References {
					return true
				}
			}
		}
		if a := s.Node.GetAlterTableStmt(); a != nil && k != nil && f.cat.Name(a.GetRelation()) == table {
			for _, c := range a.GetCmds() {
				if cmd := c.GetAlterTableCmd(); cmd.GetSubtype() == pg.AlterTableType_AT_DropColumn && slices.Contains(k.Columns, cmd.GetName()) {
					return true
				}
			}
		}
	}
	return false
}

func (f *File) checkDropConstraint(t *catalog.Table, name string) {
	k := t.Constraints[name]
	if k != nil && len(k.NotNull) > 0 && !slices.ContainsFunc(k.NotNull, func(c string) bool { return t.Columns[c] == nil || !t.Columns[c].NotNull }) {
		return // the last step of making a column NOT NULL safely
	}
	if f.replacesConstraint(t.Name, name, k) || f.goesAnyway(t.Name, k) {
		return
	}
	kind := ""
	if k != nil {
		kind = map[pg.ConstrType]string{pg.ConstrType_CONSTR_PRIMARY: "PRIMARY KEY", pg.ConstrType_CONSTR_UNIQUE: "UNIQUE", pg.ConstrType_CONSTR_CHECK: "CHECK",
			pg.ConstrType_CONSTR_FOREIGN: "FOREIGN KEY", pg.ConstrType_CONSTR_EXCLUSION: "EXCLUDE"}[k.Kind]
	}
	f.about(dropConstraint, t.Name, name, strings.TrimSpace(kind+" "+name)+" → "+t.Name, nil)
}

// replacesConstraint reports whether the file also adds the constraint again:
// one with the same name, another primary key, or another foreign key to the
// same table.
func (f *File) replacesConstraint(table, name string, old *catalog.Constraint) bool {
	for _, s := range f.parsed.Statements {
		a := s.Node.GetAlterTableStmt()
		if a == nil || f.cat.Name(a.GetRelation()) != table {
			continue
		}
		for _, c := range a.GetCmds() {
			if c.GetAlterTableCmd().GetSubtype() != pg.AlterTableType_AT_AddConstraint {
				continue
			}
			k := c.GetAlterTableCmd().GetDef().GetConstraint()
			sameKind := old != nil && old.Kind == k.GetContype()
			if catalog.ConstraintName(table, catalog.ConstraintColumns(k, nil), k) == name ||
				sameKind && k.GetContype() == pg.ConstrType_CONSTR_PRIMARY ||
				sameKind && k.GetContype() == pg.ConstrType_CONSTR_FOREIGN && f.cat.Name(k.GetPktable()) == old.References {
				return true
			}
		}
	}
	return false
}
