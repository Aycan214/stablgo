package catalog

import (
	"slices"
	"strings"

	pg "github.com/pganalyze/pg_query_go/v18"
	"google.golang.org/protobuf/proto"

	"github.com/Aycan214/stablgo/internal/sqlparse"
)

// Apply updates the catalog with one statement of a file. Statements that
// don't change what the catalog models are ignored.
func (c *Catalog) Apply(n *pg.Node, file string) {
	switch s := n.GetNode().(type) {
	case *pg.Node_CreateStmt:
		c.createTable(s.CreateStmt, file)
	case *pg.Node_CreateTableAsStmt:
		into := s.CreateTableAsStmt.GetInto()
		c.create(c.Name(into.GetRel()), file, into.GetRel())
		if s.CreateTableAsStmt.GetObjtype() == pg.ObjectType_OBJECT_MATVIEW {
			c.createView(c.Name(into.GetRel()), s.CreateTableAsStmt.GetQuery(), file)
		}
	case *pg.Node_SelectStmt:
		if into := s.SelectStmt.GetIntoClause(); into != nil {
			c.create(c.Name(into.GetRel()), file, into.GetRel())
		}
	case *pg.Node_AlterTableStmt:
		c.alterTable(s.AlterTableStmt, file)
	case *pg.Node_IndexStmt:
		c.createIndex(s.IndexStmt, file)
	case *pg.Node_DropStmt:
		c.drop(s.DropStmt)
	case *pg.Node_RenameStmt:
		c.rename(s.RenameStmt)
	case *pg.Node_AlterObjectSchemaStmt:
		if rv := s.AlterObjectSchemaStmt.GetRelation(); rv != nil {
			c.move(c.Name(rv), s.AlterObjectSchemaStmt.GetNewschema()+"."+rv.GetRelname())
		}
	case *pg.Node_CreateDomainStmt:
		c.domains[strings.Join(Strings(s.CreateDomainStmt.GetDomainname()), ".")] = len(s.CreateDomainStmt.GetConstraints()) > 0
	case *pg.Node_AlterDomainStmt:
		if s.AlterDomainStmt.GetSubtype() == "C" || s.AlterDomainStmt.GetSubtype() == "O" { // add constraint, set not null
			c.domains[strings.Join(Strings(s.AlterDomainStmt.GetTypeName()), ".")] = true
		}
	case *pg.Node_CreateEnumStmt:
		c.enums[c.listName(s.CreateEnumStmt.GetTypeName())] = file
	case *pg.Node_CreateFunctionStmt:
		c.createFunction(s.CreateFunctionStmt, file)
	case *pg.Node_AlterFunctionStmt:
		if names := Strings(s.AlterFunctionStmt.GetFunc().GetObjname()); len(names) > 0 {
			if f := c.functions[names[len(names)-1]]; f != nil {
				f.SearchPath = f.SearchPath || SetsSearchPath(s.AlterFunctionStmt.GetActions())
			}
		}
	case *pg.Node_GrantStmt:
		c.grant(s.GrantStmt)
	case *pg.Node_CreatePolicyStmt:
		c.touch(c.Name(s.CreatePolicyStmt.GetTable())).Policies[s.CreatePolicyStmt.GetPolicyName()] = true
	case *pg.Node_VariableSetStmt:
		c.set(s.VariableSetStmt)
	case *pg.Node_CreateSchemaStmt:
		if name := s.CreateSchemaStmt.GetSchemaname(); c.schemas[name] == "" {
			c.schemas[name] = file
		}
	case *pg.Node_ViewStmt:
		c.createView(c.Name(s.ViewStmt.GetView()), s.ViewStmt.GetQuery(), file)
	}
}

func (c *Catalog) createFunction(s *pg.CreateFunctionStmt, file string) {
	names := Strings(s.GetFuncname())
	if len(names) == 0 {
		return
	}
	f := &Function{CreatedIn: file, WrittenIn: file, Volatile: true, SearchPath: SetsSearchPath(s.GetOptions())}
	if old := c.functions[names[len(names)-1]]; old != nil {
		f.CreatedIn = old.CreatedIn // CREATE OR REPLACE, or an overload
	}
	for _, o := range s.GetOptions() {
		if d := o.GetDefElem(); d.GetDefname() == "volatility" {
			f.Volatile = d.GetArg().GetString_().GetSval() == "volatile"
		}
	}
	returns := Strings(s.GetReturnType().GetNames())
	f.Trigger = len(returns) > 0 && (returns[len(returns)-1] == "trigger" || returns[len(returns)-1] == "event_trigger")
	c.functions[names[len(names)-1]] = f
}

func (c *Catalog) grant(s *pg.GrantStmt) {
	if s.GetObjtype() != pg.ObjectType_OBJECT_TABLE {
		return
	}
	for _, o := range s.GetObjects() {
		tables := c.TablesIn(o.GetString_().GetSval()) // ALL TABLES IN SCHEMA
		if rv := o.GetRangeVar(); rv != nil {
			tables = []string{c.Name(rv)}
		}
		for _, t := range tables {
			for _, g := range s.GetGrantees() {
				// Taking one right away leaves the others.
				if s.GetIsGrant() || len(s.GetPrivileges()) == 0 {
					c.touch(t).Grants[g.GetRoleSpec().GetRolename()] = s.GetIsGrant()
				}
			}
		}
	}
}

// SetsSearchPath looks for SET search_path in the options of a function.
func SetsSearchPath(options []*pg.Node) bool {
	return slices.ContainsFunc(options, func(o *pg.Node) bool {
		set := o.GetDefElem().GetArg().GetVariableSetStmt()
		return o.GetDefElem().GetDefname() == "set" && set.GetName() == "search_path" && set.GetKind() != pg.VariableSetKind_VAR_RESET
	})
}

func (c *Catalog) createView(name string, query *pg.Node, file string) {
	v := &view{createdIn: file}
	if old := c.views[name]; old != nil {
		v.createdIn = old.createdIn // CREATE OR REPLACE
	}
	sqlparse.Walk(query, func(m proto.Message) {
		if rv, ok := m.(*pg.RangeVar); ok {
			v.reads = append(v.reads, c.Name(rv))
		}
	})
	c.views[name] = v
}

// set follows SET search_path, which decides where unqualified names go.
func (c *Catalog) set(s *pg.VariableSetStmt) {
	if s.GetName() != "search_path" {
		return
	}
	c.schema = "public"
	for _, a := range s.GetArgs() {
		if v := a.GetAConst().GetSval().GetSval(); v != "" && v != "$user" && s.GetKind() == pg.VariableSetKind_VAR_SET_VALUE {
			c.schema = v
			return
		}
	}
}

func (c *Catalog) create(name, file string, rv *pg.RangeVar) *Table {
	t := newTable(name)
	t.Known, t.CreatedIn, t.Unlogged = true, file, rv.GetRelpersistence() == "u"
	c.tables[name] = t
	return t
}

func (c *Catalog) createTable(s *pg.CreateStmt, file string) {
	name := c.Name(s.GetRelation())
	if old := c.tables[name]; old != nil && old.Known && s.GetIfNotExists() {
		return // it exists, so the statement does nothing
	}
	t := c.create(name, file, s.GetRelation())
	t.Partitioned = s.GetPartspec() != nil
	for _, parent := range s.GetInhRelations() {
		p := c.touch(c.Name(parent.GetRangeVar()))
		for col, def := range p.Columns {
			copied := *def
			t.Columns[col] = &copied
		}
		if s.GetPartbound() != nil {
			c.attach(p, t, s.GetPartbound())
		}
	}
	for _, e := range s.GetTableElts() {
		switch {
		case e.GetColumnDef() != nil:
			c.addColumn(t, e.GetColumnDef(), file)
		case e.GetConstraint() != nil:
			c.addConstraint(t, e.GetConstraint(), nil, file)
		case e.GetTableLikeClause() != nil:
			for col, def := range c.Table(e.GetTableLikeClause().GetRelation()).Columns {
				copied := *def
				t.Columns[col] = &copied
			}
		}
	}
	for _, k := range t.Constraints {
		k.Valid = true // NOT VALID means nothing for a new table
	}
}

func (c *Catalog) attach(parent, child *Table, bound *pg.PartitionBoundSpec) {
	parent.Partitioned, child.Parent = true, parent.Name
	if bound.GetIsDefault() {
		parent.DefaultPartition = child.Name
	}
}

func (c *Catalog) addColumn(t *Table, d *pg.ColumnDef, file string) {
	col := &Column{Type: ParseType(d.GetTypeName()), NotNull: d.GetIsNotNull(), AddedIn: file}
	if col.Type.Serial() {
		col.NotNull, col.Default = true, true
	}
	t.Columns[d.GetColname()] = col
	for _, k := range ColumnConstraints(d) {
		switch k.GetConstraint().GetContype() {
		case pg.ConstrType_CONSTR_DEFAULT, pg.ConstrType_CONSTR_IDENTITY, pg.ConstrType_CONSTR_GENERATED:
			col.Default = true
		}
		col.Virtual = col.Virtual || k.GetConstraint().GetGeneratedKind() == "v"
		c.addConstraint(t, k.GetConstraint(), []string{d.GetColname()}, file)
	}
}

// ConstraintName returns the name PostgreSQL gives a constraint written
// without one: orders_user_id_fkey.
func ConstraintName(table string, cols []string, k *pg.Constraint) string {
	if k.GetConname() != "" {
		return k.GetConname()
	}
	suffix := map[pg.ConstrType]string{pg.ConstrType_CONSTR_FOREIGN: "fkey", pg.ConstrType_CONSTR_NOTNULL: "not_null", pg.ConstrType_CONSTR_UNIQUE: "key", pg.ConstrType_CONSTR_PRIMARY: "pkey", pg.ConstrType_CONSTR_CHECK: "check", pg.ConstrType_CONSTR_EXCLUSION: "excl"}[k.GetContype()]
	parts := []string{table[strings.IndexByte(table, '.')+1:]}
	switch k.GetContype() {
	case pg.ConstrType_CONSTR_PRIMARY:
	case pg.ConstrType_CONSTR_CHECK:
		// Named after the column if the condition is about exactly one.
		if used := columnsIn(k.GetRawExpr()); len(used) == 1 {
			parts = append(parts, used[0])
		}
	default:
		parts = append(append(parts, cols...), Strings(k.GetIncluding())...)
	}
	return strings.Join(append(parts, suffix), "_")
}

// columnsIn lists the columns an expression uses, each one once.
func columnsIn(expr *pg.Node) []string {
	var out []string
	sqlparse.Walk(expr, func(m proto.Message) {
		if ref, ok := m.(*pg.ColumnRef); ok {
			if names := Strings(ref.GetFields()); len(names) > 0 && !slices.Contains(out, names[len(names)-1]) {
				out = append(out, names[len(names)-1])
			}
		}
	})
	return out
}

// ConstraintColumns returns the columns a constraint is on; column is set for
// one written as part of a column definition.
func ConstraintColumns(k *pg.Constraint, column []string) []string {
	if len(column) > 0 {
		return column
	}
	if k.GetContype() == pg.ConstrType_CONSTR_FOREIGN {
		return Strings(k.GetFkAttrs())
	}
	return Strings(k.GetKeys())
}

// ColumnConstraints returns the constraints in a column's definition. There the
// parser keeps NOT ENFORCED apart from the constraint it belongs to.
func ColumnConstraints(d *pg.ColumnDef) []*pg.Node {
	list := d.GetConstraints()
	for i, n := range list {
		if n.GetConstraint().GetContype() != pg.ConstrType_CONSTR_ATTR_NOT_ENFORCED {
			continue
		}
		for j := i - 1; j >= 0; j-- {
			if k := list[j].GetConstraint(); enforceable(k) {
				k = proto.Clone(k).(*pg.Constraint)
				k.IsEnforced = false
				list = slices.Clone(list)
				list[j] = &pg.Node{Node: &pg.Node_Constraint{Constraint: k}}
				break
			}
		}
	}
	return list
}

// enforceable reports whether a constraint can be NOT ENFORCED at all. For the
// others the parser leaves the field empty.
func enforceable(k *pg.Constraint) bool {
	return k.GetContype() == pg.ConstrType_CONSTR_CHECK || k.GetContype() == pg.ConstrType_CONSTR_FOREIGN
}

func (c *Catalog) addConstraint(t *Table, k *pg.Constraint, column []string, file string) {
	cols := ConstraintColumns(k, column)
	name := ConstraintName(t.Name, cols, k)
	kept := &Constraint{Kind: k.GetContype(), Valid: !k.GetSkipValidation(), Enforced: k.GetIsEnforced() || !enforceable(k), Columns: cols}
	notNull := func(names []string) {
		for _, n := range names {
			if col := t.Columns[n]; col != nil {
				col.NotNull = true
			} else {
				t.Columns[n] = &Column{NotNull: true}
			}
		}
	}
	switch k.GetContype() {
	case pg.ConstrType_CONSTR_NOTNULL:
		if !k.GetSkipValidation() {
			notNull(cols)
			return
		}
		kept.NotNull = cols // PostgreSQL 18: new rows only, until it is validated
	case pg.ConstrType_CONSTR_IDENTITY:
		notNull(cols)
		return
	case pg.ConstrType_CONSTR_CHECK:
		kept.NotNull, kept.Reads = notNullColumns(k.GetRawExpr()), columnsIn(k.GetRawExpr())
	case pg.ConstrType_CONSTR_FOREIGN:
		kept.References, kept.RefColumns = c.Name(k.GetPktable()), Strings(k.GetPkAttrs())
	case pg.ConstrType_CONSTR_PRIMARY, pg.ConstrType_CONSTR_UNIQUE, pg.ConstrType_CONSTR_EXCLUSION:
		schema := t.Name[:strings.IndexByte(t.Name, '.')+1]
		if using := k.GetIndexname(); using != "" {
			if i := c.indexes[schema+using]; i != nil {
				cols = i.Columns
				kept.Columns = slices.Clone(cols)
				c.dropIndex(i.Name)
			}
			if k.GetConname() == "" {
				name = using
			}
		}
		kept.Index = schema + name
		c.addIndex(&Index{Name: kept.Index, Table: t.Name, CreatedIn: file, Columns: cols, Constraint: true, Plain: k.GetContype() != pg.ConstrType_CONSTR_EXCLUSION && len(k.GetIncluding()) == 0,
			Unique: k.GetContype() != pg.ConstrType_CONSTR_EXCLUSION})
		if k.GetContype() == pg.ConstrType_CONSTR_PRIMARY {
			t.HasPrimaryKey = true
			notNull(cols)
		}
	default:
		return // defaults, generated columns, attributes of a constraint
	}
	t.Constraints[name] = kept
}

// notNullColumns returns the columns that must be non-null for expr to hold:
// "a IS NOT NULL", or several of them joined with AND.
func notNullColumns(expr *pg.Node) []string {
	switch e := expr.GetNode().(type) {
	case *pg.Node_NullTest:
		if e.NullTest.GetNulltesttype() == pg.NullTestType_IS_NOT_NULL {
			if f := e.NullTest.GetArg().GetColumnRef().GetFields(); len(f) > 0 {
				if names := Strings(f[len(f)-1:]); len(names) == 1 {
					return names
				}
			}
		}
	case *pg.Node_BoolExpr:
		if e.BoolExpr.GetBoolop() == pg.BoolExprType_AND_EXPR {
			var out []string
			for _, a := range e.BoolExpr.GetArgs() {
				out = append(out, notNullColumns(a)...)
			}
			return out
		}
	}
	return nil
}

func (c *Catalog) alterTable(s *pg.AlterTableStmt, file string) {
	if t := s.GetObjtype(); t != pg.ObjectType_OBJECT_TABLE && t != pg.ObjectType_OBJECT_MATVIEW {
		return
	}
	t := c.touch(c.Name(s.GetRelation()))
	for _, node := range s.GetCmds() {
		cmd := node.GetAlterTableCmd()
		col := t.Columns[cmd.GetName()]
		switch cmd.GetSubtype() {
		case pg.AlterTableType_AT_AddColumn:
			if _, exists := t.Columns[cmd.GetDef().GetColumnDef().GetColname()]; !exists || !cmd.GetMissingOk() {
				c.addColumn(t, cmd.GetDef().GetColumnDef(), file)
			}
		case pg.AlterTableType_AT_DropColumn:
			delete(t.Columns, cmd.GetName())
			for _, i := range c.Indexes(t.Name) {
				if slices.Contains(i.Columns, cmd.GetName()) {
					c.dropIndex(i.Name)
				}
			}
			for name, k := range t.Constraints {
				if slices.Contains(k.NotNull, cmd.GetName()) {
					delete(t.Constraints, name)
				}
			}
		case pg.AlterTableType_AT_AlterColumnType:
			typ := ParseType(cmd.GetDef().GetColumnDef().GetTypeName())
			if col == nil {
				t.Columns[cmd.GetName()] = &Column{Type: typ}
			} else {
				col.Type = typ
			}
		case pg.AlterTableType_AT_SetNotNull, pg.AlterTableType_AT_AddIdentity:
			if col == nil {
				t.Columns[cmd.GetName()] = &Column{NotNull: true}
			} else {
				col.NotNull = true
			}
		case pg.AlterTableType_AT_ColumnDefault:
			if col != nil {
				col.Default = cmd.GetDef() != nil
			}
		case pg.AlterTableType_AT_DropNotNull:
			if col != nil {
				col.NotNull = false
			}
		case pg.AlterTableType_AT_AddConstraint:
			c.addConstraint(t, cmd.GetDef().GetConstraint(), nil, file)
		case pg.AlterTableType_AT_AlterConstraint:
			change := cmd.GetDef().GetAtalterConstraint()
			if k := t.Constraints[change.GetConname()]; k != nil && change.GetAlterEnforceability() {
				k.Enforced, k.Valid = change.GetIsEnforced(), change.GetIsEnforced()
			}
		case pg.AlterTableType_AT_ValidateConstraint:
			if k := t.Constraints[cmd.GetName()]; k != nil {
				k.Valid = true
				if k.Kind == pg.ConstrType_CONSTR_NOTNULL {
					for _, name := range k.NotNull {
						if col := t.Columns[name]; col != nil {
							col.NotNull = true
						}
					}
				}
			}
		case pg.AlterTableType_AT_DropConstraint:
			if k := t.Constraints[cmd.GetName()]; k != nil {
				c.dropIndex(k.Index)
				t.HasPrimaryKey = t.HasPrimaryKey && k.Kind != pg.ConstrType_CONSTR_PRIMARY
				delete(t.Constraints, cmd.GetName())
			}
		case pg.AlterTableType_AT_AttachPartition:
			p := cmd.GetDef().GetPartitionCmd()
			c.attach(t, c.touch(c.Name(p.GetName())), p.GetBound())
		case pg.AlterTableType_AT_DetachPartition:
			child := c.touch(c.Name(cmd.GetDef().GetPartitionCmd().GetName()))
			child.Parent = ""
			if t.DefaultPartition == child.Name {
				t.DefaultPartition = ""
			}
		case pg.AlterTableType_AT_EnableRowSecurity:
			t.RowSecurity = true
		case pg.AlterTableType_AT_DisableRowSecurity:
			t.RowSecurity = false
		case pg.AlterTableType_AT_SetLogged:
			t.Unlogged = false
		case pg.AlterTableType_AT_SetUnLogged:
			t.Unlogged = true
		case pg.AlterTableType_AT_ReplicaIdentity:
			t.ReplicaIndex = cmd.GetDef().GetReplicaIdentityStmt().GetIdentityType() == "i"
		}
	}
}

func (c *Catalog) createIndex(s *pg.IndexStmt, file string) {
	table := c.Name(s.GetRelation())
	i := newIndex(s, table, file)
	if s.GetIfNotExists() && c.indexes[i.Name] != nil {
		return
	}
	c.addIndex(i)
}

func newIndex(s *pg.IndexStmt, table, file string) *Index {
	schema := table[:strings.IndexByte(table, '.')+1]
	i := &Index{Table: table, CreatedIn: file, Unique: s.GetUnique(), Reads: columnsIn(s.GetWhereClause())}
	i.Plain = s.GetAccessMethod() == "btree" && s.GetWhereClause() == nil && len(s.GetIndexIncludingParams()) == 0
	for _, p := range s.GetIndexParams() {
		e := p.GetIndexElem()
		i.Columns = append(i.Columns, e.GetName())
		i.Reads = append(i.Reads, columnsIn(e.GetExpr())...)
		i.Plain = i.Plain && e.GetName() != "" && len(e.GetOpclass()) == 0 && len(e.GetCollation()) == 0 &&
			e.GetOrdering() != pg.SortByDir_SORTBY_DESC && e.GetNullsOrdering() != pg.SortByNulls_SORTBY_NULLS_FIRST
	}
	name := s.GetIdxname()
	if name == "" {
		parts := []string{table[len(schema):]}
		for _, col := range i.Columns {
			if col == "" {
				col = "expr"
			}
			parts = append(parts, col)
		}
		name = strings.Join(append(parts, "idx"), "_")
	}
	i.Name = schema + name
	return i
}

// PartitionsIndexed reports whether every partition of the table already has the
// index a statement creates. PostgreSQL then takes those and builds nothing.
func (c *Catalog) PartitionsIndexed(s *pg.IndexStmt) bool {
	table := c.Name(s.GetRelation())
	want, parts := newIndex(s, table, ""), c.tablesWhere(func(t *Table) bool { return t.Parent == table })
	return want.Plain && len(parts) > 0 && !slices.ContainsFunc(parts, func(part string) bool {
		return !slices.ContainsFunc(c.Indexes(part), func(i *Index) bool {
			return i.Plain && !i.Constraint && i.Unique == want.Unique && slices.Equal(i.Columns, want.Columns)
		})
	})
}

func (c *Catalog) drop(s *pg.DropStmt) {
	for _, o := range s.GetObjects() {
		name := c.listName(o.GetList().GetItems())
		switch s.GetRemoveType() {
		case pg.ObjectType_OBJECT_TABLE, pg.ObjectType_OBJECT_MATVIEW:
			for _, i := range c.Indexes(name) {
				c.dropIndex(i.Name)
			}
			for _, t := range c.tables {
				if t.DefaultPartition == name {
					t.DefaultPartition = ""
				}
			}
			delete(c.tables, name)
			delete(c.views, name)
		case pg.ObjectType_OBJECT_VIEW:
			delete(c.views, name)
		case pg.ObjectType_OBJECT_SCHEMA:
			schema := o.GetString_().GetSval()
			delete(c.schemas, schema)
			for _, t := range c.TablesIn(schema) {
				delete(c.tables, t)
			}
		case pg.ObjectType_OBJECT_INDEX:
			c.dropIndex(name)
		case pg.ObjectType_OBJECT_FUNCTION, pg.ObjectType_OBJECT_PROCEDURE, pg.ObjectType_OBJECT_ROUTINE:
			if names := Strings(o.GetObjectWithArgs().GetObjname()); len(names) > 0 {
				delete(c.functions, names[len(names)-1])
			}
		case pg.ObjectType_OBJECT_POLICY:
			if items := o.GetList().GetItems(); len(items) > 1 {
				delete(c.TableNamed(c.listName(items[:len(items)-1])).Policies, Strings(items)[len(items)-1])
			}
		}
	}
}

func (c *Catalog) rename(s *pg.RenameStmt) {
	if s.GetRenameType() == pg.ObjectType_OBJECT_SCHEMA {
		c.renameSchema(s.GetSubname(), s.GetNewname())
		return
	}
	name := c.Name(s.GetRelation())
	schema := name[:strings.IndexByte(name, '.')+1]
	switch s.GetRenameType() {
	case pg.ObjectType_OBJECT_TABLE, pg.ObjectType_OBJECT_MATVIEW:
		if i := c.indexes[name]; i != nil { // ALTER TABLE also renames indexes
			c.renameIndex(i, schema+s.GetNewname())
			return
		}
		c.move(name, schema+s.GetNewname())
	case pg.ObjectType_OBJECT_INDEX:
		if i := c.indexes[name]; i != nil {
			c.renameIndex(i, schema+s.GetNewname())
		}
	case pg.ObjectType_OBJECT_COLUMN:
		t := c.touch(name)
		if col := t.Columns[s.GetSubname()]; col != nil {
			delete(t.Columns, s.GetSubname())
			t.Columns[s.GetNewname()] = col
		}
		swap := func(cols []string) {
			for i := range cols {
				if cols[i] == s.GetSubname() {
					cols[i] = s.GetNewname()
				}
			}
		}
		for _, k := range t.Constraints {
			swap(k.NotNull)
			swap(k.Columns)
			swap(k.Reads)
		}
		for _, other := range c.tables {
			for _, k := range other.Constraints {
				if k.References == name {
					swap(k.RefColumns)
				}
			}
		}
		for _, i := range c.Indexes(name) {
			swap(i.Columns)
			swap(i.Reads)
		}
	case pg.ObjectType_OBJECT_TABCONSTRAINT:
		t := c.touch(name)
		if k := t.Constraints[s.GetSubname()]; k != nil {
			delete(t.Constraints, s.GetSubname())
			t.Constraints[s.GetNewname()] = k
			if i := c.indexes[k.Index]; i != nil {
				k.Index = schema + s.GetNewname()
				c.renameIndex(i, k.Index)
			}
		}
	}
}

// renameSchema moves everything in a schema to its new name.
func (c *Catalog) renameSchema(from, to string) {
	if file, ok := c.schemas[from]; ok {
		delete(c.schemas, from)
		c.schemas[to] = file
	}
	prefix := from + "."
	for _, t := range c.tablesWhere(func(t *Table) bool { return strings.HasPrefix(t.Name, prefix) }) {
		c.move(t, to+"."+t[len(prefix):])
	}
	var indexes []*Index
	for name, i := range c.indexes {
		if strings.HasPrefix(name, prefix) {
			indexes = append(indexes, i)
		}
	}
	for _, i := range indexes {
		c.renameIndex(i, to+"."+i.Name[len(prefix):])
	}
	for name, v := range c.views {
		if strings.HasPrefix(name, prefix) {
			delete(c.views, name)
			c.views[to+"."+name[len(prefix):]] = v
		}
	}
}

func (c *Catalog) renameIndex(i *Index, name string) {
	c.dropIndex(i.Name)
	i.Name = name
	c.addIndex(i)
}

// move gives a table another name or schema.
func (c *Catalog) move(from, to string) {
	t := c.touch(from)
	delete(c.tables, from)
	t.Name = to
	c.tables[to] = t
	for _, i := range c.Indexes(from) {
		c.dropIndex(i.Name)
		i.Table = to
		c.addIndex(i)
	}
	for _, other := range c.tables {
		if other.Parent == from {
			other.Parent = to
		}
		if other.DefaultPartition == from {
			other.DefaultPartition = to
		}
		for _, k := range other.Constraints {
			if k.References == from {
				k.References = to
			}
		}
	}
}
