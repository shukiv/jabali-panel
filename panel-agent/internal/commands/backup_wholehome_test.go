package commands

import (
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/internal/backup"
)

func TestWholeHomeSnapshot(t *testing.T) {
	cases := []struct {
		paths []string
		ok    bool
	}{
		{[]string{"/home/u"}, true},
		{[]string{"/home/u/a"}, false},
		{[]string{"/home/u", "/home/u/a"}, false},
		{[]string{}, false},
		{[]string{"/home/../etc"}, false},
		{[]string{"/etc"}, false},
		{[]string{"/home/u/"}, false},
		{[]string{"/home/U$"}, false},
	}
	for _, c := range cases {
		err := wholeHomeSnapshot(&backup.Snapshot{Paths: c.paths})
		if (err == nil) != c.ok {
			t.Errorf("%v: err=%v want ok=%v", c.paths, err, c.ok)
		}
	}
	if wholeHomeSnapshot(nil) == nil {
		t.Error("nil snapshot accepted")
	}
}
