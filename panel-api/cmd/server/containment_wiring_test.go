package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"testing"
)

// Every CLI construction of domainops.CreateDeps must hand it the containment
// reader, or the CLI creates domains for a contained account. A literal that
// leaves the field out compiles and silently skips the refusal.
func TestCreateDepsCarryTheContainmentReader(t *testing.T) {
	for _, name := range []string{"cli_create.go", "migrate_pull_cmd.go"} {
		file, err := parser.ParseFile(token.NewFileSet(), name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		found := 0
		ast.Inspect(file, func(n ast.Node) bool {
			lit, ok := n.(*ast.CompositeLit)
			if !ok {
				return true
			}
			sel, ok := lit.Type.(*ast.SelectorExpr)
			if !ok || sel.Sel.Name != "CreateDeps" {
				return true
			}
			found++
			for _, el := range lit.Elts {
				if kv, _ := el.(*ast.KeyValueExpr); kv != nil && kv.Key.(*ast.Ident).Name == "Containments" {
					return true
				}
			}
			t.Errorf("%s: domainops.CreateDeps literal at %v has no Containments", name, lit.Pos())
			return true
		})
		if found == 0 {
			t.Errorf("%s: no domainops.CreateDeps literal found", name)
		}
	}
}
