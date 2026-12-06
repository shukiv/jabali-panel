package commands

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func withNodeRuntimeRoot(t *testing.T, root string) {
	t.Helper()
	prev := nodeRuntimeRoot
	nodeRuntimeRoot = root
	t.Cleanup(func() { nodeRuntimeRoot = prev })
}

// An app on an installed major runs that major's current release, and its
// PATH puts that release first, after the tenant's own variables.
func TestRenderNodeUnit_InstalledMajor(t *testing.T) {
	withNodeRuntimeRoot(t, "/opt/jabali/node")
	p := validNodeParams()
	p.NodeVersion = "24"
	p.Env = map[string]string{"PATH": "/tenant/bin", "FOO": "bar"}

	unit := renderNodeUnit(p, "/home/alice/apps/api", "/x.env")
	if !strings.Contains(unit, "\nExecStart=/opt/jabali/node/24/current/bin/node server.js\n") {
		t.Fatalf("node unit:\n%s", unit)
	}
	p.AppType, p.Entrypoint = "npm", "start"
	if unit := renderNodeUnit(p, "/home/alice/apps/api", "/x.env"); !strings.Contains(unit, "\nExecStart=/opt/jabali/node/24/current/bin/npm run start\n") {
		t.Fatalf("npm unit:\n%s", unit)
	}

	env := renderNodeEnvFile(p)
	want := "NODE_ENV=production\nFOO=bar\nPATH=/tenant/bin\nPATH=/opt/jabali/node/24/current/bin:/usr/local/bin:/usr/bin:/bin\nPORT=20001\nHOST=127.0.0.1\n"
	if env != want {
		t.Fatalf("env file:\n%s\nwant:\n%s", env, want)
	}
}

func TestValidateNodeAppParams_Majors(t *testing.T) {
	for v, ok := range map[string]bool{"22": true, "24": true, "26": true, "20": false, "25": false, "": false, "24.1.0": false, "../24": false} {
		p := validNodeParams()
		p.NodeVersion = v
		if err := validateNodeAppParams(p); (err == nil) != ok {
			t.Errorf("node_version %q: err = %v, want ok=%v", v, err, ok)
		}
	}
}

// On an installed major npm runs with that major first on PATH, and the
// build marker carries the major, so moving the app to another major
// rebuilds it.
func TestNodeAppBuildStep_InstalledMajorBuildsWithItsPATH(t *testing.T) {
	root := t.TempDir()
	withNodeRuntimeRoot(t, root)
	f := newNodeBuildFixture(t, "01NODEMAJOR24BUILD00000000", map[string]string{
		"package.json":      `{"dependencies":{"express":"^4"}}`,
		"package-lock.json": `{"lockfileVersion":3}`,
	})
	f.p.NodeVersion = "24"
	if st, err := f.build(t); err != nil || st != pythonBuildFinished {
		t.Fatalf("after build: %v, %v", st, err)
	}
	npm := filepath.Join(root, "24", "current", "bin", "npm")
	want := "PATH=" + filepath.Join(root, "24", "current", "bin") + ":/usr/local/bin:/usr/bin:/bin " + npm + " ci --cache=" + f.appRoot + "/.npm --no-audit --no-fund --no-update-notifier --omit=dev"
	if cmds := f.commands(t); len(cmds) != 1 || cmds[0] != want {
		t.Fatalf("commands = %q, want [%q]", cmds, want)
	}
	marker, err := os.ReadFile(filepath.Join(f.stateDir, f.p.AppID+".npmsha"))
	if err != nil || !strings.HasSuffix(strings.TrimSpace(string(marker)), ":node24") {
		t.Fatalf("marker = %q, %v; want it to carry the major", marker, err)
	}
	if st, err := f.step(); err != nil || st != pythonBuildNotNeeded {
		t.Fatalf("converged step = %v, %v", st, err)
	}

	// Moving the app back to 22 changes the key: it builds again.
	f.p.NodeVersion = "22"
	if st, err := f.step(); err != nil || st != pythonBuildRunning {
		t.Fatalf("after the major changed: %v, %v; want a rebuild", st, err)
	}
	waitPythonBuild(t, f.p.AppID)
}
