package script

import (
	"reflect"
	"regexp"
	"slices"

	"github.com/dop251/goja/ast"
	"github.com/dop251/goja/file"

	"github.com/Aycan214/stablgo/internal/i18n"
)

// sends are the methods of the libraries that change the database. The
// stand-ins note every call of them.
var sends = map[string]bool{
	"query": true, "raw": true, "addSql": true, "execute": true, "sql": true,
	"createTable": true, "createTableIfNotExists": true, "alterTable": true, "dropTable": true, "dropTableIfExists": true, "renameTable": true,
	"addColumn": true, "addColumns": true, "dropColumn": true, "dropColumns": true, "removeColumn": true, "changeColumn": true, "changeColumns": true, "renameColumn": true, "alterColumn": true,
	"addIndex": true, "createIndex": true, "createIndices": true, "dropIndex": true, "dropIndices": true, "removeIndex": true,
	"addConstraint": true, "removeConstraint": true, "dropConstraint": true, "createForeignKey": true, "createForeignKeys": true, "dropForeignKey": true, "dropForeignKeys": true,
	"createPrimaryKey": true, "dropPrimaryKey": true, "createUniqueConstraint": true, "dropUniqueConstraint": true, "createCheckConstraint": true, "dropCheckConstraint": true,
	"updateTable": true, "insertInto": true, "deleteFrom": true,
	"bulkInsert": true, "bulkUpdate": true, "bulkDelete": true, "createType": true, "dropType": true, "addTypeValue": true, "createExtension": true,
}

// miss is a call of the migration that no run reached.
type miss struct {
	Call
	path path
}

// missed returns the calls of the migration that no run reached. If the SQL
// is written out there, it is checked as well.
func missed(m *module, name string, src *source, seen map[int]bool) []miss {
	var out []miss
	tree := m.tree
	used := reached(tree)
	visit(tree, func(n ast.Node) bool {
		if isDown(n) || !used[nameOf(n)] {
			return false
		}
		call, ok := n.(*ast.CallExpression)
		if !ok {
			return true
		}
		dot, ok := call.Callee.(*ast.DotExpression)
		if !ok || !sends[string(dot.Identifier.Name)] && !changesData(dot) {
			return true
		}
		at, ours := position(tree.File, call.LeftParenthesis, name, src)
		p := m.paths[call.LeftParenthesis]
		if !ours || seen[at] || p.database {
			return true
		}
		if sql, ok := written(call, dot); ok && isStatement.MatchString(sql) {
			out = append(out, miss{Call{SQL: sql, Offset: at}, p})
		} else if ok && dot.Identifier.Name == "raw" {
			return false // a part of a query
		} else {
			out = append(out, miss{Call{Offset: at, Problem: i18n.T("this code did not run when stablgo tried the migration, so it was not checked")}, p})
		}
		return false
	})
	slices.SortStableFunc(out, func(a, b miss) int { return a.Offset - b.Offset })
	return out
}

// isStatement tells a statement from a part of one, such as count(*).
var isStatement = regexp.MustCompile(`(?i)^(\s|--[^\n]*\n|/\*(?s:.*?)\*/)*(abort|alter|analyze|begin|call|checkpoint|close|cluster|comment|commit|copy|create|deallocate|declare|delete|discard|do|drop|end|execute|explain|fetch|grant|import|insert|listen|load|lock|merge|move|notify|prepare|reassign|refresh|reindex|release|reset|revoke|rollback|savepoint|security|select|set|show|start|table|truncate|unlisten|update|vacuum|values|with)\b`)

// entities are what TypeORM changes rows with.
var entities = regexp.MustCompile(`(?i)(manager|repository|repo)$`)

// changesData recognizes knex("users").update(…) and the like. Other things
// have methods with these names, too: a Map, a hash.
func changesData(dot *ast.DotExpression) bool {
	switch dot.Identifier.Name {
	case "insert", "update", "del", "delete", "truncate", "increment", "decrement":
	case "save", "upsert", "remove", "softDelete":
	default:
		return false
	}
	switch l := dot.Left.(type) {
	case *ast.Identifier:
		return entities.MatchString(string(l.Name))
	case *ast.DotExpression:
		if entities.MatchString(string(l.Identifier.Name)) {
			return true
		}
	}
	for left := dot.Left; ; {
		switch l := left.(type) {
		case *ast.CallExpression:
			switch callee := l.Callee.(type) {
			case *ast.Identifier:
				return true
			case *ast.DotExpression:
				if callee.Identifier.Name == "createQueryBuilder" {
					return true
				}
			}
			left = l.Callee
		case *ast.DotExpression:
			left = l.Left
		default:
			return false
		}
	}
}

// reached finds the names that anything but "down" uses. A function whose name
// is not among them is only there to undo the migration, or not used at all.
func reached(tree *ast.Program) map[string]bool {
	used := map[string]bool{"": true, "up": true, "constructor": true}
	for before := 0; before != len(used); {
		before = len(used)
		visit(tree, func(n ast.Node) bool {
			if isDown(n) || !used[nameOf(n)] {
				return false
			}
			switch n := n.(type) {
			case *ast.Identifier:
				used[string(n.Name)] = true
			case *ast.DotExpression:
				used[string(n.Identifier.Name)] = true
			case *ast.StringLiteral:
				used[n.Value.String()] = true
			}
			return true
		})
	}
	return used
}

// nameOf returns the name that a node gives to a function, "" for others.
func nameOf(n ast.Node) string {
	isFunction := func(e ast.Expression) bool {
		switch e.(type) {
		case *ast.FunctionLiteral, *ast.ArrowFunctionLiteral:
			return true
		}
		return false
	}
	switch n := n.(type) {
	case *ast.FunctionDeclaration:
		return string(n.Function.Name.Name)
	case *ast.MethodDefinition:
		return keyOf(n.Key)
	case *ast.FieldDefinition:
		if isFunction(n.Initializer) {
			return keyOf(n.Key)
		}
	case *ast.Binding:
		if id, ok := n.Target.(*ast.Identifier); ok && isFunction(n.Initializer) {
			return string(id.Name)
		}
	}
	return ""
}

func position(f *file.File, at file.Idx, name string, src *source) (offset int, ours bool) {
	p := f.Position(int(at) - f.Base())
	return src.offset(p.Line, p.Column), p.Filename == name
}

// placeholder finds what Knex and Sequelize replace. $1 is part of SQL.
var placeholder = regexp.MustCompile(`\?|(^|[^:]):\w`)

// written returns the SQL of a call that has it as plain text.
func written(call *ast.CallExpression, dot *ast.DotExpression) (string, bool) {
	var from ast.Expression
	if t, ok := dot.Left.(*ast.TemplateLiteral); ok && t.Tag != nil {
		from = t
	} else if len(call.ArgumentList) > 0 {
		from = call.ArgumentList[0]
	}
	switch t := from.(type) {
	case *ast.StringLiteral:
		if name := string(dot.Identifier.Name); name == "query" || name == "raw" || name == "addSql" || name == "sql" || name == "execute" {
			// Values for placeholders are not known without running it.
			return t.Value.String(), len(call.ArgumentList) < 2 || !placeholder.MatchString(t.Value.String())
		}
	case *ast.TemplateLiteral:
		if len(t.Expressions) == 0 && len(t.Elements) == 1 {
			return t.Elements[0].Parsed.String(), t.Tag != nil || len(call.ArgumentList) < 2 || !placeholder.MatchString(t.Elements[0].Parsed.String())
		}
	}
	return "", false
}

// isDown reports whether a node is the part that undoes the migration.
func isDown(n ast.Node) bool {
	switch n := n.(type) {
	case *ast.FunctionLiteral:
		return n.Name != nil && n.Name.Name == "down"
	case *ast.MethodDefinition:
		return keyOf(n.Key) == "down"
	case *ast.PropertyKeyed:
		return keyOf(n.Key) == "down"
	case *ast.FieldDefinition:
		return keyOf(n.Key) == "down"
	case *ast.Binding:
		id, ok := n.Target.(*ast.Identifier)
		return ok && id.Name == "down"
	case *ast.AssignExpression:
		dot, ok := n.Left.(*ast.DotExpression)
		return ok && dot.Identifier.Name == "down"
	}
	return false
}

// undo returns where the SQL that undoes the migration stands.
func undo(tree *ast.Program, name string, src *source) [][2]int {
	var out [][2]int
	visit(tree, func(n ast.Node) bool {
		if !isDown(n) {
			return true
		}
		found := false
		visit(n, func(n ast.Node) bool {
			if block, ok := n.(*ast.BlockStatement); ok && !found {
				found = true
				from, ours := position(tree.File, block.LeftBrace, name, src)
				to, _ := position(tree.File, block.RightBrace, name, src)
				if ours && to > from {
					out = append(out, [2]int{from, to})
				}
			}
			return !found
		})
		return false
	})
	return out
}

func keyOf(e ast.Expression) string {
	switch k := e.(type) {
	case *ast.StringLiteral:
		return k.Value.String()
	case *ast.Identifier:
		return string(k.Name)
	}
	return ""
}

// does finds the "up" of the file and reports whether it has a body.
func does(tree *ast.Program, name string, src *source) (at int, ok bool) {
	body := func(e ast.Node) {
		var statements []ast.Statement
		var start file.Idx
		switch f := e.(type) {
		case *ast.FunctionLiteral:
			statements, start = f.Body.List, f.Function
		case *ast.ArrowFunctionLiteral:
			start = f.Start
			if b, isBlock := f.Body.(*ast.BlockStatement); isBlock {
				statements = b.List
			} else {
				statements = []ast.Statement{nil}
			}
		default:
			return
		}
		if offset, ours := position(tree.File, start, name, src); ours && len(statements) > 0 && !ok {
			at, ok = offset, true
		}
	}
	visit(tree, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.FunctionLiteral:
			if n.Name != nil && n.Name.Name == "up" {
				body(n)
			}
		case *ast.MethodDefinition:
			if keyOf(n.Key) == "up" {
				body(n.Body)
			}
		case *ast.PropertyKeyed:
			if keyOf(n.Key) == "up" {
				body(n.Value)
			}
		case *ast.Binding:
			if id, isName := n.Target.(*ast.Identifier); isName && id.Name == "up" && n.Initializer != nil {
				body(n.Initializer)
			}
		case *ast.AssignExpression:
			if dot, isDot := n.Left.(*ast.DotExpression); isDot && dot.Identifier.Name == "up" {
				body(n.Right)
			}
		}
		return true
	})
	return at, ok
}

var nodeType = reflect.TypeFor[ast.Node]()

// visit calls f for every node below n; f returns false to leave the rest of
// a node out. The package has no walk of its own.
func visit(n any, f func(ast.Node) bool) {
	walk(reflect.ValueOf(n), f)
}

func walk(v reflect.Value, f func(ast.Node) bool) {
	switch v.Kind() {
	case reflect.Interface:
		if !v.IsNil() {
			walk(v.Elem(), f)
		}
	case reflect.Pointer:
		if v.IsNil() || v.Type() == reflect.TypeFor[*file.File]() {
			return
		}
		if v.Type().Implements(nodeType) && !f(v.Interface().(ast.Node)) {
			return
		}
		walk(v.Elem(), f)
	case reflect.Slice:
		for i := range v.Len() {
			walk(v.Index(i), f)
		}
	case reflect.Struct:
		for i := range v.NumField() {
			// Declarations are listed a second time at each function.
			if field := v.Type().Field(i); field.IsExported() && field.Name != "DeclarationList" {
				walk(v.Field(i), f)
			}
		}
	}
}
