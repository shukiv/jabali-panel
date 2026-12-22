package api

import (
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

// A delete of a contained account needs the containment repository, the alias
// repository and the domain repository; a handler config that drops one on
// the way into userops.Deps leaves the tombstone short.
func TestUserOpsDepsCarryContainmentDeleteFields(t *testing.T) {
	cfg := UserHandlerConfig{
		AccountContainments: repository.NewAccountContainmentRepository(nil),
		WebDomainAliases:    repository.NewWebDomainAliasRepository(nil),
		Domains:             repository.NewDomainRepository(nil),
		UserTeardowns:       repository.NewUserTeardownRepository(nil),
	}
	d := (&userHandler{cfg: cfg}).userOpsDeps()
	if d.AccountContainments == nil || d.WebDomainAliases == nil || d.Domains == nil || d.UserTeardowns == nil {
		t.Fatalf("userOpsDeps dropped a containment delete field: %+v", d)
	}
}

func TestBillingUserOpsDepsCarryContainmentDeleteFields(t *testing.T) {
	cfg := AutomationConfig{
		AccountContainments: repository.NewAccountContainmentRepository(nil),
		WebDomainAliases:    repository.NewWebDomainAliasRepository(nil),
		Domains:             repository.NewDomainRepository(nil),
		UserTeardowns:       repository.NewUserTeardownRepository(nil),
	}
	d := billingUserOpsDeps(cfg)
	if d.AccountContainments == nil || d.WebDomainAliases == nil || d.Domains == nil || d.UserTeardowns == nil {
		t.Fatalf("billingUserOpsDeps dropped a containment delete field: %+v", d)
	}
}
