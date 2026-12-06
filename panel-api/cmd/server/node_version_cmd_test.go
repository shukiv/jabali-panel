package main

import "testing"

func TestCheckInstallableMajor(t *testing.T) {
	for major, ok := range map[string]bool{"24": true, "26": true, "22": false, "20": false, "": false, "24.1.0": false, "../24": false} {
		if err := checkInstallableMajor(major); (err == nil) != ok {
			t.Errorf("%q: err = %v, want ok=%v", major, err, ok)
		}
	}
}

// --node-version takes the system's 22 or an allowlisted major; whether that
// major is installed is the agent's to say (cliCheckNodeVersion).
func TestCLINodeCreate_Majors(t *testing.T) {
	for v, ok := range map[string]bool{"22": true, "24": true, "26": true, "20": false, "25": false} {
		appType, entry := "", "server.js"
		if err := cliNodeCreate(&appType, &entry, v, "", false); (err == nil) != ok {
			t.Errorf("%q: err = %v, want ok=%v", v, err, ok)
		}
	}
}
