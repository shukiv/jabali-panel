package dockerapp

import (
	"errors"
	"strings"
	"testing"
)

func renderWithResources(t *testing.T, mem, cpu string) (string, error) {
	t.Helper()
	cat, _ := LoadDir(repoCatalogDir(t))
	vw, ok := cat.Get("vaultwarden")
	if !ok {
		t.Fatal("vaultwarden missing from catalog")
	}
	return Render(vw, RenderParams{
		Slug:         "vaultwarden",
		Name:         "vault-prod",
		Domain:       "vault.example.com",
		ImageChannel: "vaultwarden/server:latest",
		DataRoot:     "/var/lib/jabali/docker-apps/vaultwarden",
		CPULimit:     cpu,
		MemoryLimit:  mem,
		Ports: map[string]RuntimePort{
			"http": {HostPort: 10001, ContainerPort: 80, BindInterface: "127.0.0.1", Protocol: "tcp"},
		},
		Env: map[string]string{"SIGNUPS_ALLOWED": "false", "ADMIN_TOKEN": "secret123"},
	})
}

func TestRender_RefusesInvalidResourceValues(t *testing.T) {
	bad := []string{"512m\n    privileged: true", "1g # x", "abc", "-1", "NaN", "0"}
	for _, v := range bad {
		if _, err := renderWithResources(t, v, ""); err == nil {
			t.Errorf("memory %q must be refused", v)
		}
		if _, err := renderWithResources(t, "", v); err == nil {
			t.Errorf("cpu %q must be refused", v)
		}
	}
	if _, err := renderWithResources(t, "", "1e3"); err == nil {
		t.Error(`cpu "1e3" must be refused`)
	}
}

func TestRender_AcceptsValidResourceValues(t *testing.T) {
	for _, v := range []string{"512m", "1g", "1024"} {
		if _, err := renderWithResources(t, v, ""); err != nil {
			t.Errorf("memory %q must render: %v", v, err)
		}
	}
	for _, v := range []string{"0.5", "2", ""} {
		if _, err := renderWithResources(t, "", v); err != nil {
			t.Errorf("cpu %q must render: %v", v, err)
		}
	}
	if _, err := renderWithResources(t, "", ""); err != nil {
		t.Errorf("empty values must render: %v", err)
	}
	if out, err := renderWithResources(t, "1024", ""); err != nil || !strings.Contains(out, "1024m") {
		t.Errorf(`memory "1024" must become 1024m: %v`, err)
	}
}

func TestValidateResourceValues_WrapsSentinel(t *testing.T) {
	for _, tc := range []struct{ mem, cpu, want string }{
		{"2 g", "", "2 g"},
		{"", "1,5", "1,5"},
	} {
		err := ValidateResourceValues(tc.mem, tc.cpu)
		if !errors.Is(err, ErrInvalidResources) {
			t.Fatalf("(%q,%q): err %v, want ErrInvalidResources", tc.mem, tc.cpu, err)
		}
		if !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("(%q,%q): err %q does not name the value", tc.mem, tc.cpu, err)
		}
	}
}
