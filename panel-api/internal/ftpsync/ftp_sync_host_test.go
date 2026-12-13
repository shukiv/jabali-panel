package ftpsync

import (
	"context"
	"encoding/json"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/agent"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

type syncHostAgent struct {
	calls []syncHostCall
	err   error
}

type syncHostCall struct {
	method string
	params any
}

func (a *syncHostAgent) Call(_ context.Context, method string, params any) (json.RawMessage, error) {
	a.calls = append(a.calls, syncHostCall{method: method, params: params})
	if method == "ssh.user.home_chown" && a.err != nil {
		return nil, a.err
	}
	return nil, nil
}

type syncHostFTPRepo struct{}

func (syncHostFTPRepo) List(context.Context) ([]models.FtpAccount, error) {
	return []models.FtpAccount{{UserID: "u1", Username: "shop_sftp", SFTPAccess: true, IsEnabled: true}}, nil
}

type syncHostUserRepo struct {
	repository.UserRepository
	user *models.User
}

func (r syncHostUserRepo) FindByUsername(context.Context, string) (*models.User, error) {
	return r.user, nil
}

func (r syncHostUserRepo) FindByID(context.Context, string) (*models.User, error) {
	return r.user, nil
}

func TestSyncFtpHostAccessPassesRecordedUID(t *testing.T) {
	uid := uint32(1001)
	ag := &syncHostAgent{}
	SyncFtpHostAccess(context.Background(), ag, syncHostFTPRepo{}, syncHostUserRepo{user: &models.User{ID: "u1", Username: strptr("shop"), LinuxUID: &uid}}, nil, nil, "shop")
	if len(ag.calls) < 2 {
		t.Fatalf("calls = %v, want home_chown and sshd_sync", ag.calls)
	}
	params := ag.calls[0].params.(map[string]any)
	if got := params["expected_uid"]; got != uid {
		t.Fatalf("expected_uid = %v, want %d", got, uid)
	}
}

func TestSyncFtpHostAccessGuardRefusalStopsHostSync(t *testing.T) {
	ag := &syncHostAgent{err: &agent.AgentError{Code: agent.CodeFailedPrecondition, Message: "tenant account verification failed: UID mismatch"}}
	SyncFtpHostAccess(context.Background(), ag, syncHostFTPRepo{}, syncHostUserRepo{user: &models.User{ID: "u1", Username: strptr("shop")}}, nil, nil, "shop")
	if len(ag.calls) != 1 || ag.calls[0].method != "ssh.user.home_chown" {
		t.Fatalf("calls = %v, want only refused home_chown", ag.calls)
	}
}
