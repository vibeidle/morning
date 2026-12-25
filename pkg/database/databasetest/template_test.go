package databasetest

import (
	"errors"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

func TestIsObjectInUse(t *testing.T) {
	t.Parallel()
	if isObjectInUse(nil) {
		t.Fatal("nil error matched object_in_use")
	}
	if isObjectInUse(errors.New("plain error")) {
		t.Fatal("plain error matched object_in_use")
	}
	if isObjectInUse(&pgconn.PgError{Code: "23505"}) {
		t.Fatal("unique_violation matched object_in_use")
	}
	if !isObjectInUse(&pgconn.PgError{Code: "55006"}) {
		t.Fatal("55006 did not match object_in_use")
	}
	if !isObjectInUse(fmt.Errorf("wrapped: %w", &pgconn.PgError{Code: "55006"})) {
		t.Fatal("wrapped 55006 did not match object_in_use")
	}
}
