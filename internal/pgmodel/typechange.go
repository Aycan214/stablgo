package pgmodel

import (
	pg "github.com/pganalyze/pg_query_go/v18"

	"github.com/Aycan214/stablgo/internal/catalog"
	"github.com/Aycan214/stablgo/internal/i18n"
)

// typeChange says what ALTER COLUMN … TYPE does to the table. reason explains
// a rewrite; unsure says what could make it unnecessary.
func typeChange(old *catalog.Column, def *pg.ColumnDef, col string, indexed bool) (work Work, reason, unsure string) {
	to := catalog.ParseType(def.GetTypeName())
	if using := def.GetRawDefault(); using != nil && !PlainCast(using, col, to) {
		return Rewrite, i18n.T("the USING clause computes new values"), ""
	}
	if old == nil || old.Type.Name == "" {
		return Rewrite, i18n.Tf("new type: %s", to), i18n.T("the migrations don't show the column's current type; some changes, like varchar to text, need no rewrite")
	}
	from := old.Type
	reason = from.String() + " → " + to.String()
	switch {
	case from.Array || to.Array:
		if from.String() != to.String() {
			return Rewrite, reason, ""
		}
	case timestampSwap(from, to):
		return Rewrite, reason, i18n.T("there is no rewrite when the session's TimeZone is UTC")
	case !sameStorage(from, to):
		return Rewrite, reason, ""
	}
	// The table stays as it is; indexes only follow when the sort order may
	// differ.
	if indexed && (def.GetCollClause() != nil || (from.Name == "citext") != (to.Name == "citext")) {
		return Build, i18n.Tf("%s changes how the column sorts, so its indexes are rebuilt", reason), ""
	}
	return Instant, "", ""
}

func timestampSwap(a, b catalog.Type) bool {
	return a.Name == "timestamp" && b.Name == "timestamptz" || a.Name == "timestamptz" && b.Name == "timestamp"
}

// sameStorage reports whether every value of type a is already a valid value
// of type b, byte for byte, so PostgreSQL can skip the rewrite.
func sameStorage(a, b catalog.Type) bool {
	wider := func(i int) bool { return len(b.Mods) == 0 || len(a.Mods) > i && b.Mods[i] >= a.Mods[i] }
	equalMods := func() bool {
		if len(a.Mods) != len(b.Mods) {
			return false
		}
		for i := range a.Mods {
			if a.Mods[i] != b.Mods[i] {
				return false
			}
		}
		return true
	}
	stringLike := func(n string) bool { return n == "text" || n == "varchar" || n == "citext" }
	switch {
	case stringLike(b.Name) && (stringLike(a.Name) || a.Name == "xml"):
		return b.Name != "varchar" || len(b.Mods) == 0 || a.Name == "varchar" && wider(0)
	case a.Name == "cidr" && b.Name == "inet":
		return true
	case a.Name != b.Name:
		return false
	}
	switch b.Name {
	case "numeric":
		if len(b.Mods) == 0 {
			return true
		}
		scale := func(t catalog.Type) int {
			if len(t.Mods) > 1 {
				return t.Mods[1]
			}
			return 0
		}
		return wider(0) && scale(a) == scale(b)
	case "varbit":
		return wider(0)
	case "timestamp", "timestamptz", "time", "timetz":
		digits := func(t catalog.Type) int {
			if len(t.Mods) == 0 {
				return 6
			}
			return t.Mods[0]
		}
		return digits(b) >= digits(a)
	case "interval":
		return len(b.Mods) == 0 || equalMods()
	}
	return equalMods()
}

// PlainCast reports whether a USING clause is just col or col::type.
func PlainCast(using *pg.Node, col string, to catalog.Type) bool {
	if c := using.GetTypeCast(); c != nil {
		if catalog.ParseType(c.GetTypeName()).String() != to.String() {
			return false
		}
		using = c.GetArg()
	}
	f := using.GetColumnRef().GetFields()
	return len(f) > 0 && len(catalog.Strings(f)) == len(f) && catalog.Strings(f)[len(f)-1] == col
}
