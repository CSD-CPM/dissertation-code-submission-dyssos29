package persistence

import (
	"context"
	"errors"
	"testing"
)

func TestOpenBunRejectsEmptyURL(t *testing.T) {
	_, err := OpenBun(context.Background(), "")

	if !errors.Is(err, ErrDatabaseConfiguration) {
		t.Fatalf(
			"expected ErrDatabaseConfiguration, got %v",
			err,
		)
	}
}

func TestOpenBunRejectsInvalidURL(t *testing.T) {
	_, err := OpenBun(
		context.Background(),
		"://not-a-postgres-url",
	)

	if !errors.Is(err, ErrDatabaseConfiguration) {
		t.Fatalf(
			"expected ErrDatabaseConfiguration, got %v",
			err,
		)
	}
}

func TestRiverInsertClientRejectsNilDB(t *testing.T) {
	_, err := NewRiverInsertClient(nil)

	if !errors.Is(err, ErrBunDatabaseRequired) {
		t.Fatalf(
			"expected ErrBunDatabaseRequired, got %v",
			err,
		)
	}
}
