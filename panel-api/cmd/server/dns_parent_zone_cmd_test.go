package main

import (
	"context"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/dnsparent"
)

type pzSetter struct {
	got   *bool
	calls int
}

func (s *pzSetter) SetDNSInParentZone(_ context.Context, _ string, v *bool) error {
	s.calls++
	s.got = v
	return nil
}

func TestDNSParentZoneRun_SetAndShow(t *testing.T) {
	w := newPZWorld()
	w.add("example.com", nil)
	child, _ := w.add("blog.example.com", nil)
	child.DNSInParentZone = nil
	deps := dnsparent.Deps{Domains: w, Zones: pzZones{w}, Records: pzRecords{w},
		DefaultInParent: func(context.Context) (bool, error) { return false, nil }}
	st := &pzSetter{}

	rep, err := dnsParentZoneRun(context.Background(), deps, st, false, child, "")
	if err != nil || st.calls != 0 {
		t.Fatalf("show must not write: err=%v calls=%d", err, st.calls)
	}
	if rep.Setting != "default" || rep.Status != "own_zone" || rep.Reason == nil || *rep.Reason != "off" {
		t.Fatalf("report = %+v", rep)
	}

	rep, err = dnsParentZoneRun(context.Background(), deps, st, false, child, "yes")
	if err != nil {
		t.Fatal(err)
	}
	if st.got == nil || !*st.got || rep.Setting != "yes" || rep.Parent == nil || *rep.Parent != "example.com" {
		t.Fatalf("after --set yes: got=%v report=%+v", st.got, rep)
	}

	if _, err := dnsParentZoneRun(context.Background(), deps, st, false, child, "maybe"); err == nil {
		t.Fatal("an invalid --set must fail")
	}
	if st.calls != 1 {
		t.Fatalf("an invalid --set wrote: calls=%d", st.calls)
	}
}
