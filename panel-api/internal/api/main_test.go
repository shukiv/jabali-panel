package api

import (
	"os"
	"testing"
)

// The free space of the machine running the tests is not a test input: with
// the real check, a nearly full disk would fail every test that stages a
// restore chunk. A test of the refusal sets its own.
func TestMain(m *testing.M) {
	restoreReserveCheck = func(string, int64) error { return nil }
	os.Exit(m.Run())
}
