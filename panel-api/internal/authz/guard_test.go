package authz

// The guard: ownership and admin decisions belong in this package. A
// handler that reads AccessClaims.IsAdmin decides inline, which is what the
// conversion PRs remove (ADR "central authorization"). Files that still do
// are listed in guardAllowlist with how many reads they have; the count may
// only go down, and a file not listed may have none. Reading Caller.IsAdmin
// outside this package is the same inline decision and is never allowed.

import (
	"fmt"
	"go/ast"
	"go/build"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// guardDirs are the packages scanned: name in the allowlist -> directory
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
	if os.Getenv("AUTHZ_GUARD_PRINT") != "" {
		keys := make([]string, 0, len(got))
		for k := range got {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			fmt.Printf("\t%q: %d,\n", k, got[k])
		}
	}
	for file, n := range got {
		allowed, ok := guardAllowlist[file]
		switch {
		case !ok:
			t.Errorf("%s reads AccessClaims.IsAdmin %d time(s): ask authz (CanActOnUser, CanActOnResource, ListScope, CanManageServer) instead", file, n)
		case n > allowed:
			t.Errorf("%s reads AccessClaims.IsAdmin %d times, more than its %d in guardAllowlist: ask authz instead", file, n, allowed)
		case n < allowed:
			t.Errorf("%s now reads AccessClaims.IsAdmin %d times: lower its guardAllowlist entry from %d", file, n, allowed)
		}
	}
	for file := range guardAllowlist {
		if _, ok := got[file]; !ok {
			t.Errorf("%s no longer reads AccessClaims.IsAdmin: remove it from guardAllowlist", file)
		}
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
