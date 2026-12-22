package pgmodel

import (
	"slices"
	"strings"

	pg "github.com/pganalyze/pg_query_go/v18"

	"github.com/Aycan214/stablgo/internal/catalog"
	"github.com/Aycan214/stablgo/internal/i18n"
	"github.com/Aycan214/stablgo/internal/sqlparse"
)

// Action is one thing a statement does. An ALTER TABLE with three subcommands
// has three actions.
type Action struct {
	// Op names the row of the lock table, e.g. "alter-table.set-not-null".
	Op string
	// Effects lists the locks; the first is on the object the command names.
	Effects []Effect
	// Column, Constraint or Index the action is about, when there is one.
	Name string
	// Cmd is the subcommand of an ALTER TABLE.
	Cmd *pg.AlterTableCmd
	// Constraint is the constraint being added, also one written in a column
	// definition; Columns are the columns it is on.
	Constraint *pg.Constraint
	Columns    []string
	// Reason explains why the action is expensive ("random() is volatile").
	Reason string
	// Unsure says what stablgo could not find out. The finding then needs
	// a person to look at it.
	Unsure string
}

// Object is the full name of the object the command names.
func (a Action) Object() string {
	if len(a.Effects) == 0 {
		return ""
	}
	return a.Effects[0].Object
}

type builder struct {
	cat     *catalog.Catalog
	version int
	out     []Action
}

// target is an object with its role in the lock table.
type target struct{ role, object string }

func (b *builder) add(op, object string, others ...target) *Action {
	a := Action{Op: op, Effects: []Effect{effect(op, "table", object, b.version)}}
	for _, t := range others {
		if t.object != "" && t.object != object {
			a.Effects = append(a.Effects, effect(op, t.role, t.object, b.version))
		}
	}
	b.out = append(b.out, a)
	return &b.out[len(b.out)-1]
}

// addWith adds more objects to an action, each one once.
func (b *builder) addWith(a *Action, others ...target) *Action {
	for _, t := range others {
		if t.object != "" && !slices.ContainsFunc(a.Effects, func(e Effect) bool { return e.Object == t.object }) {
			a.Effects = append(a.Effects, effect(a.Op, t.role, t.object, b.version))
		}
	}
	return a
}

// referenced lists the tables that foreign keys on a column point to, or all
// of the table's when column is empty. Dropping a foreign key removes its
// triggers there, which needs a lock on them.
func referenced(t *catalog.Table, column string) []target {
	var out []target
	for _, k := range t.Constraints {
		if k.References != "" && (column == "" || slices.Contains(k.Columns, column)) {
			out = append(out, target{"referenced", k.References})
		}
	}
	slices.SortFunc(out, func(a, b target) int { return strings.Compare(a.object, b.object) })
	return out
}

// referencing lists the tables with a foreign key to a table, and with all set
// those that point to them in turn.
func (b *builder) referencing(name string, all bool) []target {
	var out []target
	seen := map[string]bool{name: true}
	for next := []string{name}; len(next) > 0; next = next[1:] {
		for _, other := range b.cat.ReferencedBy(next[0]) {
			if !seen[other] {
				seen[other] = true
				out = append(out, target{"referencing", other})
				if all {
					next = append(next, other)
				}
			}
		}
	}
	return out
}

// addOnly adds an action that locks only a related object.
func (b *builder) addOnly(op string, t target) *Action {
	b.out = append(b.out, Action{Op: op, Effects: []Effect{effect(op, t.role, t.object, b.version)}})
	return &b.out[len(b.out)-1]
}

// Actions returns what a statement does, given the schema before it runs.
func Actions(s sqlparse.Statement, cat *catalog.Catalog, version int) []Action {
	b := &builder{cat: cat, version: version}
	if r := s.Repack; r != nil {
		op, object := "repack", "every table"
		if r.Concurrently {
			op = "repack-concurrently"
		}
		if r.Table != "" {
			object = RepackTable(r, cat)
		}
		b.add(op, object)
		return b.out
	}
	switch n := s.Node.GetNode().(type) {
	case *pg.Node_AlterTableStmt:
		b.alterTable(n.AlterTableStmt)
	case *pg.Node_CreateStmt:
		b.createTable(n.CreateStmt)
	case *pg.Node_IndexStmt:
		op := "create-index"
		table := cat.Name(n.IndexStmt.GetRelation())
		t := cat.TableNamed(table)
		switch {
		case n.IndexStmt.GetConcurrent():
			op = "create-index-concurrently"
		case !n.IndexStmt.GetRelation().GetInh() && (t.Partitioned || !t.Known), cat.PartitionsIndexed(n.IndexStmt):
			op = "create-index-parent" // ON ONLY, or the partitions have it already
		}
		if n.IndexStmt.GetIfNotExists() && cat.HasIndex(table, n.IndexStmt.GetIdxname()) {
			break // PostgreSQL sees the name and builds nothing
		}
		b.add(op, table).Name = n.IndexStmt.GetIdxname()
	case *pg.Node_DropStmt:
		b.drop(n.DropStmt)
	case *pg.Node_ReindexStmt:
		b.reindex(n.ReindexStmt)
	case *pg.Node_ClusterStmt:
		object := "every clustered table"
		if n.ClusterStmt.GetRelation() != nil {
			object = cat.Name(n.ClusterStmt.GetRelation())
		}
		b.add("cluster", object)
	case *pg.Node_VacuumStmt:
		b.vacuum(n.VacuumStmt)
	case *pg.Node_RefreshMatViewStmt:
		op := "refresh-matview"
		if n.RefreshMatViewStmt.GetConcurrent() {
			op = "refresh-matview-concurrently"
		}
		b.add(op, cat.Name(n.RefreshMatViewStmt.GetRelation()))
	case *pg.Node_TruncateStmt:
		for _, r := range n.TruncateStmt.GetRelations() {
			table := cat.Name(r.GetRangeVar())
			a := b.add("truncate", table)
			if n.TruncateStmt.GetBehavior() == pg.DropBehavior_DROP_CASCADE {
				b.addWith(a, b.referencing(table, true)...)
			}
		}
	case *pg.Node_LockStmt:
		mode := Mode(n.LockStmt.GetMode()) // the parser uses PostgreSQL's numbers
		for _, r := range n.LockStmt.GetRelations() {
			b.out = append(b.out, Action{Op: OpLockTable, Effects: []Effect{newEffect(OpLockTable, "table", cat.Name(r.GetRangeVar()), mode, Instant)}})
		}
	case *pg.Node_RenameStmt:
		b.rename(n.RenameStmt)
	case *pg.Node_AlterObjectSchemaStmt:
		if t := n.AlterObjectSchemaStmt.GetObjectType(); t == pg.ObjectType_OBJECT_TABLE || t == pg.ObjectType_OBJECT_MATVIEW {
			b.add("rename", cat.Name(n.AlterObjectSchemaStmt.GetRelation()))
		}
	case *pg.Node_CreateTrigStmt:
		b.add("create-trigger", cat.Name(n.CreateTrigStmt.GetRelation())).Name = n.CreateTrigStmt.GetTrigname()
	case *pg.Node_CreatePolicyStmt:
		b.add("policy", cat.Name(n.CreatePolicyStmt.GetTable()))
	case *pg.Node_AlterPolicyStmt:
		b.add("policy", cat.Name(n.AlterPolicyStmt.GetTable()))
	case *pg.Node_RuleStmt:
		b.add("rule", cat.Name(n.RuleStmt.GetRelation()))
	case *pg.Node_CreateStatsStmt:
		for _, r := range n.CreateStatsStmt.GetRelations() {
			b.add("create-statistics", cat.Name(r.GetRangeVar()))
		}
	case *pg.Node_CommentStmt:
		parts := catalog.Strings(n.CommentStmt.GetObject().GetList().GetItems())
		switch n.CommentStmt.GetObjtype() {
		case pg.ObjectType_OBJECT_TABLE:
			b.add("comment", b.name(parts))
		case pg.ObjectType_OBJECT_COLUMN:
			b.add("comment", b.name(parts[:max(0, len(parts)-1)]))
		}
	case *pg.Node_InsertStmt:
		b.add("modify-rows", cat.Name(n.InsertStmt.GetRelation()))
	case *pg.Node_UpdateStmt:
		b.add("modify-rows", cat.Name(n.UpdateStmt.GetRelation()))
	case *pg.Node_DeleteStmt:
		b.add("modify-rows", cat.Name(n.DeleteStmt.GetRelation()))
	case *pg.Node_MergeStmt:
		b.add("modify-rows", cat.Name(n.MergeStmt.GetRelation()))
	}
	return b.out
}

// OpLockTable is LOCK TABLE, whose mode is written in the statement.
const OpLockTable = "lock-table"

// RepackTable returns the full name of the table a REPACK names.
func RepackTable(r *sqlparse.Repack, cat *catalog.Catalog) string {
	var parts []string
	for _, p := range strings.Split(r.Table, ".") {
		p = strings.TrimSpace(p)
		if strings.HasPrefix(p, `"`) {
			p = strings.ReplaceAll(strings.Trim(p, `"`), `""`, `"`)
		} else {
			p = strings.ToLower(p)
		}
		parts = append(parts, p)
	}
	rv := &pg.RangeVar{Relname: parts[len(parts)-1]}
	if len(parts) > 1 {
		rv.Schemaname = parts[0]
	}
	return cat.Name(rv)
}

func (b *builder) createTable(s *pg.CreateStmt) {
	name := b.cat.Name(s.GetRelation())
	if s.GetIfNotExists() && b.cat.TableNamed(name).Known {
		return
	}
	for _, p := range s.GetInhRelations() {
		parent := b.cat.Name(p.GetRangeVar())
		if s.GetPartbound() == nil {
			b.addOnly("inherit", target{"parent", parent})
			continue
		}
		b.addWith(b.addOnly("create-partition", target{"parent", parent}), target{"default partition", b.cat.TableNamed(parent).DefaultPartition})
	}
	reference := func(k *pg.Constraint) {
		if k.GetContype() == pg.ConstrType_CONSTR_FOREIGN && b.cat.Name(k.GetPktable()) != name {
			b.addOnly("reference-from-new-table", target{"referenced", b.cat.Name(k.GetPktable())})
		}
	}
	for _, e := range s.GetTableElts() {
		reference(e.GetConstraint())
		for _, k := range catalog.ColumnConstraints(e.GetColumnDef()) {
			reference(k.GetConstraint())
		}
	}
}

// name returns the full name for the parts of a dotted name.
func (b *builder) name(parts []string) string {
	rv := &pg.RangeVar{}
	if len(parts) > 0 {
		rv.Relname = parts[len(parts)-1]
	}
	if len(parts) > 1 {
		rv.Schemaname = parts[len(parts)-2]
	}
	return b.cat.Name(rv)
}

func (b *builder) drop(s *pg.DropStmt) {
	for _, o := range s.GetObjects() {
		parts := catalog.Strings(o.GetList().GetItems())
		switch s.GetRemoveType() {
		case pg.ObjectType_OBJECT_INDEX:
			op := "drop-index"
			if s.GetConcurrent() {
				op = "drop-index-concurrently"
			}
			index := b.name(parts)
			table := index // the migrations don't say which table it is on
			if i := b.cat.Index(index); i != nil {
				table = i.Table
			}
			a := b.add(op, table)
			a.Name = index
			if table == index && s.GetMissingOk() {
				a.Unsure = i18n.T("no migration creates this index, so it may not exist")
			}
		case pg.ObjectType_OBJECT_TABLE, pg.ObjectType_OBJECT_MATVIEW:
			table := b.name(parts)
			t := b.cat.TableNamed(table)
			a := b.addWith(b.add("drop-table", table), referenced(t, "")...)
			if s.GetBehavior() == pg.DropBehavior_DROP_CASCADE {
				b.addWith(a, b.referencing(table, false)...)
			}
			if t.Parent != "" {
				a := b.addOnly("drop-partition", target{"parent", t.Parent})
				if other := b.cat.TableNamed(t.Parent).DefaultPartition; other != table {
					b.addWith(a, target{"default partition", other})
				}
			}
		case pg.ObjectType_OBJECT_TRIGGER:
			b.add("drop-trigger", b.name(parts[:max(0, len(parts)-1)]))
		case pg.ObjectType_OBJECT_POLICY:
			b.add("policy", b.name(parts[:max(0, len(parts)-1)]))
		case pg.ObjectType_OBJECT_RULE:
			b.add("rule", b.name(parts[:max(0, len(parts)-1)]))
		}
	}
}

func (b *builder) reindex(s *pg.ReindexStmt) {
	op := "reindex"
	for _, p := range s.GetParams() {
		if p.GetDefElem().GetDefname() == "concurrently" && !isOff(p.GetDefElem().GetArg()) {
			op = "reindex-concurrently"
		}
	}
	switch s.GetKind() {
	case pg.ReindexObjectType_REINDEX_OBJECT_TABLE:
		b.add(op, b.cat.Name(s.GetRelation()))
	case pg.ReindexObjectType_REINDEX_OBJECT_INDEX:
		index := b.cat.Name(s.GetRelation())
		table := index
		if i := b.cat.Index(index); i != nil {
			table = i.Table
		}
		b.add(op, table).Name = index
	case pg.ReindexObjectType_REINDEX_OBJECT_SCHEMA:
		b.add(op, "every table in schema "+s.GetName())
	default:
		b.add(op, "every table")
	}
}

func isOff(arg *pg.Node) bool {
	switch strings.ToLower(arg.GetString_().GetSval()) {
	case "false", "off":
		return true
	}
	return arg.GetInteger() != nil && arg.GetInteger().GetIval() == 0
}

func (b *builder) vacuum(s *pg.VacuumStmt) {
	op := "analyze"
	if s.GetIsVacuumcmd() {
		op = "vacuum"
	}
	for _, o := range s.GetOptions() {
		if o.GetDefElem().GetDefname() == "full" && !isOff(o.GetDefElem().GetArg()) {
			op = "vacuum-full"
		}
	}
	for _, r := range s.GetRels() {
		b.add(op, b.cat.Name(r.GetVacuumRelation().GetRelation()))
	}
	if len(s.GetRels()) == 0 {
		b.add(op, "every table")
	}
}

func (b *builder) rename(s *pg.RenameStmt) {
	name := b.cat.Name(s.GetRelation())
	switch s.GetRenameType() {
	case pg.ObjectType_OBJECT_INDEX:
		b.add("alter-index.rename", name)
	case pg.ObjectType_OBJECT_TABLE, pg.ObjectType_OBJECT_MATVIEW, pg.ObjectType_OBJECT_COLUMN, pg.ObjectType_OBJECT_TABCONSTRAINT, pg.ObjectType_OBJECT_TRIGGER, pg.ObjectType_OBJECT_POLICY, pg.ObjectType_OBJECT_RULE:
		if r := s.GetRelationType(); s.GetRenameType() != pg.ObjectType_OBJECT_COLUMN || r != pg.ObjectType_OBJECT_VIEW && r != pg.ObjectType_OBJECT_TYPE && r != pg.ObjectType_OBJECT_FOREIGN_TABLE {
			b.add("rename", name)
		}
	}
}

func (b *builder) alterTable(s *pg.AlterTableStmt) {
	name := b.cat.Name(s.GetRelation())
	switch s.GetObjtype() {
	case pg.ObjectType_OBJECT_TABLE, pg.ObjectType_OBJECT_MATVIEW:
	case pg.ObjectType_OBJECT_INDEX:
		for _, node := range s.GetCmds() {
			op := "alter-index.other"
			switch cmd := node.GetAlterTableCmd(); cmd.GetSubtype() {
			case pg.AlterTableType_AT_SetStatistics, pg.AlterTableType_AT_AttachPartition:
				op = "alter-index.light-options"
			case pg.AlterTableType_AT_SetRelOptions, pg.AlterTableType_AT_ResetRelOptions:
				if allLight(cmd) {
					op = "alter-index.light-options"
				}
			}
			b.add(op, name).Cmd = node.GetAlterTableCmd()
		}
		return
	default:
		return // views, sequences, foreign tables and types hold no rows here
	}
	t := b.cat.Table(s.GetRelation())
	for _, node := range s.GetCmds() {
		first := len(b.out)
		cmd := node.GetAlterTableCmd()
		b.subcommand(s, t, name, cmd)
		for i := first; i < len(b.out); i++ {
			b.out[i].Cmd = cmd
			if b.out[i].Name == "" {
				b.out[i].Name = cmd.GetName()
			}
		}
	}
}

func (b *builder) subcommand(s *pg.AlterTableStmt, t *catalog.Table, name string, cmd *pg.AlterTableCmd) {
	partition := func() string { return b.cat.Name(cmd.GetDef().GetPartitionCmd().GetName()) }
	switch cmd.GetSubtype() {
	case pg.AlterTableType_AT_AddColumn:
		b.addColumn(t, name, cmd.GetDef().GetColumnDef())
	case pg.AlterTableType_AT_DropColumn:
		b.addWith(b.add("alter-table.drop-column", name), referenced(t, cmd.GetName())...)
	case pg.AlterTableType_AT_ColumnDefault:
		b.add("alter-table.set-default", name)
	case pg.AlterTableType_AT_SetNotNull:
		b.setNotNull(s, t, name, cmd.GetName())
	case pg.AlterTableType_AT_DropNotNull:
		b.add("alter-table.drop-not-null", name)
	case pg.AlterTableType_AT_AlterColumnType:
		indexed := slices.ContainsFunc(b.cat.Indexes(name), func(i *catalog.Index) bool { return slices.Contains(i.Columns, cmd.GetName()) })
		work, reason, unsure := typeChange(t.Columns[cmd.GetName()], cmd.GetDef().GetColumnDef(), cmd.GetName(), indexed)
		if work == Instant {
			// What depends on the column is made again even so.
			follows := func(i *catalog.Index) bool { return i.Follows(cmd.GetName()) }
			if at := slices.IndexFunc(b.cat.Indexes(name), follows); at >= 0 {
				work, reason = Build, i18n.Tf("the index %s has WHERE or an expression, so PostgreSQL builds it again", b.cat.Indexes(name)[at].Name)
			} else if t.CheckedColumn(cmd.GetName()) {
				work, reason = Scan, i18n.T("a CHECK constraint uses the column, so PostgreSQL checks all rows again")
			}
		}
		op := map[Work]string{Rewrite: "alter-table.alter-type-rewrite", Build: "alter-table.alter-type-reindex", Scan: "alter-table.alter-type-recheck", Instant: "alter-table.alter-type-in-place"}[work]
		// Foreign keys on both sides are dropped and made again.
		others := referenced(t, cmd.GetName())
		for _, other := range b.cat.ReferencedByColumn(name, cmd.GetName(), false) {
			others = append(others, target{"referencing", other})
		}
		a := b.addWith(b.add(op, name), others...)
		checked := b.cat.ReferencedByColumn(name, cmd.GetName(), true)
		for i := range a.Effects {
			if e := &a.Effects[i]; e.Role == "referencing" && !slices.Contains(checked, e.Object) {
				e.Work = Instant
			}
		}
		a.Reason, a.Unsure = reason, unsure
	case pg.AlterTableType_AT_AddConstraint:
		b.addConstraint(t, name, cmd.GetDef().GetConstraint(), nil, true)
	case pg.AlterTableType_AT_ValidateConstraint:
		other := ""
		if k := t.Constraints[cmd.GetName()]; k != nil {
			other = k.References
		}
		b.add("alter-table.validate-constraint", name, target{"referenced", other})
	case pg.AlterTableType_AT_AlterConstraint:
		change := cmd.GetDef().GetAtalterConstraint()
		if !change.GetAlterEnforceability() {
			b.add("alter-table.other", name)
			return
		}
		op, other := "alter-table.unenforce-constraint", ""
		if change.GetIsEnforced() {
			op = "alter-table.enforce-constraint"
		}
		if k := t.Constraints[change.GetConname()]; k != nil {
			other = k.References
		}
		b.add(op, name, target{"referenced", other}).Name = change.GetConname()
	case pg.AlterTableType_AT_DropConstraint:
		other := ""
		if k := t.Constraints[cmd.GetName()]; k != nil {
			other = k.References
		}
		b.add("alter-table.drop-constraint", name, target{"referenced", other})
	case pg.AlterTableType_AT_EnableTrig, pg.AlterTableType_AT_EnableAlwaysTrig, pg.AlterTableType_AT_EnableReplicaTrig, pg.AlterTableType_AT_DisableTrig,
		pg.AlterTableType_AT_EnableTrigAll, pg.AlterTableType_AT_DisableTrigAll, pg.AlterTableType_AT_EnableTrigUser, pg.AlterTableType_AT_DisableTrigUser:
		b.add("alter-table.trigger", name)
	case pg.AlterTableType_AT_SetStatistics, pg.AlterTableType_AT_SetOptions, pg.AlterTableType_AT_ResetOptions, pg.AlterTableType_AT_ClusterOn, pg.AlterTableType_AT_DropCluster:
		b.add("alter-table.statistics", name)
	case pg.AlterTableType_AT_SetRelOptions, pg.AlterTableType_AT_ResetRelOptions:
		op := "alter-table.options"
		if allLight(cmd) {
			op = "alter-table.light-options"
		}
		b.add(op, name)
	case pg.AlterTableType_AT_SetTableSpace, pg.AlterTableType_AT_SetAccessMethod, pg.AlterTableType_AT_SetLogged, pg.AlterTableType_AT_SetUnLogged:
		if t.Partitioned {
			b.add("alter-table.other", name)
		} else {
			b.add("alter-table.rewrite", name)
		}
	case pg.AlterTableType_AT_SetExpression:
		switch col := t.Columns[cmd.GetName()]; {
		case col == nil || col.Type.Name == "":
			b.add("alter-table.set-expression-rewrite", name).Unsure = i18n.T("a virtual generated column (PostgreSQL 18) is not rewritten")
		case col.Virtual:
			b.add("alter-table.other", name)
		default:
			b.add("alter-table.set-expression-rewrite", name)
		}
	case pg.AlterTableType_AT_AttachPartition:
		child := partition()
		op, unsure := "alter-table.attach-partition", ""
		if b.cat.TableNamed(child).Checked() {
			op, unsure = "alter-table.attach-partition-proven", i18n.T("the scan is skipped only if the CHECK constraint matches the partition's bounds")
		}
		a := b.add(op, name, target{"partition", child}, target{"default partition", t.DefaultPartition})
		a.Name, a.Unsure = child, unsure
	case pg.AlterTableType_AT_DetachPartition:
		op, others := "alter-table.detach-partition", []target{{"partition", partition()}, {"default partition", t.DefaultPartition}}
		if cmd.GetDef().GetPartitionCmd().GetConcurrent() {
			// PostgreSQL refuses it when there is a default partition.
			op, others = "alter-table.detach-partition-concurrently", others[:1]
		}
		b.addWith(b.add(op, name), others...).Name = partition()
	case pg.AlterTableType_AT_AddInherit:
		b.add("alter-table.other", name)
		b.addOnly("inherit", target{"parent", b.cat.Name(cmd.GetDef().GetRangeVar())})
	default:
		b.add("alter-table.other", name)
	}
}

// allLight reports whether a SET or RESET changes only light options.
func allLight(cmd *pg.AlterTableCmd) bool {
	return !slices.ContainsFunc(cmd.GetDef().GetList().GetItems(), func(o *pg.Node) bool { return !lightOption(o.GetDefElem()) })
}

// lightOption reports whether a storage parameter needs only SHARE UPDATE
// EXCLUSIVE: "fillfactor, TOAST and autovacuum storage parameters, as well as
// the planner parameter parallel_workers".
func lightOption(d *pg.DefElem) bool {
	name := d.GetDefname()
	return d.GetDefnamespace() == "toast" || name == "fillfactor" || name == "deduplicate_items" || name == "parallel_workers" ||
		strings.HasPrefix(name, "autovacuum_") || strings.HasPrefix(name, "toast") || strings.HasPrefix(name, "vacuum_") || name == "log_autovacuum_min_duration"
}

func (b *builder) setNotNull(s *pg.AlterTableStmt, t *catalog.Table, name, col string) {
	if c := t.Columns[col]; c != nil && c.NotNull {
		b.add("alter-table.set-not-null-proven", name)
		return
	}
	if !t.ProvesNotNull(col) {
		b.add("alter-table.set-not-null", name)
		return
	}
	// "if a valid CHECK constraint exists (and is not dropped in the same
	// command)"
	for _, n := range s.GetCmds() {
		c := n.GetAlterTableCmd()
		if c.GetSubtype() == pg.AlterTableType_AT_DropConstraint && slices.Contains(t.Constraints[c.GetName()].NotNullColumns(), col) {
			b.add("alter-table.set-not-null", name).Reason = i18n.T("the CHECK constraint that would make it instant is dropped in the same command")
			return
		}
	}
	b.add("alter-table.set-not-null-proven", name)
}

func (b *builder) addColumn(t *catalog.Table, name string, d *pg.ColumnDef) {
	typ := catalog.ParseType(d.GetTypeName())
	reason, unsure := "", ""
	var def *pg.Node
	if typ.Serial() {
		reason = i18n.Tf("%s fills the column with nextval()", typ.Name)
	}
	if constrained, _ := b.cat.DomainHasConstraints(typ); constrained {
		reason = i18n.Tf("the domain %s has constraints", typ.Name)
	}
	for _, node := range catalog.ColumnConstraints(d) {
		k := node.GetConstraint()
		switch k.GetContype() {
		case pg.ConstrType_CONSTR_IDENTITY:
			reason = i18n.T("an identity column gets a number for every row")
		case pg.ConstrType_CONSTR_GENERATED:
			if k.GetGeneratedKind() != "v" { // PostgreSQL 18 computes those when they are read
				reason = i18n.T("a stored generated column is computed for every row")
			}
		case pg.ConstrType_CONSTR_DEFAULT:
			def = k.GetRawExpr()
			if fn, maybe := volatileCall(def, b.cat); fn != "" {
				reason = i18n.Tf("%s() is volatile, so every row gets its own value", fn)
				if maybe {
					reason = i18n.Tf("%s() may be volatile", fn)
					unsure = i18n.Tf("the migrations don't define %s(); there is no rewrite if it is STABLE or IMMUTABLE", fn)
				}
			}
		}
	}
	op := "alter-table.add-column"
	if reason != "" {
		op = "alter-table.add-column-rewrite"
	}
	a := b.add(op, name)
	a.Name, a.Reason, a.Unsure = d.GetColname(), reason, unsure
	for _, node := range catalog.ColumnConstraints(d) {
		b.addConstraint(t, name, node.GetConstraint(), []string{d.GetColname()}, def != nil && !def.GetAConst().GetIsnull())
	}
}

// addConstraint handles ADD CONSTRAINT, and a constraint in ADD COLUMN when
// column is set. hasValues is false for a new column that is NULL everywhere:
// a foreign key on it has nothing to check.
func (b *builder) addConstraint(t *catalog.Table, name string, k *pg.Constraint, column []string, hasValues bool) {
	cols := catalog.ConstraintColumns(k, column)
	var a *Action
	switch k.GetContype() {
	case pg.ConstrType_CONSTR_CHECK:
		if k.GetSkipValidation() || !k.GetIsEnforced() {
			a = b.add("alter-table.add-not-valid", name)
		} else if op := "alter-table.add-check"; len(column) == 0 {
			a = b.add(op, name)
		} else {
			a = b.add("alter-table.add-column-scan", name)
		}
	case pg.ConstrType_CONSTR_FOREIGN:
		op := "alter-table.add-foreign-key"
		if k.GetSkipValidation() || !hasValues || !k.GetIsEnforced() {
			op = "alter-table.add-foreign-key-not-valid"
		}
		a = b.add(op, name, target{"referenced", b.cat.Name(k.GetPktable())})
	case pg.ConstrType_CONSTR_UNIQUE:
		if k.GetIndexname() != "" {
			a = b.add("alter-table.add-constraint-using-index", name)
		} else {
			a = b.add("alter-table.add-unique", name)
		}
	case pg.ConstrType_CONSTR_PRIMARY:
		switch {
		case k.GetIndexname() == "":
			a = b.add("alter-table.add-primary-key", name)
		default:
			index := b.cat.Index(name[:strings.IndexByte(name, '.')+1] + k.GetIndexname())
			nullable := index == nil || slices.ContainsFunc(index.Columns, func(c string) bool {
				col := t.Columns[c]
				return (col == nil || !col.NotNull) && !t.ProvesNotNull(c)
			})
			if nullable {
				a = b.add("alter-table.add-primary-key-using-index-scan", name)
				if index == nil {
					a.Unsure = i18n.T("the migrations don't show the index's columns; there is no scan if they are all NOT NULL")
				}
			} else {
				a = b.add("alter-table.add-constraint-using-index", name)
			}
		}
	case pg.ConstrType_CONSTR_EXCLUSION:
		a = b.add("alter-table.add-exclusion", name)
	case pg.ConstrType_CONSTR_NOTNULL:
		if len(column) > 0 {
			return // part of the new column
		}
		if k.GetSkipValidation() {
			a = b.add("alter-table.add-not-valid", name)
		} else {
			for _, col := range cols {
				b.setNotNull(nil, t, name, col)
				b.out[len(b.out)-1].Name = col
			}
			return
		}
	default:
		return // NOT NULL, DEFAULT and generated are part of the column
	}
	a.Constraint, a.Columns, a.Name = k, cols, catalog.ConstraintName(name, cols, k)
}
