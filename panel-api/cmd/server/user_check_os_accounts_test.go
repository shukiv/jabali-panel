package main

import "testing"

func TestOSAccountIssue(t *testing.T) {
	recorded := uint32(1001)
	tests := []struct {
		name         string
		uid          *uint32
		current, min uint32
		home, shell  string
		want         string
	}{
		{"matching", &recorded, 1001, 1000, "/home/alice", "/usr/local/bin/jabali-ssh-shell", ""},
		{"missing recorded uid", nil, 1001, 1000, "/home/alice", "/usr/local/bin/jabali-ssh-shell", "uid_not_recorded"},
		{"uid mismatch", &recorded, 1002, 1000, "/home/alice", "/usr/local/bin/jabali-ssh-shell", "uid_mismatch"},
		{"system uid", &recorded, 999, 1000, "/home/alice", "/usr/local/bin/jabali-ssh-shell", "system_uid"},
		{"wrong home", &recorded, 1001, 1000, "/var/lib/alice", "/usr/local/bin/jabali-ssh-shell", "not_panel_made"},
		{"wrong home system uid", &recorded, 0, 1000, "/var/lib/alice", "/usr/local/bin/jabali-ssh-shell", "not_panel_made"},
		{"wrong shell", &recorded, 1001, 1000, "/home/alice", "/bin/bash", "not_panel_made"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := osAccountIssue(tt.uid, tt.current, tt.min, tt.home, tt.shell, "alice"); got != tt.want {
				t.Fatalf("issue=%q, want %q", got, tt.want)
			}
		})
	}
}
