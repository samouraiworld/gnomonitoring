package api

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5/pgconn"
	"gorm.io/gorm"
)

// dbErrorSummary describes a database error for a log line without quoting
// its text: a PostgreSQL error's message and detail can hold row values (a
// webhook URL with its token, for example), and so can some client-side
// driver errors. For a *pgconn.PgError it gives the severity, SQLSTATE,
// constraint and table; for anything else, a known cause or the Go type of
// the innermost error.
func dbErrorSummary(err error) string {
	var pgErr *pgconn.PgError
	switch {
	case err == nil:
		return "<nil>"
	case errors.As(err, &pgErr):
		return fmt.Sprintf("postgres %s SQLSTATE %s (constraint %q, table %q)",
			pgErr.Severity, pgErr.Code, pgErr.ConstraintName, pgErr.TableName)
	case errors.Is(err, context.DeadlineExceeded):
		return "context deadline exceeded"
	case errors.Is(err, context.Canceled):
		return "context canceled"
	case errors.Is(err, gorm.ErrRecordNotFound):
		return "record not found"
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
