package scanner

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
	"unicode"
)

// Rule describes one kind of issue stablgo can report.
type Rule struct {
	ID          string   `json:"id"`
	Title       string   `json:"title"`
	Severity    Severity `json:"severity"`
	Description string   `json:"description"`
	Remediation string   `json:"remediation"`
	References  []string `json:"references,omitempty"`
	Category    Category `json:"category"`
	// Hazards name what can go wrong, e.g. "blocks-writes", "deletes-data".
	Hazards []string `json:"hazards,omitempty"`
	// Equivalents maps another tool to its rule for the same issue.
	Equivalents map[string]string `json:"equivalents,omitempty"`
	// OptIn rules run only when the project enables them.
	OptIn bool `json:"opt_in,omitempty"`
}

// Finding is a single issue in a migration. Fields shared with vulngo keep
// its names, so one parser reads the reports of every Larch tool.
type Finding struct {
	RuleID   string   `json:"rule_id"`
	Check    string   `json:"check"`
	Category Category `json:"category"`
	Title    string   `json:"title"`
	Severity Severity `json:"severity"`
	// URL is the migration file, slash-separated, as in vulngo's code findings.
	URL         string   `json:"url"`
	Line        int      `json:"line,omitempty"` // 1-based
	Evidence    string   `json:"evidence,omitempty"`
	Description string   `json:"description"`
	Remediation string   `json:"remediation"`
	References  []string `json:"references,omitempty"`
	// Fingerprint identifies the finding across runs, for baselines. It does
	// not depend on the file name or line, so moving a file keeps it.
	Fingerprint string `json:"fingerprint"`
	// New is true unless the same fingerprint was present in the baseline.
	New        bool       `json:"new"`
	Confidence Confidence `json:"confidence"`

	// Statement is the 1-based position of the statement in its file.
	Statement int    `json:"statement,omitempty"`
	Object    string `json:"object,omitempty"` // e.g. "public.orders"
	Lock      string `json:"lock,omitempty"`   // e.g. "ACCESS EXCLUSIVE"
	Fix       *Fix   `json:"fix,omitempty"`
	// CheckSQL is a query that shows whether the existing data is a problem.
	CheckSQL    string            `json:"check_sql,omitempty"`
	Hazards     []string          `json:"hazards,omitempty"`
	Equivalents map[string]string `json:"equivalents,omitempty"`
	// Table holds the numbers of the table, when there are any.
	Table *Table `json:"table,omitempty"`
}

// Table is how big and busy a table is in production.
type Table struct {
	Size            string  `json:"size"` // small, medium, large or huge
	Rows            int64   `json:"rows,omitempty"`
	Bytes           int64   `json:"bytes,omitempty"`
	WritesPerSecond float64 `json:"writes_per_second,omitempty"`
}

// Fix is SQL that does the same thing safely.
type Fix struct {
	// Autofix is "safe" when the result is the same schema and the SQL can be
	// used as it is, "review" when a person has to decide something first.
	Autofix string `json:"autofix"`
	SQL     string `json:"sql"`
	// RunnerNote says how to run it with the project's migration tool.
	RunnerNote string `json:"runner_note,omitempty"`
	// Split means the steps belong in separate migrations.
	Split bool `json:"split"`
	// Apply says how stablgo fix puts it into the file: "replace" the
	// statement, "before" it, or "" if that takes a person.
	Apply string `json:"apply,omitempty"`
}

// Confidence is how certain a finding is.
type Confidence string

const (
	// ConfidenceConfirmed: certain from the statement itself, or measured.
	ConfidenceConfirmed Confidence = "confirmed"
	// ConfidenceLikely: static analysis with enough context; usually real.
	ConfidenceLikely Confidence = "likely"
	// ConfidenceReview: stablgo could not see the whole picture (unknown
	// table size, dynamic SQL). It does not fail the gate, and an agent must
	// not fix it without a person looking first.
	ConfidenceReview Confidence = "review"
)

// NeedsReview reports whether a person should verify the finding before
// anyone changes the migration because of it.
func (f Finding) NeedsReview() bool { return f.Confidence == ConfidenceReview }

// NewFinding creates a finding from rule at a statement. sql is the
// statement's text; with object it identifies the finding across runs.
func NewFinding(rule Rule, file string, line, statement int, sql, object, evidence string) Finding {
	return Finding{
		RuleID:      rule.ID,
		Check:       string(rule.Category),
		Category:    rule.Category,
		Title:       rule.Title,
		Severity:    rule.Severity,
		URL:         file,
		Line:        line,
		Evidence:    SanitizeEvidence(evidence),
		Description: rule.Description,
		Remediation: rule.Remediation,
		References:  rule.References,
		Fingerprint: fingerprint(rule.ID, object, strings.Join(strings.Fields(sql), " ")),
		New:         true,
		Confidence:  ConfidenceLikely,
		Statement:   statement,
		Object:      object,
		Hazards:     rule.Hazards,
		Equivalents: rule.Equivalents,
	}
}

// Location is file:line.
func (f Finding) Location() string {
	if f.Line > 0 {
		return fmt.Sprintf("%s:%d", f.URL, f.Line)
	}
	return f.URL
}

func fingerprint(parts ...string) string {
	sum := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return hex.EncodeToString(sum[:8])
}

// distinctFingerprints numbers findings that share a fingerprint (the same
// statement twice). Without it a baseline holding one of them would hide a
// second one added later.
func distinctFingerprints(findings []Finding) {
	seen := map[string]int{}
	for i := range findings {
		fp := findings[i].Fingerprint
		seen[fp]++
		if n := seen[fp]; n > 1 {
			findings[i].Fingerprint = fingerprint(fp, fmt.Sprint(n))
		}
	}
}

const maxEvidenceRunes = 240

// SanitizeEvidence makes text taken from a migration safe to print in a
// terminal or report: it drops control characters (ANSI escapes could rewrite
// the terminal) and bidi overrides, collapses whitespace and limits length.
func SanitizeEvidence(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		switch {
		case r == '\n' || r == '\r' || r == '\t':
			b.WriteByte(' ')
		case unicode.IsControl(r), unicode.Is(unicode.Bidi_Control, r), r == unicode.ReplacementChar:
			// dropped
		default:
			b.WriteRune(r)
		}
	}
	out := strings.Join(strings.Fields(b.String()), " ")
	if runes := []rune(out); len(runes) > maxEvidenceRunes {
		out = string(runes[:maxEvidenceRunes-3]) + "..."
	}
	return out
}
