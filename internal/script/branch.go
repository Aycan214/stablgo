package script

import (
	"reflect"
	"regexp"
	"slices"
	"strconv"

	"github.com/dop251/goja/ast"
	"github.com/dop251/goja/file"
	"github.com/dop251/goja/token"
	"github.com/dop251/goja/unistring"
)

// force is the way that a condition has to go.
type force struct {
	id  int
	yes bool
}

// path is what stands between the start of a function and a call in it.
type path struct {
	forces []force
	// database is set behind a condition that asks which database it is. For
	// PostgreSQL the interpreter has the answer.
	database bool
}

func (p path) and(f ...force) path {
	p.forces = append(slices.Clip(p.forces), f...)
	return p
}

// brancher wraps the conditions of a migration, so that a run can go the other
// way: many depend on rows that only the database has.
type brancher struct {
	conditions int
	paths      map[file.Idx]path // by the parenthesis of the call
}

// endLoops wraps the loops of a file that a migration imports.
func endLoops(tree *ast.Program) {
	yes := func(at file.Idx) ast.Expression { return &ast.BooleanLiteral{Idx: at, Literal: "true", Value: true} }
	visit(tree, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.ForStatement:
			if n.Test == nil {
				n.Test = yes(n.For)
			}
			n.Test = branchCall("__branch", 0, n.Test, true)
		case *ast.WhileStatement:
			n.Test = branchCall("__branch", 0, n.Test, true)
		case *ast.DoWhileStatement:
			n.Test = branchCall("__branch", 0, n.Test, true)
		}
		return true
	})
}

func branchCall(function unistring.String, id int, test ast.Expression, loop bool) *ast.CallExpression {
	at := test.Idx0()
	return &ast.CallExpression{
		Callee: &ast.Identifier{Name: function, Idx: at}, LeftParenthesis: at, RightParenthesis: at,
		ArgumentList: []ast.Expression{&ast.NumberLiteral{Idx: at, Literal: strconv.Itoa(id), Value: int64(id)}, test, &ast.BooleanLiteral{Idx: at, Literal: strconv.FormatBool(loop), Value: loop}},
	}
}

func branches(tree *ast.Program) map[file.Idx]path {
	b := &brancher{paths: map[file.Idx]path{}}
	b.walk(reflect.ValueOf(tree), path{})
	return b.paths
}

var databases = regexp.MustCompile(`(?i)^(pg|pglite|postgres(ql)?|better-sqlite3?|sqlite3?|mysql2?|maria(db)?|mssql|oracledb|oracle|cockroach(db)?|redshift)$|is_?(postgres|sqlite|mysql|maria|oracle|mssql|cockroach)`)

// wrap turns a condition into __branch(id, condition, loop).
func (b *brancher) wrap(test *ast.Expression, p *path, loop bool) int {
	return b.wrapWith("__branch", test, p, loop)
}

func (b *brancher) wrapWith(function unistring.String, test *ast.Expression, p *path, loop bool) int {
	b.walk(reflect.ValueOf(*test), *p)
	visit(*test, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.StringLiteral:
			p.database = p.database || databases.MatchString(n.Value.String())
		case *ast.Identifier:
			p.database = p.database || databases.MatchString(string(n.Name))
		case *ast.DotExpression:
			p.database = p.database || databases.MatchString(string(n.Identifier.Name))
		}
		return true
	})
	b.conditions++
	*test = branchCall(function, b.conditions, *test, loop)
	return b.conditions
}

func (b *brancher) walk(v reflect.Value, p path) {
	switch v.Kind() {
	case reflect.Interface:
		if !v.IsNil() {
			b.walk(v.Elem(), p)
		}
	case reflect.Pointer:
		if v.IsNil() || v.Type() == reflect.TypeFor[*file.File]() {
			return
		}
		switch n := v.Interface().(type) {
		case *ast.CallExpression:
			b.paths[n.LeftParenthesis] = p
		case *ast.IfStatement:
			id := b.wrap(&n.Test, &p, false)
			b.walk(reflect.ValueOf(n.Consequent), p.and(force{id, true}))
			b.walk(reflect.ValueOf(n.Alternate), p.and(force{id, false}))
			return
		case *ast.ConditionalExpression:
			id := b.wrap(&n.Test, &p, false)
			b.walk(reflect.ValueOf(n.Consequent), p.and(force{id, true}))
			b.walk(reflect.ValueOf(n.Alternate), p.and(force{id, false}))
			return
		case *ast.BinaryExpression:
			if n.Operator == token.LOGICAL_AND || n.Operator == token.LOGICAL_OR {
				id := b.wrap(&n.Left, &p, false)
				b.walk(reflect.ValueOf(n.Right), p.and(force{id, n.Operator == token.LOGICAL_AND}))
				return
			}
		case *ast.ForStatement:
			b.walk(reflect.ValueOf(n.Initializer), p)
			b.walk(reflect.ValueOf(n.Update), p)
			if n.Test == nil {
				n.Test = &ast.BooleanLiteral{Idx: n.For, Literal: "true", Value: true}
			}
			id := b.wrap(&n.Test, &p, true)
			b.walk(reflect.ValueOf(n.Body), p.and(force{id, true}))
			return
		case *ast.DoWhileStatement:
			b.walk(reflect.ValueOf(n.Body), p)
			b.wrap(&n.Test, &p, true)
			return
		case *ast.ForOfStatement:
			b.walk(reflect.ValueOf(n.Into), p)
			id := b.wrapWith("__each", &n.Source, &p, true)
			b.walk(reflect.ValueOf(n.Body), p.and(force{id, true}))
			return
		case *ast.WhileStatement:
			id := b.wrap(&n.Test, &p, true)
			b.walk(reflect.ValueOf(n.Body), p.and(force{id, true}))
			return
		}
		b.walk(v.Elem(), p)
	case reflect.Slice:
		for i := range v.Len() {
			b.walk(v.Index(i), p)
			// if (…) return: what follows needs the opposite.
			if s, ok := v.Index(i).Interface().(*ast.IfStatement); ok && s.Alternate == nil && leaves(s.Consequent) {
				if call, ok := s.Test.(*ast.CallExpression); ok {
					id := call.ArgumentList[0].(*ast.NumberLiteral).Value.(int64)
					p = p.and(force{int(id), false})
				}
			}
		}
	case reflect.Struct:
		for i := range v.NumField() {
			if field := v.Type().Field(i); field.IsExported() && field.Name != "DeclarationList" {
				b.walk(v.Field(i), p)
			}
		}
	}
}

// leaves reports whether nothing after a statement runs.
func leaves(s ast.Statement) bool {
	switch s := s.(type) {
	case *ast.ReturnStatement, *ast.ThrowStatement, *ast.BranchStatement:
		return true
	case *ast.BlockStatement:
		return len(s.List) > 0 && leaves(s.List[len(s.List)-1])
	}
	return false
}
