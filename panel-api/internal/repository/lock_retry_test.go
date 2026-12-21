package repository

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/go-sql-driver/mysql"
)

func TestRetryLockConflict(t *testing.T) {
	changed := &mysql.MySQLError{Number: 1020, Message: "Record has changed since last read"}
	deadlock := &mysql.MySQLError{Number: 1213, Message: "Deadlock found"}
	dup := &mysql.MySQLError{Number: 1062, Message: "dup"}
	plain := errors.New("plain")
	cases := []struct {
		name     string
		results  []error
		wantRuns int
		want     error
	}{
		{"1020 twice then success", []error{changed, changed, nil}, 3, nil},
		{"wrapped 1020 is retried", []error{fmt.Errorf("update: %w", translate(changed)), nil}, 2, nil},
		{"1213 three times gives up", []error{deadlock, deadlock, deadlock, nil}, 3, deadlock},
		{"1062 runs once", []error{dup, nil}, 1, dup},
		{"a plain error runs once", []error{plain, nil}, 1, plain},
		{"success runs once", []error{nil, plain}, 1, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			runs := 0
			err := retryLockConflict(context.Background(), func() error {
				runs++
				return tc.results[runs-1]
			})
			if runs != tc.wantRuns {
				t.Fatalf("ran %d times, want %d", runs, tc.wantRuns)
			}
			if !errors.Is(err, tc.want) {
				t.Fatalf("got %v, want %v", err, tc.want)
			}
		})
	}
}

func TestRetryLockConflictStopsWhenTheContextIsDone(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	runs := 0
	deadlock := &mysql.MySQLError{Number: 1213}
	err := retryLockConflict(ctx, func() error { runs++; return deadlock })
	if runs != 1 || !errors.Is(err, deadlock) {
		t.Fatalf("ran %d times with %v, want one run and the deadlock", runs, err)
	}
}
