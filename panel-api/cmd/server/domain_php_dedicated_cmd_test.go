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
