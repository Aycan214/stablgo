package reporter

import (
	"fmt"
	"io"
	"strings"

	"github.com/Aycan214/stablgo/internal/i18n"
	"github.com/Aycan214/stablgo/internal/scanner"
	"github.com/Aycan214/stablgo/internal/secrets"
	"github.com/Aycan214/stablgo/internal/theme"
)

// RenderDiff shows how a file changes. old is "" for a new file.
func RenderDiff(w io.Writer, st theme.Styles, path, old, content string) {
	head := path
	if old == "" {
		head += "  " + i18n.T("(new file)")
	}
	fmt.Fprintln(w, st.Title.Render(head))
	print := func(mark byte, line string) {
		text := fmt.Sprintf("  %c %s", mark, clean(line))
		switch mark {
		case '+':
			text = st.Success.Render(text)
		case '-':
			text = st.Error.Render(text)
		}
		fmt.Fprintln(w, text)
	}
	// Whole texts are masked, because a credential can span lines.
	changes := diffLines(lines(secrets.Redact(old)), lines(secrets.Redact(content)))
	const context = 2
	last := -1
	for i, c := range changes {
		near := c.mark != ' '
		for j := max(0, i-context); j <= min(len(changes)-1, i+context); j++ {
			near = near || changes[j].mark != ' '
		}
		if !near {
			continue
		}
		if last >= 0 && last != i-1 {
			fmt.Fprintln(w, st.Muted.Render("    …"))
		}
		print(c.mark, c.text)
		last = i
	}
	fmt.Fprintln(w)
}

func clean(line string) string {
	return strings.Map(func(r rune) rune {
		if r == '\t' {
			return ' '
		}
		if r < ' ' || r == 0x7f {
			return -1 // escape sequences could rewrite the terminal
		}
		return r
	}, line)
}

func lines(s string) []string {
	if s == "" {
		return nil
	}
	return strings.Split(strings.TrimSuffix(strings.ReplaceAll(s, "\r\n", "\n"), "\n"), "\n")
}

type diffLine struct {
	mark byte // ' ', '-' or '+'
	text string
}

// diffLines compares line by line: what both ends share, and the longest
// common part in between.
func diffLines(a, b []string) []diffLine {
	var head, tail []diffLine
	for len(a) > 0 && len(b) > 0 && a[0] == b[0] {
		head, a, b = append(head, diffLine{' ', a[0]}), a[1:], b[1:]
	}
	for len(a) > 0 && len(b) > 0 && a[len(a)-1] == b[len(b)-1] {
		tail, a, b = append(tail, diffLine{' ', a[len(a)-1]}), a[:len(a)-1], b[:len(b)-1]
	}
	out := head
	if len(a)*len(b) <= 4_000_000 {
		common := make([][]int, len(a)+1)
		for i := range common {
			common[i] = make([]int, len(b)+1)
		}
		for i := len(a) - 1; i >= 0; i-- {
			for j := len(b) - 1; j >= 0; j-- {
				if a[i] == b[j] {
					common[i][j] = common[i+1][j+1] + 1
				} else {
					common[i][j] = max(common[i+1][j], common[i][j+1])
				}
			}
		}
		i, j := 0, 0
		for i < len(a) && j < len(b) {
			switch {
			case a[i] == b[j]:
				out = append(out, diffLine{' ', a[i]})
				i, j = i+1, j+1
			case common[i+1][j] >= common[i][j+1]:
				out = append(out, diffLine{'-', a[i]})
				i++
			default:
				out = append(out, diffLine{'+', b[j]})
				j++
			}
		}
		a, b = a[i:], b[j:]
	}
	for _, l := range a {
		out = append(out, diffLine{'-', l})
	}
	for _, l := range b {
		out = append(out, diffLine{'+', l})
	}
	for i := len(tail) - 1; i >= 0; i-- {
		out = append(out, tail[i])
	}
	return out
}

// RenderGitHub writes workflow commands, which GitHub shows next to the lines
// of the pull request. It shows at most ten of each kind per step.
func RenderGitHub(rep *scanner.Report) []byte {
	const most = 10
	var b strings.Builder
	shown, hidden := map[string]int{}, 0
	for _, f := range rep.Findings { // the worst first
		kind := "notice"
		switch {
		case f.Severity >= scanner.SeverityHigh && !f.NeedsReview():
			kind = "error"
		case f.Severity >= scanner.SeverityMedium:
			kind = "warning"
		}
		if rep.BaselineApplied && !f.New {
			continue
		}
		if shown[kind]++; shown[kind] > most {
			hidden++
			continue
		}
		text := f.Evidence + "\n" + f.Remediation
		if f.Fix != nil {
			text += "\n\n" + f.Fix.SQL
			if f.Fix.RunnerNote != "" {
				text += "\n" + f.Fix.RunnerNote
			}
		}
		fmt.Fprintf(&b, "::%s file=%s,line=%d,title=%s::%s\n", kind, property(f.URL), max(1, f.Line), property(f.Severity.Label()+" "+f.Title+" ("+f.RuleID+")"), message(text))
	}
	if hidden > 0 {
		fmt.Fprintf(&b, "::notice::%s\n", message(i18n.Tf("%d more finding(s) are in the report", hidden)))
	}
	return []byte(b.String())
}

func message(s string) string {
	return strings.NewReplacer("%", "%25", "\r", "%0D", "\n", "%0A").Replace(s)
}

func property(s string) string {
	return strings.NewReplacer(":", "%3A", ",", "%2C").Replace(message(s))
}
