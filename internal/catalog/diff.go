package catalog

import (
	"fmt"
	"slices"
	"strings"

	pg "github.com/pganalyze/pg_query_go/v18"
)

// describe writes the schema as one sorted line per fact, without the files
// that things come from.
func (c *Catalog) describe() []string {
	var out []string
	add := func(format string, a ...any) { out = append(out, fmt.Sprintf(format, a...)) }
	for name, t := range c.tables {
		if t.Known {
			add("table %s partitioned=%v unlogged=%v parent=%s default=%s", name, t.Partitioned, t.Unlogged, t.Parent, t.DefaultPartition)
		}
		for col, d := range t.Columns {
			add("column %s.%s %s not null=%v default=%v", name, col, d.Type, d.NotNull, d.Default)
		}
		for k, v := range t.Constraints {
			if v.Kind == pg.ConstrType_CONSTR_NOTNULL && v.Valid {
				continue // the column says it already
			}
			add("constraint %s.%s kind=%s valid=%v enforced=%v columns=%s references=%s", name, k, v.Kind, v.Valid, v.Enforced, strings.Join(v.Columns, ","), v.References)
		}
	}
	for name, i := range c.indexes {
		add("index %s on %s unique=%v columns=%s constraint=%v", name, i.Table, i.Unique, strings.Join(i.Columns, ","), i.Constraint)
	}
	for name := range c.views {
		add("view %s", name)
	}
	for name := range c.enums {
		add("enum %s", name)
	}
	for name := range c.domains {
		add("domain %s", name)
	}
	for name := range c.schemas {
		add("schema %s", name)
	}
	slices.Sort(out)
	return out
}

// Difference returns the first thing in which two schemas differ, or "".
func (c *Catalog) Difference(other *Catalog) string {
	a, b := c.describe(), other.describe()
	for _, line := range a {
		if !slices.Contains(b, line) {
			return line
		}
	}
	for _, line := range b {
		if !slices.Contains(a, line) {
			return line
		}
	}
	return ""
}
