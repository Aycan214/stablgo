package reporter

import (
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/charmbracelet/lipgloss"

	"github.com/Aycan214/stablgo/internal/i18n"
	"github.com/Aycan214/stablgo/internal/scanner"
	"github.com/Aycan214/stablgo/internal/theme"
)

// TerminalOptions controls the human-readable report.
type TerminalOptions struct {
	Width int
	// MinSeverity hides less severe findings from the terminal (reports keep all).
	MinSeverity scanner.Severity
}

// Disclaimer is printed under every report.
const Disclaimer = "stablgo checks how migrations lock, change and lose data; it does not test that your data or queries are correct."

// reviewNote is shown next to findings that need review.
const reviewNote = "stablgo could not see the whole picture here (for example the table's size). Check it by hand first; don't hand it to an agent to fix blindly."

// RenderTerminal writes the styled report to w.
func RenderTerminal(w io.Writer, st theme.Styles, rep *scanner.Report, gates scanner.Gates, opts TerminalOptions) {
	width := opts.Width
	if width <= 0 {
		width = defaultTermWidth
	}
	boxW := ClampWidth(width, 96, 40)

	counts := rep.Counts()
	findingsText := i18n.Tf("%d finding(s)", counts.Total())
	if n := len(rep.Accepted); n > 0 {
		findingsText += i18n.Tf(" (+%d ignored)", n)
	}
	header := strings.Join([]string{
		st.Brand.Render("STABLGO") + "  " + st.Title.Render(Truncate(rep.Target, boxW-22)),
		st.Muted.Render(ScopeText(rep)),
		st.Muted.Render(strings.Join(slices.DeleteFunc([]string{ToolText(rep), PostgresText(rep), findingsText, FormatDuration(rep.Duration())}, func(s string) bool { return s == "" }), " • ")),
	}, "\n")
	fmt.Fprintln(w)
	fmt.Fprintln(w, st.Box.Width(boxW).Render(header))
	for _, n := range Notes(rep) {
		fmt.Fprintln(w, " "+st.Muted.Render(n))
	}

	var parts []string
	for _, sev := range scanner.AllSeverities {
		label := fmt.Sprintf("%s %d", sev.Label(), counts[sev])
		if counts[sev] == 0 {
			parts = append(parts, st.Muted.Render(label))
		} else {
			parts = append(parts, st.SeverityText(sev, label))
		}
	}
	fmt.Fprintln(w, " "+strings.Join(parts, st.Muted.Render("  •  ")))
	fmt.Fprintln(w)
	renderReadiness(w, st, scanner.ComputeReadiness(rep), boxW)
	fmt.Fprintln(w)

	shown, hidden := 0, 0
	bodyStyle := st.NewStyle().PaddingLeft(4).Width(boxW)
	for _, f := range rep.Findings {
		if f.Severity < opts.MinSeverity {
			hidden++
			continue
		}
		shown++
		meta := st.Muted.Render(f.RuleID + " · " + f.Category.Label())
		if rep.BaselineApplied && f.New {
			meta += " " + st.Selected.Render(i18n.T("NEW"))
		}
		if f.NeedsReview() {
			meta += " " + st.Warning.Render(i18n.T("VERIFY"))
		}
		fmt.Fprintf(w, " %s %s  %s\n", st.SeverityBadge(f.Severity), st.Title.Render(f.Title), meta)

		lines := []string{st.Muted.Render(f.Location())}
		if f.Evidence != "" {
			lines = append(lines, st.Text.Render(f.Evidence))
		}
		if f.NeedsReview() {
			lines = append(lines, st.Warning.Render(i18n.T("Verify first: "))+st.Text.Render(i18n.T(reviewNote)))
		}
		lines = append(lines, st.Success.Render(i18n.T("Fix: "))+st.Text.Render(f.Remediation))
		if f.CheckSQL != "" {
			lines = append(lines, st.Warning.Render(i18n.T("Check first: "))+st.Text.Render(f.CheckSQL))
		}
		if f.Fix != nil {
			for _, sql := range strings.Split(f.Fix.SQL, "\n") {
				lines = append(lines, "  "+st.Selected.Render(sql))
			}
			if f.Fix.RunnerNote != "" {
				lines = append(lines, "  "+st.Muted.Render(f.Fix.RunnerNote))
			}
		}
		fmt.Fprintln(w, bodyStyle.Render(strings.Join(lines, "\n")))
		fmt.Fprintln(w)
	}
	switch {
	case shown > 0:
	case hidden > 0:
		fmt.Fprintln(w, " "+st.Muted.Render(i18n.T("No issues at or above the selected severity."))+"\n")
	default:
		// A green check mark is only for a run that saw everything.
		msg, style := i18n.T("No issues found."), st.Success
		if rep.NothingChanged() {
			msg = i18n.T("No migration to check.")
		}
		if scanner.ComputeReadiness(rep).Verdict != scanner.VerdictReady {
			msg, style = i18n.T("No issues found in what was checked."), st.Muted
		} else {
			msg = "✓ " + msg
		}
		fmt.Fprintln(w, " "+style.Render(msg)+"\n")
	}
	if hidden > 0 {
		fmt.Fprintln(w, " "+st.Muted.Render(i18n.Tf("%d lower-severity finding(s) hidden (--min-severity %s); they are still in exported reports.", hidden, opts.MinSeverity))+"\n")
	}

	renderChecks(w, st, rep, boxW)
	renderGates(w, st, rep, gates, boxW)
	fmt.Fprintln(w, st.NewStyle().PaddingLeft(1).Width(boxW).Render(st.Hint.Render(i18n.T(Disclaimer))))
	fmt.Fprintln(w)
}

func renderChecks(w io.Writer, st theme.Styles, rep *scanner.Report, boxW int) {
	var parts []string
	for _, c := range rep.Checks {
		switch c.Status {
		case scanner.StatusOK:
			parts = append(parts, st.Success.Render("✓")+" "+st.Text.Render(c.ID))
		case scanner.StatusError:
			parts = append(parts, st.Error.Render("✗")+" "+st.Text.Render(c.ID))
		case scanner.StatusNotApplicable:
			parts = append(parts, st.Success.Render("✓")+" "+st.Text.Render(c.ID)+st.Muted.Render(i18n.T(" (not applicable)")))
		default:
			parts = append(parts, st.Warning.Render("–")+" "+st.Text.Render(c.ID))
		}
	}
	note := st.NewStyle().PaddingLeft(3).Width(boxW)
	fmt.Fprintln(w, st.NewStyle().PaddingLeft(1).Width(boxW).Render(st.Muted.Render(i18n.T("Checks: "))+strings.Join(parts, "  ")))
	for _, c := range rep.FailedChecks() {
		fmt.Fprintln(w, note.Render(st.Error.Render(c.ID+": ")+st.Muted.Render(scanner.SanitizeEvidence(c.Error))))
	}
	for _, g := range UnavailableGroups(rep) {
		fmt.Fprintln(w, note.Render(st.Warning.Render(strings.Join(g.IDs, ", ")+i18n.T(" could not run: "))+st.Text.Render(i18n.T(g.Reason))))
	}
}

func renderGates(w io.Writer, st theme.Styles, rep *scanner.Report, gates scanner.Gates, boxW int) {
	line := func(passed bool, label, text string) string {
		badge := st.NewStyle().Bold(true).Foreground(theme.ColorBg).Background(theme.ColorSuccess).Padding(0, 1).Render(i18n.T("PASS"))
		if !passed {
			badge = st.NewStyle().Bold(true).Foreground(theme.ColorWhite).Background(theme.ColorDanger).Padding(0, 1).Render(i18n.T("FAIL"))
		}
		return fmt.Sprintf("%s  %s: %s", badge, st.Title.Render(label), st.Text.Render(text))
	}
	var lines []string
	if g := gates.Severity; g.Enabled {
		lines = append(lines, line(g.Passed, fmt.Sprintf("--fail-on %s", g.Threshold), g.Reason))
	} else if rep.Interrupted {
		lines = append(lines, line(false, i18n.T("Quality gate"), g.Reason))
	}
	for _, l := range gates.Limits {
		lines = append(lines, line(l.Passed, "--"+l.Name+" "+l.Limit, l.Actual))
	}
	if len(lines) == 0 {
		return
	}
	border := theme.ColorSuccess
	if !gates.Passed() {
		border = theme.ColorDanger
	}
	fmt.Fprintln(w)
	fmt.Fprintln(w, st.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(border).Padding(0, 2).Width(boxW).Render(strings.Join(lines, "\n")))
}
