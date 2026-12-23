package main

import (
	"reflect"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

type cliWiringUsers struct{ repository.UserRepository }

// TestCLIUserDeleteDepsWired builds the delete deps the way `jabali user
// delete` does and fails when a field a delete of a contained account needs
// is nil.
func TestCLIUserDeleteDepsWired(t *testing.T) {
	d := cliUserDeleteDeps(cliWiringUsers{}, nil, nil)
	v := reflect.ValueOf(d)
	for _, name := range []string{
		"AccountContainments", "Users", "Domains", "UserTeardowns", "WebDomainAliases",
		"DomainTeardowns", "DockerApps", "PortAllocations", "Packages", "Resellers",
	} {
		if f := v.FieldByName(name); !f.IsValid() || f.IsNil() {
			t.Errorf("userops.Deps.%s is nil in the CLI delete path", name)
		}
	}
}
