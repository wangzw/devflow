package ledger

import (
	"context"
	"database/sql"
	"errors"
	"strings"

	"gorm.io/gorm"
)

// transactionCanceled reports whether err is an artifact of tx's ended
// context. It only skips internal failure logs; returned errors are still
// normalized at the dbtx transaction boundary. database/sql does not export
// the closed-rows error, so its text is matched as dbtx does.
func transactionCanceled(tx *gorm.DB, err error) bool {
	if err == nil || tx == nil || tx.Statement == nil || tx.Statement.Context == nil {
		return false
	}
	ctxErr := tx.Statement.Context.Err()
	if ctxErr == nil {
		return false
	}
	return errors.Is(err, ctxErr) ||
		errors.Is(err, context.Canceled) ||
		errors.Is(err, context.DeadlineExceeded) ||
		errors.Is(err, sql.ErrTxDone) ||
		strings.Contains(err.Error(), "sql: Rows are closed")
}
