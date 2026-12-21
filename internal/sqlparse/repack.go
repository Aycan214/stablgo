package sqlparse

import (
	"regexp"
	"strings"
)

// Repack is a REPACK command. PostgreSQL 19 added it, so the embedded grammar
// rejects it; its syntax is small enough to read here.
type Repack struct {
	Table        string // as written, "" for every table
	Concurrently bool
	UsingIndex   bool
}

const ident = `(?:"(?:[^"]|"")+"|[A-Za-z_\x{80}-\x{10FFFF}][\w$\x{80}-\x{10FFFF}]*)`

var (
	repackRE = regexp.MustCompile(`(?is)^REPACK\s*(?:\(([^()]*)\))?\s*(?:(` + ident + `(?:\s*\.\s*` + ident + `)?)\s*(?:\([^()]*\))?)?\s*(USING\s+INDEX(?:\s+` + ident + `)?)?$`)
	optionRE = regexp.MustCompile(`(?i)^(VERBOSE|ANALYZE|ANALYSE|CONCURRENTLY)(?:\s+(TRUE|ON|1|FALSE|OFF|0))?$`)
)

// parseRepack returns nil for anything that isn't exactly a REPACK command.
func parseRepack(sql string) *Repack {
	m := repackRE.FindStringSubmatch(strings.TrimSpace(sql))
	if m == nil {
		return nil
	}
	r := &Repack{Table: m[2], UsingIndex: m[3] != ""}
	if strings.EqualFold(r.Table, "using") { // REPACK USING INDEX
		return nil
	}
	if m[1] != "" {
		for _, o := range strings.Split(m[1], ",") {
			opt := optionRE.FindStringSubmatch(strings.TrimSpace(o))
			if opt == nil {
				return nil
			}
			off := strings.EqualFold(opt[2], "false") || strings.EqualFold(opt[2], "off") || opt[2] == "0"
			if strings.EqualFold(opt[1], "concurrently") {
				r.Concurrently = !off
			}
		}
	}
	return r
}
