package analyze

import (
	"context"
	"strings"
	"testing"

	"github.com/Aycan214/stablgo/internal/scanner"
	"github.com/Aycan214/stablgo/internal/sources"
)

func runSQL(t *testing.T, sql string, opts Options) *scanner.Report {
	t.Helper()
	rep, err := Run(context.Background(), sources.Set{Files: []sources.File{{Path: "m/1.sql", Tool: "sql", SQL: sql}}}, opts)
	if err != nil {
		t.Fatal(err)
	}
	return rep
}

func TestUnanalyzableIsReported(t *testing.T) {
	rep := runSQL(t, "SELECT 1;\nALTER TABLE t ADD KOLUMN x int;", Options{})
	if rep.Coverage.Statements != 2 || rep.Coverage.Analyzed != 1 || len(rep.Coverage.Unanalyzable) != 1 {
		t.Fatalf("coverage = %+v", rep.Coverage)
	}
	if len(rep.Findings) != 1 || rep.Findings[0].Line != 2 || rep.Findings[0].Statement != 2 || rep.Findings[0].NeedsReview() {
		t.Fatalf("findings = %+v", rep.Findings)
	}
	// Turning the rule off hides the finding, never the gap itself.
	rep = runSQL(t, "ALTER TABLE t ADD KOLUMN x int;", Options{Skip: []string{"process.unanalyzable-statement"}})
	if len(rep.Findings) != 0 || len(rep.Coverage.Unanalyzable) != 1 || scanner.ComputeReadiness(rep).Verdict != scanner.VerdictIncomplete {
		t.Errorf("skipping the rule hid the gap: %+v", rep.Coverage)
	}
}

// Every category has rules, so a clean migration can be "ready".
func TestEveryCategoryHasRules(t *testing.T) {
	built := map[scanner.Category]bool{}
	for _, r := range Rules() {
		built[r.Category] = true
		if !strings.HasPrefix(r.ID, string(r.Category)+".") || r.Title == "" || r.Description == "" || r.Remediation == "" || len(r.References) == 0 {
			t.Errorf("rule %s is incomplete", r.ID)
		}
	}
	for _, c := range scanner.AllCategories {
		if !built[c] {
			t.Errorf("no rules for %s", c)
		}
	}
	if v := scanner.ComputeReadiness(runSQL(t, "SELECT 1", Options{})).Verdict; v != scanner.VerdictReady {
		t.Errorf("verdict %s for a harmless file", v)
	}
}

func TestInterrupted(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	rep, err := Run(ctx, sources.Set{Files: []sources.File{{Path: "1.sql", SQL: "SELECT 1"}}}, Options{})
	if err != nil || !rep.Interrupted {
		t.Errorf("err=%v interrupted=%v", err, rep.Interrupted)
	}
}

func TestSelect(t *testing.T) {
	if _, err := Select([]string{"lokc"}, nil, nil); err == nil {
		t.Error("a typo in --only was accepted")
	}
	if _, err := Select([]string{"lock"}, []string{"lock"}, nil); err == nil {
		t.Error("an empty selection was accepted")
	}
	if sel, err := Select([]string{"process.unanalyzable-statement"}, nil, nil); err != nil || len(sel.categories) != 1 {
		t.Errorf("sel=%+v err=%v", sel, err)
	}
}

// Neither the text nor its fingerprint may give a password away.
func TestReportHidesPasswords(t *testing.T) {
	rep := runSQL(t, "ALTER ROLE a PASWORD PASSWORD 's3cr''et' x", Options{})
	for _, s := range []string{rep.Findings[0].Evidence, rep.Coverage.Unanalyzable[0].Reason, rep.Migrations[0].Statements[0].SQL} {
		if strings.Contains(s, "s3cr") {
			t.Errorf("leaked: %s", s)
		}
	}
	other := runSQL(t, "ALTER ROLE a PASWORD PASSWORD 'other' x", Options{})
	if rep.Findings[0].Fingerprint != other.Findings[0].Fingerprint {
		t.Error("the fingerprint depends on the password, so a report lets others test guesses")
	}
}

func TestParsePostgres(t *testing.T) {
	for raw, want := range map[string]string{"16": "16", " 16.4 ": "16", "19": "19", "9.6": "", "20": "", "x": "", "": ""} {
		if got, err := ParsePostgres(raw); got != want || (err == nil) != (want != "") {
			t.Errorf("ParsePostgres(%q) = %q, %v", raw, got, err)
		}
	}
}
