package rules

import (
	"slices"
	"time"

	pg "github.com/pganalyze/pg_query_go/v18"

	"github.com/Aycan214/stablgo/internal/catalog"
	"github.com/Aycan214/stablgo/internal/i18n"
	"github.com/Aycan214/stablgo/internal/pgmodel"
	"github.com/Aycan214/stablgo/internal/scanner"
	"github.com/Aycan214/stablgo/internal/sources"
	"github.com/Aycan214/stablgo/internal/sqlparse"
)

// Wait describes who waits for a lock, and for how long.
func Wait(e pgmodel.Effect) string {
	if e.Blocks.Reads {
		switch e.Work {
		case pgmodel.Scan:
			return i18n.Tf("%s on %s: reads and writes wait while all rows are read", e.Lock, e.Object)
		case pgmodel.Build:
			return i18n.Tf("%s on %s: reads and writes wait while the index is built", e.Lock, e.Object)
		case pgmodel.Rewrite:
			return i18n.Tf("%s on %s: reads and writes wait while it is rewritten", e.Lock, e.Object)
		}
		return i18n.Tf("%s on %s: brief, but reads and writes queue behind it", e.Lock, e.Object)
	}
	switch e.Work {
	case pgmodel.Scan:
		return i18n.Tf("%s on %s: writes wait while all rows are read", e.Lock, e.Object)
	case pgmodel.Build:
		return i18n.Tf("%s on %s: writes wait while the index is built", e.Lock, e.Object)
	}
	return i18n.Tf("%s on %s: brief, but writes queue behind it", e.Lock, e.Object)
}

// concurrently holds the actions PostgreSQL refuses in a transaction block.
var concurrently = map[string]bool{"create-index-concurrently": true, "drop-index-concurrently": true, "reindex-concurrently": true,
	"alter-table.detach-partition-concurrently": true, "repack-concurrently": true}

// avoidable holds the actions whose own rule replaces the blocking lock, so a
// lock_timeout for it would be a second finding about the same thing. Nobody
// writes to a materialized view, so its concurrent refresh is here as well.
var avoidable = map[string]bool{"create-index": true, "drop-index": true, "reindex": true, "alter-table.detach-partition": true,
	"vacuum-full": true, "cluster": true, "repack": true, "refresh-matview": true, "refresh-matview-concurrently": true}

func (f *File) checkLocks() {
	for _, a := range f.actions {
		f.checkAction(a)
	}
	if value := f.usesAdded(); value != "" {
		a := pgmodel.Action{Name: value}
		_, certain := f.transaction()
		f.report(enumAddValue, a, i18n.Tf("'%s' was added earlier in this transaction", value), sure(certain))
	}
	f.checkLongHold()
	f.checkLockTimeout()
}

// sure raises a finding to confirmed when nothing about it is a guess.
func sure(certain bool) func(*scanner.Finding) {
	return func(x *scanner.Finding) {
		if certain {
			x.Confidence = scanner.ConfidenceConfirmed
		}
	}
}

func (f *File) checkAction(a pgmodel.Action) {
	if len(a.Effects) == 0 {
		return
	}
	if concurrently[a.Op] {
		f.checkConcurrent(a)
		return
	}
	e := a.Effects[0]
	evidence := Wait(e)
	if a.Reason != "" {
		evidence += " (" + a.Reason + ")"
	}
	flag := func(rule scanner.Rule, fix *scanner.Fix) {
		if f.busy(e.Object) {
			f.report(rule, a, evidence, func(x *scanner.Finding) { x.Fix = fix })
		}
	}
	switch a.Op {
	case "create-index":
		flag(indexNotConcurrent, f.fixIndex())
	case "drop-index":
		if i := f.cat.Index(a.Name); i == nil || !i.Constraint { // PostgreSQL refuses to drop those anyway
			flag(dropIndexNotConcurrent, f.fixDropIndex(a))
		}
	case "reindex":
		flag(reindexNotConcurrent, f.fixReindex())
	case "alter-table.add-foreign-key":
		flag(fkNotValid, f.fixNotValid(a))
	case "alter-table.add-check", "alter-table.add-column-scan":
		flag(checkNotValid, f.fixNotValid(a))
	case "alter-table.enforce-constraint":
		flag(enforceConstraint, nil)
	case "alter-table.set-not-null":
		flag(setNotNull, f.fixNotNull(a))
	case "alter-table.add-unique":
		flag(uniqueWithoutIndex, f.fixUnique(a))
	case "alter-table.add-primary-key", "alter-table.add-primary-key-using-index-scan":
		flag(primaryKeyWithoutIndex, f.fixPrimaryKey(a))
	case "alter-table.add-exclusion":
		flag(exclusionConstraint, nil)
	case "alter-table.alter-type-rewrite", "alter-table.alter-type-reindex":
		flag(typeChangeRewrite, nil)
	case "alter-table.add-column-rewrite":
		if hasDefault(a.Cmd.GetDef().GetColumnDef()) {
			flag(volatileDefault, f.fixDefault(a))
		} else {
			flag(generatedOrIdentity, nil)
		}
	case "alter-table.rewrite", "alter-table.set-expression-rewrite":
		flag(tableRewriteOther, nil)
	case "vacuum-full", "cluster":
		flag(vacuumFull, f.fixRepack(e.Object))
	case "repack":
		f.checkRepack(a, evidence)
	case "refresh-matview":
		flag(refreshMatview, f.fixRefresh())
	case "alter-table.attach-partition", "alter-table.attach-partition-proven", "create-partition":
		if i := slices.IndexFunc(a.Effects, func(e pgmodel.Effect) bool { return e.Work == pgmodel.Scan && f.busy(e.Object) }); i >= 0 {
			a.Unsure = ""
			if f.cat.TableNamed(a.Effects[i].Object).Checked() {
				a.Unsure = i18n.T("the scan is skipped only if the CHECK constraint matches the partition's bounds")
			}
			f.report(attachPartitionScan, a, Wait(a.Effects[i]), func(x *scanner.Finding) { x.Object, x.Lock = a.Effects[i].Object, a.Effects[i].Lock.String() })
		}
	case "alter-table.detach-partition":
		if f.version >= 14 {
			flag(detachPartition, f.fixDetach(e.Object))
		}
	case pgmodel.OpLockTable:
		if e.Blocks.Writes {
			flag(explicitLockTable, nil)
		}
	}
}

func hasDefault(d *pg.ColumnDef) bool {
	return slices.ContainsFunc(d.GetConstraints(), func(n *pg.Node) bool {
		return n.GetConstraint().GetContype() == pg.ConstrType_CONSTR_DEFAULT
	})
}

// checkConcurrent looks at what stops a CONCURRENTLY command: a transaction,
// a statement_timeout, or a table REPACK doesn't support.
func (f *File) checkConcurrent(a pgmodel.Action) {
	mode, _ := f.src.ModeAt(f.stmt.Start)
	if in, certain := f.transaction(); in {
		if !f.explicit && mode == sources.TxSingleSend {
			if f.src.TxUnsure {
				a.Unsure = i18n.T("Prisma 7.4 and later run every statement on its own, and this project doesn't say which version it uses")
			}
			f.report(concurrentInMultiStatement, a, i18n.Tf("%s runs this file's %d statements together", sources.ToolName(f.src.Tool), f.together()),
				func(x *scanner.Finding) { x.Fix = f.fixAlone() })
		} else {
			evidence := i18n.T("inside BEGIN … COMMIT")
			if !f.explicit {
				evidence = i18n.Tf("%s runs this file in a transaction", sources.ToolName(f.src.Tool))
			}
			f.report(concurrentInTransaction, a, evidence, func(x *scanner.Finding) {
				sure(certain)(x)
				x.Fix = f.fixAlone()
			})
		}
	}
	// Somebody who allows half an hour knows how long it takes.
	if t := f.statementTimeout.length(); t > 0 && t < 30*time.Minute {
		f.report(concurrentStatementTimeout, a, i18n.Tf("statement_timeout is %s here", minutes(t)), func(x *scanner.Finding) {
			if x.Fix = f.fix("safe", false, "", "SET statement_timeout = 0"); x.Fix != nil {
				x.Fix.Apply = "before"
			}
		})
	}
	if s := f.stmt.Node.GetIndexStmt(); s.GetIfNotExists() && f.busy(a.Object()) && !f.dropsFirst(s) {
		f.report(concurrentIfNotExists, a, f.fullName([]string{s.GetIdxname()}), func(x *scanner.Finding) {
			create := f.clone()
			create.GetIndexStmt().IfNotExists = false
			name := quote(s.GetIdxname())
			if schema := s.GetRelation().GetSchemaname(); schema != "" {
				name = quote(schema) + "." + name
			}
			x.Fix = f.fix("review", true, f.outside(), "DROP INDEX CONCURRENTLY IF EXISTS "+name, create)
		})
	}
	if a.Op == "repack-concurrently" {
		f.checkRepack(a, "")
	}
}

// dropsFirst reports whether the file drops an index before it creates it, so
// that nothing broken can stay behind.
func (f *File) dropsFirst(s *pg.IndexStmt) bool {
	return slices.ContainsFunc(f.parsed.Statements[:f.index], func(other sqlparse.Statement) bool {
		d := other.Node.GetDropStmt()
		return d.GetRemoveType() == pg.ObjectType_OBJECT_INDEX && slices.ContainsFunc(d.GetObjects(), func(o *pg.Node) bool {
			names := catalog.Strings(o.GetList().GetItems())
			return len(names) > 0 && names[len(names)-1] == s.GetIdxname()
		})
	})
}

// checkRepack knows what PostgreSQL 19 refuses to repack.
func (f *File) checkRepack(a pgmodel.Action, evidence string) {
	object := a.Object()
	why := f.repackProblem(object)
	if f.versionKnown && f.version < 19 {
		why = i18n.Tf("REPACK needs PostgreSQL 19; the migrations run on %d", f.version)
	}
	concurrent := a.Op == "repack-concurrently"
	switch {
	case why != "" && (concurrent || f.versionKnown && f.version < 19):
		f.report(repackNotConcurrent, a, why, sure(true))
	case !concurrent && f.busy(object):
		f.report(repackNotConcurrent, a, evidence, func(x *scanner.Finding) { x.Fix = f.fixRepack(object) })
	}
}

// repackProblem says why REPACK (CONCURRENTLY) can't work on a table, or "".
func (f *File) repackProblem(object string) string {
	t := f.cat.TableNamed(object)
	switch {
	case !t.Known:
		return ""
	case t.Partitioned:
		return i18n.Tf("%s is partitioned; repack each partition instead", object)
	case t.Unlogged:
		return i18n.Tf("%s is unlogged", object)
	case !t.HasPrimaryKey && !t.ReplicaIndex:
		return i18n.Tf("%s has no primary key", object)
	}
	return ""
}

// checkLongHold finds slow work done while an earlier statement's lock is
// still held. A statement with a finding of its own is left out: fixing that
// one moves it to another migration anyway.
func (f *File) checkLongHold() {
	if len(f.held) == 0 || len(f.findings) > 0 {
		return
	}
	for _, a := range f.actions {
		e := a.Effects[0]
		slow := e.Work.Long() && a.Op != "modify-rows" || a.Op == "modify-rows" && f.changesManyRows()
		if !slow || !f.busy(e.Object) {
			continue
		}
		h := f.held[0]
		for _, other := range f.held { // the strongest one matters most
			if other.mode > h.mode {
				h = other
			}
		}
		_, certain := f.transaction()
		f.report(longHold, a, i18n.Tf("%s on %s is held since line %d", h.mode, h.object, h.line), func(x *scanner.Finding) {
			x.Object, x.Lock = h.object, h.mode.String()
			if !certain {
				x.Confidence = scanner.ConfidenceReview
			}
		})
		return
	}
}

// checkLockTimeout reports the first blocking lock that is taken without a
// lock_timeout. The size of the table doesn't matter: see the lock queue.
func (f *File) checkLockTimeout() {
	if f.lockTimeout.length() > 0 || f.reportedTimeout {
		return
	}
	for _, a := range f.actions {
		if avoidable[a.Op] || concurrently[a.Op] {
			continue
		}
		for _, e := range a.Effects {
			if !e.Blocks.Writes || !f.busy(e.Object) {
				continue
			}
			f.reportedTimeout = true
			set := "SET lock_timeout = '2s'"
			if in, _ := f.transaction(); in {
				set = "SET LOCAL lock_timeout = '2s'"
			}
			f.report(missingLockTimeout, pgmodel.Action{Effects: []pgmodel.Effect{e}}, i18n.Tf("%s on %s", e.Lock, e.Object), func(x *scanner.Finding) {
				if x.Fix = f.fix("safe", false, "", set); x.Fix != nil && !f.stmt.Block {
					x.Fix.Apply = "before"
				}
			})
			return
		}
	}
}
