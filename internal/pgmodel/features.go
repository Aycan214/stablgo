package pgmodel

import (
	"regexp"
	"strings"

	pg "github.com/pganalyze/pg_query_go/v18"
	"google.golang.org/protobuf/proto"

	"github.com/Aycan214/stablgo/internal/catalog"
	"github.com/Aycan214/stablgo/internal/sqlparse"
)

// Feature is syntax or a function that older servers don't have.
type Feature struct {
	Name  string // as PostgreSQL writes it
	Since int
}

// functionsSince holds built-in functions by the version that brought them.
// Only names that no common extension provides are listed.
var functionsSince = map[string]int{
	"bit_count": 14, "date_bin": 14, "range_agg": 14, "string_to_table": 14, "trim_array": 14, "unistr": 14,
	"regexp_count": 15, "regexp_instr": 15, "regexp_like": 15, "regexp_substr": 15,
	"any_value": 16, "array_sample": 16, "array_shuffle": 16, "date_add": 16, "date_subtract": 16, "erf": 16, "pg_input_is_valid": 16, "random_normal": 16,
	"to_bin": 17, "to_oct": 17, "uuid_extract_timestamp": 17, "uuid_extract_version": 17, "xmltext": 17,
	"array_reverse": 18, "array_sort": 18, "casefold": 18, "crc32": 18, "crc32c": 18, "gamma": 18, "lgamma": 18, "uuidv4": 18, "uuidv7": 18,
}

var reindexOption = regexp.MustCompile(`(?is)^\s*reindex\s*\([^)]*\bconcurrently\b`)

// Newest returns the feature of a statement that needs the newest server.
func Newest(s sqlparse.Statement, cat *catalog.Catalog) Feature {
	var newest Feature
	uses := func(name string, since int) {
		if since > newest.Since {
			newest = Feature{name, since}
		}
	}
	when := func(cond bool, name string, since int) {
		if cond {
			uses(name, since)
		}
	}
	when(reindexOption.MatchString(s.Text), "REINDEX (CONCURRENTLY)", 14)
	sqlparse.Walk(s.Node, func(m proto.Message) {
		switch m := m.(type) {
		case *pg.MergeStmt:
			uses("MERGE", 15)
			when(m.GetReturningClause() != nil && len(m.GetReturningClause().GetExprs()) > 0, "MERGE … RETURNING", 17)
		case *pg.MergeWhenClause:
			when(m.GetMatchKind() == pg.MergeMatchKind_MERGE_WHEN_NOT_MATCHED_BY_SOURCE, "MERGE … WHEN NOT MATCHED BY SOURCE", 17)
		case *pg.Constraint:
			when(m.GetContype() == pg.ConstrType_CONSTR_ATTR_NOT_ENFORCED, "NOT ENFORCED", 18)
			when(m.GetNullsNotDistinct(), "NULLS NOT DISTINCT", 15)
			when(len(m.GetFkDelSetCols()) > 0, "ON DELETE SET NULL (column)", 15)
			when(m.GetGeneratedKind() == "v", "GENERATED ALWAYS AS (…) VIRTUAL", 18)
			when(m.GetWithoutOverlaps(), "WITHOUT OVERLAPS", 18)
			when(m.GetFkWithPeriod(), "FOREIGN KEY (… PERIOD …)", 18)
			check := m.GetContype() == pg.ConstrType_CONSTR_CHECK || m.GetContype() == pg.ConstrType_CONSTR_FOREIGN
			when(check && !m.GetIsEnforced(), "NOT ENFORCED", 18)
			when(m.GetContype() == pg.ConstrType_CONSTR_NOTNULL && len(m.GetKeys()) > 0, "ADD CONSTRAINT … NOT NULL", 18)
		case *pg.IndexStmt:
			when(m.GetNullsNotDistinct(), "NULLS NOT DISTINCT", 15)
		case *pg.ColumnDef:
			when(m.GetCompression() != "", "COMPRESSION", 14)
			when(m.GetStorageName() != "", "STORAGE in a column definition", 16)
		case *pg.AlterTableCmd:
			switch m.GetSubtype() {
			case pg.AlterTableType_AT_DropExpression:
				uses("DROP EXPRESSION", 13)
			case pg.AlterTableType_AT_SetCompression:
				uses("SET COMPRESSION", 14)
			case pg.AlterTableType_AT_SetAccessMethod:
				uses("SET ACCESS METHOD", 15)
			case pg.AlterTableType_AT_SetExpression:
				uses("SET EXPRESSION", 17)
			case pg.AlterTableType_AT_AlterConstraint:
				when(m.GetDef().GetAtalterConstraint().GetAlterEnforceability(), "ALTER CONSTRAINT … ENFORCED", 18)
				when(m.GetDef().GetAtalterConstraint().GetAlterInheritability(), "ALTER CONSTRAINT … INHERIT", 18)
			}
			when(m.GetDef().GetPartitionCmd().GetConcurrent(), "DETACH PARTITION … CONCURRENTLY", 14)
		case *pg.CreateTrigStmt:
			when(m.GetReplace(), "CREATE OR REPLACE TRIGGER", 14)
		case *pg.CreateFunctionStmt:
			when(m.GetSqlBody() != nil, "a function body without quotes", 14)
		case *pg.StatsElem:
			when(m.GetExpr() != nil, "CREATE STATISTICS on an expression", 14)
		case *pg.ViewStmt:
			for _, o := range m.GetOptions() {
				when(o.GetDefElem().GetDefname() == "security_invoker", "security_invoker", 15)
			}
		case *pg.SelectStmt:
			when(m.GetLimitOption() == pg.LimitOption_LIMIT_OPTION_WITH_TIES, "FETCH FIRST … WITH TIES", 13)
			when(m.GetGroupDistinct(), "GROUP BY DISTINCT", 14)
		case *pg.CommonTableExpr:
			when(m.GetSearchClause() != nil || m.GetCycleClause() != nil, "SEARCH and CYCLE", 14)
		case *pg.RangeSubselect:
			when(m.GetAlias() == nil, "a subquery in FROM without an alias", 16)
		case *pg.JsonObjectConstructor, *pg.JsonArrayConstructor, *pg.JsonObjectAgg, *pg.JsonArrayAgg, *pg.JsonArrayQueryConstructor:
			uses("the SQL/JSON constructors", 16)
		case *pg.JsonIsPredicate:
			uses("IS JSON", 16)
		case *pg.JsonFuncExpr:
			uses("JSON_VALUE, JSON_QUERY and JSON_EXISTS", 17)
		case *pg.JsonTable:
			uses("JSON_TABLE", 17)
		case *pg.JsonParseExpr, *pg.JsonScalarExpr, *pg.JsonSerializeExpr:
			uses("the SQL/JSON functions", 17)
		case *pg.FuncCall:
			names := catalog.Strings(m.GetFuncname())
			if n := len(names); n == 1 || n == 2 && names[0] == "pg_catalog" {
				name := strings.ToLower(names[n-1])
				if _, own := cat.FunctionVolatile(name); !own {
					when(functionsSince[name] > 0, name+"()", functionsSince[name])
				}
			}
		}
	})
	return newest
}
