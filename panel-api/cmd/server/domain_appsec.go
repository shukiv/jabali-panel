package main

import (
	"context"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/appsecops"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

func cliAppSecSync(ctx context.Context, name string) error {
	if err := initAgent(); err != nil {
		return err
	}
	return appsecops.SyncHost(ctx, appsecops.Deps{
		Agent:      sharedAgent,
		Exclusions: repository.NewCRSRuleExclusionRepository(sharedDB),
		HostModes:  repository.NewCRSHostModeRepository(sharedDB),
	}, name)
}
