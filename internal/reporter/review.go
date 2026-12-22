package reporter

import (
	"crypto/sha256"
	"fmt"
	"slices"
	"strings"

	"github.com/Aycan214/stablgo/internal/i18n"
	"github.com/Aycan214/stablgo/internal/scanner"
	"github.com/Aycan214/stablgo/internal/secrets"
)

// ReviewComment is a comment on lines of a pull request, in the form that
// GitHub's API takes.
type ReviewComment struct {
	Path      string `json:"path"`
	StartLine int    `json:"start_line,omitempty"` // only if it isn't Line
	StartSide string `json:"start_side,omitempty"`
	Line      int    `json:"line"`
	Side      string `json:"side"`
	Body      string `json:"body"`
}

// NewFile is a migration that a fix adds.
type NewFile struct{ Path, Content string }

// hunk is a run of changed lines: from..to of the old text, 1-based and
// inclusive, become text.
type hunk struct {
	from, to int
	text     []string
}

// hunks groups the changes of a file. A suggestion replaces lines, so new lines
// come together with one that is there already.
func hunks(old, content string) []hunk {
	var out []hunk
	before := lines(old)
	changes := diffLines(before, lines(content))
	at := 1 // the next old line
	for i := 0; i < len(changes); {
		if changes[i].mark == ' ' {
			i, at = i+1, at+1
			continue
		}
		h := hunk{from: at}
		for ; i < len(changes) && changes[i].mark != ' '; i++ {
			if changes[i].mark == '-' {
				at++
			} else {
				h.text = append(h.text, changes[i].text)
			}
		}
		h.to = at - 1
		if h.to < h.from { // only new lines
			switch {
			case at <= len(before):
				h.to, h.text = at, append(h.text, before[at-1])
				i, at = i+1, at+1
			case at > 1:
				h.from, h.to, h.text = at-1, at-1, append([]string{before[at-2]}, h.text...)
			default:
				continue // the file was empty
			}
		}
		if n := len(out); n > 0 && out[n-1].to >= h.from {
			// Two comments can't replace the same line.
			out[n-1].to, out[n-1].text = h.to, append(out[n-1].text, h.text[1:]...)
			continue
		}
		out = append(out, h)
	}
	return out
}

// Review writes the changes to one migration as comments on a pull request.
// If the fix stays inside the file, each can be accepted with a click. If it
// moves something to a new migration, accepting only a part would lose that
// step, so the comment shows the whole change and how to apply it.
func Review(path, old, content string, fixed []scanner.Finding, created []NewFile, command string) []ReviewComment {
	changed := hunks(old, content)
	if len(changed) == 0 || secrets.Redact(old) != old || secrets.Redact(content) != content {
		return nil // nothing to say, or a password to repeat
	}
	comment := func(h hunk, body string) ReviewComment {
		c := ReviewComment{Path: path, Line: h.to, Side: "RIGHT", Body: body}
		if h.from != h.to {
			c.StartLine, c.StartSide = h.from, "RIGHT"
		}
		c.Body += fmt.Sprintf("\n\n<!-- stablgo-fix:%x -->", sha256.Sum256([]byte(path+"\x00"+body)))
		return c
	}
	if len(created) > 0 {
		var b strings.Builder
		b.WriteString(headings(fixed))
		b.WriteString(i18n.T("The safe version needs a migration of its own:") + "\n\n")
		b.WriteString(fence("diff", "--- "+path+"\n"+unified(old, content)))
		for _, f := range created {
			b.WriteString("\n" + i18n.Tf("New file `%s`:", f.Path) + "\n\n" + fence("sql", strings.TrimRight(f.Content, "\n")))
		}
		b.WriteString("\n" + i18n.T("To write both into your branch:") + "\n\n" + fence("sh", command))
		return []ReviewComment{comment(changed[0], b.String())}
	}
	about := make([][]scanner.Finding, len(changed))
	for _, f := range fixed {
		best, distance := 0, -1
		for i, h := range changed {
			d := max(h.from-f.Line, f.Line-h.to, 0)
			if distance < 0 || d < distance {
				best, distance = i, d
			}
		}
		about[best] = append(about[best], f)
	}
	var out []ReviewComment
	for i, h := range changed {
		text := headings(about[i])
		if len(changed) > 1 {
			text += i18n.Tf("Part %d of %d. Accept all of them together.", i+1, len(changed)) + "\n\n"
		}
		out = append(out, comment(h, text+fence("suggestion", strings.Join(h.text, "\n"))))
	}
	return out
}

func headings(findings []scanner.Finding) string {
	var b strings.Builder
	var seen []string
	for _, f := range findings {
		if slices.Contains(seen, f.RuleID) {
			continue
		}
		seen = append(seen, f.RuleID)
		fmt.Fprintf(&b, "**%s** (`%s`)\n%s\n\n", mdText(f.Title), f.RuleID, mdText(f.Evidence))
	}
	return b.String()
}

// unified is the changed lines with two lines around them.
func unified(old, content string) string {
	var b strings.Builder
	changes := diffLines(lines(old), lines(content))
	last := -1
	for i, c := range changes {
		if !slices.ContainsFunc(changes[max(0, i-2):min(len(changes), i+3)], func(d diffLine) bool { return d.mark != ' ' }) {
			continue
		}
		if last >= 0 && last != i-1 {
			b.WriteString("@@\n")
		}
		fmt.Fprintf(&b, "%c%s\n", c.mark, c.text)
		last = i
	}
	return strings.TrimSuffix(b.String(), "\n")
}

// fence writes a code block that the text can't end early.
func fence(language, text string) string {
	marks := "```"
	for strings.Contains(text, marks) {
		marks += "`"
	}
	return marks + language + "\n" + text + "\n" + marks + "\n"
}
