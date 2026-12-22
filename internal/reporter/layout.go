package reporter

import (
	"fmt"
	"github.com/Aycan214/stablgo/internal/i18n"
	"os"
	"strconv"
	"strings"
	"time"

	"golang.org/x/term"

	"github.com/Aycan214/stablgo/internal/scanner"
	"github.com/Aycan214/stablgo/internal/sources"
)

const defaultTermWidth = 80

// TerminalWidth returns the column width of f, falling back to $COLUMNS or 80.
func TerminalWidth(f *os.File) int {
	if f != nil {
		if w, _, err := term.GetSize(int(f.Fd())); err == nil && w > 0 {
			return w
		}
	}
	if cols, err := strconv.Atoi(strings.TrimSpace(os.Getenv("COLUMNS"))); err == nil && cols > 0 {
		return cols
	}
	return defaultTermWidth
}

// ClampWidth keeps a box between minW and maxW and never wider than the terminal.
func ClampWidth(termW, maxW, minW int) int {
	w := min(maxW, termW-2)
	return max(w, minW)
}

// FormatDuration prints short durations in ms so fast checks don't show "0s".
func FormatDuration(d time.Duration) string {
	switch {
	case d < time.Millisecond:
		return "<1ms"
	case d < time.Second:
		return fmt.Sprintf("%dms", d.Milliseconds())
	default:
		return d.Round(10 * time.Millisecond).String()
	}
}

// Truncate shortens s to at most n runes, adding "..." when cut.
func Truncate(s string, n int) string {
	r := []rune(s)
	if n <= 0 {
		return ""
	}
	if len(r) <= n {
		return s
	}
	if n <= 3 {
		return string(r[:n])
	}
	return string(r[:n-3]) + "..."
}

// ScopeText says what was read and how much of it was analyzed.
func ScopeText(rep *scanner.Report) string {
	c := rep.Coverage
	if rep.Base != "" {
		text := i18n.Tf("%d of %d file(s) changed since %s", c.ChangedFiles, c.Files, rep.Base)
		if c.ChangedFiles > 0 {
			text += " • " + i18n.Tf("%d statement(s) • coverage %d%%", c.Statements, c.Percent())
		}
		return text
	}
	return i18n.Tf("%d file(s)", c.Files) + " • " + i18n.Tf("%d statement(s) • coverage %d%%", c.Statements, c.Percent())
}

// ToolText names the migration tools, "" when none was recognized.
func ToolText(rep *scanner.Report) string {
	var names []string
	for _, t := range rep.Tools {
		if t != "sql" {
			names = append(names, sources.ToolName(t))
		}
	}
	return strings.Join(names, ", ")
}

// Notes are remarks about the run itself that a reader should know.
func Notes(rep *scanner.Report) []string {
	var out []string
	if n := rep.Coverage.HistoryUnanalyzed; n > 0 {
		out = append(out, i18n.Tf("%d statement(s) in earlier migrations could not be read, so the schema may miss something", n))
	}
	if n := len(rep.Coverage.Undo); n > 0 {
		out = append(out, i18n.Tf("%d undo file(s) are not checked: a deploy doesn't run them", n))
	}
	if other := rep.Coverage.OtherDatabase; len(other) > 0 {
		out = append(out, i18n.Tf("%d file(s) are for another database and were not checked, e.g. %s: %s (%s). stablgo checks PostgreSQL only", len(other), other[0].Path, other[0].Database, other[0].Why))
	}
	return append(out, rep.Notes...)
}

// PostgresText names the target version and where it came from.
func PostgresText(rep *scanner.Report) string {
	pg := rep.Postgres
	target, _ := strconv.Atoi(pg.TargetVersion)
	if grammar, _ := strconv.Atoi(pg.Grammar); target > grammar {
		// Newer syntax is reported as not analyzed; say why.
		return i18n.Tf("PostgreSQL %s (%s, read with the PostgreSQL %s grammar)", pg.TargetVersion, i18n.T(pg.Source), pg.Grammar)
	}
	return fmt.Sprintf("PostgreSQL %s (%s)", pg.TargetVersion, i18n.T(pg.Source))
}

// AcceptedWhy says why a finding was accepted and where that is written.
func AcceptedWhy(a scanner.Accepted) string {
	reason := a.Reason
	if reason == "" {
		reason = i18n.T("no reason given")
	}
	switch a.Source {
	case "config":
		return reason + " (.stablgo.yml)"
	case "stablgo":
		return reason
	}
	return reason + " (" + i18n.Tf("%s comment", a.Source) + ")"
}

// UnavailableGroup is a set of checks that could not run for the same reason.
type UnavailableGroup struct {
	IDs    []string
	Reason string
}

// UnavailableGroups groups the checks that could not run by reason, so six
// browser checks show one explanation and one fix.
func UnavailableGroups(rep *scanner.Report) []UnavailableGroup {
	var out []UnavailableGroup
	index := map[string]int{}
	for _, c := range rep.Unavailable() {
		i, ok := index[c.Note]
		if !ok {
			i = len(out)
			index[c.Note] = i
			out = append(out, UnavailableGroup{Reason: c.Note})
		}
		out[i].IDs = append(out[i].IDs, c.ID)
	}
	return out
}
