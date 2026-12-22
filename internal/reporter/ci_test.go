package reporter

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/Aycan214/stablgo/internal/scanner"
	"github.com/Aycan214/stablgo/internal/theme"
)

func ciReport() *scanner.Report {
	rule := scanner.Rule{ID: "lock.x", Title: "Index, built: slowly", Severity: scanner.SeverityHigh, Remediation: "Do it\nin two steps, 100% safe"}
	rep := &scanner.Report{}
	for i := range 13 {
		f := scanner.NewFinding(rule, "db/a,b.sql", 3+i, i+1, "SELECT "+strings.Repeat("1", i+1), "public.a", "evidence ::error::x")
		f.Fix = &scanner.Fix{SQL: "SELECT 1;"}
		rep.Findings = append(rep.Findings, f)
	}
	rep.Findings[1].Severity, rep.Findings[2].Confidence, rep.Findings[3].New = scanner.SeverityLow, scanner.ConfidenceReview, false
	return rep
}

func TestGitHubAnnotations(t *testing.T) {
	rep := ciReport()
	rep.BaselineApplied = true
	lines := strings.Split(strings.TrimSpace(string(RenderGitHub(rep))), "\n")
	want := "::error file=db/a%2Cb.sql,line=3,title=HIGH Index%2C built%3A slowly (lock.x)::evidence ::error::x%0ADo it%0Ain two steps, 100%25 safe%0A%0ASELECT 1;"
	if lines[0] != want {
		t.Errorf("got  %s\nwant %s", lines[0], want)
	}
	kinds := map[string]int{}
	for _, l := range lines {
		kinds[strings.FieldsFunc(l, func(r rune) bool { return r == ':' || r == ' ' })[0]]++
	}
	// 13 findings: one low, one to review, one known already.
	if kinds["error"] != 10 || kinds["warning"] != 1 || kinds["notice"] != 1 {
		t.Errorf("%v", kinds)
	}
	rep = ciReport()
	if out := string(RenderGitHub(rep)); strings.Count(out, "::error file") != 10 || !strings.Contains(out, "1 more finding(s)") {
		t.Errorf("GitHub shows ten at most, and the rest has to be mentioned:\n%s", out)
	}
}

func TestGitLab(t *testing.T) {
	data, err := RenderGitLab(ciReport())
	if err != nil {
		t.Fatal(err)
	}
	var out []struct {
		Description, Fingerprint, Severity string
		CheckName                          string `json:"check_name"`
		Location                           struct {
			Path  string
			Lines struct{ Begin int }
		}
	}
	if err := json.Unmarshal(data, &out); err != nil || len(out) != 13 || out[0].Severity != "critical" || out[1].Severity != "minor" || out[0].CheckName != "lock.x" || out[0].Location.Path != "db/a,b.sql" || out[0].Location.Lines.Begin != 3 || out[0].Fingerprint == "" {
		t.Errorf("%v %+v", err, out)
	}
	if data, _ := RenderGitLab(&scanner.Report{}); strings.TrimSpace(string(data)) != "[]" {
		t.Errorf("an empty report must be a list: %s", data)
	}
}

func TestDiff(t *testing.T) {
	var b strings.Builder
	RenderDiff(&b, theme.New(nil), "a.sql", "one\ntwo\nthree\nfour\nfive\nsix\nseven\n", "one\ntwo\n2.5\nthree\nfour\nfive\nsix\n7\x1b[2J PASSWORD 'hunter2'\n")
	got := b.String()
	for _, want := range []string{"+ 2.5", "- seven", "+ 7[2J PASSWORD '***'", "    two"} {
		if !strings.Contains(got, want) {
			t.Errorf("lacks %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "+ three") || strings.Contains(got, "hunter2") || strings.Contains(got, "\x1b[2J") {
		t.Error(got)
	}
}
