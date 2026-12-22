package pgmodel

import (
	"strings"

	pg "github.com/pganalyze/pg_query_go/v18"
	"google.golang.org/protobuf/proto"

	"github.com/Aycan214/stablgo/internal/catalog"
	"github.com/Aycan214/stablgo/internal/sqlparse"
)

func names(list string) map[string]bool {
	out := map[string]bool{}
	for _, n := range strings.Fields(list) {
		out[n] = true
	}
	return out
}

var (
	// volatileFuncs return a new value for every row.
	volatileFuncs = names(`random random_normal gen_random_uuid gen_random_bytes gen_salt uuid_generate_v1 uuid_generate_v1mc
		uuid_generate_v4 uuidv4 uuidv7 clock_timestamp timeofday nextval currval lastval setval pg_sleep`)
	// steadyFuncs are the stable and immutable functions seen in defaults.
	steadyFuncs = names(`now transaction_timestamp statement_timestamp current_setting to_timestamp to_char to_date to_number
		date_trunc date_part extract age timezone make_date make_time make_timestamp make_timestamptz make_interval justify_interval
		lower upper initcap concat concat_ws format md5 sha224 sha256 sha384 sha512 encode decode digest length char_length
		substring substr left right btrim ltrim rtrim replace repeat lpad rpad reverse split_part string_to_array array_to_string
		abs round floor ceil ceiling trunc mod power sqrt greatest least array_fill array_append cardinality
		to_json to_jsonb json_build_object jsonb_build_object json_build_array jsonb_build_array jsonb_set row_to_json
		uuid_nil txid_current pg_current_xact_id int4range int8range numrange tsrange tstzrange daterange to_tsvector`)
)

// volatileCall looks for a function in expr whose result differs per row.
// unsure is set for a function neither PostgreSQL nor the migrations define.
func volatileCall(expr *pg.Node, cat *catalog.Catalog) (name string, unsure bool) {
	sqlparse.Walk(expr, func(m proto.Message) {
		call, ok := m.(*pg.FuncCall)
		if !ok {
			return
		}
		parts := catalog.Strings(call.GetFuncname())
		if len(parts) == 0 {
			return
		}
		fn := parts[len(parts)-1]
		if len(call.GetArgs()) == 1 && cat.EnumCreatedIn(call.GetFuncname()) != "" {
			return // "Status"('open') is a cast
		}
		isVolatile, known := cat.FunctionVolatile(fn)
		switch {
		case volatileFuncs[fn] || known && isVolatile:
			name, unsure = fn, false
		case steadyFuncs[fn] || known:
		case name == "":
			name, unsure = fn, true
		}
	})
	return name, unsure
}
