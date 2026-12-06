package appsecops

import (
	"context"
	"testing"
)

// SyncHost is the lifecycle fast path used after delete, create and rename:
// it applies only when the old name may still be rendered.
func TestSyncHost_AppliesOnlyWhenTheNameWasRendered(t *testing.T) {
	saved := lastRenderedHosts
	t.Cleanup(func() { lastRenderedHosts = saved })

	t.Run("unknown last-rendered set applies", func(t *testing.T) {
		e := newEnv()
		lastRenderedHosts = nil
		if err := SyncHost(context.Background(), e.deps, "shop.example"); err != nil {
			t.Fatal(err)
		}
		if e.agent.calls != 1 {
			t.Fatalf("agent calls = %d, want 1", e.agent.calls)
		}
	})

	t.Run("a set without the name makes no agent call", func(t *testing.T) {
		e := newEnv()
		lastRenderedHosts = map[string]struct{}{"other.example": {}}
		if err := SyncHost(context.Background(), e.deps, "shop.example"); err != nil {
			t.Fatal(err)
		}
		if e.agent.calls != 0 {
			t.Fatalf("agent calls = %d, want 0", e.agent.calls)
		}
	})

	t.Run("a set with www.name applies", func(t *testing.T) {
		e := newEnv()
		lastRenderedHosts = map[string]struct{}{"www.shop.example": {}}
		if err := SyncHost(context.Background(), e.deps, "Shop.Example"); err != nil {
			t.Fatal(err)
		}
		if e.agent.calls != 1 {
			t.Fatalf("agent calls = %d, want 1", e.agent.calls)
		}
	})
}
