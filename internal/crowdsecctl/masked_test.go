package crowdsecctl

import (
	"context"
	"testing"
)

// GH #2640: Security off masks crowdsec; only "masked" counts, so a disabled
// crowdsec (a box that went off and on before the fix) is still reloaded.
func TestMasked(t *testing.T) {
	prev := unitFileState
	t.Cleanup(func() { unitFileState = prev })
	for state, want := range map[string]bool{
		"masked": true, "enabled": false, "disabled": false, "": false, "masked-runtime": false,
	} {
		unitFileState = func(context.Context) string { return state }
		if got := Masked(context.Background()); got != want {
			t.Errorf("Masked with is-enabled %q = %v, want %v", state, got, want)
		}
	}
}
