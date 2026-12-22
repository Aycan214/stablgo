package rules

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	pg "github.com/pganalyze/pg_query_go/v18"
	"google.golang.org/protobuf/proto"

	"github.com/Aycan214/stablgo/internal/catalog"
	"github.com/Aycan214/stablgo/internal/i18n"
	"github.com/Aycan214/stablgo/internal/scanner"
	"github.com/Aycan214/stablgo/internal/sources"
	"github.com/Aycan214/stablgo/internal/sqlparse"
)

// timeout is a setting such as lock_timeout: whether it limits anything for
// the session, and for the current transaction (SET LOCAL).
type timeout struct {
	session time.Duration // 0: off, or nobody knows
	local   *time.Duration
}

func (t timeout) length() time.Duration {
	if t.local != nil {
		return *t.local
	}
	return t.session
}

// minutes writes 5m0s as 5min.
func minutes(t time.Duration) string {
	if t >= time.Minute && t%time.Minute == 0 {
		return fmt.Sprintf("%dmin", t/time.Minute)
	}
	return t.String()
}

var duration = regexp.MustCompile(`^\s*(\d+(?:\.\d+)?)\s*(us|ms|s|min|h|d)?\s*$`)

// parseTimeout reads a time the way PostgreSQL does, milliseconds by default.
func parseTimeout(value string) time.Duration {
	m := duration.FindStringSubmatch(value)
	if m == nil {
		return 0
	}
	n, _ := strconv.ParseFloat(m[1], 64)
	unit := map[string]time.Duration{"us": time.Microsecond, "": time.Millisecond, "ms": time.Millisecond, "s": time.Second, "min": time.Minute, "h": time.Hour, "d": 24 * time.Hour}[m[2]]
	return time.Duration(n * float64(unit))
}

// track follows what one statement leaves behind for the next ones:
// transactions, locks that are still held, timeouts and new enum values.
func (f *File) track() {
	node := f.stmt.Node
	switch n := node.GetNode().(type) {
	case *pg.Node_TransactionStmt:
		f.beginOrEnd(n.TransactionStmt.GetKind())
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

func (f *File) beginOrEnd(kind pg.TransactionStmtKind) {
	switch kind {
	case pg.TransactionStmtKind_TRANS_STMT_BEGIN, pg.TransactionStmtKind_TRANS_STMT_START:
		f.explicit, f.began, f.nested = true, f.index, f.toolsTransaction()
	case pg.TransactionStmtKind_TRANS_STMT_COMMIT, pg.TransactionStmtKind_TRANS_STMT_ROLLBACK, pg.TransactionStmtKind_TRANS_STMT_PREPARE:
		// Drizzle sends one statement after the other, so what follows is on
		// its own. The others send the file as a whole, and PostgreSQL puts
		// the rest of it into a transaction again.
		f.left = f.left || (!f.explicit || f.nested) && f.src.Tool == "drizzle"
		f.endTransaction()
	}
}

// NeedsOwnRunner reports whether PostgreSQL would refuse the file if the tool ran
// it as usual: it builds an index concurrently inside the tool's transaction.
// When such a file has been followed by others, the project runs it differently.
func NeedsOwnRunner(src sources.File, parsed *sqlparse.File) bool {
	f := &File{src: src, parsed: parsed, section: -1}
	for i, s := range parsed.Statements {
		if s.Err != nil {
			continue
		}
		f.index, f.stmt = i, s
		if _, section := src.ModeAt(s.Start); section != f.section {
			f.section = section
			f.endTransaction()
		}
		f.beginOrEnd(s.Node.GetTransactionStmt().GetKind())
		if in, _ := f.transaction(); in && !f.explicit && isConcurrent(s.Node) {
			return true
		}
	}
	return false
}

func isConcurrent(n *pg.Node) bool {
	return n.GetIndexStmt().GetConcurrent() || n.GetDropStmt().GetConcurrent() ||
		slices.ContainsFunc(n.GetReindexStmt().GetParams(), func(p *pg.Node) bool { return p.GetDefElem().GetDefname() == "concurrently" })
}

// SetEarlier says how many earlier migrations need a runner of their own, see
// NeedsOwnRunner.
func (f *File) SetEarlier(n int) { f.earlier = n }

// ownRunner turns a finding about the tool's transaction into a note when the
// history shows that the project has its own way for such files.
func (f *File) ownRunner(x *scanner.Finding) {
	if f.earlier >= 2 && !f.explicit {
		x.Severity, x.Confidence, x.Fix = scanner.SeverityLow, scanner.ConfidenceReview, nil
		x.Evidence += i18n.Tf("; %d earlier migrations do the same, so this project seems to run them another way", f.earlier)
	}
}

// toolsTransaction reports whether the tool's own transaction is still open.
func (f *File) toolsTransaction() bool {
	mode, _ := f.src.ModeAt(f.stmt.Start)
	return mode == sources.TxFile && !f.left
}

func (f *File) endTransaction() {
	f.explicit, f.held, f.added = false, nil, nil
	f.lockTimeout.local, f.statementTimeout.local = nil, nil
}

func (f *File) setTimeout(name, value string, local bool) {
	if f.set == nil {
		f.set = map[string]bool{}
	}
	f.set[strings.ToLower(name)] = value != ""
	var t *timeout
	switch strings.ToLower(name) {
	case "lock_timeout":
		t = &f.lockTimeout
	case "statement_timeout":
		t = &f.statementTimeout
	default:
		return
	}
	length := parseTimeout(value)
	if !local {
		t.session, t.local = length, nil
		return
	}
	if in, _ := f.transaction(); in { // SET LOCAL does nothing outside one
		t.local = &length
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
		return strconv.Itoa(int(c.GetIval().GetIval()))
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
