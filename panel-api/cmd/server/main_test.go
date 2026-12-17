package main

import (
	"errors"
	"io"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/spf13/cobra"
	"gorm.io/driver/mysql"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func TestRunClosesSharedDB(t *testing.T) {
	tests := []struct {
		name       string
		commandErr error
		wantCode   int
	}{
		{name: "success", wantCode: 0},
		{name: "command error", commandErr: errors.New("command failed"), wantCode: 1},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			raw, mock, err := sqlmock.New()
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = raw.Close() })
			mock.ExpectClose()
			gdb, err := gorm.Open(mysql.New(mysql.Config{
				Conn:                      raw,
				SkipInitializeWithVersion: true,
			}), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
			if err != nil {
				t.Fatal(err)
			}

			previousDB := sharedDB
			previousFactory := rootCmdFactory
			sharedDB = gdb
			rootCmdFactory = func() *cobra.Command {
				cmd := &cobra.Command{Use: "test", RunE: func(*cobra.Command, []string) error { return tt.commandErr }}
				cmd.SetOut(io.Discard)
				cmd.SetErr(io.Discard)
				return cmd
			}
			t.Cleanup(func() {
				sharedDB = previousDB
				rootCmdFactory = previousFactory
			})

			if code := runCLI(); code != tt.wantCode {
				t.Fatalf("run() = %d, want %d", code, tt.wantCode)
			}
			if sharedDB != nil {
				t.Fatal("sharedDB was not cleared after run")
			}
			if err := mock.ExpectationsWereMet(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestCloseSharedDBIsNilSafeAndIdempotent(t *testing.T) {
	if err := closeSharedDB(); err != nil {
		t.Fatalf("closeSharedDB() with nil DB: %v", err)
	}

	raw, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = raw.Close() })
	mock.ExpectClose()
	gdb, err := gorm.Open(mysql.New(mysql.Config{
		Conn:                      raw,
		SkipInitializeWithVersion: true,
	}), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatal(err)
	}
	previousDB := sharedDB
	sharedDB = gdb
	t.Cleanup(func() { sharedDB = previousDB })

	if err := closeSharedDB(); err != nil {
		t.Fatalf("first closeSharedDB(): %v", err)
	}
	if err := closeSharedDB(); err != nil {
		t.Fatalf("second closeSharedDB(): %v", err)
	}
	if sharedDB != nil {
		t.Fatal("sharedDB was not cleared after close")
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}
