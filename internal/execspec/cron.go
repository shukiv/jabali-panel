package execspec

import (
	"errors"
	"fmt"
	"os"
	"regexp"
	"strings"
)

// Each ExecStart gets the entire cron EnvironmentFile. Only its own
// command should reach the program it starts.
const (
	HTTPTriggerURL = "JABALI_HTTP_TRIGGER_URL"
	RootCron       = "JABALI_ROOT_CRON"
)

var cronIndex = regexp.MustCompile(`^[0-9]{1,2}$`)

// TakeCronValue reads one indexed command and removes all command variables
// before any further checks or exec, including on invalid input.
func TakeCronValue(prefix string, args []string) (string, error) {
	valid := len(args) == 1 && cronIndex.MatchString(args[0])
	var key, raw string
	var found bool
	if valid {
		key = prefix + "_" + args[0]
		raw, found = os.LookupEnv(key)
	}
	for _, entry := range os.Environ() {
		name, _, _ := strings.Cut(entry, "=")
		if strings.HasPrefix(name, EnvVar) || strings.HasPrefix(name, HTTPTriggerURL) || strings.HasPrefix(name, RootCron) {
			if err := os.Unsetenv(name); err != nil {
				return "", fmt.Errorf("unset cron variable: %w", err)
			}
		}
	}
	if !valid {
		return "", errors.New("expected a single one- or two-digit cron index")
	}
	if !found {
		return "", fmt.Errorf("%s is not set", key)
	}
	return raw, nil
}
