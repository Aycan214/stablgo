package rules

import (
	"fmt"
	"slices"
	"strings"

	pg "github.com/pganalyze/pg_query_go/v18"
	"google.golang.org/protobuf/proto"

	"github.com/Aycan214/stablgo/internal/catalog"
	"github.com/Aycan214/stablgo/internal/i18n"
	"github.com/Aycan214/stablgo/internal/pgmodel"
	"github.com/Aycan214/stablgo/internal/scanner"
	"github.com/Aycan214/stablgo/internal/sqlparse"
)

// query checks a query with PostgreSQL's parser and writes it out cleanly, or
// returns "" if there is anything wrong with it.
func (f *File) query(sql string) string {
	if fix := f.fix("", false, "", sql); fix != nil {
		return fix.SQL
	}
	return ""
}

// ---- a rename written as drop and add ----

// checkRename looks for a new column that is probably the dropped one under
// another name. It reports nothing when the file copies the values over.
func (f *File) checkRename(table, dropped string, col *catalog.Column) bool {
	type column struct {
		name string
		typ  catalog.Type
	}
	var adds []column
	drops := 0
	for _, s := range f.parsed.Statements {
		if u := s.Node.GetUpdateStmt(); u != nil && f.cat.Name(u.GetRelation()) == table && reads(u.GetTargetList(), dropped) {
			return false
		}
		a := s.Node.GetAlterTableStmt()
		if a == nil || f.cat.Name(a.GetRelation()) != table {
			continue
		}
		for _, c := range a.GetCmds() {
			switch cmd := c.GetAlterTableCmd(); cmd.GetSubtype() {
			case pg.AlterTableType_AT_AddColumn:
				d := cmd.GetDef().GetColumnDef()
				adds = append(adds, column{d.GetColname(), catalog.ParseType(d.GetTypeName())})
			case pg.AlterTableType_AT_DropColumn:
				drops++
			}
		}
	}

	match, confidence := "", scanner.ConfidenceLikely
	for _, a := range adds {
		if a.name == dropped {
			return false // the same column again, empty: not another name
		}
	}
	for _, a := range adds {
		if (col == nil || col.Type.Name == "" || col.Type.Name == a.typ.Name) && similar(dropped, a.name) {
			match = a.name
			break
		}
	}
	if match == "" && len(adds) == 1 && drops == 1 && col != nil && col.Type.String() == adds[0].typ.String() {
		// One column out, one in, the same type: likely enough to ask.
		match, confidence = adds[0].name, scanner.ConfidenceReview
	}
	if match == "" {
		return false
	}
	f.about(renameAsDropAdd, table, dropped, i18n.Tf("%s is dropped and %s is added; the values are not copied", table+"."+dropped, match)+f.lost(table, dropped), func(x *scanner.Finding) {
		x.Confidence = confidence
		if x.Fix = f.fix("review", false, i18n.T("Use this instead of the DROP and the ADD"),
			fmt.Sprintf("ALTER TABLE %s RENAME COLUMN %s TO %s", f.table(), quote(dropped), quote(match))); x.Fix != nil {
			x.Fix.Apply = "" // the ADD has to go as well
		}
	})
	return true
}

// reads reports whether the new values of an UPDATE use a column.
func reads(targets []*pg.Node, column string) bool {
	found := false
	for _, t := range targets {
		sqlparse.Walk(t.GetResTarget().GetVal(), func(m proto.Message) {
			if ref, ok := m.(*pg.ColumnRef); ok && slices.Contains(catalog.Strings(ref.GetFields()), column) {
				found = true
			}
		})
	}
	return found
}

// similar compares two column names: userName and user_name, email and
// email_address, fist_name and first_name.
func similar(a, b string) bool {
	flat := func(s string) string { return strings.ToLower(strings.ReplaceAll(s, "_", "")) }
	x, y := flat(a), flat(b)
	short, long := min(len(x), len(y)), max(len(x), len(y))
	if x == y || short >= 4 && (strings.Contains(x, y) || strings.Contains(y, x)) {
		return true
	}
	return short >= 3 && distance(x, y)*4 <= long
}

// distance is the number of single-character edits between a and b.
func distance(a, b string) int {
	row := make([]int, len(b)+1)
	for j := range row {
		row[j] = j
	}
	for i := 1; i <= len(a); i++ {
		diagonal := row[0]
		row[0] = i
		for j := 1; j <= len(b); j++ {
			cost := diagonal
			if a[i-1] != b[j-1] {
				cost++
			}
			diagonal = row[j]
			row[j] = min(cost, row[j]+1, row[j-1]+1)
		}
	}
	return row[len(b)]
}

// ---- values that don't fit a new type ----

func (f *File) checkNarrowing(table, name string, from catalog.Type, d *pg.ColumnDef) {
	to := catalog.ParseType(d.GetTypeName())
	using := d.GetRawDefault()
	if using != nil && !pgmodel.PlainCast(using, name, to) {
		return // the author says how each value is converted
	}
	n := narrowing(from, to, quote(name), using.GetTypeCast() != nil, f.version)
	if n == nil {
		return
	}
	change := from.String() + " → " + to.String()
	evidence := ""
	switch n.kind {
	case fails:
		evidence = i18n.Tf("%s: a larger value makes the migration fail", change)
	case cuts:
		evidence = i18n.Tf("%s: part of the value is silently lost", change)
	case parses:
		evidence = i18n.Tf("%s: a value that isn't valid for the new type makes the migration fail", change)
	}
	f.about(narrowingType, table, name, evidence, func(x *scanner.Finding) {
		if n.fits != "" {
			x.CheckSQL = f.query(fmt.Sprintf("SELECT count(*) FROM %s WHERE NOT (%s)", f.table(), n.fits))
		}
	})
}

type narrowKind int

const (
	fails  narrowKind = iota // PostgreSQL refuses a value that doesn't fit
	cuts                     // PostgreSQL stores a shortened value
	parses                   // text is read as another type
)

type narrow struct {
	kind narrowKind
	// fits is the condition a value meets if nothing happens to it.
	fits string
}

var intRange = map[string]string{"int2": "-32768 AND 32767", "int4": "-2147483648 AND 2147483647", "int8": "-9223372036854775808 AND 9223372036854775807"}

// narrowing says what happens to values that the new type can't hold, or
// returns nil if it holds all of them. explicit is set for USING col::type,
// which shortens text where a plain type change refuses it.
func narrowing(from, to catalog.Type, col string, explicit bool, version int) *narrow {
	if from.Array || to.Array || from.String() == to.String() {
		return nil
	}
	size := map[string]int{"int2": 2, "int4": 4, "int8": 8}
	fraction := from.Name == "numeric" || from.Name == "float4" || from.Name == "float8"
	stringLike := func(n string) bool { return n == "text" || n == "varchar" || n == "citext" || n == "bpchar" }
	stamp := from.Name == "timestamp" || from.Name == "timestamptz"
	switch {
	case size[from.Name] > size[to.Name] && size[to.Name] > 0:
		return &narrow{fails, col + " BETWEEN " + intRange[to.Name]}
	case fraction && size[to.Name] > 0:
		return &narrow{cuts, fmt.Sprintf("%s = trunc(%s) AND %s BETWEEN %s", col, col, col, intRange[to.Name])}
	case from.Name == "numeric" && to.Name == "numeric" && len(to.Mods) > 0:
		scale := func(t catalog.Type) int {
			if len(t.Mods) > 1 {
				return t.Mods[1]
			}
			return 0
		}
		whole := to.Mods[0] - scale(to)
		kind := fails
		if len(from.Mods) == 0 || scale(to) < scale(from) {
			kind = cuts
		} else if whole >= from.Mods[0]-scale(from) {
			return nil
		}
		return &narrow{kind, fmt.Sprintf("%s = round(%s, %d) AND abs(%s) < 1e%d", col, col, scale(to), col, whole)}
	case from.Name == "float8" && to.Name == "float4":
		return &narrow{cuts, fmt.Sprintf("%s = %s::real", col, col)}
	case stringLike(from.Name) && stringLike(to.Name):
		if len(to.Mods) == 0 || len(from.Mods) > 0 && from.Mods[0] <= to.Mods[0] {
			return nil
		}
		kind := fails
		if explicit {
			kind = cuts
		}
		return &narrow{kind, fmt.Sprintf("length(%s) <= %d", col, to.Mods[0])}
	case stringLike(from.Name):
		fits := ""
		if version >= 16 {
			fits = fmt.Sprintf("pg_input_is_valid(%s, '%s')", col, strings.ReplaceAll(to.String(), "'", "''"))
		}
		return &narrow{parses, fits}
	case stamp && to.Name == "date":
		return &narrow{cuts, fmt.Sprintf("%s = date_trunc('day', %s)", col, col)}
	case stamp && to.Name == "time", from.Name == "timestamptz" && to.Name == "timestamp":
		return &narrow{cuts, ""}
	}
	return nil
}

// ---- uniqueness ----

func (f *File) checkUniqueIndex(s *pg.IndexStmt) {
	table := f.cat.Name(s.GetRelation())
	if !s.GetUnique() || !f.busy(table) {
		return
	}
	var names, exprs []string
	for _, p := range s.GetIndexParams() {
		e := p.GetIndexElem()
		names = append(names, e.GetName())
		if e.GetName() != "" {
			exprs = append(exprs, quote(e.GetName()))
		} else if sql := expression(e.GetExpr()); sql != "" {
			exprs = append(exprs, sql)
		}
	}
	f.checkDuplicates(table, names, exprs, expression(s.GetWhereClause()))
}

// expression writes one expression of a parse tree as SQL.
func expression(n *pg.Node) string {
	if n == nil {
		return ""
	}
	sql, err := sqlparse.Deparse(&pg.Node{Node: &pg.Node_SelectStmt{SelectStmt: &pg.SelectStmt{
		TargetList:  []*pg.Node{{Node: &pg.Node_ResTarget{ResTarget: &pg.ResTarget{Val: n}}}},
		LimitOption: pg.LimitOption_LIMIT_OPTION_DEFAULT, Op: pg.SetOperation_SETOP_NONE}}})
	if err != nil {
		return ""
	}
	return strings.TrimPrefix(sql, "SELECT ")
}

// checkDuplicates warns that existing rows may break a new uniqueness rule.
// names are the columns, "" for an expression; exprs is the same as SQL.
func (f *File) checkDuplicates(table string, names, exprs []string, where string) {
	for _, i := range f.cat.Indexes(table) {
		// A unique index on some of the columns already proves it.
		if i.Unique && len(i.Columns) > 0 && !slices.ContainsFunc(i.Columns, func(c string) bool { return c == "" || !slices.Contains(names, c) }) {
			return
		}
	}
	t := f.cat.TableNamed(table)
	shown := make([]string, len(names))
	for i, n := range names {
		if col := t.Columns[n]; col != nil && f.thisDeploy(col.AddedIn) && !col.Default {
			return // the column is new and NULL everywhere, which is no duplicate
		}
		if shown[i] = n; n == "" {
			shown[i] = i18n.T("an expression")
		}
	}
	columns := strings.Join(shown, ", ")
	f.about(uniqueOnExisting, table, columns, i18n.Tf("%s must have no duplicates in %s", table, columns), func(x *scanner.Finding) {
		x.Confidence = scanner.ConfidenceReview
		if len(exprs) != len(names) {
			return
		}
		rel := f.stmt.Node.GetIndexStmt().GetRelation()
		if rel == nil {
			rel = f.stmt.Node.GetAlterTableStmt().GetRelation()
		}
		if where != "" {
			where = " WHERE " + where
		}
		list := strings.Join(exprs, ", ")
		x.CheckSQL = f.query(fmt.Sprintf("SELECT %s, count(*) FROM %s%s GROUP BY %s HAVING count(*) > 1", list, written(rel), where, list))
	})
}
