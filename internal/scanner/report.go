package scanner

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/Aycan214/stablgo/internal/catalog"
	"github.com/Aycan214/stablgo/internal/i18n"
	"github.com/Aycan214/stablgo/internal/pgmodel"
	"github.com/Aycan214/stablgo/internal/trace"
)

// CheckStatus is the outcome of running one check.
type CheckStatus string

const (
	StatusOK    CheckStatus = "ok"
	StatusError CheckStatus = "error"
	// StatusNotApplicable: it ran and there was nothing for it to check.
	StatusNotApplicable CheckStatus = "n/a"
	// StatusSkipped: it could not run; Note says why. The verdict is then
	// "incomplete".
	StatusSkipped CheckStatus = "skipped"
)

// CheckResult summarizes one check: the rules of one category.
type CheckResult struct {
	ID         string      `json:"id"`
	Name       string      `json:"name"`
	Category   Category    `json:"category"`
	Status     CheckStatus `json:"status"`
	Error      string      `json:"error,omitempty"`
	Note       string      `json:"note,omitempty"`
	Findings   int         `json:"findings"`
	DurationMs int64       `json:"duration_ms"`
}

// OtherDatabase is a migration that was left out, because it is written for
// another database.
type OtherDatabase struct {
	Path     string `json:"path"`
	Database string `json:"database"`
	Why      string `json:"why"`
}

// Postgres is the server version the migrations are checked for.
type Postgres struct {
	// TargetVersion is the major version, e.g. "16".
	TargetVersion string `json:"target_version"`
	// Source says where it came from: a flag, a file and line, or the default.
	Source string `json:"source"`
	// Grammar is the PostgreSQL version whose parser reads the SQL.
	Grammar string `json:"grammar"`
}

// Unanalyzable is a statement stablgo could not read.
type Unanalyzable struct {
	Path      string `json:"path"`
	Line      int    `json:"line"`
	Statement int    `json:"statement"`
	Reason    string `json:"reason"`
}

// Coverage says how much of the input was analyzed. It is part of every
// report, so nothing is ever left out silently.
type Coverage struct {
	Files int `json:"files"`
	// ChangedFiles is how many of them were checked; the others were only
	// replayed to learn the schema.
	ChangedFiles int            `json:"changed_files"`
	Statements   int            `json:"statements"`
	Analyzed     int            `json:"analyzed"`
	Unanalyzable []Unanalyzable `json:"unanalyzable"`
	// HistoryUnanalyzed counts statements of already deployed migrations that
	// could not be read, so the schema may miss something.
	HistoryUnanalyzed int `json:"history_unanalyzed"`
	// Undo lists files that only revert a migration; a deploy doesn't run them.
	Undo []string `json:"undo_files,omitempty"`
	// OtherDatabase lists the migrations that are not for PostgreSQL.
	OtherDatabase []OtherDatabase `json:"other_database,omitempty"`
}

// NothingChanged reports whether a comparison with a base branch found no
// migration to check, which is a pass and not a gap.
func (r *Report) NothingChanged() bool {
	return r.Base != "" && r.Coverage.ChangedFiles == 0 && !r.Interrupted
}

// Percent is the share of statements that were analyzed, rounded down so that
// 100 means all of them. Without statements it is 0.
func (c Coverage) Percent() int {
	if c.Statements == 0 {
		return 0
	}
	return c.Analyzed * 100 / c.Statements
}

// Statement is one SQL statement of a migration.
type Statement struct {
	Index int    `json:"index"` // 1-based
	Line  int    `json:"line"`  // 1-based
	Kind  string `json:"kind"`  // "CREATE INDEX"; empty if not analyzed
	SQL   string `json:"sql"`
	// Effects lists what the statement locks, for how long and for whom.
	Effects []pgmodel.Effect `json:"effects,omitempty"`
	// Trace is what a real server did with it, nil if it wasn't tried.
	Trace *Traced `json:"trace,omitempty"`
}

// Traced is the result of running a statement on a real server.
type Traced struct {
	Locks []trace.Lock `json:"locks"`
	Error string       `json:"error,omitempty"`
}

// Trace says how the migrations were tried on a real server.
type Trace struct {
	Server  string `json:"server"`
	Version string `json:"version"`
	// Statements ran, Failed of them didn't work.
	Statements int `json:"statements"`
	Failed     int `json:"failed"`
	// HistoryFailed counts statements of deployed migrations that didn't work
	// on the empty server, for example because an extension is missing.
	HistoryFailed int      `json:"history_failed,omitempty"`
	Missing       []string `json:"missing,omitempty"`
}

// Migration is one migration file.
type Migration struct {
	Path       string      `json:"path"`
	Tool       string      `json:"tool"`
	Statements []Statement `json:"statements"`
}

// Report is the result of a run.
type Report struct {
	Target          string
	StartedAt       time.Time
	FinishedAt      time.Time
	Postgres        Postgres
	Base            string   // the branch the changes are compared with
	Tools           []string // the migration tools that were recognized
	Coverage        Coverage
	Migrations      []Migration
	Checks          []CheckResult
	Findings        []Finding
	Rules           []Rule
	Interrupted     bool
	Accepted        []Accepted
	BaselineApplied bool
	// Notes are remarks about the run, such as an ignore comment that expired.
	Notes []string
	// Schema is what the database looks like after the last migration.
	Schema *catalog.Catalog `json:"-"`
	// Stats says which numbers the table sizes come from, nil without any.
	Stats *Stats
	// Trace is set when a real server ran the migrations.
	Trace *Trace
}

// Stats names the source of the table sizes.
type Stats struct {
	Source     string    `json:"source"`
	CapturedAt time.Time `json:"captured_at,omitzero"`
	Tables     int       `json:"tables"`
}

// Accepted is a finding that somebody decided to live with. It doesn't count,
// but it stays in the report with the reason, so the decision can be reviewed.
type Accepted struct {
	RuleID   string   `json:"rule_id"`
	Title    string   `json:"title"`
	Severity Severity `json:"severity"`
	URL      string   `json:"url"`
	Line     int      `json:"line,omitempty"`
	Reason   string   `json:"reason"`
	// Source is "config", or the tool whose comment it is.
	Source string `json:"source"`
}

// Location is file:line.
func (a Accepted) Location() string { return Finding{URL: a.URL, Line: a.Line}.Location() }

// Accept takes a finding out of the count.
func (r *Report) Accept(f Finding, reason, source string) {
	r.Accepted = append(r.Accepted, Accepted{RuleID: f.RuleID, Title: f.Title, Severity: f.Severity, URL: f.URL, Line: f.Line, Reason: reason, Source: source})
}

// Finish orders the findings (worst first, then by place) and gives every
// one its own fingerprint.
func (r *Report) Finish() {
	slices.SortStableFunc(r.Findings, func(a, b Finding) int {
		return cmp.Or(cmp.Compare(a.URL, b.URL), cmp.Compare(a.Statement, b.Statement), cmp.Compare(a.Line, b.Line))
	})
	distinctFingerprints(r.Findings)
	slices.SortStableFunc(r.Findings, func(a, b Finding) int { return cmp.Compare(b.Severity, a.Severity) })
	counts := map[string]int{}
	for _, f := range r.Findings {
		counts[f.Check]++
	}
	for i := range r.Checks {
		r.Checks[i].Findings = counts[r.Checks[i].ID]
	}
}

// Duration is the wall-clock time the run took.
func (r *Report) Duration() time.Duration {
	if r.FinishedAt.IsZero() {
		return 0
	}
	return r.FinishedAt.Sub(r.StartedAt)
}

// SeverityCounts holds the number of findings per severity.
type SeverityCounts [SeverityCritical + 1]int

// Total returns the number of findings.
func (c SeverityCounts) Total() int {
	n := 0
	for _, v := range c {
		n += v
	}
	return n
}

// Counts tallies findings per severity.
func (r *Report) Counts() SeverityCounts {
	var c SeverityCounts
	for _, f := range r.Findings {
		if f.Severity >= SeverityInfo && f.Severity <= SeverityCritical {
			c[f.Severity]++
		}
	}
	return c
}

// NewCount returns how many findings are not present in the baseline.
func (r *Report) NewCount() int {
	n := 0
	for _, f := range r.Findings {
		if f.New {
			n++
		}
	}
	return n
}

// ToVerify returns how many findings a person should check first.
func (r *Report) ToVerify() int {
	n := 0
	for _, f := range r.Findings {
		if f.NeedsReview() {
			n++
		}
	}
	return n
}

func (r *Report) withStatus(s CheckStatus) []CheckResult {
	var out []CheckResult
	for _, c := range r.Checks {
		if c.Status == s {
			out = append(out, c)
		}
	}
	return out
}

// FailedChecks returns the checks that ended with an error.
func (r *Report) FailedChecks() []CheckResult { return r.withStatus(StatusError) }

// Unavailable lists the checks that could not run.
func (r *Report) Unavailable() []CheckResult { return r.withStatus(StatusSkipped) }

// ApplyBaseline marks findings whose fingerprint appears in known as not new.
func (r *Report) ApplyBaseline(known map[string]bool) {
	if known == nil {
		return
	}
	r.BaselineApplied = true
	for i := range r.Findings {
		r.Findings[i].New = !known[r.Findings[i].Fingerprint]
	}
}

// GateResult is the CI/CD quality gate verdict.
type GateResult struct {
	Enabled   bool     `json:"enabled"`
	Threshold Severity `json:"threshold"`
	Passed    bool     `json:"passed"`
	// Blocking counts findings at or above the threshold (only new ones when a
	// baseline was applied).
	Blocking int `json:"blocking"`
	// Review counts findings at or above the threshold that need a person to
	// verify them; they don't fail the gate.
	Review int    `json:"review"`
	Reason string `json:"reason"`
}

// EvaluateGate decides whether the run passes --fail-on. It fails closed: an
// interrupted run or a failed check never passes, because missing results are
// not proof that a migration is safe. A statement that can't be analyzed is a
// finding of its own, so it is not repeated here.
func EvaluateGate(r *Report, enabled bool, threshold Severity) GateResult {
	g := GateResult{Enabled: enabled, Threshold: threshold, Passed: true}
	for _, f := range r.Findings {
		if f.Severity >= threshold && (!r.BaselineApplied || f.New) {
			if f.NeedsReview() {
				g.Review++
				continue
			}
			g.Blocking++
		}
	}
	switch {
	case r.Interrupted:
		g.Passed = false
		g.Reason = i18n.T("the run was interrupted; results are incomplete")
	case !enabled:
		g.Reason = i18n.T("no gate configured (use --fail-on)")
	case len(r.FailedChecks()) > 0:
		g.Passed = false
		g.Reason = i18n.Tf("%d check(s) failed to run; results are incomplete", len(r.FailedChecks()))
	case g.Blocking > 0:
		g.Passed = false
		g.Reason = i18n.Tf("%d finding(s) at or above %s", g.Blocking, i18n.T(threshold.String()))
		if r.BaselineApplied {
			g.Reason = i18n.Tf("%d new finding(s) at or above %s", g.Blocking, i18n.T(threshold.String()))
		}
	default:
		g.Reason = i18n.Tf("no findings at or above %s", i18n.T(threshold.String()))
	}
	if g.Review > 0 && enabled {
		g.Reason += i18n.Tf(" (%d more to verify by hand; they don't fail the gate)", g.Review)
	}
	return g
}

// Limit is one threshold gate such as --min-coverage, in tensgo's format.
type Limit struct {
	Name   string `json:"name"`
	Limit  string `json:"limit"`
	Actual string `json:"actual"`
	Passed bool   `json:"passed"`
}

// MinCoverage evaluates --min-coverage (percent of statements analyzed).
func MinCoverage(r *Report, percent int) Limit {
	actual := r.Coverage.Percent()
	if r.NothingChanged() {
		actual = 100
	}
	return Limit{
		Name:   "min-coverage",
		Limit:  fmt.Sprintf("%d%%", percent),
		Actual: fmt.Sprintf("%d%%", actual),
		Passed: actual >= percent,
	}
}

// Gates is every pass/fail decision of a run.
type Gates struct {
	Severity GateResult
	Limits   []Limit
}

// Enabled reports whether the user asked for any gate.
func (g Gates) Enabled() bool { return g.Severity.Enabled || len(g.Limits) > 0 }

// Passed reports whether all gates passed.
func (g Gates) Passed() bool {
	return g.Severity.Passed && !slices.ContainsFunc(g.Limits, func(l Limit) bool { return !l.Passed })
}

// Suppression accepts a known finding (from .stablgo.yml) so it no longer
// appears, counts in the score or fails the gate.
type Suppression struct {
	// Rule is a rule ID, or a prefix ending in "*" such as "design.*".
	Rule string
	// URL optionally limits the suppression to files matching this glob ("*"
	// matches anything, including "/").
	URL    string
	Reason string
	// Until makes the suppression expire (zero means it never does).
	Until time.Time
}

func (s Suppression) matches(f Finding) bool {
	if prefix, ok := strings.CutSuffix(s.Rule, "*"); ok {
		if !strings.HasPrefix(f.RuleID, prefix) {
			return false
		}
	} else if f.RuleID != s.Rule {
		return false
	}
	return s.URL == "" || globMatch(s.URL, f.URL)
}

// globMatch matches s against a pattern in which "*" stands for any text.
func globMatch(pattern, s string) bool {
	parts := strings.Split(pattern, "*")
	if len(parts) == 1 {
		return pattern == s
	}
	if !strings.HasPrefix(s, parts[0]) {
		return false
	}
	s = s[len(parts[0]):]
	for _, p := range parts[1 : len(parts)-1] {
		i := strings.Index(s, p)
		if i < 0 {
			return false
		}
		s = s[i+len(p):]
	}
	return strings.HasSuffix(s, parts[len(parts)-1])
}

// ApplySuppressions removes accepted findings. Suppressions past their Until
// date are not applied and are returned, so the caller can warn about them.
func (r *Report) ApplySuppressions(list []Suppression, now time.Time) (expired []Suppression) {
	var active []Suppression
	for _, s := range list {
		if !s.Until.IsZero() && now.After(s.Until) {
			expired = append(expired, s)
			continue
		}
		active = append(active, s)
	}
	removed := map[string]int{}
	r.Findings = slices.DeleteFunc(r.Findings, func(f Finding) bool {
		i := slices.IndexFunc(active, func(s Suppression) bool { return s.matches(f) })
		if i < 0 {
			return false
		}
		removed[f.Check]++
		r.Accept(f, active[i].Reason, "config")
		return true
	})
	for i := range r.Checks {
		r.Checks[i].Findings -= removed[r.Checks[i].ID]
	}
	return expired
}
