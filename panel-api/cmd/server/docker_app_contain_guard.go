package main

import (
	"context"
	"errors"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/containops"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

// cliContainments is the containment reader the CLI doors share with the API
// (C2b-4). A var so a test can swap the reader; production builds it on the
// shared DB like every other CLI repository.
var cliContainments = func() containops.ContainmentGetter {
	return repository.NewAccountContainmentRepository(sharedDB)
}

// cliDockerGuard refuses a bring-up (install, start, restart, update, env or
// restore) of a Docker app owned by userID while that owner is contained(docker).
// The error text is the detail the API returns; the command exits non-zero.
func cliDockerGuard(ctx context.Context, userID *string) error {
	if err := containops.DockerGuard(ctx, cliContainments(), userID); err != nil {
		if errors.Is(err, containops.ErrAccountContained) {
			return errors.New(containops.AccountContainedDetail)
		}
		return err
	}
	return nil
}
