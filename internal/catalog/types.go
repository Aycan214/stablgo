package catalog

import (
	"strconv"
	"strings"

	pg "github.com/pganalyze/pg_query_go/v18"
)

// Type is a column type with its canonical name: "varchar", not "character
// varying". A type from another schema keeps its schema.
type Type struct {
	Name  string
	Mods  []int // varchar(50) → [50]
	Array bool
}

// ParseType reads a type from the parse tree. The parser has already turned
// spellings such as "character varying" and "bigint" into pg_catalog names.
func ParseType(t *pg.TypeName) Type {
	if t == nil {
		return Type{}
	}
	out := Type{Array: len(t.GetArrayBounds()) > 0}
	names := Strings(t.GetNames())
	if len(names) == 2 && names[0] == "pg_catalog" {
		names = names[1:]
	}
	out.Name = strings.Join(names, ".")
	if len(names) == 1 {
		if long, ok := aliases[out.Name]; ok {
			out.Name = long
		}
	}
	for _, m := range t.GetTypmods() {
		if i := m.GetAConst().GetIval(); i != nil {
			out.Mods = append(out.Mods, int(i.GetIval()))
		}
	}
	return out
}

// aliases maps names that are not translated by the parser itself.
var aliases = map[string]string{"serial4": "serial", "serial8": "bigserial", "serial2": "smallserial"}

var pretty = map[string]string{"int2": "smallint", "int4": "integer", "int8": "bigint", "float4": "real", "float8": "double precision", "bool": "boolean", "bpchar": "char"}

func (t Type) String() string {
	name := t.Name
	if p, ok := pretty[name]; ok {
		name = p
	}
	if len(t.Mods) > 0 {
		mods := make([]string, len(t.Mods))
		for i, m := range t.Mods {
			mods[i] = strconv.Itoa(m)
		}
		name += "(" + strings.Join(mods, ",") + ")"
	}
	if t.Array {
		name += "[]"
	}
	return name
}

// Serial reports whether the type is serial, bigserial or smallserial, which
// add a sequence and a volatile default.
func (t Type) Serial() bool {
	return t.Name == "serial" || t.Name == "bigserial" || t.Name == "smallserial"
}
