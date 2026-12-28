package commands

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
)

const materializeTestJobID = "01HZ0000000000000000000ABC"

// Preparing a download restores the whole backup to disk, so it does not start
// when the disk is under the host reserve, and nothing is restored.
func TestMaterialize_RefusedUnderHostReserve(t *testing.T) {
	paths := refuseHostReserve(t)

	_, aerr := Default.Dispatch(context.Background(), "backup.materialize",
		json.RawMessage(`{"job_id":"`+materializeTestJobID+`"}`))

	if aerr == nil || aerr.Code != agentwire.CodeUnavailable {
		t.Fatalf("want a %q refusal under the reserve, got %v", agentwire.CodeUnavailable, aerr)
	}
	if len(*paths) == 0 {
		t.Fatal("the host reserve was never checked")
	}
	if _, err := os.Stat(filepath.Join(downloadRoot, materializeTestJobID)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a download folder was made under the reserve: %v", err)
	}
}
