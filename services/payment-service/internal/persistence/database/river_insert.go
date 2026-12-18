package database

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverdatabasesql"
	"github.com/uptrace/bun"

	"github.com/dyssos29/food-delivery-platform/services/payment-service/internal/messaging/publisher"
)

var (
	ErrBunDatabaseRequired = errors.New(
		"Bun database is required",
	)
	ErrRiverInsertClientRequired = errors.New(
		"River insert client is required",
	)
	ErrBunTransactionRequired = errors.New(
		"Bun transaction is required",
	)
)

// NewRiverInsertClient creates a River client that
// participates in database/sql transactions.
//
// The existing pgx-backed River worker remains the
// authoritative asynchronous publisher.
//
// This client is insert-only: do not call Start on it.
func NewRiverInsertClient(
	db *bun.DB,
) (*river.Client[*sql.Tx], error) {
	if db == nil {
		return nil, ErrBunDatabaseRequired
	}

	return river.NewClient(
		riverdatabasesql.New(db.DB),
		&river.Config{
			Schema: "river",
		},
	)
}

// EnqueuePaymentEventBunTx inserts a River outbox job
// inside the caller-owned Bun transaction.
//
// The same underlying *sql.Tx must be used for all
// related financial changes.
//
// This function never commits, rolls back or publishes
// to RabbitMQ.
func EnqueuePaymentEventBunTx(
	ctx context.Context,
	client *river.Client[*sql.Tx],
	tx bun.Tx,
	eventJSON []byte,
) error {
	if client == nil {
		return ErrRiverInsertClientRequired
	}

	if tx.Tx == nil {
		return ErrBunTransactionRequired
	}

	// Reuse existing Payment event validation
	// and the original River job argument format.
	args, err := publisher.PreparePaymentEvent(eventJSON)
	if err != nil {
		return fmt.Errorf(
			"prepare Payment event: %w",
			err,
		)
	}

	if _, err := client.InsertTx(
		ctx,
		tx.Tx,
		args,
		nil,
	); err != nil {
		return fmt.Errorf(
			"enqueue Payment event in Bun transaction: %w",
			err,
		)
	}

	return nil
}
