// Package rules holds the checks. A rule looks at one statement, what it does
// (pgmodel), the schema before it runs (catalog) and how the migration tool
// runs its file (sources).
package rules

import (
	"regexp"
	"slices"
	"strings"

	"github.com/Aycan214/stablgo/internal/catalog"
	"github.com/Aycan214/stablgo/internal/i18n"
	"github.com/Aycan214/stablgo/internal/pgmodel"
	"github.com/Aycan214/stablgo/internal/scanner"
	"github.com/Aycan214/stablgo/internal/secrets"
	"github.com/Aycan214/stablgo/internal/sources"
	"github.com/Aycan214/stablgo/internal/sqlparse"
	"github.com/Aycan214/stablgo/internal/stats"
)

// All lists every rule, in category order.
func All() []scanner.Rule {
	return slices.Concat(lockRules, dataRules, compatRules, securityRules, perfRules, designRules, processRules)
}

// Unanalyzable is reported by the run itself.
var Unanalyzable = scanner.Rule{
	ID:       "process.unanalyzable-statement",
	Category: scanner.CategoryProcess,
	Title:    "Statement could not be analyzed",
	Severity: scanner.SeverityHigh,
	Description: "PostgreSQL's parser rejected this statement, so stablgo can't tell what it locks, rewrites or deletes. " +
		"Either it would fail when the migration runs, or it uses syntax or placeholders the parser doesn't know.",
	Remediation: "Fix the syntax error. If the statement is right, check it by hand before you deploy.",
	References:  []string{"https://www.postgresql.org/docs/current/sql-commands.html"},
	Equivalents: map[string]string{"squawk": "syntax-error", "pg-migration-lint": "PGM902"},
}

var dynamicSQL = scanner.Rule{
	ID:       "process.dynamic-sql",
	Category: scanner.CategoryProcess,
	Title:    "Schema change inside a DO block",
	Severity: scanner.SeverityMedium,
	Description: "stablgo looks inside a DO block only when it runs a single fixed command. This one does more, or puts its SQL together while it runs. " +
		"The locks and data loss of the commands in it are not part of this report.",
	Remediation: "Write the commands as plain statements if you can. Otherwise check the block by hand.",
	References:  []string{docs + "sql-do.html"},
}

var schemaChange = regexp.MustCompile(`(?i)\b(alter|create|drop|reindex|truncate|cluster|vacuum|execute|lock\s+table|refresh\s+materialized)\b`)

func (f *File) checkDynamic() {
	for _, a := range f.stmt.Node.GetDoStmt().GetArgs() {
		word := schemaChange.FindString(a.GetDefElem().GetArg().GetString_().GetSval())
		if word != "" {
			f.report(dynamicSQL, pgmodel.Action{}, i18n.Tf("the block contains %s", strings.ToUpper(strings.Join(strings.Fields(word), " "))),
				func(x *scanner.Finding) { x.Confidence = scanner.ConfidenceReview })
		}
	}
}

// File checks one migration, statement by statement.
type File struct {
	src     sources.File
	parsed  *sqlparse.File
	cat     *catalog.Catalog
	version int
	// versionKnown is false when the PostgreSQL version is only the default.
	versionKnown bool
	// versionFile is the project file that names the version, if that is all
	// there is to know.
	versionFile string
	// thisDeploy reports whether a file is part of the deploy that is being
	// checked: what it creates is empty and nobody uses it yet.
	thisDeploy func(path string) bool
	stats      *stats.Stats // nil without numbers from a database

	section  int
	explicit bool // inside BEGIN … COMMIT
	held     []heldLock
	added    []string // enum values added in this transaction

	lockTimeout      timeout
	statementTimeout timeout
	set              map[string]bool // every setting that was set so far
	nested           bool            // the file's BEGIN stands inside the tool's transaction
	left             bool            // a COMMIT of the file has ended the tool's transaction

	earlier int // earlier migrations that the tool alone could not run

	own    []Own    // the project's rules
	wanted []string // the settings it asks for
	// reportedTimeout keeps missing-lock-timeout to one finding per file.
	reportedTimeout bool
	reportedNesting bool
	reportedQuotes  bool
	began           int // the statement that opened the explicit transaction
	late            []lateCheck

	index    int
	stmt     sqlparse.Statement
	actions  []pgmodel.Action
	findings []scanner.Finding
	sizes    map[int]int // statements per section
}

// heldLock is a lock kept until the transaction ends.
type heldLock struct {
	object string
	mode   pgmodel.Mode
	line   int
}

// NewFile starts checking a file.
func NewFile(src sources.File, parsed *sqlparse.File, cat *catalog.Catalog, version int, versionKnown bool, thisDeploy func(path string) bool) *File {
	return &File{src: src, parsed: parsed, cat: cat, version: version, versionKnown: versionKnown, thisDeploy: thisDeploy, section: -1}
}

// SetVersionFile says that the version comes from a file of the project, such as
// docker-compose.yml. The servers may run another one, so it is no basis for a
// fix that older versions reject.
func (f *File) SetVersionFile(path string) { f.versionFile = path }

// Check runs the rules over statement i, which must be the next one, and
// returns the findings and the statement's effects. The caller applies the
// statement to the catalog afterwards.
func (f *File) Check(i int) ([]scanner.Finding, []pgmodel.Effect) {
	f.index, f.stmt, f.findings = i, f.parsed.Statements[i], nil
	if _, section := f.src.ModeAt(f.stmt.Start); section != f.section {
		f.section = section
		f.endTransaction()
	}
	f.actions = pgmodel.Actions(f.stmt, f.cat, f.version)
	f.checkDynamic()
	f.checkLocks()
	f.checkData()
	f.checkCompat()
	f.checkSecurity()
	f.checkAccess()
	f.checkPerf()
	f.checkDesign()
	f.checkProcess()
	f.checkProject()
	f.track()

	var effects []pgmodel.Effect
	for _, a := range f.actions {
		for _, e := range a.Effects {
			if !slices.ContainsFunc(effects, func(o pgmodel.Effect) bool { return o.Object == e.Object && o.Lock == e.Lock && o.Work == e.Work }) {
				effects = append(effects, e)
			}
		}
	}
	return f.sized(), effects
}

// transaction says whether the statement runs inside a transaction block.
func (f *File) transaction() (in bool, certain bool) {
	mode, _ := f.src.ModeAt(f.stmt.Start)
	switch {
	case f.explicit:
		return true, true
	case mode == sources.TxFile && f.left:
		return false, true
	case mode == sources.TxFile:
		// Drizzle's behavior is known from its source, not documented.
		return true, f.src.Tool != "drizzle"
	case mode == sources.TxSingleSend:
		return f.together() > 1, false
	}
	return false, mode == sources.TxNone
}

// together counts the statements that the tool sends with the current one.
func (f *File) together() int {
	if f.sizes == nil {
		f.sizes = map[int]int{}
		for _, s := range f.parsed.Statements {
			_, section := f.src.ModeAt(s.Start)
			f.sizes[section]++
		}
	}
	_, section := f.src.ModeAt(f.stmt.Start)
	return f.sizes[section]
}

// busy reports whether anyone can be using the object: it isn't new and isn't
// temporary.
func (f *File) busy(object string) bool {
	t := f.cat.TableNamed(object)
	return !strings.HasPrefix(object, "pg_temp.") && !(t.Known && f.thisDeploy(t.CreatedIn))
}

// report adds a finding about an action. evidence completes the sentence
// after the lock, e.g. "while the index is built".
func (f *File) report(rule scanner.Rule, a pgmodel.Action, evidence string, change func(*scanner.Finding)) {
	object := a.Object()
	finding := scanner.NewFinding(rule, f.src.Path, f.stmt.Line, f.index+1, secrets.Redact(f.stmt.Text), object, evidence)
	if a.Name != "" {
		// Two subcommands of one ALTER TABLE are two findings.
		finding = scanner.NewFinding(rule, f.src.Path, f.stmt.Line, f.index+1, secrets.Redact(f.stmt.Text), object+" "+a.Name, evidence)
		finding.Object = object
	}
	if len(a.Effects) > 0 {
		finding.Lock = a.Effects[0].Lock.String()
	}
	if a.Unsure != "" {
		finding.Confidence = scanner.ConfidenceReview
		finding.Evidence = scanner.SanitizeEvidence(evidence + " (" + i18n.T("to check: ") + a.Unsure + ")")
	}
	if change != nil {
		change(&finding)
	}
	f.findings = append(f.findings, finding)
}
