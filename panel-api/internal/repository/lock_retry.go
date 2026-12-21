package repository

import (
	"context"
	"errors"
	"time"

	"github.com/go-sql-driver/mysql"
	"gorm.io/gorm"
)

const (
	mysqlErrRecordChanged = 1020 // ER_CHECKREAD: the locked record is not in the transaction's read view
	mysqlErrDeadlock      = 1213 // ER_LOCK_DEADLOCK
	lockConflictTries     = 3
)

// retryLockConflict runs fn, a whole transaction, again while it fails with a
// deadlock or with MariaDB's "record has changed since last read" (snapshot
// isolation, on by default since 11.6.2). MariaDB asks for both to be handled
// by restarting the transaction. fn must re-read everything it uses: nothing
// from a failed run may be kept.
func retryLockConflict(ctx context.Context, fn func() error) error {
	var err error
	for try := 0; try < lockConflictTries; try++ {
		if try > 0 {
			select {
			case <-ctx.Done():
				return err
			case <-time.After(time.Duration(try) * 10 * time.Millisecond):
			}
		}
		err = fn()
		var my *mysql.MySQLError
		if !errors.As(err, &my) || (my.Number != mysqlErrDeadlock && my.Number != mysqlErrRecordChanged) {
			return err
		}
	}
	return err
}

// inLockRetryTx runs fn in one transaction, restarted on a lock conflict.
func inLockRetryTx(ctx context.Context, db *gorm.DB, fn func(tx *gorm.DB) error) error {
	return retryLockConflict(ctx, func() error { return db.WithContext(ctx).Transaction(fn) })
}
