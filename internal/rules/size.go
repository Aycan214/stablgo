package rules

import (
	"fmt"
	"slices"
	"strings"

	"github.com/Aycan214/stablgo/internal/i18n"
	"github.com/Aycan214/stablgo/internal/scanner"
	"github.com/Aycan214/stablgo/internal/stats"
)

// SetStats tells the rules how big and busy the tables are.
func (f *File) SetStats(s *stats.Stats) { f.stats = s }

// growing holds the rules besides the scans, index builds and rewrites whose
// harm grows with the table.
var growing = map[string]bool{"lock.refresh-matview-not-concurrent": true, "data.unbounded-dml": true, "perf.large-backfill-in-migration": true, "perf.fk-without-index": true}

// fitToSize changes how serious a finding is by the size of its table, and
// adds the numbers. A missing lock_timeout never gets less serious: the lock
// queue behind it takes a site down on a tiny table as well.
func (f *File) fitToSize(x *scanner.Finding) {
	t, known := f.stats.Table(x.Object)
	if !known || x.Category != scanner.CategoryLock && x.Category != scanner.CategoryData && x.Category != scanner.CategoryPerf {
		return
	}
	size := t.Size()
	x.Table = &scanner.Table{Size: string(size)}
	text := i18n.Tf("marked %s in the config", i18n.T(string(size)))
	if t.Measured() {
		x.Table.Rows, x.Table.Bytes, x.Table.WritesPerSecond = t.Rows, t.Bytes, t.WritesPerSecond
		text = i18n.Tf("≈ %s rows, %s", stats.Rows(t.Rows), stats.Bytes(t.Bytes))
		if t.WritesPerSecond >= 1 && slices.Contains(x.Hazards, "blocks-writes") {
			text += i18n.Tf(", %s writes per second", stats.Rows(int64(t.WritesPerSecond+0.5)))
		}
	}
	x.Evidence = scanner.SanitizeEvidence(x.Evidence + " [" + text + "]")

	rewrites := slices.Contains(x.Hazards, "rewrite")
	if !rewrites && !growing[x.RuleID] && !slices.Contains(x.Hazards, "scan") && !slices.Contains(x.Hazards, "index-build") {
		return
	}
	switch size {
	case stats.Small:
		if t.Measured() && f.stats.LooksLikeDevelopment() {
			return
		}
		x.Severity = min(x.Severity, max(scanner.SeverityLow, x.Severity-2))
	case stats.Large:
		x.Severity = min(scanner.SeverityCritical, x.Severity+1)
	case stats.Huge:
		x.Severity = max(scanner.SeverityHigh, min(scanner.SeverityCritical, x.Severity+1))
		if rewrites {
			x.Severity = scanner.SeverityCritical
		}
	}
	// The open question was how many rows there are.
	if x.RuleID == largeBackfill.ID && size != stats.Small && size != stats.Medium {
		x.Confidence = scanner.ConfidenceLikely
	}
}

// lost says how many values go with a column, or rows with a table.
func (f *File) lost(table, column string) string {
	t, ok := f.stats.Table(table)
	if !ok || !t.Measured() {
		return ""
	}
	if column == "" {
		return " " + fmt.Sprintf("(≈ %s)", stats.Rows(t.Rows))
	}
	nulls, ok := t.NullFraction[column]
	if !ok {
		return ""
	}
	return i18n.Tf(" (≈ %s filled values)", stats.Rows(int64(float64(t.Rows)*(1-nulls))))
}

// sized applies fitToSize to everything a check found.
func (f *File) sized() []scanner.Finding {
	if f.stats != nil {
		for i := range f.findings {
			if f.findings[i].Object != "" && strings.Contains(f.findings[i].Object, ".") {
				f.fitToSize(&f.findings[i])
			}
		}
	}
	return f.findings
}
