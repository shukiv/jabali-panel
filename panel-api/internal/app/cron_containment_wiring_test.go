package app

import (
	"os"
	"strings"
	"testing"
)

// Each place app.go builds a config that reaches the Cron Job Intake or a
// suspension hands it the containment repository; left out, a contained
// account's cron jobs would still be installed or run on demand.
func TestApp_WiresTheContainmentIntoCronPaths(t *testing.T) {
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
	for _, call := range []string{"api.RegisterCronRoutes(v1, api.CronHandlerConfig{", "appCfg := api.ApplicationHandlerConfig{", "userCfg := api.UserHandlerConfig{", "api.RegisterAutomation(autoGroup, api.AutomationConfig{"} {
		i := strings.Index(src, call)
		if i < 0 {
			t.Errorf("%s not found in app.go", call)
			continue
		}
		end := strings.Index(src[i:], "\n\t\t\t}")
		if end < 0 {
			end = len(src) - i
		}
		if !strings.Contains(src[i:i+end], "AccountContainments:") {
			t.Errorf("%s does not set AccountContainments", call)
		}
	}
}
