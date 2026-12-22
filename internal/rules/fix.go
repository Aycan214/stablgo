package rules

import (
	"fmt"
	"regexp"
	"slices"
	"strings"

	pg "github.com/pganalyze/pg_query_go/v18"
	"google.golang.org/protobuf/proto"

	"github.com/Aycan214/stablgo/internal/catalog"
	"github.com/Aycan214/stablgo/internal/i18n"
	"github.com/Aycan214/stablgo/internal/pgmodel"
	"github.com/Aycan214/stablgo/internal/scanner"
	"github.com/Aycan214/stablgo/internal/sources"
	"github.com/Aycan214/stablgo/internal/sqlparse"
)

// fix builds a Fix from SQL text or changed parse trees. Every step goes
// through PostgreSQL's parser; if one doesn't, there is no fix rather than a
// broken one.
func (f *File) fix(autofix string, split bool, note string, steps ...any) *scanner.Fix {
	var out []string
	for _, s := range steps {
		node, ok := s.(*pg.Node)
		if !ok {
			parsed, err := sqlparse.Parse(s.(string))
			if err != nil || len(parsed.Statements) != 1 || parsed.Statements[0].Err != nil {
				return nil
			}
			// REPACK can't be written back, SET would come out as lock_timeout
			// TO "2s", and REINDEX in a form that needs PostgreSQL 14.
			if parsed.Statements[0].Repack != nil || parsed.Statements[0].Node.GetReindexStmt() != nil || parsed.Statements[0].Node.GetVariableSetStmt() != nil {
				out = append(out, s.(string)+";")
				continue
			}
			if node = parsed.Statements[0].Node; node.GetIndexStmt().GetAccessMethod() == "btree" {
				node.GetIndexStmt().AccessMethod = "" // the parser filled in the default
			}
		}
		sql, err := sqlparse.Deparse(node)
		if err != nil || !sqlparse.Means(sql, node) {
			return nil // better none than one that says something else
		}
		out = append(out, sql+";")
	}
	apply := ""
	// A fix for one of several subcommands would lose the others.
	if len(f.stmt.Node.GetAlterTableStmt().GetCmds()) <= 1 && len(f.stmt.Node.GetDropStmt().GetObjects()) <= 1 && !f.stmt.Block {
		apply = "replace"
	}
	return &scanner.Fix{Autofix: autofix, SQL: strings.Join(out, "\n"), RunnerNote: note, Split: split, Apply: apply}
}

// clone copies the statement so a fix can change it.
func (f *File) clone() *pg.Node { return proto.Clone(f.stmt.Node).(*pg.Node) }

func quote(name string) string { return `"` + strings.ReplaceAll(name, `"`, `""`) + `"` }

// plain writes a full table name with quotes only where they are needed.
func plain(name string) string {
	schema, table, _ := strings.Cut(name, ".")
	quoted := quote(schema) + "." + quote(table)
	parsed, err := sqlparse.Parse("SELECT FROM " + quoted)
	if err != nil || len(parsed.Statements) != 1 || parsed.Statements[0].Err != nil {
		return quoted
	}
	sql, err := sqlparse.Deparse(parsed.Statements[0].Node)
	if short, ok := strings.CutPrefix(sql, "SELECT FROM "); ok && err == nil {
		return short
	}
	return quoted
}

// written returns a table's name the way the statement writes it.
func written(rv *pg.RangeVar) string {
	if rv.GetSchemaname() != "" {
		return quote(rv.GetSchemaname()) + "." + quote(rv.GetRelname())
	}
	return quote(rv.GetRelname())
}

// table is the table an ALTER TABLE changes.
func (f *File) table() string { return written(f.stmt.Node.GetAlterTableStmt().GetRelation()) }

// outside says how to run a statement without a transaction in the project's
// migration tool.
func (f *File) outside() string {
	mode, _ := f.src.ModeAt(f.stmt.Start)
	note := ""
	switch f.src.Tool {
	case "goose":
		note = i18n.T("goose: a file of its own that starts with `-- +goose NO TRANSACTION`")
	case "dbmate":
		note = i18n.T("dbmate: a file of its own that starts with `-- migrate:up transaction:false`")
	case "sql-migrate":
		note = i18n.T("sql-migrate: a file of its own that starts with `-- +migrate Up notransaction`")
	case "atlas":
		note = i18n.T("Atlas: a file of its own that starts with `-- atlas:txmode none`")
	case "liquibase":
		note = i18n.T("Liquibase: a changeset of its own with `runInTransaction:false`")
	case "prisma":
		note = i18n.T("Prisma: the only statement in its own migration folder")
	case "golang-migrate":
		note = i18n.T("golang-migrate: the only statement in its own .up.sql file")
	case "flyway":
		note = i18n.T("Flyway: the only statement in its own script")
	case "drizzle":
		note = i18n.T("Drizzle runs migrations in one transaction, so run this statement yourself, for example with psql")
	case "typeorm":
		note = i18n.T("TypeORM: a migration of its own with `transaction = false`, run with `--transaction each`")
	case "knex":
		note = i18n.T("Knex: a migration of its own with `export const config = { transaction: false }`")
	case "mikro-orm":
		note = i18n.T("MikroORM: a migration of its own whose `isTransactional()` returns false")
	case "node-pg-migrate":
		note = i18n.T("node-pg-migrate: a migration of its own that calls `pgm.noTransaction()`")
	case "kysely":
		note = i18n.T("Kysely runs migrations in one transaction; turn that off with `disableTransactions` for this one, or run the statement yourself")
	case "sequelize":
		note = i18n.T("Sequelize: a call of its own, without the `transaction` option")
	default:
		note = i18n.T("The only statement in its own migration, run without a transaction")
	}
	if mode == sources.TxNone && f.src.Tool != "liquibase" && !f.explicit {
		return ""
	}
	return note
}

// fixAlone keeps the statement and says where it has to go.
func (f *File) fixAlone() *scanner.Fix {
	x := &scanner.Fix{Autofix: "review", SQL: f.stmt.Text + ";", RunnerNote: f.outside(), Split: true}
	if !f.explicit && !f.stmt.Block {
		x.Autofix, x.Apply = "safe", "replace"
	}
	return x
}

func (f *File) fixIndex() *scanner.Fix {
	node := f.clone()
	s := node.GetIndexStmt()
	if f.cat.Table(s.GetRelation()).Partitioned {
		return nil // PostgreSQL can't build an index on a partitioned table concurrently
	}
	s.Concurrent = true
	if s.GetAccessMethod() == "btree" && !strings.Contains(strings.ToLower(f.stmt.Text), "using") {
		s.AccessMethod = "" // the parser filled in the default; leave it out again
	}
	if s.GetIfNotExists() {
		return f.fixIfNotExists(node)
	}
	return f.fix("safe", true, f.outside(), node)
}

// fixIfNotExists drops the index before a concurrent build. IF NOT EXISTS would
// keep the broken one that a build which failed has left behind.
func (f *File) fixIfNotExists(create *pg.Node) *scanner.Fix {
	s := create.GetIndexStmt()
	s.IfNotExists = false
	name := quote(s.GetIdxname())
	if schema := s.GetRelation().GetSchemaname(); schema != "" {
		name = quote(schema) + "." + name
	}
	return f.fix("review", true, f.outside(), "DROP INDEX CONCURRENTLY IF EXISTS "+name, create)
}

func (f *File) fixDropIndex(a pgmodel.Action) *scanner.Fix {
	s := f.stmt.Node.GetDropStmt()
	if s.GetBehavior() == pg.DropBehavior_DROP_CASCADE {
		return nil // not supported together with CONCURRENTLY
	}
	for _, o := range s.GetObjects() {
		names := catalog.Strings(o.GetList().GetItems())
		if len(names) == 0 || !strings.HasSuffix(a.Name, "."+names[len(names)-1]) {
			continue
		}
		// It takes one index at a time.
		return f.fix("safe", true, f.outside(), &pg.Node{Node: &pg.Node_DropStmt{DropStmt: &pg.DropStmt{
			Objects: []*pg.Node{proto.Clone(o).(*pg.Node)}, RemoveType: s.GetRemoveType(), Behavior: s.GetBehavior(), MissingOk: s.GetMissingOk(), Concurrent: true}}})
	}
	return nil
}

var reindexKind = regexp.MustCompile(`(?i)\b(?:table|index|schema|database)\b`)

func (f *File) fixReindex() *scanner.Fix {
	if f.stmt.Node.GetReindexStmt().GetKind() == pg.ReindexObjectType_REINDEX_OBJECT_SYSTEM {
		return nil // not supported
	}
	// REINDEX (CONCURRENTLY) TABLE needs PostgreSQL 14; this works since 12.
	at := reindexKind.FindStringIndex(f.stmt.Text)
	if at == nil {
		return nil
	}
	return f.fix("safe", true, f.outside(), f.stmt.Text[:at[1]]+" CONCURRENTLY"+f.stmt.Text[at[1]:])
}

func (f *File) fixRefresh() *scanner.Fix {
	node := f.clone()
	s := node.GetRefreshMatViewStmt()
	if s.GetSkipData() {
		return nil
	}
	s.Concurrent = true
	return f.fix("review", false, i18n.T("Needs a unique index on the view"), node)
}

func (f *File) fixRepack(object string) *scanner.Fix {
	if f.version < 19 || f.repackProblem(object) != "" || strings.HasPrefix(object, "every ") {
		return nil
	}
	table := plain(object)
	if r := f.stmt.Repack; r != nil {
		table = r.Table
	}
	return f.fix("safe", true, f.outside(), "REPACK (CONCURRENTLY) "+table)
}

func (f *File) fixDetach(parent string) *scanner.Fix {
	if f.cat.TableNamed(parent).DefaultPartition != "" {
		return nil
	}
	node := f.clone()
	cmds := node.GetAlterTableStmt().GetCmds()
	if len(cmds) != 1 {
		return nil
	}
	cmds[0].GetAlterTableCmd().GetDef().GetPartitionCmd().Concurrent = true
	return f.fix("safe", true, f.outside(), node)
}

// fixNotValid adds a foreign key or CHECK constraint in two steps.
func (f *File) fixNotValid(a pgmodel.Action) *scanner.Fix {
	k := proto.Clone(a.Constraint).(*pg.Constraint)
	steps := []any{}
	if a.Cmd.GetSubtype() == pg.AlterTableType_AT_AddColumn {
		// Add the column without the constraint, which then gets its own step.
		column := f.columnWithout(a, k.GetContype())
		if column == nil {
			return nil
		}
		steps = append(steps, column)
		if k.GetContype() == pg.ConstrType_CONSTR_FOREIGN {
			for _, c := range a.Columns {
				k.FkAttrs = append(k.FkAttrs, &pg.Node{Node: &pg.Node_String_{String_: &pg.String{Sval: c}}})
			}
		}
	}
	if a.Name = f.freeName(a); a.Name == "" {
		return nil
	}
	k.Conname, k.SkipValidation, k.InitiallyValid = a.Name, true, false
	return f.fix("safe", true, i18n.T("Run VALIDATE CONSTRAINT in a later migration, so the first lock is released before the scan"),
		append(steps, f.alter(&pg.AlterTableCmd{Subtype: pg.AlterTableType_AT_AddConstraint, Behavior: pg.DropBehavior_DROP_RESTRICT,
			Def: &pg.Node{Node: &pg.Node_Constraint{Constraint: k}}}),
			fmt.Sprintf("ALTER TABLE %s VALIDATE CONSTRAINT %s", f.table(), quote(a.Name)))...)
}

// freeName returns the name PostgreSQL gives a constraint: with a number if
// the plain one is taken. It is "" for one that would have to be cut.
func (f *File) freeName(a pgmodel.Action) string {
	table := f.cat.Name(f.stmt.Node.GetAlterTableStmt().GetRelation())
	schema := table[:strings.IndexByte(table, '.')+1]
	name := a.Name
	for n := 1; a.Constraint.GetConname() == "" && (f.cat.TableNamed(table).Constraints[name] != nil || f.cat.Index(schema+name) != nil || f.cat.TableNamed(schema+name).Known); n++ {
		name = fmt.Sprint(a.Name, n)
	}
	if len(name) > maxName {
		return ""
	}
	return name
}

// alter wraps one subcommand in an ALTER TABLE on the statement's table.
func (f *File) alter(cmd *pg.AlterTableCmd) *pg.Node {
	s := f.stmt.Node.GetAlterTableStmt()
	return &pg.Node{Node: &pg.Node_AlterTableStmt{AlterTableStmt: &pg.AlterTableStmt{
		Relation: s.GetRelation(), Objtype: s.GetObjtype(), MissingOk: s.GetMissingOk(),
		Cmds: []*pg.Node{{Node: &pg.Node_AlterTableCmd{AlterTableCmd: cmd}}}}}}
}

// columnWithout returns the ADD COLUMN without its constraints of some kinds.
func (f *File) columnWithout(a pgmodel.Action, kinds ...pg.ConstrType) *pg.Node {
	cmd := proto.Clone(a.Cmd).(*pg.AlterTableCmd)
	d := cmd.GetDef().GetColumnDef()
	if d == nil {
		return nil
	}
	var kept []*pg.Node
	for _, n := range d.GetConstraints() {
		if !slices.Contains(kinds, n.GetConstraint().GetContype()) {
			kept = append(kept, n)
		}
	}
	d.Constraints = kept
	return f.alter(cmd)
}

// notNullSteps makes a column NOT NULL without a scan under a lock.
func (f *File) notNullSteps(column string) []any {
	table, col := f.table(), quote(column)
	// PostgreSQL 18 does it in two steps, and names the constraint just as SET
	// NOT NULL would.
	name := f.stmt.Node.GetAlterTableStmt().GetRelation().GetRelname() + "_" + column + "_not_null"
	if f.versionKnown && f.version >= 18 && len(name) <= maxName && f.cat.TableNamed(f.cat.Name(f.stmt.Node.GetAlterTableStmt().GetRelation())).Constraints[name] == nil {
		return []any{
			fmt.Sprintf("ALTER TABLE %s ADD CONSTRAINT %s NOT NULL %s NOT VALID", table, quote(name), col),
			fmt.Sprintf("ALTER TABLE %s VALIDATE CONSTRAINT %s", table, quote(name)),
		}
	}
	// Not "…_not_null": PostgreSQL 18 gives that name to the constraint that
	// SET NOT NULL creates.
	const ending = "_not_null_check"
	check := quote(cut(f.stmt.Node.GetAlterTableStmt().GetRelation().GetRelname()+"_"+column, maxName-len(ending)) + ending)
	return []any{
		fmt.Sprintf("ALTER TABLE %s ADD CONSTRAINT %s CHECK (%s IS NOT NULL) NOT VALID", table, check, col),
		fmt.Sprintf("ALTER TABLE %s VALIDATE CONSTRAINT %s", table, check),
		fmt.Sprintf("ALTER TABLE %s ALTER COLUMN %s SET NOT NULL", table, col),
		fmt.Sprintf("ALTER TABLE %s DROP CONSTRAINT %s", table, check),
	}
}

func (f *File) fixNotNull(a pgmodel.Action) *scanner.Fix {
	return f.fix("safe", true, i18n.T("Run VALIDATE CONSTRAINT in a later migration, so the first lock is released before the scan"), f.notNullSteps(a.Name)...)
}

// fixUnique builds the index of a UNIQUE constraint first.
func (f *File) fixUnique(a pgmodel.Action) *scanner.Fix {
	if a.Name = f.freeName(a); a.Constraint.GetDeferrable() || a.Constraint.GetWithoutOverlaps() || len(a.Columns) == 0 || a.Name == "" {
		return nil
	}
	var steps []any
	if a.Cmd.GetSubtype() == pg.AlterTableType_AT_AddColumn {
		steps = append(steps, f.columnWithout(a, a.Constraint.GetContype()))
	}
	return f.fix("safe", true, f.outside(), append(steps, f.indexSteps(a, "UNIQUE")...)...)
}

// fixPrimaryKey also makes the columns NOT NULL first, or attaching the index
// would scan the table under the lock.
func (f *File) fixPrimaryKey(a pgmodel.Action) *scanner.Fix {
	if a.Constraint.GetDeferrable() || a.Constraint.GetWithoutOverlaps() || a.Cmd.GetSubtype() == pg.AlterTableType_AT_AddColumn {
		return nil
	}
	relation := f.stmt.Node.GetAlterTableStmt().GetRelation()
	cols, attach := a.Columns, []any(nil)
	if using := a.Constraint.GetIndexname(); using != "" {
		full := f.cat.Name(relation)
		index := f.cat.Index(full[:strings.IndexByte(full, '.')+1] + using)
		if index == nil {
			return nil
		}
		cols, attach = index.Columns, []any{f.clone()}
	} else {
		attach = f.indexSteps(a, "PRIMARY KEY")
	}
	t := f.cat.Table(relation)
	var steps []any
	for _, c := range cols {
		if col := t.Columns[c]; (col == nil || !col.NotNull) && !t.ProvesNotNull(c) {
			steps = append(steps, f.notNullSteps(c)...)
		}
	}
	return f.fix("safe", true, f.outside(), append(steps, attach...)...)
}

// indexSteps builds a constraint's index concurrently and attaches it.
func (f *File) indexSteps(a pgmodel.Action, kind string) []any {
	list := func(names []string) string {
		quoted := make([]string, len(names))
		for i, n := range names {
			quoted[i] = quote(n)
		}
		return strings.Join(quoted, ", ")
	}
	index := fmt.Sprintf("CREATE UNIQUE INDEX CONCURRENTLY %s ON %s (%s)", quote(a.Name), f.table(), list(a.Columns))
	if inc := catalog.Strings(a.Constraint.GetIncluding()); len(inc) > 0 {
		index += " INCLUDE (" + list(inc) + ")"
	}
	if a.Constraint.GetNullsNotDistinct() {
		index += " NULLS NOT DISTINCT"
	}
	return []any{index, fmt.Sprintf("ALTER TABLE %s ADD CONSTRAINT %s %s USING INDEX %s", f.table(), quote(a.Name), kind, quote(a.Name))}
}

func (f *File) fixDefault(a pgmodel.Action) *scanner.Fix {
	d := a.Cmd.GetDef().GetColumnDef()
	var value *pg.Node
	notNull := false
	for _, n := range d.GetConstraints() {
		if n.GetConstraint().GetContype() == pg.ConstrType_CONSTR_DEFAULT {
			value = n.GetConstraint().GetRawExpr()
		}
		notNull = notNull || n.GetConstraint().GetContype() == pg.ConstrType_CONSTR_NOTNULL
		if n.GetConstraint().GetContype() == pg.ConstrType_CONSTR_PRIMARY {
			return nil
		}
	}
	steps := []any{
		f.columnWithout(a, pg.ConstrType_CONSTR_DEFAULT, pg.ConstrType_CONSTR_NOTNULL),
		f.alter(&pg.AlterTableCmd{Subtype: pg.AlterTableType_AT_ColumnDefault, Name: d.GetColname(), Def: value, Behavior: pg.DropBehavior_DROP_RESTRICT}),
	}
	note := i18n.T("Then fill the existing rows in batches, outside this transaction")
	if notNull {
		steps = append(steps, f.notNullSteps(d.GetColname())...)
		note = i18n.T("After SET DEFAULT, fill the existing rows in batches. Run the remaining steps in later migrations")
	}
	return f.fix("review", true, note, steps...)
}
