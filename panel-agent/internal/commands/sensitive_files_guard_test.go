package commands

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// TestNoGroupReadableModeForSecretFiles is a static guard: no code in the agent
// (or the shared internal/ packages it uses) may hand a hard-coded 0640 to a
// call that writes or chmods a secret file (sensitiveBasenames). Such files
// stay owner-only; use sensitiveFileMode instead of a literal.
//
// A path counts as a secret file when a filepath.Join names a secret basename
// as one of its elements, or when a value is derived from such a path in the
// same function (a variable, an opened descriptor). A call is flagged when it
// uses such a value (as receiver or argument) and also takes 0640, 0o640 or
// "0640" as an argument. Names merely ending in a secret basename (root-owned
// "<id>.env" files under /etc) are not tenant secret files and are not matched.
func TestNoGroupReadableModeForSecretFiles(t *testing.T) {
	var found []string
	for _, root := range []string{"../..", "../../../internal"} {
		err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				if d.Name() == "testdata" || d.Name() == "vendor" {
					return filepath.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			fset := token.NewFileSet()
			f, perr := parser.ParseFile(fset, path, nil, 0)
			if perr != nil {
				return perr
			}
			for _, decl := range f.Decls {
				found = append(found, secretModeViolations(fset, decl)...)
			}
			return nil
		})
		if err != nil {
			t.Fatalf("walk %s: %v", root, err)
		}
	}
	for _, v := range found {
		t.Errorf("%s: group-readable 0640 for a secret file; use sensitiveFileMode", v)
	}
}

// secretModeViolations reports the calls in one top-level declaration that
// pass a 0640 mode for a secret-file path.
func secretModeViolations(fset *token.FileSet, decl ast.Decl) []string {
	tainted := map[string]bool{}
	var out []string
	ast.Inspect(decl, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.AssignStmt:
			if anySecret(x.Rhs, tainted) {
				taintIdents(x.Lhs, tainted)
			}
		case *ast.ValueSpec:
			if anySecret(x.Values, tainted) {
				for _, id := range x.Names {
					taintIdents([]ast.Expr{id}, tainted)
				}
			}
		case *ast.CallExpr:
			if id, ok := x.Fun.(*ast.Ident); ok && id.Name == "sensitiveFileMode" {
				return true // the sanctioned way to pass a default mode
			}
			if !anyGroupReadMode(x.Args) {
				return true
			}
			if refersToSecret(x.Fun, tainted) || anySecret(x.Args, tainted) {
				out = append(out, fset.Position(x.Pos()).String())
			}
		}
		return true
	})
	return out
}

func taintIdents(lhs []ast.Expr, tainted map[string]bool) {
	for _, e := range lhs {
		if id, ok := e.(*ast.Ident); ok && id.Name != "_" && id.Name != "err" {
			tainted[id.Name] = true
		}
	}
}

func anySecret(exprs []ast.Expr, tainted map[string]bool) bool {
	for _, e := range exprs {
		if refersToSecret(e, tainted) {
			return true
		}
	}
	return false
}

// refersToSecret reports whether e contains a filepath.Join that names a secret
// basename as an element, or an identifier already derived from one.
func refersToSecret(e ast.Node, tainted map[string]bool) bool {
	hit := false
	ast.Inspect(e, func(n ast.Node) bool {
		if hit {
			return false
		}
		switch x := n.(type) {
		case *ast.Ident:
			hit = tainted[x.Name]
		case *ast.CallExpr:
			if sel, ok := x.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "Join" {
				for _, a := range x.Args {
					if s, ok := stringLit(a); ok && sensitiveBasenames[s] {
						hit = true
					}
				}
			}
		}
		return !hit
	})
	return hit
}

// anyGroupReadMode reports whether an argument is a 0640 literal, directly or
// through a one-argument conversion such as uint32(0640) or os.FileMode(0o640).
func anyGroupReadMode(args []ast.Expr) bool {
	for _, a := range args {
		if c, ok := a.(*ast.CallExpr); ok && len(c.Args) == 1 {
			a = c.Args[0]
		}
		lit, ok := a.(*ast.BasicLit)
		if !ok {
			continue
		}
		switch lit.Kind {
		case token.INT:
			if v := strings.ToLower(lit.Value); v == "0640" || v == "0o640" {
				return true
			}
		case token.STRING:
			if s, _ := strconv.Unquote(lit.Value); s == "0640" {
				return true
			}
		}
	}
	return false
}

func stringLit(e ast.Expr) (string, bool) {
	lit, ok := e.(*ast.BasicLit)
	if !ok || lit.Kind != token.STRING {
		return "", false
	}
	s, err := strconv.Unquote(lit.Value)
	return s, err == nil
}
