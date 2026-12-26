package dbops

import (
	"context"
	"errors"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

type fakeConnLimits struct {
	repository.DBConnLimitRepository
	acct *repository.DBConnLimitAccount
	err  error
}

func (f fakeConnLimits) AccountFor(context.Context, string) (*repository.DBConnLimitAccount, error) {
	return f.acct, f.err
}

type fakeConnSettings struct {
	repository.ServerSettingsRepository
	pg  uint16
	err error
}

func (f fakeConnSettings) Get(context.Context) (*models.ServerSettings, error) {
	if f.err != nil {
		return nil, f.err
	}
	return &models.ServerSettings{PostgresMaxConnectionsPerUser: f.pg}, nil
}

func TestCreateConnectionLimit(t *testing.T) {
	ctx := context.Background()
	acct := &repository.DBConnLimitAccount{Username: "alice", HasPackage: true, PackageCap: 80, PoolSum: 20}
	for _, c := range []struct {
		name   string
		limits repository.DBConnLimitRepository
		set    repository.ServerSettingsRepository
		engine string
		want   int
	}{
		{"mariadb from the owner's package", fakeConnLimits{acct: acct}, nil, "mariadb", 90},
		{"mariadb, owner without a username", fakeConnLimits{}, nil, "mariadb", 50},
		{"mariadb, read failed: none sent", fakeConnLimits{err: errors.New("db")}, nil, "mariadb", 0},
		{"mariadb, nothing wired", nil, nil, "mariadb", 0},
		{"postgres from the setting", nil, fakeConnSettings{pg: 25}, "postgres", 25},
		{"postgres, setting 0: none sent", nil, fakeConnSettings{pg: 0}, "postgres", 0},
		{"postgres, read failed", nil, fakeConnSettings{err: errors.New("db")}, "postgres", 0},
	} {
		if got := CreateConnectionLimit(ctx, c.limits, c.set, "u1", c.engine); got != c.want {
			t.Errorf("%s: got %d, want %d", c.name, got, c.want)
		}
	}
}
