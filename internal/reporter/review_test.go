package reporter

import (
	"math/rand"
	"slices"
	"strings"
	"testing"

	"github.com/Aycan214/stablgo/internal/scanner"
)

// Accepting every suggestion must give the file that the fixer wrote.
func TestHunksMakeTheNewFile(t *testing.T) {
	check := func(old, content []string) {
		t.Helper()
		got := slices.Clone(old)
		all := hunks(strings.Join(old, "\n")+"\n", strings.Join(content, "\n")+"\n")
		for i, h := range slices.Backward(all) {
			if h.from < 1 || h.to > len(old) || h.from > h.to || i > 0 && all[i-1].to >= h.from {
				t.Fatalf("%q → %q: bad place %+v", old, content, all)
			}
			got = slices.Concat(got[:h.from-1], h.text, got[h.to:])
		}
		if !slices.Equal(got, content) {
			t.Fatalf("%q → %q: got %q from %+v", old, content, got, all)
		}
	}
	check([]string{"a"}, []string{"x", "a"})
	check([]string{"a"}, []string{"a", "x"})
	check([]string{"a", "b"}, []string{"x", "a", "y", "b", "z"})
	check([]string{"a", "b"}, []string{"b"})
	r := rand.New(rand.NewSource(1))
	random := func() []string {
		out := make([]string, 1+r.Intn(7))
		for i := range out {
			out[i] = string(rune('a' + r.Intn(4)))
		}
		return out
	}
	for range 20_000 {
		check(random(), random())
	}
}

func TestReview(t *testing.T) {
	finding := func(line int, id string) scanner.Finding {
		return scanner.NewFinding(scanner.Rule{ID: id, Title: "Title of " + id, Severity: scanner.SeverityHigh}, "a.sql", line, 1, "", "", "evidence")
	}
	old := "-- one\nALTER a;\nSELECT 1;\nSELECT 2;\nALTER b;\n"
	in := Review("a.sql", old, "-- one\nSET x;\nALTER a;\nSELECT 1;\nSELECT 2;\nALTER c;\n", []scanner.Finding{finding(2, "lock.first"), finding(5, "lock.second")}, nil, "")
	if len(in) != 2 || in[0].Line != 2 || in[1].Line != 5 || in[0].StartLine != 0 {
		t.Fatalf("%+v", in)
	}
	if !strings.Contains(in[0].Body, "```suggestion\nSET x;\nALTER a;\n```") || !strings.Contains(in[0].Body, "lock.first") || strings.Contains(in[0].Body, "lock.second") || !strings.Contains(in[1].Body, "lock.second") {
		t.Errorf("%s\n%s", in[0].Body, in[1].Body)
	}
	// A click must not take the index out of one file without adding it to
	// another.
	moved := Review("a.sql", old, "-- one\nSELECT 1;\nSELECT 2;\nALTER b;\n", []scanner.Finding{finding(2, "lock.first")}, []NewFile{{"b.sql", "ALTER a;\n"}}, "stablgo fix a.sql")
	if len(moved) != 1 || strings.Contains(moved[0].Body, "```suggestion") || !strings.Contains(moved[0].Body, "b.sql") || !strings.Contains(moved[0].Body, "stablgo fix a.sql") {
		t.Errorf("%+v", moved)
	}
	if again := Review("a.sql", old, "-- one\nSELECT 1;\nSELECT 2;\nALTER b;\n", []scanner.Finding{finding(2, "lock.first")}, []NewFile{{"b.sql", "ALTER a;\n"}}, "stablgo fix a.sql"); again[0].Body != moved[0].Body {
		t.Error("the mark changes from run to run")
	}
	if secret := Review("a.sql", "CREATE ROLE a PASSWORD 'hunter2';\n", "SET x;\nCREATE ROLE a PASSWORD 'hunter2';\n", nil, nil, ""); secret != nil {
		t.Errorf("a password is repeated: %+v", secret)
	}
	if fence("sql", "a ``` b") != "````sql\na ``` b\n````\n" {
		t.Error("the text ends the code block")
	}
}
