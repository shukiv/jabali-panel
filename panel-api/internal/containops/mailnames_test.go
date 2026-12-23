package containops

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

type mailDomains struct {
	byUser map[string][]models.Domain
	err    error
}

func (m mailDomains) ListByUserID(_ context.Context, id string, _ repository.ListOptions) ([]models.Domain, int64, error) {
	l := m.byUser[id]
	return l, int64(len(l)), m.err
}

type mailAliases map[string][]string

func (m mailAliases) ListHostnamesByDomainID(_ context.Context, id string) ([]string, error) {
	return m[id], nil
}

func TestMailDomainNames_AliasIDNDedupeSortedRefused(t *testing.T) {
	d := MailNameDeps{
		Domains: mailDomains{byUser: map[string][]models.Domain{
			"u1": {{ID: "d1", Name: "B.Example.com."}, {ID: "d2", Name: "bad_name"}},
			"u2": {{ID: "d3", Name: "a.example.com"}},
		}},
		Aliases: mailAliases{"d1": {"münchen.example", "a.example.com"}},
	}
	names, leftOut, err := MailDomainNames(context.Background(), d, []string{"u1", "u2"})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"a.example.com", "b.example.com", "xn--mnchen-3ya.example"}
	if !reflect.DeepEqual(names, want) {
		t.Fatalf("names=%v want %v", names, want)
	}
	if len(leftOut) != 1 || leftOut[0] != "bad_name refused by name check" {
		t.Fatalf("leftOut=%v", leftOut)
	}
}

func TestMailDomainNames_RepoErrorReturnsNoNames(t *testing.T) {
	names, _, err := MailDomainNames(context.Background(),
		MailNameDeps{Domains: mailDomains{err: errors.New("db down")}}, []string{"u1"})
	if err == nil || names != nil {
		t.Fatalf("names=%v err=%v", names, err)
	}
}

func TestCheckMailName(t *testing.T) {
	if n, r := CheckMailName("Example.COM."); n != "example.com" || r != "" {
		t.Fatalf("got %q %q", n, r)
	}
	if n, r := CheckMailName("nodot"); n != "" || r == "" {
		t.Fatalf("got %q %q", n, r)
	}
}

type bigMailDomains struct{ total int64 }

func (b bigMailDomains) ListByUserID(context.Context, string, repository.ListOptions) ([]models.Domain, int64, error) {
	return nil, b.total, nil
}

func TestMailDomainNames_PerUserLimitIsErrTooManyMailNames(t *testing.T) {
	_, _, err := MailDomainNames(context.Background(), MailNameDeps{Domains: bigMailDomains{total: mailDomainListLimit + 1}}, []string{"u1"})
	if !errors.Is(err, ErrTooManyMailNames) {
		t.Fatalf("err=%v", err)
	}
}

func TestMailDomainNames_TotalLimitIsErrTooManyMailNames(t *testing.T) {
	doms := make([]models.Domain, MaxMailNames+1)
	for i := range doms {
		doms[i] = models.Domain{ID: "d", Name: fmt.Sprintf("h%d.example.com", i)}
	}
	_, _, err := MailDomainNames(context.Background(), MailNameDeps{Domains: mailDomains{byUser: map[string][]models.Domain{"u1": doms}}}, []string{"u1"})
	if !errors.Is(err, ErrTooManyMailNames) {
		t.Fatalf("err=%v", err)
	}
}
