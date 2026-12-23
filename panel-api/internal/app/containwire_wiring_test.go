package app

import (
	"go/ast"
	"go/parser"
	"go/token"
	"testing"
)

// The containment Deps come from containwire.Build, called once, and reach
// the handler config that mounts the contain / release routes. A second
// builder, or a UserHandlerConfig literal that leaves Containment out, would
// run Contain with an effect unwired.
func TestContainwireBuildIsCalledOnceAndFeedsTheUserRoutes(t *testing.T) {
	file, err := parser.ParseFile(token.NewFileSet(), "app.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	builds, userCfgs := 0, 0
	ast.Inspect(file, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.CallExpr:
			if sel, ok := x.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "Build" {
				if pkg, ok := sel.X.(*ast.Ident); ok && pkg.Name == "containwire" {
					builds++
				}
			}
		case *ast.CompositeLit:
			sel, ok := x.Type.(*ast.SelectorExpr)
			if !ok || sel.Sel.Name != "UserHandlerConfig" {
				return true
			}
			userCfgs++
			set := false
			for _, el := range x.Elts {
				if kv, _ := el.(*ast.KeyValueExpr); kv != nil {
					if k, _ := kv.Key.(*ast.Ident); k != nil && k.Name == "Containment" {
						set = true
					}
				}
			}
			if !set {
				t.Errorf("UserHandlerConfig literal at %v does not set Containment", x.Pos())
			}
		}
		return true
	})
	if builds != 1 {
		t.Errorf("app.go calls containwire.Build %d times, want exactly 1", builds)
	}
	if userCfgs < 1 {
		t.Error("no UserHandlerConfig literal found in app.go")
	}
}
