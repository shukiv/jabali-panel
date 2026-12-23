package app

import (
	"os"
	"strings"
	"testing"
)

// A suspension stops the account's background workers through the repository
// and key the admin API and the automation API are handed. Left out of either
// config, a suspended account's workers would keep running.
func TestApp_WiresTheWorkersIntoSuspension(t *testing.T) {
	b, err := os.ReadFile("app.go")
	if err != nil {
		t.Fatal(err)
	}
	var kept []string
	for _, ln := range strings.Split(string(b), "\n") {
		if i := strings.Index(ln, "//"); i >= 0 {
			ln = ln[:i]
		}
		kept = append(kept, ln)
	}
	src := strings.Join(kept, "\n")
	for call, fields := range map[string][]string{
		"userCfg := api.UserHandlerConfig{":                       {"BackgroundWorkers:", "SSOKey:"},
		"api.RegisterAutomation(autoGroup, api.AutomationConfig{": {"BackgroundWorkers:", "Key:"},
	} {
		i := strings.Index(src, call)
		if i < 0 {
			t.Errorf("%s not found in app.go", call)
			continue
		}
		end := strings.Index(src[i:], "\n\t\t\t}")
		if end < 0 {
			end = len(src) - i
		}
		for _, f := range fields {
			if !strings.Contains(src[i:i+end], f) {
				t.Errorf("%s does not set %s", call, f)
			}
		}
	}
}
