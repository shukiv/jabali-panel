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
				typeName := compositeTypeName(n.Type)
				if typeName != "AccessClaims" && typeName != "Caller" {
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
						allowed := typeName == "AccessClaims" && base == "auth_kratos.go" || typeName == "Caller" && base == "authz.go"
						if !allowed {
							t.Errorf("%s.IsReseller is assigned in %s; only auth_kratos.go and authz.FromClaims may assign it", typeName, path)
						}
					case "ImpersonatorIsAdmin", "ImpersonatedBy":
						allowed := typeName == "AccessClaims" && base == "impersonation.go" || typeName == "Caller" && base == "authz.go"
						if !allowed {
							t.Errorf("%s.%s is assigned in %s; use impersonation.go or authz.FromClaims", typeName, key.Name, path)
						}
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

func TestGuard_ResellerClaimReads(t *testing.T) {
	dirs := map[string]string{"internal/api": "../api", "cmd/server": "../../cmd/server", "internal/middleware": "../middleware"}
	claimsReads, callerReads, err := inlineFieldReads(dirs, "IsReseller")
	if err != nil {
		t.Fatal(err)
	}
	for file, n := range claimsReads {
		t.Errorf("%s reads AccessClaims.IsReseller %d time(s); read it only in authz", file, n)
	}
	for file, n := range callerReads {
		t.Errorf("%s reads Caller.IsReseller %d time(s); ask authz.CanManageCustomers", file, n)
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

// inlineAdminReads type-checks each directory's non-test Go files and counts,
// per file, the reads of the IsAdmin field of auth.AccessClaims and, apart,
// of authz.Caller.
func inlineAdminReads(dirs map[string]string) (claimsReads, callerReads map[string]int, err error) {
	return inlineFieldReads(dirs, "IsAdmin")
}

func inlineFieldReads(dirs map[string]string, field string) (claimsReads, callerReads map[string]int, err error) {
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
				if s.Kind() != types.FieldVal || sel.Sel.Name != field {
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
