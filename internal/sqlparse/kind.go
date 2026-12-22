package sqlparse

import (
	"reflect"
	"strings"

	pg "github.com/pganalyze/pg_query_go/v18"
)

// Kind names the command of a parse tree the way a person would write it:
// "CREATE INDEX", "ALTER TABLE", "DROP COLUMN" stays "ALTER TABLE".
func Kind(n *pg.Node) string {
	switch s := n.GetNode().(type) {
	case *pg.Node_IndexStmt:
		return "CREATE INDEX"
	case *pg.Node_AlterTableStmt:
		return "ALTER " + object(s.AlterTableStmt.GetObjtype())
	case *pg.Node_DropStmt:
		return "DROP " + object(s.DropStmt.GetRemoveType())
	case *pg.Node_RenameStmt:
		t := s.RenameStmt.GetRenameType()
		if t == pg.ObjectType_OBJECT_COLUMN || t == pg.ObjectType_OBJECT_TABCONSTRAINT {
			t = s.RenameStmt.GetRelationType()
			if t == pg.ObjectType_OBJECT_ACCESS_METHOD || t == pg.ObjectType_OBJECT_TYPE_UNDEFINED {
				t = pg.ObjectType_OBJECT_TABLE
			}
		}
		return "ALTER " + object(t)
	case *pg.Node_AlterObjectSchemaStmt:
		return "ALTER " + object(s.AlterObjectSchemaStmt.GetObjectType())
	case *pg.Node_AlterOwnerStmt:
		return "ALTER " + object(s.AlterOwnerStmt.GetObjectType())
	case *pg.Node_CommentStmt:
		return "COMMENT ON " + object(s.CommentStmt.GetObjtype())
	case *pg.Node_CreateTableAsStmt:
		return "CREATE " + object(s.CreateTableAsStmt.GetObjtype())
	case *pg.Node_TransactionStmt:
		return strings.ReplaceAll(strings.TrimPrefix(s.TransactionStmt.GetKind().String(), "TRANS_STMT_"), "_", " ")
	case *pg.Node_VariableSetStmt:
		if k := s.VariableSetStmt.GetKind(); k == pg.VariableSetKind_VAR_RESET || k == pg.VariableSetKind_VAR_RESET_ALL {
			return "RESET"
		}
		return "SET"
	case *pg.Node_GrantStmt:
		if s.GrantStmt.GetIsGrant() {
			return "GRANT"
		}
		return "REVOKE"
	case *pg.Node_VacuumStmt:
		if s.VacuumStmt.GetIsVacuumcmd() {
			return "VACUUM"
		}
		return "ANALYZE"
	case *pg.Node_CreateFunctionStmt:
		if s.CreateFunctionStmt.GetIsProcedure() {
			return "CREATE PROCEDURE"
		}
		return "CREATE FUNCTION"
	case nil:
		return ""
	}
	name := strings.TrimPrefix(reflect.TypeOf(n.GetNode()).Elem().Name(), "Node_")
	if k, ok := kinds[name]; ok {
		return k
	}
	return words(strings.TrimSuffix(name, "Stmt"))
}

// kinds holds the tree names whose words are not the command.
var kinds = map[string]string{
	"CreateStmt":             "CREATE TABLE",
	"ViewStmt":               "CREATE VIEW",
	"CreateSeqStmt":          "CREATE SEQUENCE",
	"AlterSeqStmt":           "ALTER SEQUENCE",
	"CreateEnumStmt":         "CREATE TYPE",
	"CompositeTypeStmt":      "CREATE TYPE",
	"CreateRangeStmt":        "CREATE TYPE",
	"AlterEnumStmt":          "ALTER TYPE",
	"CreateTrigStmt":         "CREATE TRIGGER",
	"CreatePlangStmt":        "CREATE LANGUAGE",
	"RuleStmt":               "CREATE RULE",
	"DefineStmt":             "CREATE",
	"RefreshMatViewStmt":     "REFRESH MATERIALIZED VIEW",
	"CreateForeignTableStmt": "CREATE FOREIGN TABLE",
	"CreateStatsStmt":        "CREATE STATISTICS",
	"CreatedbStmt":           "CREATE DATABASE",
	"DropdbStmt":             "DROP DATABASE",
	"LockStmt":               "LOCK TABLE",
	"DropOwnedStmt":          "DROP OWNED",
	"GrantRoleStmt":          "GRANT",
}

func object(t pg.ObjectType) string {
	switch t {
	case pg.ObjectType_OBJECT_MATVIEW:
		return "MATERIALIZED VIEW"
	case pg.ObjectType_OBJECT_TYPE_UNDEFINED:
		return "OBJECT"
	}
	return strings.ReplaceAll(strings.TrimPrefix(t.String(), "OBJECT_"), "_", " ")
}

// words turns "CreatePolicy" into "CREATE POLICY".
func words(camel string) string {
	var b strings.Builder
	for i, r := range camel {
		if i > 0 && r >= 'A' && r <= 'Z' {
			b.WriteByte(' ')
		}
		b.WriteRune(r)
	}
	return strings.ToUpper(b.String())
}
