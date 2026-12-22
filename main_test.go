package main

import (
	"encoding/json"
	"encoding/xml"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Aycan214/stablgo/internal/i18n"
	"github.com/Aycan214/stablgo/internal/scanner"
)

// quiet sends the report for people nowhere while a test runs.
func quiet(t *testing.T) {
	t.Helper()
	null, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	stdout, stderr := os.Stdout, os.Stderr
	os.Stdout, os.Stderr = null, null
	t.Cleanup(func() {
		os.Stdout, os.Stderr = stdout, stderr
		null.Close()
		_ = i18n.SetLang("en")
	})
	t.Setenv("GITHUB_STEP_SUMMARY", "")
	t.Setenv("STABLGO_LANG", "")
}

func TestExitCodes(t *testing.T) {
	quiet(t)
	empty := filepath.Join(t.TempDir(), "empty.sql")
	if err := os.WriteFile(empty, []byte("-- nothing here\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		args string
		want int
	}{
		{"testdata/migrations", exitOK},
		{"check testdata/migrations --fail-on low --min-coverage 100", exitOK},
		{"--fail-on low testdata/migrations", exitOK},
		{"testdata/locks --fail-on high", exitGateFailed},
		{"testdata/locks --fail-on high --skip lock", exitOK},
		{"testdata/locks --base no-such-branch", exitError},
		{"testdata/data --fail-on critical", exitGateFailed},
		{"testdata/data --fail-on critical --skip data", exitOK},
		{"testdata/broken", exitOK},
		{"testdata/broken --fail-on high", exitGateFailed},
		{"testdata/broken --fail-on critical", exitOK},
		{"testdata/broken --min-coverage 100%", exitGateFailed},
		{"testdata/broken --fail-on high --skip process.unanalyzable-statement,security", exitOK},
		{"testdata/goose --fail-on high --only process", exitGateFailed},
		{"testdata/goose --fail-on info --only design --skip design", exitError},
		{"testdata/migrations --fail-on low --enable design.prefer-text", exitOK},
		{"testdata/migrations --enable design.prefer-txt", exitError},
		{empty, exitError},
		{"testdata/missing", exitError},
		{"testdata/migrations testdata/broken", exitError},
		{"testdata/migrations --fail-on hihg", exitError},
		{"testdata/migrations --min-coverage 101", exitError},
		{"testdata/migrations --pg-version 11", exitError},
		{"testdata/migrations --output-format jsn", exitError},
		{"testdata/migrations --output-file x.json", exitError},
		{"testdata/migrations --no-such-flag", exitError},
		{"testdata/migrations --config missing.yml", exitError},
		{"--version", exitOK},
		{"-h", exitOK},
		{"rules", exitOK},
		{"rules process", exitOK},
		{"rules nope", exitError},
	} {
		if got := run(strings.Fields(tc.args)); got != tc.want {
			t.Errorf("stablgo %s: exit %d, want %d", tc.args, got, tc.want)
		}
	}
}

func TestReports(t *testing.T) {
	quiet(t)
	dir := t.TempDir()
	args := []string{"testdata/broken", "--fail-on", "high", "--output-format", "json,sarif,markdown,junit,html", "--output-dir", dir, "--badge", filepath.Join(dir, "badge.svg")}
	if got := run(args); got != exitGateFailed {
		t.Fatalf("exit %d", got)
	}
	read := func(name string) string {
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(data), "hunter2") {
			t.Errorf("%s contains the password from the migration", name)
		}
		return string(data)
	}

	var doc map[string]any
	if err := json.Unmarshal([]byte(read("stablgo-report.json")), &doc); err != nil {
		t.Fatal(err)
	}
	// The contract shared with vulngo and tensgo: one parser reads the reports
	// of every Larch tool.
	for _, key := range []string{"schema_version", "tool", "target", "started_at", "finished_at", "duration_ms", "interrupted", "baseline_applied", "summary", "readiness", "gate", "gates", "checks", "findings"} {
		if _, ok := doc[key]; !ok {
			t.Errorf("the JSON report has no %q", key)
		}
	}
	var finding map[string]any
	for _, f := range doc["findings"].([]any) {
		if f := f.(map[string]any); f["rule_id"] == "process.unanalyzable-statement" {
			finding = f
		}
	}
	for _, key := range []string{"rule_id", "check", "category", "title", "severity", "url", "line", "evidence", "description", "remediation", "references", "fingerprint", "new", "confidence"} {
		if _, ok := finding[key]; !ok {
			t.Errorf("a finding has no %q", key)
		}
	}
	if finding["url"] != "testdata/broken/003_broken.sql" || finding["line"] != 3.0 {
		t.Errorf("finding at %v:%v", finding["url"], finding["line"])
	}

	var sarif struct {
		Runs []struct {
			Results []struct {
				RuleID    string
				Locations []struct {
					PhysicalLocation struct {
						ArtifactLocation struct{ URI string }
						Region           struct{ StartLine int }
					}
				}
			}
		}
	}
	if err := json.Unmarshal([]byte(read("stablgo-report.sarif")), &sarif); err != nil {
		t.Fatal(err)
	}
	last := sarif.Runs[0].Results[len(sarif.Runs[0].Results)-1]
	if loc := last.Locations[0].PhysicalLocation; loc.ArtifactLocation.URI != "testdata/broken/003_broken.sql" || loc.Region.StartLine != 3 {
		t.Errorf("SARIF location %+v", loc)
	}

	var junit struct {
		Failures int `xml:"failures,attr"`
		Suites   []struct {
			Cases []struct {
				Name string `xml:"name,attr"`
			} `xml:"testcase"`
		} `xml:"testsuite"`
	}
	if err := xml.Unmarshal([]byte(read("stablgo-junit.xml")), &junit); err != nil || junit.Failures != 2 || len(junit.Suites[0].Cases) != 7 {
		t.Errorf("JUnit: err=%v %+v", err, junit)
	}
	if md := read("stablgo-report.md"); !strings.Contains(md, "❌") || !strings.Contains(md, "003_broken.sql:3") {
		t.Errorf("Markdown:\n%s", md)
	}
	if html := read("stablgo-report.html"); !strings.Contains(html, "process.unanalyzable-statement") || !strings.Contains(html, "script-src 'sha256-") {
		t.Error("the HTML report is missing its finding or its CSP")
	}
	if !strings.Contains(read("badge.svg"), "incomplete") {
		t.Error("the badge of an incomplete run must say so")
	}

	// A Turkish report has no English left in it, apart from the SQL.
	tr := filepath.Join(dir, "tr.html")
	run([]string{"testdata/broken", "--lang", "tr", "--html", tr})
	for _, english := range []string{"Locking &", "Data safety", "could not", "Deploy readiness", "How to fix"} {
		if strings.Contains(read("tr.html"), english) {
			t.Errorf("the Turkish report still says %q", english)
		}
	}
	_ = i18n.SetLang("en")

	// Running again with the report as baseline: known, so the gate passes.
	if got := run([]string{"testdata/broken", "--fail-on", "high", "--baseline", filepath.Join(dir, "stablgo-report.json")}); got != exitOK {
		t.Errorf("with a baseline: exit %d", got)
	}
}

func TestConfigFile(t *testing.T) {
	quiet(t)
	t.Chdir(t.TempDir())
	write := func(name, text string) {
		if err := os.WriteFile(name, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("m.sql", "SELECT 1;\nSELEKT 2;\n")
	write(".stablgo.yml", "migrations: m.sql\npg-version: 16\nfail-on: high # gate\n")
	if got := run([]string{"check"}); got != exitGateFailed {
		t.Errorf("the config's path and gate were not used: exit %d", got)
	}
	if got := run([]string{"--fail-on", "critical"}); got != exitOK {
		t.Errorf("the command line must win over the config: exit %d", got)
	}
	write(".stablgo.yml", "migrations: m.sql\nfail-on: high\nignore:\n  - rule: process.unanalyzable-statement\n    url: \"*.sql\"\n    reason: checked by hand\n")
	if got := run([]string{"check"}); got != exitOK {
		t.Errorf("the ignore entry was not used: exit %d", got)
	}
	write(".stablgo.yml", "fail-onn: high\n")
	if got := run([]string{"m.sql"}); got != exitError {
		t.Errorf("a typo in the config was accepted: exit %d", got)
	}
}

// The project's own rules are gated, accepted and turned off like any other, and
// a setting that is asked for has to be there before the first lock.
func TestOwnRulesAndSettings(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	config := `own-rules:
  - id: no-truncate
    match: ^truncate
    message: Ask the data team before a table is emptied
    severity: high
require-settings: [application_name, idle_in_transaction_session_timeout]
fail-on: high
`
	os.Mkdir("m", 0o755)
	os.WriteFile("m/1.sql", []byte("CREATE TABLE t (id bigint PRIMARY KEY);\n"), 0o644)
	check := func(sql, config string) []string {
		t.Helper()
		os.WriteFile("m/2.sql", []byte(sql), 0o644)
		os.WriteFile(".stablgo.yml", []byte(config), 0o644)
		run([]string{"m", "--no-tui", "--output-format", "json", "--output-file", "r.json"})
		var rep scanner.Report
		data, _ := os.ReadFile("r.json")
		if err := json.Unmarshal(data, &rep); err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, f := range rep.Findings {
			if strings.HasPrefix(f.RuleID, "own.") || f.RuleID == "process.missing-setting" {
				out = append(out, f.RuleID+": "+f.Evidence)
			}
		}
		return out
	}
	set := "SET application_name = 'deploy'; SELECT set_config('idle_in_transaction_session_timeout', '10s', false);\n"
	for _, c := range []struct {
		sql, config string
		want        []string
	}{
		{"-- all of it\n  TRUNCATE  t;", config, []string{"own.no-truncate: TRUNCATE", "process.missing-setting: not set before this statement: application_name, idle_in_transaction_session_timeout"}},
		{set + "TRUNCATE t;", config, []string{"own.no-truncate: TRUNCATE"}},
		{set + "-- stablgo:ignore own.no-truncate reason=\"it is empty\"\nTRUNCATE t;", config, nil},
		{set + "TRUNCATE t;", config + "skip: [own.no-truncate]\n", nil},
		{"SET application_name = 'deploy';\nALTER TABLE t ADD COLUMN a int;", config, []string{"process.missing-setting: not set before this statement: idle_in_transaction_session_timeout"}},
		{"CREATE TABLE u (id bigint PRIMARY KEY);", config, nil},
		{"TRUNCATE t;", "fail-on: high\n", nil},
	} {
		if got := check(c.sql, c.config); !slices.Equal(got, c.want) {
			t.Errorf("%s\n  got  %q\n  want %q", c.sql, got, c.want)
		}
	}
}

func TestParseConfigErrors(t *testing.T) {
	for _, text := range []string{"skip: [design\n  x", "\tfail-on: high", "ignore:\n  - rule: a.b", "ignore:\n  - rule: a.b\n    reason: x\n    until: soon", "fail-on:", "tables:\n  a: 1",
		"own-rules:\n  - id: a\n    message: b", "own-rules:\n  - id: a\n    match: '('\n    message: b", "own-rules:\n  - id: a\n    match: x*\n    message: b",
		"own-rules:\n  - id: a\n    match: x\n    message: b\n    reason: c", "own-rules:\n  - id: a\n    match: x\n    message: b\n  - id: own.a\n    match: y\n    message: b"} {
		if _, err := parseConfig([]byte(text)); err == nil {
			t.Errorf("accepted:\n%s", text)
		}
	}
	cfg, err := parseConfig([]byte("\r\nonly: [lock, 'data']\r\nskip:\r\n  - design\r\n"))
	if err != nil || !slices.Equal(cfg.lists["only"], []string{"lock", "data"}) || !slices.Equal(cfg.lists["skip"], []string{"design"}) {
		t.Errorf("cfg=%+v err=%v", cfg, err)
	}
}
