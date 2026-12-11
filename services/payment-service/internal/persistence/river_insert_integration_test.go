//go:build integration

package persistence

import (
	"context"
	"errors"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/uptrace/bun"
)

var errTestRollback = errors.New("intentional test rollback")

func TestBunRiverTransactionAtomicity(t *testing.T) {
	dsn := os.Getenv("PAYMENT_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("PAYMENT_TEST_DATABASE_URL not set")
	}

	// Match the existing Payment Service integration
	// test convention: never run against development
	// or production database names.
	ctx, cancel := context.WithTimeout(
		context.Background(),
		30*time.Second,
	)
	defer cancel()

	db, err := OpenBun(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	var currentDatabase string
	if err := db.QueryRowContext(
		ctx,
		"SELECT current_database()",
	).Scan(&currentDatabase); err != nil {
		t.Fatal(err)
	}

	if currentDatabase != "payment_service_it_db" {
		t.Fatalf(
			"refusing to alter database %q",
			currentDatabase,
		)
	}

	// Ensure the prerequisite Payment and River schemas
	// were already migrated.
	var paymentTable, riverTable *string

	if err := db.QueryRowContext(
		ctx,
		`SELECT
			to_regclass('public.payments')::text,
			to_regclass('river.river_job')::text`,
	).Scan(&paymentTable, &riverTable); err != nil {
		t.Fatal(err)
	}

	if paymentTable == nil || riverTable == nil {
		t.Fatal("Payment and River migrations are required")
	}

	client, err := NewRiverInsertClient(db)
	if err != nil {
		t.Fatal(err)
	}

	var paymentID, orderID, eventID string

	// No worker is started by this test.
	//
	// Returning errTestRollback forces the transaction
	// to roll back after both inserts have succeeded.
	err = db.RunInTx(ctx, nil, func(
		ctx context.Context,
		tx bun.Tx,
	) error {
		if err := tx.QueryRowContext(
			ctx,
			`SELECT
				gen_random_uuid()::text,
				gen_random_uuid()::text,
				gen_random_uuid()::text`,
		).Scan(
			&paymentID,
			&orderID,
			&eventID,
		); err != nil {
			return err
		}

		// In this foundational test, use a small,
		// transaction-scoped fixture. Later repository
		// stages will replace this with Bun models.
		_, err := tx.ExecContext(ctx, `
				INSERT INTO public.payments (
					id,
					order_id,
					customer_id,
					restaurant_id,
					currency,
					total_minor_units,
					status
				)
				VALUES (
					?::uuid,
					?::uuid,
					'stage-4-bun-test',
					'33333333-3333-4333-8333-333333333333'::uuid,
					'EUR',
					2000,
					'FUNDING_PENDING'
				)`,
			paymentID,
			orderID,
		)
		if err != nil {
			return fmt.Errorf(
				"insert temporary Payment: %w",
				err,
			)
		}

		// Only the job envelope is tested here.
		// No actual refund or blockchain action occurs.
		eventJSON := []byte(fmt.Sprintf(
			`{"eventId":%q,"eventType":"payment.refunded","eventVersion":1,"producer":"payment-service","payload":{}}`,
			eventID,
		))

		if err := EnqueuePaymentEventBunTx(
			ctx,
			client,
			tx,
			eventJSON,
		); err != nil {
			return err
		}

		// Verify both writes using the same Bun
		// transaction before rollback.
		var paymentCount int

		err = tx.NewSelect().
			TableExpr("public.payments").
			ColumnExpr("count(*)").
			Where("id = ?::uuid", paymentID).
			Scan(ctx, &paymentCount)
		if err != nil {
			return err
		}

		if paymentCount != 1 {
			return fmt.Errorf(
				"expected one Payment, got %d",
				paymentCount,
			)
		}

		var jobCount int

		err = tx.QueryRowContext(ctx, `
				SELECT COUNT(*)
				FROM river.river_job
				WHERE kind = ?
					AND args->>'eventId' = ?`,
			"publish_domain_event",
			eventID,
		).Scan(&jobCount)
		if err != nil {
			return err
		}

		if jobCount != 1 {
			return fmt.Errorf(
				"expected one River job, got %d",
				jobCount,
			)
		}

		return errTestRollback
	})

	if !errors.Is(err, errTestRollback) {
		t.Fatalf(
			"expected intentional rollback, got %v",
			err,
		)
	}

	// Verify neither write survived the rollback.
	var remainingPayments int

	err = db.QueryRowContext(ctx, `
			SELECT COUNT(*)
			FROM public.payments
			WHERE id = ?::uuid`,
		paymentID,
	).Scan(&remainingPayments)
	if err != nil {
		t.Fatal(err)
	}

	var remainingJobs int

	err = db.QueryRowContext(ctx, `
			SELECT COUNT(*)
			FROM river.river_job
			WHERE kind = ?
				AND args->>'eventId' = ?`,
		"publish_domain_event",
		eventID,
	).Scan(&remainingJobs)
	if err != nil {
		t.Fatal(err)
	}

	if remainingPayments != 0 || remainingJobs != 0 {
		t.Fatalf(
			"transaction rollback leaked records: payments=%d jobs=%d",
			remainingPayments,
			remainingJobs,
		)
	}
}
