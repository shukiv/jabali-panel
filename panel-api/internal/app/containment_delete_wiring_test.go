package app

import (
	"go/ast"
	"go/parser"
	"go/token"
	"testing"
)

// TestAppWiresContainmentDeleteFields reads app.go and fails when a user
// delete entry point (the user routes, the automation billing routes) is built
// without the repositories a delete of a contained account needs. NewWithDeps
// cannot be run here without a whole panel, so this checks the literals the
// way they are written.
func TestAppWiresContainmentDeleteFields(t *testing.T) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "app.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string][]string{
		"UserHandlerConfig": {"AccountContainments", "ApplyContainment", "WebDomainAliases", "Domains", "UserTeardowns"},
		"AutomationConfig":  {"AccountContainments", "ApplyContainment", "WebDomainAliases", "Domains", "UserTeardowns"},
	}
	seen := map[string]int{}
	ast.Inspect(f, func(n ast.Node) bool {
		lit, ok := n.(*ast.CompositeLit)
		if !ok {
			return true
		}
		sel, ok := lit.Type.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		fields, ok := want[sel.Sel.Name]
		if !ok {
			return true
		}
		keys := map[string]bool{}
		for _, e := range lit.Elts {
			if kv, ok := e.(*ast.KeyValueExpr); ok {
				if id, ok := kv.Key.(*ast.Ident); ok {
					keys[id.Name] = true
				}
			}
		}
		if !keys["Users"] && !keys["Repo"] {
			return true // not the delete-capable literal (a partial config)
		}
		seen[sel.Sel.Name]++
		for _, name := range fields {
			if !keys[name] {
				t.Errorf("app.go: api.%s literal at %s does not set %s", sel.Sel.Name, fset.Position(lit.Pos()), name)
			}
		}
		return true
	})
	for name := range want {
		if seen[name] == 0 {
			t.Errorf("app.go: no api.%s literal found; the wiring test needs updating", name)
		}
	}
}
