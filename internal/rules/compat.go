package rules

import (
	"fmt"
	"slices"

	pg "github.com/pganalyze/pg_query_go/v18"

	"github.com/Aycan214/stablgo/internal/catalog"
	"github.com/Aycan214/stablgo/internal/i18n"
	"github.com/Aycan214/stablgo/internal/scanner"
	"github.com/Aycan214/stablgo/internal/sqlparse"
)

// checkCompat finds changes that break the app version that is still running
// while the deploy goes on.
func (f *File) checkCompat() {
	switch n := f.stmt.Node.GetNode().(type) {
	case *pg.Node_RenameStmt:
		f.checkRenameBreaks(n.RenameStmt)
	case *pg.Node_AlterObjectSchemaStmt:
		s := n.AlterObjectSchemaStmt
		if t := s.GetObjectType(); s.GetRelation() == nil || t != pg.ObjectType_OBJECT_TABLE && t != pg.ObjectType_OBJECT_VIEW {
			return
		}
		if old := f.cat.Name(s.GetRelation()); f.inUse(old) {
			f.about(renameBreaks, old, "", old+" → "+s.GetNewschema()+"."+s.GetRelation().GetRelname(), nil)
		}
	case *pg.Node_AlterEnumStmt:
		s := n.AlterEnumStmt
		if old := s.GetOldVal(); old != "" && !f.thisDeploy(f.cat.EnumCreatedIn(s.GetTypeName())) {
			name := f.fullName(catalog.Strings(s.GetTypeName()))
			f.about(renameBreaks, name, old, name+": '"+old+"' → '"+s.GetNewVal()+"'", nil)
		}
	case *pg.Node_AlterTableStmt:
		s := n.AlterTableStmt
		table := f.cat.Name(s.GetRelation())
		if s.GetObjtype() != pg.ObjectType_OBJECT_TABLE || !f.busy(table) {
			return
		}
		for _, c := range s.GetCmds() {
			if cmd := c.GetAlterTableCmd(); cmd.GetSubtype() == pg.AlterTableType_AT_ColumnDefault && cmd.GetDef() == nil {
				f.checkDropDefault(table, cmd.GetName())
			}
		}
	}
}

// inUse is busy for a name that may also be a view.
func (f *File) inUse(name string) bool {
	if file := f.cat.ViewCreatedIn(name); file != "" {
		return !f.thisDeploy(file)
	}
	return f.busy(name)
}

func (f *File) checkRenameBreaks(s *pg.RenameStmt) {
	if s.GetRenameType() == pg.ObjectType_OBJECT_SCHEMA {
		if old := s.GetSubname(); !f.thisDeploy(f.cat.SchemaCreatedIn(old)) {
			f.about(renameBreaks, old, "", i18n.Tf("schema %s → %s", old, s.GetNewname()), nil)
		}
		return
	}
	old := f.cat.Name(s.GetRelation())
	switch s.GetRenameType() {
	case pg.ObjectType_OBJECT_TABLE, pg.ObjectType_OBJECT_VIEW, pg.ObjectType_OBJECT_MATVIEW:
		if !f.inUse(old) || f.cat.Index(old) != nil || f.keepsName(old) {
			return
		}
		f.about(renameBreaks, old, "", old+" → "+s.GetNewname(), func(x *scanner.Finding) {
			if s.GetRenameType() != pg.ObjectType_OBJECT_TABLE {
				return
			}
			next := quote(s.GetNewname())
			if schema := s.GetRelation().GetSchemaname(); schema != "" {
				next = quote(schema) + "." + next
			}
			x.Fix = f.fix("review", false, i18n.T("Run both in one transaction. The old code reads and writes through the view; drop it in a later release"),
				f.clone(), fmt.Sprintf("CREATE VIEW %s AS SELECT * FROM %s", written(s.GetRelation()), next))
		})
	case pg.ObjectType_OBJECT_COLUMN:
		if t := s.GetRelationType(); t == pg.ObjectType_OBJECT_TYPE || t == pg.ObjectType_OBJECT_FOREIGN_TABLE || !f.inUse(old) {
			return
		}
		if col := f.cat.TableNamed(old).Columns[s.GetSubname()]; col != nil && f.thisDeploy(col.AddedIn) {
			return
		}
		f.about(renameBreaks, old, s.GetSubname(), old+"."+s.GetSubname()+" → "+s.GetNewname(), nil)
	}
}

// keepsName reports whether the file creates a view under a table's old name,
// so the running code keeps working.
func (f *File) keepsName(old string) bool {
	for _, s := range f.parsed.Statements {
		if v := s.Node.GetViewStmt(); v != nil && f.cat.Name(v.GetView()) == old {
			return true
		}
	}
	return false
}

// goesOn reports whether this statement or a later one of the file also does
// something else to a table.
func (f *File) goesOn(table string, match func(*pg.AlterTableCmd) bool) bool {
	return slices.ContainsFunc(f.parsed.Statements[f.index:], func(s sqlparse.Statement) bool {
		a := s.Node.GetAlterTableStmt()
		return a != nil && f.cat.Name(a.GetRelation()) == table &&
			slices.ContainsFunc(a.GetCmds(), func(c *pg.Node) bool { return match(c.GetAlterTableCmd()) })
	})
}

func (f *File) checkDropDefault(table, name string) {
	// Tools drop a default and set it again around a change of the type.
	if f.goesOn(table, func(cmd *pg.AlterTableCmd) bool {
		return cmd.GetSubtype() == pg.AlterTableType_AT_ColumnDefault && cmd.GetName() == name && cmd.GetDef() != nil
	}) {
		return
	}
	col := f.cat.TableNamed(table).Columns[name]
	if col != nil && col.Type.Name != "" && !col.Default {
		return // the migrations show it has no default, so nothing changes
	}
	full := table + "." + name
	required := col != nil && col.NotNull && !f.goesOn(table, func(cmd *pg.AlterTableCmd) bool {
		return cmd.GetSubtype() == pg.AlterTableType_AT_DropNotNull && cmd.GetName() == name
	})
	evidence := i18n.Tf("INSERTs without %s lose their value", full)
	switch {
	case col != nil && f.thisDeploy(col.AddedIn):
		// Django writes ADD COLUMN … DEFAULT and drops the default right away.
		if !required {
			return
		}
		evidence = i18n.Tf("the running app doesn't know %s yet, so its INSERTs fail", full)
	case required:
		evidence = i18n.Tf("INSERTs without %s fail, because it is NOT NULL", full)
	case col != nil:
		evidence = i18n.Tf("INSERTs without %s store NULL from now on", full)
	}
	f.about(dropDefaultBreaks, table, name, evidence, func(x *scanner.Finding) {
		if required {
			x.Severity = scanner.SeverityHigh
		}
	})
}
