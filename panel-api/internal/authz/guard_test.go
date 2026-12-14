//go:build !race

// Runs without -race through make test-sweeps (part of make test): it is a
// behaviour sweep, not a concurrency test, and it dominated the race step.

package authz

// The guard: ownership and admin decisions belong in this package. A handler
// or CLI file may not read AccessClaims.IsAdmin or authz.Caller.IsAdmin; it
// asks authz instead (ADR "central authorization").

import (
	"fmt"
	"go/ast"
	"go/build"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// guardDirs are the packages scanned: file name prefix -> directory
// relative to panel-api/internal/authz.
var guardDirs = map[string]string{"internal/api": "../api", "cmd/server": "../../cmd/server"}

func TestGuard_NoInlineAdminDecisions(t *testing.T) {
	if testing.Short() {
		t.Skip("type-checks two packages from source")
	}
	got, callerReads, err := inlineAdminReads(guardDirs)
	if err != nil {
		t.Fatal(err)
	}
	for file, n := range callerReads {
		t.Errorf("%s reads authz.Caller.IsAdmin %d time(s): ask authz (CanActOnUser, CanActOnResource, ListScope, CanManageServer) instead", file, n)
	}
	for file, n := range got {
		t.Errorf("%s reads AccessClaims.IsAdmin %d time(s): ask authz (CanActOnUser, CanActOnResource, ListScope, CanManageServer) instead", file, n)
	}
}

func TestGuard_ResellerClaimWriters(t *testing.T) {
	root := filepath.Clean("../..")
	fset := token.NewFileSet()
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if entry.Name() == ".git" || entry.Name() == "vendor" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		file, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			return err
		}
		base := filepath.Base(path)
		ast.Inspect(file, func(node ast.Node) bool {
			switch n := node.(type) {
			case *ast.CompositeLit:
				if compositeTypeName(n.Type) != "AccessClaims" {
					return true
				}
				for _, elt := range n.Elts {
					kv, ok := elt.(*ast.KeyValueExpr)
					if !ok {
						continue
					}
					key, ok := kv.Key.(*ast.Ident)
					if !ok {
						continue
					}
					switch key.Name {
					case "IsReseller":
						if base != "auth_kratos.go" {
							t.Errorf("IsReseller claim is assigned in %s; only auth_kratos.go may set it", path)
						}
					case "ImpersonatorIsAdmin", "ImpersonatedBy":
						if base != "impersonation.go" {
							t.Errorf("%s claim is assigned in %s; only impersonation.go may set it", key.Name, path)
						}
					}
				}
			case *ast.AssignStmt:
				for _, lhs := range n.Lhs {
					if isResellerRoutesWrite(lhs) && base != "routes.go" && !strings.HasSuffix(base, "_test.go") {
						t.Errorf("ResellerRoutes is assigned/indexed for write in %s; only routes.go and tests may write it", path)
					}
				}
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func compositeTypeName(expr ast.Expr) string {
	switch e := expr.(type) {
	case *ast.Ident:
		return e.Name
	case *ast.SelectorExpr:
		return e.Sel.Name
	case *ast.StarExpr:
		return compositeTypeName(e.X)
	default:
		return ""
	}
}

func isResellerRoutesWrite(expr ast.Expr) bool {
	switch e := expr.(type) {
	case *ast.Ident:
		return e.Name == "ResellerRoutes"
	case *ast.IndexExpr:
		id, ok := e.X.(*ast.Ident)
		return ok && id.Name == "ResellerRoutes"
	case *ast.IndexListExpr:
		id, ok := e.X.(*ast.Ident)
		return ok && id.Name == "ResellerRoutes"
	default:
		return false
	}
}

// inlineAdminReads type-checks each directory's non-test Go files and counts,
// per file, the reads of the IsAdmin field of auth.AccessClaims and, apart,
// of authz.Caller.
func inlineAdminReads(dirs map[string]string) (claimsReads, callerReads map[string]int, err error) {
	fset := token.NewFileSet()
	imp := importer.ForCompiler(fset, "source", nil)
	claimsReads, callerReads = map[string]int{}, map[string]int{}
	for label, dir := range dirs {
		pkgs, err := parser.ParseDir(fset, dir, func(fi os.FileInfo) bool {
			// The files a default build compiles (build tags applied).
			ok, err := build.Default.MatchFile(dir, fi.Name())
			return err == nil && ok && !strings.HasSuffix(fi.Name(), "_test.go")
		}, parser.SkipObjectResolution)
		if err != nil {
			return nil, nil, err
		}
		for _, p := range pkgs {
			var files []*ast.File
			for _, f := range p.Files {
				files = append(files, f)
			}
			info := &types.Info{Selections: map[*ast.SelectorExpr]*types.Selection{}}
			conf := types.Config{Importer: imp}
			if _, err := conf.Check(p.Name, fset, files, info); err != nil {
				return nil, nil, fmt.Errorf("type-check %s: %w", dir, err)
			}
			for sel, s := range info.Selections {
				if s.Kind() != types.FieldVal || sel.Sel.Name != "IsAdmin" {
					continue
				}
				key := label + "/" + filepath.Base(fset.Position(sel.Pos()).Filename)
				switch {
				case isNamed(s.Recv(), "AccessClaims", "/panel-api/internal/auth"):
					claimsReads[key]++
				case isNamed(s.Recv(), "Caller", "/panel-api/internal/authz"):
					callerReads[key]++
				}
			}
		}
	}
	return claimsReads, callerReads, nil
}

func isNamed(t types.Type, name, pkgSuffix string) bool {
	if p, ok := t.(*types.Pointer); ok {
		t = p.Elem()
	}
	n, ok := t.(*types.Named)
	return ok && n.Obj().Name() == name && n.Obj().Pkg() != nil &&
		strings.HasSuffix(n.Obj().Pkg().Path(), pkgSuffix)
}
