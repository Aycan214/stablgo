package reporter

import (
	"fmt"
	"strings"

	"github.com/Aycan214/stablgo/internal/i18n"
	"github.com/Aycan214/stablgo/internal/scanner"
)

var severityEmoji = map[scanner.Severity]string{
	scanner.SeverityCritical: "🟥",
	scanner.SeverityHigh:     "🟧",
	scanner.SeverityMedium:   "🟨",
	scanner.SeverityLow:      "🟦",
	scanner.SeverityInfo:     "⬜",
}

var verdictEmoji = map[scanner.Verdict]string{
	scanner.VerdictReady:      "🟢",
	scanner.VerdictNeedsWork:  "🟠",
	scanner.VerdictNotReady:   "🔴",
	scanner.VerdictIncomplete: "⚪",
}

// RenderMarkdown produces a summary suited to PR comments and GitHub step summaries.
func RenderMarkdown(rep *scanner.Report, gates scanner.Gates) string {
	var b strings.Builder

	status := "✅ " + i18n.T("PASS")
	switch {
	case !gates.Passed():
		status = "❌ " + i18n.T("FAIL")
	case !gates.Enabled():
		status = "ℹ️ " + i18n.T("REPORT")
	}
	fmt.Fprintf(&b, "## %s — %s\n\n", status, i18n.T("stablgo Migration Preflight"))
	fmt.Fprintf(&b, "**%s:** `%s` | %s | %s | `%s`\n\n", i18n.T("Target"), mdCode(rep.Target), mdText(PostgresText(rep)), ScopeText(rep), FormatDuration(rep.Duration()))
	for _, n := range Notes(rep) {
		fmt.Fprintf(&b, "%s\n\n", mdText(n))
	}
	if g := gates.Severity; g.Enabled {
		fmt.Fprintf(&b, "> `--fail-on %s`: %s\n\n", g.Threshold, mdText(g.Reason))
	} else if !g.Passed {
		fmt.Fprintf(&b, "> %s\n\n", mdText(g.Reason))
	}
	for _, l := range gates.Limits {
		mark := "✅"
		if !l.Passed {
			mark = "❌"
		}
		fmt.Fprintf(&b, "> %s `--%s %s`: %s\n\n", mark, l.Name, l.Limit, mdText(l.Actual))
	}

	rd := scanner.ComputeReadiness(rep)
	fmt.Fprintf(&b, "### %s: **%d/100** · %s %s\n\n> %s\n\n", i18n.T("Deploy readiness"), rd.Score, verdictEmoji[rd.Verdict], rd.Verdict.Label(), mdText(rd.Reason))
	b.WriteString(i18n.T("| Category | Score | Findings |") + "\n| :--- | ---: | ---: |\n")
	for _, c := range rd.Categories {
		fmt.Fprintf(&b, "| %s | %d | %d |\n", c.Label, c.Score, c.Findings)
	}
	b.WriteString("\n")

	counts := rep.Counts()
	b.WriteString(i18n.T("| Critical | High | Medium | Low | Info |") + "\n| ---: | ---: | ---: | ---: | ---: |\n")
	fmt.Fprintf(&b, "| %d | %d | %d | %d | %d |\n\n",
		counts[scanner.SeverityCritical], counts[scanner.SeverityHigh], counts[scanner.SeverityMedium],
		counts[scanner.SeverityLow], counts[scanner.SeverityInfo])

	if len(rep.Findings) == 0 {
		msg := "No issues found."
		if rd.Verdict != scanner.VerdictReady {
			msg = "No issues found in what was checked."
		}
		b.WriteString(i18n.T(msg) + "\n\n")
	} else {
		mdFindings(&b, rep)
	}

	if len(rep.Accepted) > 0 {
		fmt.Fprintf(&b, "<details><summary>%s (%d)</summary>\n\n", i18n.T("Accepted findings"), len(rep.Accepted))
		for _, a := range rep.Accepted {
			fmt.Fprintf(&b, "- %s · `%s` · `%s`: %s\n", mdText(a.Title), a.RuleID, mdCode(a.Location()), mdText(AcceptedWhy(a)))
		}
		b.WriteString("\n</details>\n\n")
	}
	if groups := UnavailableGroups(rep); len(groups) > 0 {
		b.WriteString("### " + i18n.T("Checks that could not run") + "\n\n")
		for _, g := range groups {
			fmt.Fprintf(&b, "- `%s`: %s\n", strings.Join(g.IDs, "`, `"), mdText(i18n.T(g.Reason)))
		}
		b.WriteString("\n")
	}
	if failed := rep.FailedChecks(); len(failed) > 0 {
		b.WriteString("### " + i18n.T("Checks that failed to run") + "\n\n")
		for _, c := range failed {
			fmt.Fprintf(&b, "- `%s`: %s\n", c.ID, mdText(scanner.SanitizeEvidence(c.Error)))
		}
		b.WriteString("\n")
	}
	b.WriteString("<sub>" + i18n.T(Disclaimer) + "</sub>\n")
	return b.String()
}

func mdFindings(b *strings.Builder, rep *scanner.Report) {
	b.WriteString("### " + i18n.T("Findings") + "\n\n" + i18n.T("| Severity | Finding | Location | Rule |") + "\n| :--- | :--- | :--- | :--- |\n")
	for _, f := range rep.Findings {
		title := mdText(f.Title)
		if rep.BaselineApplied && f.New {
			title += " **(" + i18n.T("NEW") + ")**"
		}
		if f.NeedsReview() {
			title += " ⚠️ *" + i18n.T("VERIFY") + "*"
		}
		fmt.Fprintf(b, "| %s %s | %s | `%s` | `%s` |\n", severityEmoji[f.Severity], f.Severity.Label(), title, mdCode(f.Location()), f.RuleID)
	}
	if rep.ToVerify() > 0 {
		b.WriteString("\n> ⚠️ " + i18n.T(reviewNote) + "\n")
	}
	b.WriteString("\n")
	for _, f := range rep.Findings {
		fmt.Fprintf(b, "<details><summary>%s %s · <code>%s</code></summary>\n\n", severityEmoji[f.Severity], mdText(f.Title), mdText(f.Location()))
		if f.Evidence != "" {
			fmt.Fprintf(b, "%s\n\n", mdText(f.Evidence))
		}
		fmt.Fprintf(b, "**%s** %s\n\n", i18n.T("How to fix")+":", mdText(f.Remediation))
		if f.CheckSQL != "" {
			fmt.Fprintf(b, "%s\n\n```sql\n%s\n```\n\n", i18n.T("Check first: "), strings.ReplaceAll(f.CheckSQL, "```", ""))
		}
		if f.Fix != nil {
			fence := "```"
			for strings.Contains(f.Fix.SQL, fence) {
				fence += "`"
			}
			fmt.Fprintf(b, "%ssql\n%s\n%s\n\n", fence, f.Fix.SQL, fence)
			if f.Fix.RunnerNote != "" {
				fmt.Fprintf(b, "%s\n\n", f.Fix.RunnerNote)
			}
		}
		b.WriteString("</details>\n")
	}
	b.WriteString("\n")
}

// mdText escapes characters that would break a Markdown table or inject HTML.
func mdText(s string) string {
	return strings.NewReplacer("|", `\|`, "<", "&lt;", ">", "&gt;", "\n", " ").Replace(s)
}

// mdCode makes s safe inside a single-backtick code span within a table.
func mdCode(s string) string {
	return strings.NewReplacer("`", "'", "|", `\|`, "\n", " ").Replace(s)
}
