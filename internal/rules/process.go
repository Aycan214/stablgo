package rules

import (
	"slices"
	"strings"

	pg "github.com/pganalyze/pg_query_go/v18"

	"github.com/Aycan214/stablgo/internal/i18n"
	"github.com/Aycan214/stablgo/internal/pgmodel"
	"github.com/Aycan214/stablgo/internal/scanner"
	"github.com/Aycan214/stablgo/internal/secrets"
	"github.com/Aycan214/stablgo/internal/sources"
	"github.com/Aycan214/stablgo/internal/sqlparse"
)

func (f *File) checkSecurity() {
	for _, s := range secrets.Find(f.stmt.Text) {
		f.about(secretInMigration, s.Kind, "", i18n.T(s.Kind)+": "+secrets.Redact(f.stmt.Text), func(x *scanner.Finding) {
			x.Confidence = scanner.ConfidenceConfirmed
			if s.Hash {
				x.Severity = scanner.SeverityMedium
				x.Evidence = scanner.SanitizeEvidence(i18n.T("password hash") + ": " + secrets.Redact(f.stmt.Text))
			}
		})
	}
	switch n := f.stmt.Node.GetNode().(type) {
	case *pg.Node_AlterTableStmt:
		table := f.cat.Name(n.AlterTableStmt.GetRelation())
		for _, c := range n.AlterTableStmt.GetCmds() {
			name := c.GetAlterTableCmd().GetName()
			switch c.GetAlterTableCmd().GetSubtype() {
			case pg.AlterTableType_AT_DisableTrigAll:
				name = "ALL"
			case pg.AlterTableType_AT_DisableTrigUser:
				name = "USER"
			case pg.AlterTableType_AT_DisableTrig:
			default:
				continue
			}
			if f.busy(table) {
				f.about(disableTrigger, table, name, i18n.Tf("trigger %s of %s", name, table), f.reviewIf(f.enablesTriggers(table)))
			}
		}
	case *pg.Node_VariableSetStmt:
		s := n.VariableSetStmt
		if strings.EqualFold(s.GetName(), "session_replication_role") && len(s.GetArgs()) > 0 && strings.EqualFold(constant(s.GetArgs()[0]), "replica") {
			f.about(disableTrigger, "session_replication_role", "", i18n.T("all triggers and foreign key checks are off for this session"), nil)
		}
	}
}

func (f *File) reviewIf(yes bool) func(*scanner.Finding) {
	if yes {
		return review
	}
	return nil
}

// enablesTriggers reports whether a later statement switches a table's
// triggers on again.
func (f *File) enablesTriggers(table string) bool {
	return slices.ContainsFunc(f.parsed.Statements[f.index+1:], func(s sqlparse.Statement) bool {
		a := s.Node.GetAlterTableStmt()
		return a != nil && f.cat.Name(a.GetRelation()) == table && slices.ContainsFunc(a.GetCmds(), func(c *pg.Node) bool {
			switch c.GetAlterTableCmd().GetSubtype() {
			case pg.AlterTableType_AT_EnableTrig, pg.AlterTableType_AT_EnableTrigAll, pg.AlterTableType_AT_EnableTrigUser:
				return true
			}
			return false
		})
	})
}

// psqlHarmless are psql commands that change nothing in the database and that
// files written for psql, such as those of pg_dump, contain.
var psqlHarmless = []string{`\restrict`, `\unrestrict`, `\echo`, `\qecho`, `\warn`, `\timing`, `\pset`, `\x`, `\encoding`, `\q`, `\set`, `\unset`, `\!`}

func (f *File) checkProcess() {
	if f.stmt.Meta != "" {
		known := f.src.Tool != "sql"
		if known || !slices.Contains(psqlHarmless, f.stmt.Meta) {
			f.about(psqlMeta, f.stmt.Meta, "", secrets.Redact(f.stmt.Text), func(x *scanner.Finding) {
				x.Confidence = scanner.ConfidenceConfirmed
				if !known { // someone may run plain .sql files with psql
					x.Confidence = scanner.ConfidenceReview
				}
			})
		}
		return
	}
	if f.versionKnown || f.versionFile != "" {
		if n := pgmodel.Newest(f.stmt, f.cat); n.Since > f.version {
			evidence := i18n.Tf("%s needs PostgreSQL %d; the migrations run on %d", n.Name, n.Since, f.version)
			if f.versionFile != "" {
				evidence = i18n.Tf("%s needs PostgreSQL %d; %s names %d", n.Name, n.Since, f.versionFile, f.version)
			}
			f.about(needsNewer, n.Name, "", evidence, sure(f.versionKnown))
		}
	}
	t := f.stmt.Node.GetTransactionStmt()
	mode, _ := f.src.ModeAt(f.stmt.Start)
	if t == nil || mode != sources.TxFile || f.reportedNesting {
		return
	}
	switch t.GetKind() {
	case pg.TransactionStmtKind_TRANS_STMT_BEGIN, pg.TransactionStmtKind_TRANS_STMT_START, pg.TransactionStmtKind_TRANS_STMT_COMMIT, pg.TransactionStmtKind_TRANS_STMT_ROLLBACK:
		f.reportedNesting = true
		f.about(transactionNesting, f.src.Tool, "", i18n.Tf("%s runs this file in a transaction", sources.ToolName(f.src.Tool)), func(x *scanner.Finding) {
			sure(f.src.Tool != "drizzle")(x)
			if f.harmlessNesting() {
				x.Severity = scanner.SeverityLow
			}
		})
	}
}

// harmlessNesting reports whether BEGIN or COMMIT do no damage here: a BEGIN that
// the file never ends is only a warning of the server, and a COMMIT is the one
// way out of Drizzle's transaction for what can't run inside it.
func (f *File) harmlessNesting() bool {
	ends, outside := false, false
	for _, s := range f.parsed.Statements[f.index:] {
		switch s.Node.GetTransactionStmt().GetKind() {
		case pg.TransactionStmtKind_TRANS_STMT_COMMIT, pg.TransactionStmtKind_TRANS_STMT_ROLLBACK:
			ends = true
		}
		n := s.Node
		outside = outside || ends && (n.GetIndexStmt().GetConcurrent() || n.GetDropStmt().GetConcurrent() || n.GetReindexStmt() != nil || n.GetVacuumStmt() != nil)
	}
	return !ends || outside && f.src.Tool == "drizzle"
}

// Finish returns the findings that only show when the file has ended.
func (f *File) Finish() []scanner.Finding {
	f.findings = nil
	mode, _ := f.src.ModeAt(max(0, len(f.src.SQL)-1))
	if f.explicit && mode != sources.TxFile {
		f.index, f.stmt = f.began, f.parsed.Statements[f.began]
		f.about(uncommittedTransaction, "BEGIN", "", i18n.Tf("BEGIN on line %d is never committed", f.stmt.Line), sure(true))
	}
	return f.findings
}

// lateCheck is a question that only the finished schema can answer.
type lateCheck struct {
	index  int
	still  func() bool
	report func()
}

// later asks a question again when every migration has run.
func (f *File) later(still func() bool, report func()) {
	f.late = append(f.late, lateCheck{f.index, still, report})
}

// Late returns the findings that depend on the schema after all migrations.
func (f *File) Late() []scanner.Finding {
	f.findings = nil
	for _, l := range f.late {
		if l.still() {
			f.index, f.stmt = l.index, f.parsed.Statements[l.index]
			l.report()
		}
	}
	return f.sized()
}

// Names knows the versions of all migrations of a run.
type Names struct {
	folders map[string][]versioned
	// changed and edited tell what the branch did to a file; hasBase whether
	// there is a branch to compare with.
	changed, edited func(sources.File) bool
	hasBase         bool
}

type versioned struct {
	file    sources.File
	version string
}

// NewNames collects the versions of files, which are in the order they run.
func NewNames(files []sources.File, changed, edited func(sources.File) bool, hasBase bool) *Names {
	n := &Names{folders: map[string][]versioned{}, changed: changed, edited: edited, hasBase: hasBase}
	for _, f := range files {
		if v := sources.VersionOf(f); v != "" && f.Skip == "" {
			folder := sources.Folder(f)
			n.folders[folder] = append(n.folders[folder], versioned{f, v})
		}
	}
	return n
}

// Check says what a migration's name and history mean for the deploy.
func (n *Names) Check(file sources.File) []scanner.Finding {
	var out []scanner.Finding
	add := func(rule scanner.Rule, evidence string, confidence scanner.Confidence) {
		name := file.Path[strings.LastIndexByte(file.Path, '/')+1:]
		x := scanner.NewFinding(rule, file.Path, 1, 0, "", name, evidence)
		x.Object, x.Confidence = "", confidence
		out = append(out, x)
	}
	if file.Skip != "" {
		add(fileSkipped, file.Skip, scanner.ConfidenceConfirmed)
	}
	if n.edited(file) {
		add(editedAfterMerge, file.Path, scanner.ConfidenceConfirmed)
	}

	version := sources.VersionOf(file)
	// These tools identify a migration by its version alone.
	byVersion := slices.Contains([]string{"golang-migrate", "goose", "dbmate", "flyway", "supabase", "drizzle", "atlas"}, file.Tool)
	if version == "" || file.Skip != "" || file.Tool != "sql" && file.Tool != "prisma" && !byVersion {
		return out
	}
	confidence := scanner.ConfidenceConfirmed
	if !byVersion {
		confidence = scanner.ConfidenceReview
	}
	siblings := n.folders[sources.Folder(file)]
	at := slices.IndexFunc(siblings, func(o versioned) bool { return o.file.Abs == file.Abs })
	if file.Tool != "prisma" {
		// Files with one version run after each other. Without a branch to
		// compare with, blame the second of the two.
		for _, i := range []int{at - 1, at + 1} {
			if i < 0 || i >= len(siblings) || siblings[i].version != version {
				continue
			}
			if o := siblings[i].file; n.hasBase && !n.changed(o) || i < at {
				add(versionConflict, i18n.Tf("version %s is also used by %s", version, o.Path), confidence)
				return out
			}
		}
	}
	if !n.hasBase || n.edited(file) {
		return out
	}
	for _, o := range slices.Backward(siblings[at+1:]) {
		if !n.changed(o.file) && sources.CompareVersions(file.Tool, o.version, version) > 0 {
			add(versionConflict, i18n.Tf("version %s is older than %s, which is already merged", version, o.file.Path), confidence)
			break
		}
	}
	return out
}
