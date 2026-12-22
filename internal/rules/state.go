package rules

import (
	"slices"
	"strings"

	pg "github.com/pganalyze/pg_query_go/v18"
	"google.golang.org/protobuf/proto"

	"github.com/Aycan214/stablgo/internal/catalog"
	"github.com/Aycan214/stablgo/internal/sqlparse"
)

// timeout is a setting such as lock_timeout: whether it limits anything for
// the session, and for the current transaction (SET LOCAL).
type timeout struct {
	session bool
	local   *bool
}

func (t timeout) on() bool {
	if t.local != nil {
		return *t.local
	}
	return t.session
}

// track follows what one statement leaves behind for the next ones:
// transactions, locks that are still held, timeouts and new enum values.
func (f *File) track() {
	node := f.stmt.Node
	switch n := node.GetNode().(type) {
	case *pg.Node_TransactionStmt:
		switch n.TransactionStmt.GetKind() {
		case pg.TransactionStmtKind_TRANS_STMT_BEGIN, pg.TransactionStmtKind_TRANS_STMT_START:
			f.explicit, f.began = true, f.index
		case pg.TransactionStmtKind_TRANS_STMT_COMMIT, pg.TransactionStmtKind_TRANS_STMT_ROLLBACK, pg.TransactionStmtKind_TRANS_STMT_PREPARE:
			f.endTransaction()
		}
	case *pg.Node_VariableSetStmt:
		s := n.VariableSetStmt
		value := ""
		if len(s.GetArgs()) > 0 && s.GetKind() == pg.VariableSetKind_VAR_SET_VALUE {
			value = constant(s.GetArgs()[0])
		}
		if s.GetKind() == pg.VariableSetKind_VAR_RESET_ALL {
			f.lockTimeout, f.statementTimeout = timeout{}, timeout{}
			return
		}
		f.setTimeout(s.GetName(), value, s.GetIsLocal())
	case *pg.Node_SelectStmt:
		// SELECT set_config('lock_timeout', '2s', false)
		for _, t := range n.SelectStmt.GetTargetList() {
			call := t.GetResTarget().GetVal().GetFuncCall()
			if fn := catalog.Strings(call.GetFuncname()); len(fn) > 0 && fn[len(fn)-1] == "set_config" && len(call.GetArgs()) == 3 {
				f.setTimeout(constant(call.GetArgs()[0]), constant(call.GetArgs()[1]), constant(call.GetArgs()[2]) == "true")
			}
		}
	case *pg.Node_AlterEnumStmt:
		s := n.AlterEnumStmt
		created := f.cat.EnumCreatedIn(s.GetTypeName()) == f.src.Path
		if in, _ := f.transaction(); in && s.GetOldVal() == "" && !created {
			f.added = append(f.added, s.GetNewVal())
		}
	}
	if in, _ := f.transaction(); in {
		for _, a := range f.actions {
			for _, e := range a.Effects {
				if e.Blocks.Writes && f.busy(e.Object) && (a.Op != "drop-index" || a.Unsure == "") {
					f.held = append(f.held, heldLock{object: e.Object, mode: e.Lock, line: f.stmt.Line})
				}
			}
		}
	}
}

func (f *File) endTransaction() {
	f.explicit, f.held, f.added = false, nil, nil
	f.lockTimeout.local, f.statementTimeout.local = nil, nil
}

func (f *File) setTimeout(name, value string, local bool) {
	var t *timeout
	switch strings.ToLower(name) {
	case "lock_timeout":
		t = &f.lockTimeout
	case "statement_timeout":
		t = &f.statementTimeout
	default:
		return
	}
	on := strings.Trim(value, "0 smhind") != "" // "0", "0ms" and "" are off
	if !local {
		t.session, t.local = on, nil
		return
	}
	if in, _ := f.transaction(); in { // SET LOCAL does nothing outside one
		t.local = &on
	}
}

// constant returns the text of a literal.
func constant(n *pg.Node) string {
	if c := n.GetTypeCast(); c != nil {
		n = c.GetArg()
	}
	c := n.GetAConst()
	switch {
	case c.GetSval() != nil:
		return c.GetSval().GetSval()
	case c.GetFval() != nil:
		return c.GetFval().GetFval()
	case c.GetBoolval() != nil:
		if c.GetBoolval().GetBoolval() {
			return "true"
		}
		return "false"
	case c.GetIval() != nil && c.GetIval().GetIval() != 0:
		return "1" // which number doesn't matter, only that it isn't zero
	}
	return "0"
}

// usesAdded returns an enum value that this transaction added and the
// statement uses.
func (f *File) usesAdded() string {
	found := ""
	if len(f.added) > 0 && f.stmt.Node.GetAlterEnumStmt() == nil {
		plain := map[*pg.A_Const]bool{} // compared as text, which is allowed
		sqlparse.Walk(f.stmt.Node, func(m proto.Message) {
			switch m := m.(type) {
			case *pg.A_Expr: // seen before the literals below it
				for _, sides := range [][2]*pg.Node{{m.GetLexpr(), m.GetRexpr()}, {m.GetRexpr(), m.GetLexpr()}} {
					if isText(sides[0]) {
						for _, n := range append(sides[1].GetList().GetItems(), sides[1]) {
							if isText(n) {
								n = n.GetTypeCast().GetArg()
							}
							plain[n.GetAConst()] = true
						}
					}
				}
			case *pg.A_Const:
				if value := m.GetSval().GetSval(); !plain[m] && slices.Contains(f.added, value) {
					found = value
				}
			}
		})
	}
	return found
}

// isText recognizes x::text.
func isText(n *pg.Node) bool {
	name := catalog.ParseType(n.GetTypeCast().GetTypeName()).Name
	return n.GetTypeCast() != nil && (name == "text" || name == "varchar")
}

// changesManyRows reports whether a statement reads or writes a number of
// rows that grows with a table.
func (f *File) changesManyRows() bool {
	switch n := f.stmt.Node.GetNode().(type) {
	case *pg.Node_UpdateStmt:
		return !f.oneRow(n.UpdateStmt.GetRelation(), n.UpdateStmt.GetWhereClause())
	case *pg.Node_DeleteStmt:
		return !f.oneRow(n.DeleteStmt.GetRelation(), n.DeleteStmt.GetWhereClause())
	case *pg.Node_MergeStmt:
		return true
	case *pg.Node_InsertStmt:
		return len(n.InsertStmt.GetSelectStmt().GetSelectStmt().GetFromClause()) > 0
	}
	return false
}

// oneRow recognizes WHERE id = 1 on a column with a unique index.
func (f *File) oneRow(rel *pg.RangeVar, where *pg.Node) bool {
	e := where.GetAExpr()
	if e == nil || e.GetKind() != pg.A_Expr_Kind_AEXPR_OP || !slices.Equal(catalog.Strings(e.GetName()), []string{"="}) || e.GetRexpr().GetAConst() == nil && e.GetRexpr().GetTypeCast() == nil {
		return false
	}
	cols := catalog.Strings(e.GetLexpr().GetColumnRef().GetFields())
	return len(cols) > 0 && slices.ContainsFunc(f.cat.Indexes(f.cat.Name(rel)), func(i *catalog.Index) bool {
		return i.Unique && slices.Equal(i.Columns, cols[len(cols)-1:])
	})
}
