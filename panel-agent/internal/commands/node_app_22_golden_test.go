package commands

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// An app on Node.js 22 (the system's NodeSource build) renders exactly what it
// rendered before other majors existed: the same env file, unit and build
// marker. A change here restarts every Node.js app on the next reconcile and
// re-runs npm on all of them, so this golden only changes on purpose.
func TestNodeApp22_RendersAsBefore(t *testing.T) {
	p := validNodeParams()
	p.Env = map[string]string{"PATH": "/tenant/bin", "FOO": "bar"}
	envPath := "/etc/jabali/python-apps/01NODEAPP00000000000000000.env"
	if got := renderNodeEnvFile(p); got != golden22Env {
		t.Errorf("env file changed:\n%s\nwant:\n%s", got, golden22Env)
	}
	if got := renderNodeUnit(p, "/home/alice/apps/api", envPath); got != golden22Unit {
		t.Errorf("node unit changed:\n%s\nwant:\n%s", got, golden22Unit)
	}
	p.AppType, p.Entrypoint = "npm", "start"
	if got := renderNodeUnit(p, "/home/alice/apps/api", envPath); got != golden22NpmUnit {
		t.Errorf("npm unit changed:\n%s\nwant:\n%s", got, golden22NpmUnit)
	}
}

// The build marker of a 22 app holds the manifests' sha alone.
func TestNodeApp22_MarkerIsTheManifestSHA(t *testing.T) {
	f := newNodeBuildFixture(t, "01NODEMARKER22000000000000", map[string]string{
		"package.json":      `{"dependencies":{"express":"^4"}}`,
		"package-lock.json": `{"lockfileVersion":3}`,
	})
	if _, err := f.build(t); err != nil {
		t.Fatal(err)
	}
	dir, err := os.Open(f.appRoot)
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	_, sum, _, err := nodeManifests(dir)
	if err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(f.stateDir, f.p.AppID+".npmsha"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(string(got)) != sum {
		t.Fatalf("marker = %q, want the manifest sha %q", got, sum)
	}
}

const golden22Env = `NODE_ENV=production
FOO=bar
PATH=/tenant/bin
PORT=20001
HOST=127.0.0.1
`

const golden22Unit = `[Unit]
Description=Jabali Node.js app 01NODEAPP00000000000000000
After=network.target

[Service]
User=alice
Group=alice
Slice=jabali-user-alice.slice
WorkingDirectory=/home/alice/apps/api
EnvironmentFile=/etc/jabali/python-apps/01NODEAPP00000000000000000.env
ExecStart=/usr/bin/node server.js
Restart=on-failure
RestartSec=3
NoNewPrivileges=true
PrivateTmp=true
InaccessiblePaths=-/run/dbus/system_bus_socket
InaccessiblePaths=-/run/php

[Install]
WantedBy=multi-user.target
`

const golden22NpmUnit = `[Unit]
Description=Jabali Node.js app 01NODEAPP00000000000000000
After=network.target

[Service]
User=alice
Group=alice
Slice=jabali-user-alice.slice
WorkingDirectory=/home/alice/apps/api
EnvironmentFile=/etc/jabali/python-apps/01NODEAPP00000000000000000.env
ExecStart=/usr/bin/npm run start
Restart=on-failure
RestartSec=3
NoNewPrivileges=true
PrivateTmp=true
InaccessiblePaths=-/run/dbus/system_bus_socket
InaccessiblePaths=-/run/php

[Install]
WantedBy=multi-user.target
`
