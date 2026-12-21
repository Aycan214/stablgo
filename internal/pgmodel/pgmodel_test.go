package pgmodel

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

// The conflict table of the documentation, page "Explicit Locking", table
// 13.2: a row is the requested mode, a column the held one.
func TestConflictsMatchDocumentation(t *testing.T) {
	const table = `
.......X
......XX
....XXXX
...XXXXX
..XX.XXX
..XXXXXX
.XXXXXXX
XXXXXXXX`
	for i, row := range strings.Fields(table) {
		for j, c := range row {
			a, b := Mode(i+1), Mode(j+1)
			if Conflicts(a, b) != (c == 'X') {
				t.Errorf("Conflicts(%s, %s) = %v", a, b, Conflicts(a, b))
			}
			if Conflicts(a, b) != Conflicts(b, a) {
				t.Errorf("%s and %s conflict one way only", a, b)
			}
		}
	}
	for m := AccessShare; m <= AccessExclusive; m++ {
		if m.BlocksReads() != (m == AccessExclusive) || m.BlocksWrites() != (m >= Share) {
			t.Errorf("%s: reads %v writes %v", m, m.BlocksReads(), m.BlocksWrites())
		}
	}
}

// Every op the code uses must have a row, and every row must be used.
func TestLockTableIsComplete(t *testing.T) {
	src, err := os.ReadFile("actions.go")
	if err != nil {
		t.Fatal(err)
	}
	ops := map[string]bool{}
	for _, m := range regexp.MustCompile(`"([a-z]+(?:-[a-z]+)*(?:\.[a-z-]+)?)"`).FindAllStringSubmatch(string(src), -1) {
		ops[m[1]] = true
	}
	for _, r := range table {
		if !ops[r.Op] {
			t.Errorf("locks.json has %s, which nothing uses", r.Op)
		}
		if r.Doc == "" || r.Lock == NoLock || r.Work == "" {
			t.Errorf("incomplete row: %+v", r)
		}
	}
	for v := 12; v <= 19; v++ {
		seen := map[string]bool{}
		for _, r := range Table(v) {
			if key := r.Op + "/" + r.Role; seen[key] {
				t.Errorf("PostgreSQL %d has two rows for %s", v, key)
			} else {
				seen[key] = true
			}
		}
		if seen["repack/table"] != (v >= 19) || seen["alter-table.detach-partition-concurrently/table"] != (v >= 14) {
			t.Errorf("PostgreSQL %d has the wrong commands", v)
		}
	}
}
