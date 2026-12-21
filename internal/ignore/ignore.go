// Package ignore reads the comments that accept a finding:
//
//	-- stablgo:ignore data.drop-column reason="unused since v41" until=2027-03-31
//	-- stablgo:ignore-file lock.*
//
// It also understands the comments of other linters, so a project can switch
// without touching its migrations.
package ignore

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/Aycan214/stablgo/internal/i18n"
	"github.com/Aycan214/stablgo/internal/scanner"
	"github.com/Aycan214/stablgo/internal/sqlparse"
)

// Options are the project's rules for ignore comments.
type Options struct {
	// RequireReason ignores comments without a reason.
	RequireReason bool
	// OwnOnly leaves the comments of other linters out.
	OwnOnly bool
	Now     time.Time
}

// entry is one ignore comment.
type entry struct {
	tool      string
	line      int
	statement int // index of the statement it is about, -1 for the whole file
	rules     []string
	reason    string
	used      bool
}

// File holds the ignore comments of one migration.
type File struct {
	path    string
	entries []*entry
	// Notes says which comments have no effect, and why.
	Notes []string
}

var (
	own        = regexp.MustCompile(`(?i)^stablgo:ignore(-file)?\b(.*)$`)
	reasonPart = regexp.MustCompile(`(?i)\breason\s*=\s*(?:"([^"]*)"|'([^']*)'|(\S+))`)
	untilPart  = regexp.MustCompile(`(?i)\buntil\s*=\s*"?([0-9-]+)"?`)
	// others lists the comment syntax of other linters.
	others = []struct {
		tool string // as in Rule.Equivalents
		re   *regexp.Regexp
	}{
		{"squawk", regexp.MustCompile(`(?i)^squawk-ignore(-file)?\b(.*)$`)},
		{"eugene", regexp.MustCompile(`(?i)^eugene:\s*ignore()\b(.*)$`)},
		{"pg-migration-lint", regexp.MustCompile(`(?i)^pgm-lint:suppress(-file)?\b(.*)$`)},
	}
)

// Parse reads the comments of a file. rules are all rules there are.
func Parse(path string, f *sqlparse.File, rules []scanner.Rule, opts Options) *File {
	out := &File{path: path}
	for _, c := range f.Comments {
		text := strings.TrimSpace(strings.TrimSuffix(strings.TrimLeft(strings.TrimPrefix(c.Text, "/*"), "-* \t\r\n"), "*/"))
		if m := own.FindStringSubmatch(text); m != nil {
			out.addOwn(f, c, m, rules, opts)
			continue
		}
		if opts.OwnOnly {
			continue
		}
		for _, o := range others {
			if m := o.re.FindStringSubmatch(text); m != nil {
				out.addOther(f, c, o.tool, m, rules)
			}
		}
	}
	return out
}

func (f *File) note(line int, format string, args ...any) {
	f.Notes = append(f.Notes, fmt.Sprintf("%s:%d: ", f.path, line)+i18n.Tf(format, args...))
}

func (f *File) addOwn(parsed *sqlparse.File, c sqlparse.Comment, m []string, rules []scanner.Rule, opts Options) {
	e := &entry{tool: "stablgo", line: c.Line, statement: target(parsed, c, m[1] != "")}
	rest := m[2]
	if r := reasonPart.FindStringSubmatch(rest); r != nil {
		e.reason = strings.TrimSpace(r[1] + r[2] + r[3])
		rest = strings.Replace(rest, r[0], "", 1)
	}
	if u := untilPart.FindStringSubmatch(rest); u != nil {
		day, err := time.Parse("2006-01-02", u[1])
		if err != nil {
			f.note(c.Line, "until must be a date like 2027-03-31, got %q; the comment has no effect", u[1])
			return
		}
		if opts.Now.After(day.Add(24*time.Hour - time.Nanosecond)) { // valid through that day
			f.note(c.Line, "this ignore comment expired on %s", u[1])
			return
		}
		rest = strings.Replace(rest, u[0], "", 1)
	}
	if e.reason == "" && opts.RequireReason {
		f.note(c.Line, "this ignore comment has no reason, so it has no effect")
		return
	}
	for _, name := range split(rest) {
		if !slices.ContainsFunc(rules, func(r scanner.Rule) bool { return covers(name, r.ID) }) {
			f.note(c.Line, "unknown rule %q in an ignore comment", name)
			continue
		}
		e.rules = append(e.rules, name)
	}
	if len(split(rest)) == 0 {
		f.note(c.Line, "this ignore comment names no rule, so it has no effect")
	}
	if len(e.rules) > 0 {
		f.entries = append(f.entries, e)
	}
}

// addOther translates another linter's rule names. Without names its comment
// covers that linter's rules, not everything stablgo finds.
func (f *File) addOther(parsed *sqlparse.File, c sqlparse.Comment, tool string, m []string, rules []scanner.Rule) {
	e := &entry{tool: tool, line: c.Line, statement: target(parsed, c, m[1] != "")}
	names := split(m[2])
	for _, r := range rules {
		if same := r.Equivalents[tool]; same != "" && (len(names) == 0 || slices.ContainsFunc(names, func(n string) bool { return strings.EqualFold(n, same) })) {
			e.rules = append(e.rules, r.ID)
		}
	}
	if len(e.rules) > 0 {
		f.entries = append(f.entries, e)
	}
}

func split(s string) []string {
	return strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == ' ' || r == '\t' || r == ':' || r == ';' })
}

// covers reports whether a name in an ignore comment covers a rule: the rule
// itself, or "data.*".
func covers(name, rule string) bool {
	if prefix, ok := strings.CutSuffix(name, "*"); ok {
		return strings.HasPrefix(rule, prefix)
	}
	return name == rule
}

// target returns the statement a comment is about: the one it stands in, the
// one that ends on its line, or else the next one.
func target(f *sqlparse.File, c sqlparse.Comment, file bool) int {
	if file {
		return -1
	}
	for i, s := range f.Statements {
		end := s.Start + len(s.Text)
		if c.Start < end || s.Line+strings.Count(s.Text, "\n") == c.Line {
			return i
		}
	}
	return len(f.Statements) // after the last statement: about nothing
}

// Accepts reports whether a comment accepts a finding, with its reason and the
// tool whose comment it is.
func (f *File) Accepts(x scanner.Finding) (reason, tool string, ok bool) {
	for _, e := range f.entries {
		// A finding about the file itself (statement 0) can also be accepted
		// at its top.
		if e.statement >= 0 && e.statement != max(0, x.Statement-1) {
			continue
		}
		if slices.ContainsFunc(e.rules, func(name string) bool { return covers(name, x.RuleID) }) {
			e.used = true
			return e.reason, e.tool, true
		}
	}
	return "", "", false
}

// Unused adds a note for every comment that accepted nothing. Comments of
// other linters are left out: they often have rules stablgo doesn't.
func (f *File) Unused() {
	for _, e := range f.entries {
		if !e.used && e.tool == "stablgo" {
			f.note(e.line, "this ignore comment matches no finding, so it can go")
		}
	}
}
