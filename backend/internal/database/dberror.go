package database

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"net"

	"github.com/jackc/pgx/v5/pgconn"
	"gorm.io/gorm"
)

// knownErrors are errors whose text quotes no value, so it is logged as is.
var knownErrors = []error{
	context.DeadlineExceeded, context.Canceled,
	gorm.ErrRecordNotFound, gorm.ErrInvalidTransaction, gorm.ErrInvalidDB,
	gorm.ErrDuplicatedKey, gorm.ErrForeignKeyViolated, gorm.ErrCheckConstraintViolated,
	net.ErrClosed, sql.ErrNoRows, sql.ErrTxDone, sql.ErrConnDone, driver.ErrBadConn,
}

// ErrorSummary describes a database error for a log line without quoting
// its text: a PostgreSQL error's message and detail can hold row values (a
// webhook URL with its token, for example), and so can some client-side
// driver errors. For a *pgconn.PgError it gives the severity, SQLSTATE,
// constraint and table; for a known error its text; for a network error its
// operation; for anything else the Go type of the innermost error.
func ErrorSummary(err error) string {
	var pgErr *pgconn.PgError
	var opErr *net.OpError
	if err == nil {
		return "<nil>"
	}
	if errors.As(err, &pgErr) {
		return fmt.Sprintf("postgres %s SQLSTATE %s (constraint %q, table %q)",
			pgErr.Severity, pgErr.Code, pgErr.ConstraintName, pgErr.TableName)
	}
	for _, known := range knownErrors {
		if errors.Is(err, known) {
			return known.Error()
		}
	}
	if errors.As(err, &opErr) {
		return fmt.Sprintf("network error (%s %s)", opErr.Op, opErr.Net)
	}
	inner := err
	for {
		next := errors.Unwrap(inner)
		if next == nil {
			break
		}
		inner = next
	}
	return fmt.Sprintf("database error of type %T", inner)
}
