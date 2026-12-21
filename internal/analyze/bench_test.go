package analyze

import (
	"context"
	"fmt"
	"testing"

	"github.com/Aycan214/stablgo/internal/sources"
)

// A thousand migrations have to be checked in well under two seconds.
//
// With -cpuprofile this sometimes crashes on Windows: Go's profiler can't read
// the stack while the parser's compiled WebAssembly runs. It never happens
// without the profiler, which stablgo itself doesn't use.
func BenchmarkThousandFiles(b *testing.B) {
	var set sources.Set
	for i := range 1000 {
		p := fmt.Sprintf("/m/%04d_t.sql", i+1)
		set.Files = append(set.Files, sources.File{Path: p[1:], Abs: p, Tool: "sql", SQL: fmt.Sprintf(
			"CREATE TABLE t%d (id bigint PRIMARY KEY, name text NOT NULL, up bigint REFERENCES t%d (id));\nCREATE INDEX i%d ON t%d (name);\nALTER TABLE t%d ADD COLUMN note text;\n", i, max(0, i-1), i, i, i)})
	}
	if _, err := Run(context.Background(), set, Options{}); err != nil { // start the parser
		b.Fatal(err)
	}
	b.ResetTimer()
	for b.Loop() {
		if _, err := Run(context.Background(), set, Options{}); err != nil {
			b.Fatal(err)
		}
	}
}
