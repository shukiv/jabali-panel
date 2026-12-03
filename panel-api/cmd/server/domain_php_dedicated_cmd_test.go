package main

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// GH #2680 phase 2: the set command refuses bad flag combinations before it
// touches the database.
func TestDomainPHPDedicatedSetFlagValidation(t *testing.T) {
	cases := []struct {
		name  string
		flags map[string]string
		args  []string
	}{
		{"neither on nor off", map[string]string{}, []string{"ex.test"}},
		{"both on and off", map[string]string{"on": "true", "off": "true"}, []string{"ex.test"}},
		{"all with on", map[string]string{"all": "true", "on": "true"}, nil},
		{"cpu not a number", map[string]string{"on": "true", "cpu": "fast"}, []string{"ex.test"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cmd := newDomainPHPDedicatedSetCmd()
			cmd.SetContext(context.Background())
			for k, v := range tc.flags {
				require.NoError(t, cmd.Flags().Set(k, v))
			}
			err := cmd.RunE(cmd, tc.args)
			assert.Error(t, err)
		})
	}
}

// An omitted --cpu keeps the current cap, --cpu default clears it, a number sets it.
func TestDedicatedCPUWrite(t *testing.T) {
	cur := uint32(30)
	seven := uint32(7)
	assert.Equal(t, &cur, dedicatedCPUWrite(false, nil, &cur), "omitted keeps the cap")
	assert.Nil(t, dedicatedCPUWrite(false, nil, nil), "omitted keeps no cap")
	assert.Nil(t, dedicatedCPUWrite(true, nil, &cur), "--cpu default clears it")
	assert.Equal(t, &seven, dedicatedCPUWrite(true, &seven, &cur), "--cpu N sets it")
}

// Only an on/off change re-applies the pool. A CPU-only change is a DB write that
// the limits sync applies with php.pool.cpu, so PHP is not reloaded.
func TestDedicatedNeedsPoolApply(t *testing.T) {
	assert.True(t, dedicatedNeedsPoolApply(false, true), "turning it on")
	assert.True(t, dedicatedNeedsPoolApply(true, false), "turning it off")
	assert.False(t, dedicatedNeedsPoolApply(true, true), "CPU change while on")
	assert.False(t, dedicatedNeedsPoolApply(false, false), "already off")
}
