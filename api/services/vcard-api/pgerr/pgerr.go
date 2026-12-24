// Package pgerr names the Postgres errors that are the caller's doing, so the
// repositories can turn them into an answer. Every other database error is
// ours: it belongs in the log and never in a response.
package pgerr

import (
	"errors"

	"github.com/jackc/pgx/v5/pgconn"
)

// NoParent reports a foreign key violation: the row belongs to a user or a
// card that does not exist, or is being deleted right now.
func NoParent(err error) bool { return code(err) == "23503" }

// BadID reports a value that cannot be an id, such as a malformed UUID.
func BadID(err error) bool { return code(err) == "22P02" }

// LockTimeout reports that a lock was not free within lock_timeout.
func LockTimeout(err error) bool { return code(err) == "55P03" }

func code(err error) string {
	var e *pgconn.PgError
	if errors.As(err, &e) {
		return e.Code
	}
	return ""
}
