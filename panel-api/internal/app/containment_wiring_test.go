package app

import (
	"go/ast"
	"go/parser"
	"go/token"
	"testing"
)

// Every production construction of a handler config that refuses work while
// an account is contained must hand it the containment reader. A literal
// that leaves the field out compiles and silently skips the refusal (C2a
// shipped code that was never wired), so this reads the literals in app.go.
func TestContainmentReaderIsWiredIntoEveryHandlerConfig(t *testing.T) {
	file, err := parser.ParseFile(token.NewFileSet(), "app.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	// config type -> the field that carries the containment reader
	wiredKeys := map[string]string{
		"DomainHandlerConfig":    "Containments",
		"PythonAppHandlerConfig": "Containments",
		"AutomationConfig":       "AccountContainments",
	}
	seen := map[string]int{}
	ast.Inspect(file, func(n ast.Node) bool {
		lit, ok := n.(*ast.CompositeLit)
		if !ok {
			return true
		}
		sel, ok := lit.Type.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		key := wiredKeys[sel.Sel.Name]
		if key == "" {
			return true
		}
		seen[sel.Sel.Name]++
		for _, el := range lit.Elts {
			kv, _ := el.(*ast.KeyValueExpr)
			if kv == nil || kv.Key.(*ast.Ident).Name != key {
				continue
			}
			if v, ok := kv.Value.(*ast.SelectorExpr); ok && v.Sel.Name == "AccountContainments" {
				return true
			}
		}
		t.Errorf("%s literal at %v does not set %s: deps.AccountContainments", sel.Sel.Name, lit.Pos(), key)
		return true
	})
	if seen["DomainHandlerConfig"] < 2 || seen["PythonAppHandlerConfig"] < 1 || seen["AutomationConfig"] < 1 {
		t.Errorf("expected the domain (x2) and python app configs in app.go, saw %v", seen)
	}
}
