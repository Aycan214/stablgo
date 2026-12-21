package scanner

import (
	"testing"
	"time"
)

func report(findings ...Finding) *Report {
	r := &Report{Coverage: Coverage{Files: 1, Statements: 4, Analyzed: 4}, Findings: findings}
	for _, c := range AllCategories {
		r.Checks = append(r.Checks, CheckResult{ID: string(c), Category: c, Status: StatusOK})
	}
	return r
}

func finding(sev Severity, cat Category, conf Confidence, sql string) Finding {
	f := NewFinding(Rule{ID: string(cat) + ".x", Category: cat, Severity: sev}, "a.sql", 1, 1, sql, "", sql)
	f.Confidence = conf
	return f
}

func TestReadiness(t *testing.T) {
	critical := finding(SeverityCritical, CategoryDesign, ConfidenceConfirmed, "a")
	high := finding(SeverityHigh, CategoryDesign, ConfidenceConfirmed, "b")
	review := finding(SeverityCritical, CategoryDesign, ConfidenceReview, "c")
	for name, tc := range map[string]struct {
		rep     *Report
		change  func(*Report)
		verdict Verdict
		score   int
	}{
		"clean":           {rep: report(), verdict: VerdictReady, score: 100},
		"critical caps":   {rep: report(critical), verdict: VerdictNotReady, score: 39},
		"high caps":       {rep: report(high), verdict: VerdictNeedsWork, score: 69},
		"review is half":  {rep: report(review), verdict: VerdictReady, score: 99},
		"not analyzed":    {rep: report(), change: func(r *Report) { r.Coverage.Unanalyzable = []Unanalyzable{{}} }, verdict: VerdictIncomplete, score: 100},
		"nothing to read": {rep: report(), change: func(r *Report) { r.Coverage = Coverage{} }, verdict: VerdictIncomplete, score: 0},
		"interrupted":     {rep: report(), change: func(r *Report) { r.Interrupted = true }, verdict: VerdictIncomplete, score: 100},
		"check missing":   {rep: report(), change: func(r *Report) { r.Checks[0].Status = StatusSkipped }, verdict: VerdictIncomplete, score: 100},
		"check failed":    {rep: report(), change: func(r *Report) { r.Checks[0].Status = StatusError }, verdict: VerdictIncomplete, score: 100},
	} {
		if tc.change != nil {
			tc.change(tc.rep)
		}
		if got := ComputeReadiness(tc.rep); got.Verdict != tc.verdict || got.Score != tc.score {
			t.Errorf("%s: %d %s, want %d %s", name, got.Score, got.Verdict, tc.score, tc.verdict)
		}
	}
}

func TestGate(t *testing.T) {
	high := finding(SeverityHigh, CategoryLock, ConfidenceConfirmed, "a")
	review := finding(SeverityHigh, CategoryLock, ConfidenceReview, "b")
	if g := EvaluateGate(report(high, review), true, SeverityHigh); g.Passed || g.Blocking != 1 || g.Review != 1 {
		t.Errorf("%+v", g)
	}
	if g := EvaluateGate(report(high), true, SeverityCritical); !g.Passed {
		t.Errorf("%+v", g)
	}
	r := report()
	r.Checks[0].Status = StatusError
	if g := EvaluateGate(r, true, SeverityHigh); g.Passed {
		t.Error("the gate passed although a check failed to run")
	}
	r = report()
	r.Coverage.Statements, r.Coverage.Analyzed = 1000, 999
	if l := MinCoverage(r, 100); l.Passed || l.Actual != "99%" {
		t.Errorf("999 of 1000 counted as full coverage: %+v", l)
	}
	if (Gates{Severity: GateResult{Passed: true}, Limits: []Limit{{Passed: false}}}).Passed() {
		t.Error("a failed limit was ignored")
	}
}

// A baseline that knows a statement once must not hide a second copy of it.
func TestBaselineSeesRepeatedStatements(t *testing.T) {
	a := finding(SeverityHigh, CategoryData, ConfidenceConfirmed, "DROP TABLE t")
	first := report(a)
	first.Finish()
	known := map[string]bool{first.Findings[0].Fingerprint: true}

	moved := a
	moved.URL, moved.Line = "b.sql", 9
	second := report(a, moved)
	second.Finish()
	second.ApplyBaseline(known)
	if second.NewCount() != 1 {
		t.Errorf("%d new findings, want 1", second.NewCount())
	}
	reformatted := report(finding(SeverityHigh, CategoryData, ConfidenceConfirmed, "DROP\n  TABLE t"))
	reformatted.Finish()
	reformatted.ApplyBaseline(known)
	if reformatted.NewCount() != 0 {
		t.Error("reformatting a statement changed its fingerprint")
	}
}

func TestSuppressions(t *testing.T) {
	now := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	r := report(finding(SeverityHigh, CategoryLock, ConfidenceConfirmed, "a"), finding(SeverityHigh, CategoryData, ConfidenceConfirmed, "b"))
	r.Finish()
	expired := r.ApplySuppressions([]Suppression{
		{Rule: "lock.*", URL: "*.sql"},
		{Rule: "data.x", Until: now.Add(-time.Hour)},
	}, now)
	if len(expired) != 1 || len(r.Findings) != 1 || r.Findings[0].RuleID != "data.x" || len(r.Accepted) != 1 || r.Checks[0].Findings != 0 {
		t.Errorf("expired=%v findings=%v accepted=%v", expired, r.Findings, r.Accepted)
	}
}

func TestSanitizeEvidence(t *testing.T) {
	if got := SanitizeEvidence("a\x1b[31m\n b\u202e"); got != "a[31m b" {
		t.Errorf("%q", got)
	}
}
