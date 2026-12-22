package rules

import (
	"slices"

	"github.com/Aycan214/stablgo/internal/i18n"
	"github.com/Aycan214/stablgo/internal/pgmodel"
	"github.com/Aycan214/stablgo/internal/scanner"
	"github.com/Aycan214/stablgo/internal/secrets"
	"github.com/Aycan214/stablgo/internal/trace"
)

// Observe compares the findings about the statement that was checked last with
// what a real server did, and adds what only the server knew.
func (f *File) Observe(findings []scanner.Finding, effects []pgmodel.Effect, server string, s trace.Statement) []scanner.Finding {
	f.findings = nil
	if s.Follows {
		return findings // the first failure is the one to look at
	}
	if s.Err != nil {
		answer := secrets.Redact(s.Err.Error())
		f.about(failsOnServer, "", s.Err.Code, i18n.Tf("PostgreSQL %s: %s", server, answer), func(x *scanner.Finding) {
			x.Confidence = scanner.ConfidenceConfirmed
			if s.Unsure {
				// Maybe only the empty test server lacks something.
				x.Confidence = scanner.ConfidenceReview
			}
		})
		return append(findings, f.findings...)
	}
	if !s.Ran {
		return findings
	}
	for _, l := range s.Locks {
		var expected pgmodel.Mode
		var rewrites bool
		for _, e := range effects {
			if e.Object == l.Object {
				expected, rewrites = max(expected, e.Lock), rewrites || e.Work == pgmodel.Rewrite
			}
		}
		for i := range findings {
			x := &findings[i]
			if x.Category != scanner.CategoryLock || x.Object != l.Object {
				continue
			}
			switch {
			case s.Watched || l.Mode < expected: // maybe held before, or not seen
			case rewrites && !l.Rewritten && slices.Contains(x.Hazards, "rewrite"):
				x.Confidence = scanner.ConfidenceReview
				x.Evidence = scanner.SanitizeEvidence(x.Evidence + "; " + i18n.Tf("PostgreSQL %s didn't rewrite the table", server))
			case x.Confidence == scanner.ConfidenceLikely:
				x.Confidence = scanner.ConfidenceConfirmed
			}
		}
		if l.Mode <= expected || !l.Mode.BlocksWrites() || !f.busy(l.Object) {
			continue
		}
		evidence := i18n.Tf("PostgreSQL %s took %s on %s", server, l.Mode, l.Object)
		switch {
		case l.Rewritten:
			evidence += i18n.T(" and rewrote the table")
		case l.Scanned:
			evidence += i18n.T(" and read all of it")
		}
		f.about(seenOnServer, l.Object, "", evidence, func(x *scanner.Finding) {
			x.Confidence = scanner.ConfidenceConfirmed
			if !l.Rewritten && !l.Scanned {
				x.Severity = scanner.SeverityMedium // short, but it can still queue
			}
		})
	}
	return append(findings, f.findings...)
}
