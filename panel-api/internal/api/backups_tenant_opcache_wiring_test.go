package api

import (
	"os"
	"strings"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

// GH #2964: the tenant's OPcache layer rides in every backup. The producers
// read it from the handler config, so a config that app.go builds without it
// leaves the layer out of every backup and restore made through the API, with
// no message. backupmetadata's own tests fill Deps in by hand and cannot see
// that gap; this pins it where the configs are built.

// The admin and the tenant handler hand the layer to the shared builder, and
// the admin restore hands it to the restore rebuild.
func TestBackupProducers_CarryTheTenantOpcacheLayer(t *testing.T) {
	layer := struct {
		repository.PHPPoolTenantOpcacheRepository
	}{}
	if got := (BackupHandlerConfig{PHPPoolTenantOpcache: layer}).metadataDeps().PHPPoolTenantOpcache; got != layer {
		t.Fatalf("admin backup: builder tenant OPcache store %v, want the handler's", got)
	}
	if got := (MeBackupsHandlerConfig{PHPPoolTenantOpcache: layer}).metadataDeps().PHPPoolTenantOpcache; got != layer {
		t.Fatalf("tenant backup: builder tenant OPcache store %v, want the handler's", got)
	}
	h := &backupHandler{cfg: BackupHandlerConfig{PHPPoolTenantOpcache: layer}}
	if got := h.restoreMetadataDeps(nil).PHPPoolTenantOpcache; got != layer {
		t.Fatalf("admin restore: rebuild tenant OPcache store %v, want the handler's", got)
	}
}

// The panel wires the layer into both handler configs, and the commands that
// build backupmetadata.Deps themselves wire it too.
func TestBackupWiring_PassesTheTenantOpcacheLayer(t *testing.T) {
	src, err := os.ReadFile("../app/app.go")
	if err != nil {
		t.Fatal(err)
	}
	s := string(src)
	for _, lit := range []string{"api.BackupHandlerConfig{", "api.MeBackupsHandlerConfig{"} {
		// The literal runs to the "})" indented as the line that opens it.
		i := strings.Index(s, lit)
		if i < 0 {
			t.Fatalf("app.go: no %s literal", lit)
		}
		line := s[strings.LastIndex(s[:i], "\n")+1 : i]
		indent := line[:len(line)-len(strings.TrimLeft(line, "\t"))]
		j := strings.Index(s[i:], "\n"+indent+"})")
		if j < 0 || !strings.Contains(s[i:i+j], "PHPPoolTenantOpcache:") {
			t.Errorf("app.go: %s must wire PHPPoolTenantOpcache", lit)
		}
	}
	for _, file := range []string{
		"../../cmd/server/account_restore_cmd.go",
		"../../cmd/server/backup_scheduler_tick_cmd.go",
		"../../cmd/server/serve.go",
	} {
		b, err := os.ReadFile(file)
		if err != nil || !strings.Contains(string(b), "PHPPoolTenantOpcache:") {
			t.Errorf("%s must wire PHPPoolTenantOpcache", file)
		}
	}
}
