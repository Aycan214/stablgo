package rules

import (
	"regexp"
	"slices"
	"strings"

	"github.com/Aycan214/stablgo/internal/i18n"
	"github.com/Aycan214/stablgo/internal/pgmodel"
	"github.com/Aycan214/stablgo/internal/scanner"
	"github.com/Aycan214/stablgo/internal/secrets"
	"github.com/Aycan214/stablgo/internal/sqlparse"
)

// Own is a rule that a project writes into its config: a pattern that no
// statement may match. It is data, not code, so a pull request that changes the
// config can't run anything.
type Own struct {
	scanner.Rule
	Match *regexp.Regexp
}

// OwnPrefix starts the ID of every such rule.
const OwnPrefix = "own."

var missingSetting = scanner.Rule{
	ID:       "process.missing-setting",
	Category: scanner.CategoryProcess,
	Title:    "A setting the project asks for is missing",
	Severity: scanner.SeverityMedium,
	Description: "The project's config lists settings that every migration has to set before it locks a table that is in use. " +
		"application_name, for example, shows in pg_stat_activity who holds a lock, and idle_in_transaction_session_timeout ends a migration whose connection got stuck.",
	Remediation: "Set it at the start of the migration, with SET LOCAL inside a transaction.",
	References:  []string{docs + "runtime-config-client.html"},
	OptIn:       true,
}

// SetProject passes the rules and the settings of the project's config.
func (f *File) SetProject(own []Own, settings []string) { f.own, f.wanted = own, settings }

func (f *File) checkProject() {
	if len(f.own) > 0 {
		sql := strings.Join(strings.Fields(sqlparse.WithoutComments(f.stmt.Text)), " ")
		for _, o := range f.own {
			if hit := o.Match.FindString(sql); hit != "" {
				f.about(o.Rule, "", "", secrets.Redact(hit), func(x *scanner.Finding) { x.Confidence = scanner.ConfidenceConfirmed })
			}
		}
	}
	if len(f.wanted) == 0 || !slices.ContainsFunc(f.actions, func(a pgmodel.Action) bool {
		return slices.ContainsFunc(a.Effects, func(e pgmodel.Effect) bool { return e.Blocks.Writes && f.busy(e.Object) })
	}) {
		return
	}
	var missing []string
	for _, name := range f.wanted {
		if !f.set[strings.ToLower(name)] {
			missing = append(missing, name)
		}
	}
	f.wanted = nil // once per file
	if len(missing) > 0 {
		f.about(missingSetting, "", "", i18n.Tf("not set before this statement: %s", strings.Join(missing, ", ")), nil)
	}
}
