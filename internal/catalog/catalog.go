// Package catalog keeps an in-memory model of the database schema by replaying
// migrations in order. It answers what a single statement can't: does this
// table already exist, what type did the column have, is there a constraint
// that proves it has no NULLs.
package catalog

import (
	"slices"
	"strings"

	pg "github.com/pganalyze/pg_query_go/v18"
)

// Table is a table or materialized view.
type Table struct {
	Name string // "public.orders"
	// Known is false for a table that was only referenced: it exists, but the
	// migrations don't say what it looks like.
	Known bool
	// CreatedIn is the file that created it.
	CreatedIn   string
	Partitioned bool
	Unlogged    bool
	// DefaultPartition is the name of the table's default partition, if any.
	DefaultPartition string
	Parent           string // the partitioned table it belongs to
	Columns          map[string]*Column
	Constraints      map[string]*Constraint
	HasPrimaryKey    bool
	ReplicaIndex     bool // REPLICA IDENTITY USING INDEX
	RowSecurity      bool // ENABLE ROW LEVEL SECURITY
	Policies         map[string]bool
	Grants           map[string]bool // role → granted, or revoked
}

// Checked reports whether the table has a valid CHECK constraint, which may
// spare it a scan.
func (t *Table) Checked() bool {
	for _, k := range t.Constraints {
		if k.Kind == pg.ConstrType_CONSTR_CHECK && k.Valid && k.Enforced {
			return true
		}
	}
	return false
}

// Column of a table.
type Column struct {
	Type    Type
	NotNull bool
	Default bool
	// Virtual is a generated column that is computed when it is read
	// (PostgreSQL 18), so it takes no space in the table.
	Virtual bool
	// AddedIn is the file that added it, also when that created the table.
	AddedIn string
}

// Constraint of a table.
type Constraint struct {
	Kind  pg.ConstrType
	Valid bool
	// Enforced is false for NOT ENFORCED (PostgreSQL 18): nothing is checked.
	Enforced bool
	// NotNull lists the columns that a CHECK proves to be not null, or that a
	// NOT NULL constraint is on.
	NotNull []string
	Columns []string // empty for a CHECK
	Reads   []string // the columns in the expression of a CHECK
	// References is the other table of a foreign key, and RefColumns its
	// columns; empty means its primary key.
	References string
	RefColumns []string
	Index      string // of a primary key or unique constraint
}

// NotNullColumns returns the columns the constraint proves to be not null. It
// accepts a nil constraint.
func (k *Constraint) NotNullColumns() []string {
	if k == nil {
		return nil
	}
	return k.NotNull
}

// Index of a table.
type Index struct {
	Name       string
	Table      string
	CreatedIn  string
	Unique     bool
	Columns    []string // "" for an expression
	Reads      []string // columns in an expression or in WHERE
	Constraint bool     // it backs a primary key or unique constraint
	// Plain is a B-tree on whole columns in default order, without WHERE or
	// INCLUDE. Two plain indexes can be compared by their columns alone.
	Plain bool
}

// Follows reports whether PostgreSQL builds the index again when a column gets
// another type, although the table can stay as it is. It compares old and new
// only for indexes without WHERE and expressions.
func (i *Index) Follows(column string) bool {
	return len(i.Reads) > 0 && (slices.Contains(i.Reads, column) || slices.Contains(i.Columns, column))
}

// CheckedColumn reports whether a valid CHECK constraint uses the column.
func (t *Table) CheckedColumn(name string) bool {
	for _, k := range t.Constraints {
		if k.Kind == pg.ConstrType_CONSTR_CHECK && k.Valid && k.Enforced && slices.Contains(k.Reads, name) {
			return true
		}
	}
	return false
}

// Catalog is the schema after the statements applied so far.
type Catalog struct {
	tables    map[string]*Table
	indexes   map[string]*Index
	byTable   map[string]map[*Index]bool // the same indexes by their table
	domains   map[string]bool            // whether the domain has constraints
	functions map[string]*Function
	enums     map[string]string // type name → file that created it
	schemas   map[string]string // schema → file that created it
	views     map[string]*view
	schema    string // where unqualified names go
}

// Function is a function that the migrations created. Overloads count as one.
type Function struct {
	CreatedIn string
	WrittenIn string // the last CREATE OR REPLACE
	Volatile  bool
	Trigger   bool
	// SearchPath is true when the function sets its own search_path.
	SearchPath bool
}

// view is a view and the tables its query reads.
type view struct {
	createdIn string
	reads     []string
}

// New returns an empty catalog.
func New() *Catalog {
	return &Catalog{tables: map[string]*Table{}, indexes: map[string]*Index{}, byTable: map[string]map[*Index]bool{}, domains: map[string]bool{},
		functions: map[string]*Function{}, enums: map[string]string{}, schemas: map[string]string{}, views: map[string]*view{}, schema: "public"}
}

// StartFile resets what lasts only for one migration's session.
func (c *Catalog) StartFile() { c.schema = "public" }

// Name returns the full name of a table, index or view.
func (c *Catalog) Name(rv *pg.RangeVar) string {
	if rv == nil {
		return ""
	}
	if s := rv.GetSchemaname(); s != "" {
		return s + "." + rv.GetRelname()
	}
	if rv.GetRelpersistence() == "t" || c.tables["pg_temp."+rv.GetRelname()] != nil {
		return "pg_temp." + rv.GetRelname()
	}
	return c.schema + "." + rv.GetRelname()
}

func (c *Catalog) listName(items []*pg.Node) string {
	parts := Strings(items)
	switch len(parts) {
	case 0:
		return ""
	case 1:
		if c.tables["pg_temp."+parts[0]] != nil {
			return "pg_temp." + parts[0]
		}
		return c.schema + "." + parts[0]
	}
	return strings.Join(parts[len(parts)-2:], ".")
}

// Table returns the table named by rv. A table the migrations never created
// is returned with Known unset.
func (c *Catalog) Table(rv *pg.RangeVar) *Table { return c.TableNamed(c.Name(rv)) }

// TableNamed is Table for a full name.
func (c *Catalog) TableNamed(name string) *Table {
	if t := c.tables[name]; t != nil {
		return t
	}
	return newTable(name)
}

// Index returns the index with a full name, or nil if the migrations never
// created it.
func (c *Catalog) Index(name string) *Index { return c.indexes[name] }

// HasIndex reports whether a migration has created an index with this name in the
// table's schema.
func (c *Catalog) HasIndex(table, name string) bool {
	schema, _, _ := strings.Cut(table, ".")
	return name != "" && c.indexes[schema+"."+name] != nil
}

func (c *Catalog) addIndex(i *Index) {
	c.dropIndex(i.Name)
	c.indexes[i.Name] = i
	if c.byTable[i.Table] == nil {
		c.byTable[i.Table] = map[*Index]bool{}
	}
	c.byTable[i.Table][i] = true
}

func (c *Catalog) dropIndex(name string) {
	if i := c.indexes[name]; i != nil {
		delete(c.indexes, name)
		delete(c.byTable[i.Table], i)
	}
}

// Indexes returns the indexes of a table.
func (c *Catalog) Indexes(table string) []*Index {
	var out []*Index
	for i := range c.byTable[table] {
		out = append(out, i)
	}
	slices.SortFunc(out, func(a, b *Index) int { return strings.Compare(a.Name, b.Name) })
	return out
}

// DomainHasConstraints reports whether a type is a domain with constraints;
// known is false when the migrations never defined it.
func (c *Catalog) DomainHasConstraints(t Type) (constrained, known bool) {
	constrained, known = c.domains[t.Name]
	return constrained, known
}

// FunctionVolatile reports whether a function the migrations created is
// volatile.
func (c *Catalog) FunctionVolatile(name string) (volatile, known bool) {
	if f := c.functions[name]; f != nil {
		return f.Volatile, true
	}
	return false, false
}

// Function returns a function by its name without the schema, or nil.
func (c *Catalog) Function(name string) *Function { return c.functions[name] }

// EnumCreatedIn returns the file that created an enum type, or "".
func (c *Catalog) EnumCreatedIn(names []*pg.Node) string { return c.enums[c.listName(names)] }

// SchemaCreatedIn returns the file that created a schema, or "".
func (c *Catalog) SchemaCreatedIn(name string) string { return c.schemas[name] }

// ViewCreatedIn returns the file that created a view, or "".
func (c *Catalog) ViewCreatedIn(name string) string {
	if v := c.views[name]; v != nil {
		return v.createdIn
	}
	return ""
}

// TablesIn lists the tables the migrations created in a schema.
func (c *Catalog) TablesIn(schema string) []string {
	return c.tablesWhere(func(t *Table) bool { return t.Known && strings.HasPrefix(t.Name, schema+".") })
}

// ReferencedBy lists the tables with a foreign key to a table.
func (c *Catalog) ReferencedBy(name string) []string {
	return c.tablesWhere(func(t *Table) bool {
		for _, k := range t.Constraints {
			if k.References == name && t.Name != name {
				return true
			}
		}
		return false
	})
}

// ReferencedByColumn returns the tables with a foreign key to a column. With
// checked it leaves out keys that existing rows were never compared with.
func (c *Catalog) ReferencedByColumn(name, column string, checked bool) []string {
	key := false // the column is part of the primary key
	if t := c.tables[name]; t != nil {
		for _, k := range t.Constraints {
			key = key || k.Kind == pg.ConstrType_CONSTR_PRIMARY && slices.Contains(k.Columns, column)
		}
	}
	return c.tablesWhere(func(t *Table) bool {
		for _, k := range t.Constraints {
			if k.References == name && t.Name != name && !(checked && !(k.Valid && k.Enforced)) && (slices.Contains(k.RefColumns, column) || key && len(k.RefColumns) == 0) {
				return true
			}
		}
		return false
	})
}

func (c *Catalog) tablesWhere(match func(*Table) bool) []string {
	var out []string
	for _, t := range c.tables {
		if match(t) {
			out = append(out, t.Name)
		}
	}
	slices.Sort(out)
	return out
}

// ViewsOn lists the views that read a table or view.
func (c *Catalog) ViewsOn(name string) []string {
	var out []string
	for v, def := range c.views {
		if v != name && slices.Contains(def.reads, name) {
			out = append(out, v)
		}
	}
	slices.Sort(out)
	return out
}

// ColumnsOfType lists the columns that have a type, as "public.users.mood".
func (c *Catalog) ColumnsOfType(typ string) []string {
	var out []string
	short := typ[strings.LastIndexByte(typ, '.')+1:]
	for _, t := range c.tables {
		for name, col := range t.Columns {
			if col.Type.Name == typ || col.Type.Name == short {
				out = append(out, t.Name+"."+name)
			}
		}
	}
	slices.Sort(out)
	return out
}

// Covers reports whether an index can look up rows by cols: they are its first
// columns, in any order.
func (c *Catalog) Covers(table string, cols []string) bool {
	return slices.ContainsFunc(c.Indexes(table), func(i *Index) bool {
		return len(i.Columns) >= len(cols) && !slices.ContainsFunc(i.Columns[:len(cols)], func(x string) bool { return !slices.Contains(cols, x) })
	})
}

func newTable(name string) *Table {
	return &Table{Name: name, Columns: map[string]*Column{}, Constraints: map[string]*Constraint{}, Policies: map[string]bool{}, Grants: map[string]bool{}}
}

// touch returns the stored table, adding an unknown one when needed.
func (c *Catalog) touch(name string) *Table {
	t := c.tables[name]
	if t == nil {
		t = newTable(name)
		c.tables[name] = t
	}
	return t
}

// ProvesNotNull reports whether a validated CHECK constraint guarantees that
// col has no NULLs, so SET NOT NULL can skip its scan.
func (t *Table) ProvesNotNull(col string) bool {
	for _, k := range t.Constraints {
		if k.Valid && k.Enforced && slices.Contains(k.NotNull, col) {
			return true
		}
	}
	return false
}

// Strings returns the values of a list of String nodes.
func Strings(items []*pg.Node) []string {
	out := make([]string, 0, len(items))
	for _, n := range items {
		if s := n.GetString_(); s != nil {
			out = append(out, s.GetSval())
		}
	}
	return out
}
