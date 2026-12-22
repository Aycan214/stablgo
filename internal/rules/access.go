package rules

import (
	"slices"
	"strings"

	pg "github.com/pganalyze/pg_query_go/v18"

	"github.com/Aycan214/stablgo/internal/catalog"
	"github.com/Aycan214/stablgo/internal/i18n"
	"github.com/Aycan214/stablgo/internal/scanner"
)

// apiRoles are the roles that Supabase and PostgREST use for requests from the
// app's users.
var apiRoles = []string{"anon", "authenticated"}

// checkAccess finds changes to who can read and write the rows.
func (f *File) checkAccess() {
	switch n := f.stmt.Node.GetNode().(type) {
	case *pg.Node_AlterTableStmt:
		if n.AlterTableStmt.GetObjtype() != pg.ObjectType_OBJECT_TABLE {
			return
		}
		for _, c := range n.AlterTableStmt.GetCmds() {
			switch c.GetAlterTableCmd().GetSubtype() {
			case pg.AlterTableType_AT_EnableRowSecurity:
				f.checkEnableRLS(f.cat.Name(n.AlterTableStmt.GetRelation()))
			case pg.AlterTableType_AT_DisableRowSecurity:
				f.checkDisableRLS(f.cat.Name(n.AlterTableStmt.GetRelation()))
			}
		}
	case *pg.Node_CreateStmt:
		table := f.cat.Name(n.CreateStmt.GetRelation())
		if f.src.Tool == "supabase" && strings.HasPrefix(table, "public.") && !f.cat.TableNamed(table).Known {
			f.checkOpenTable(table)
		}
	case *pg.Node_CreateFunctionStmt:
		f.checkDefiner(n.CreateFunctionStmt)
	case *pg.Node_GrantStmt:
		f.checkGrant(n.GrantStmt)
	case *pg.Node_AlterDefaultPrivilegesStmt:
		f.checkGrant(n.AlterDefaultPrivilegesStmt.GetAction())
	}
}

func (f *File) checkEnableRLS(table string) {
	if !f.busy(table) || f.cat.TableNamed(table).RowSecurity {
		return
	}
	// The policies may follow.
	f.later(func() bool {
		t := f.cat.TableNamed(table)
		return t.RowSecurity && len(t.Policies) == 0
	}, func() {
		f.about(rlsWithoutPolicy, table, "", i18n.Tf("%s has no policy", table), func(x *scanner.Finding) {
			// The owner sees everything unless it is forced, and Supabase
			// projects close tables this way on purpose.
			if f.src.Tool == "supabase" || !f.cat.TableNamed(table).Known {
				review(x)
			}
		})
	})
}

func (f *File) checkDisableRLS(table string) {
	t := f.cat.TableNamed(table)
	if !f.busy(table) || t.Known && !t.RowSecurity {
		return
	}
	f.later(func() bool {
		now := f.cat.TableNamed(table)
		return !now.RowSecurity && now.Known == t.Known // not dropped
	}, func() {
		evidence := table
		if n := len(t.Policies); n > 0 {
			evidence = i18n.Tf("%s has %d policies", table, n)
		}
		f.about(rlsDisabled, table, "", evidence, nil)
	})
}

// checkOpenTable finds a table that a Supabase project serves to everyone.
func (f *File) checkOpenTable(table string) {
	granted := func(yes bool) []string {
		return slices.DeleteFunc(slices.Clone(apiRoles), func(role string) bool {
			given, known := f.cat.TableNamed(table).Grants[role]
			return !known || given != yes
		})
	}
	f.later(func() bool {
		t := f.cat.TableNamed(table)
		return t.Known && !t.RowSecurity && len(granted(false)) < len(apiRoles)
	}, func() {
		if roles := granted(true); len(roles) > 0 {
			f.about(tableWithoutRLS, table, "", i18n.Tf("%s is granted to %s", table, strings.Join(roles, ", ")), nil)
			return
		}
		// Projects used to grant new tables by themselves.
		f.about(tableWithoutRLS, table, "", i18n.Tf("%s has no GRANT, but a project that exposes new tables automatically opens it too", table), review)
	})
}

func (f *File) checkDefiner(s *pg.CreateFunctionStmt) {
	definer := slices.ContainsFunc(s.GetOptions(), func(o *pg.Node) bool {
		return o.GetDefElem().GetDefname() == "security" && o.GetDefElem().GetArg().GetBoolean().GetBoolval()
	})
	names := catalog.Strings(s.GetFuncname())
	// The names in a BEGIN ATOMIC body are looked up when it is created.
	if !definer || len(names) == 0 || s.GetSqlBody() != nil || catalog.SetsSearchPath(s.GetOptions()) {
		return
	}
	name := names[len(names)-1]
	// ALTER FUNCTION … SET search_path or a new version may follow.
	f.later(func() bool {
		fn := f.cat.Function(name)
		return fn != nil && !fn.SearchPath && fn.WrittenIn == f.src.Path
	}, func() {
		f.about(definerSearchPath, strings.Join(names, "."), "", strings.Join(names, ".")+"()", nil)
	})
}

func (f *File) checkGrant(s *pg.GrantStmt) {
	if !s.GetIsGrant() || s.GetObjtype() != pg.ObjectType_OBJECT_TABLE {
		return
	}
	var tables []string
	for _, o := range s.GetObjects() {
		if rv := o.GetRangeVar(); rv != nil {
			tables = append(tables, f.cat.Name(rv))
		} else if schema := o.GetString_().GetSval(); schema != "" {
			tables = append(tables, schema+".*")
		}
	}
	if len(tables) == 0 {
		tables = []string{i18n.T("every new table")} // ALTER DEFAULT PRIVILEGES
	}
	var rights []string
	for _, p := range s.GetPrivileges() {
		rights = append(rights, strings.ToUpper(p.GetAccessPriv().GetPrivName()))
	}
	for _, g := range s.GetGrantees() {
		if g.GetRoleSpec().GetRoletype() != pg.RoleSpecType_ROLESPEC_PUBLIC {
			continue
		}
		what := "ALL"
		if len(rights) > 0 {
			what = strings.Join(rights, ", ")
		}
		f.about(grantToPublic, tables[0], "", i18n.Tf("%s for %s", what, some(tables)), func(x *scanner.Finding) {
			if what == "SELECT" {
				x.Severity = scanner.SeverityLow
			}
		})
	}
	// A table from an earlier deploy that is opened now.
	opened := slices.ContainsFunc(s.GetGrantees(), func(g *pg.Node) bool { return slices.Contains(apiRoles, g.GetRoleSpec().GetRolename()) })
	for _, table := range tables {
		if t := f.cat.TableNamed(table); opened && f.src.Tool == "supabase" && t.Known && !f.thisDeploy(t.CreatedIn) && !t.RowSecurity {
			f.checkOpenTable(table)
		}
	}
}
