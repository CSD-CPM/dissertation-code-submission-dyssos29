//go:build integration

package persistence

import (
	"context"
	"errors"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/dyssos29/food-delivery-platform/services/payment-service/internal/domain"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/uptrace/bun"
)

// Open only the dedicated Payment integration database.
func openPaymentRepositoryTestDB(t *testing.T) *bun.DB {
	t.Helper()

	dsn := os.Getenv("PAYMENT_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("PAYMENT_TEST_DATABASE_URL not configured")
	}

	// Refuse a non-integration database before opening it.
	config, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}

	if config.ConnConfig.Database != "payment_service_it_db" {
		t.Fatalf(
			"refusing database %q",
			config.ConnConfig.Database,
		)
	}

	ctx, cancel := context.WithTimeout(
		context.Background(),
		10*time.Second,
	)
	defer cancel()

	db, err := OpenBun(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}

	var actual string
	err = db.QueryRowContext(
		ctx,
		"SELECT current_database()",
	).Scan(&actual)

	if err != nil || actual != "payment_service_it_db" {
		db.Close()
		t.Fatalf(
			"unexpected database %q: %v",
			actual, err,
		)
	}

	t.Cleanup(func() {
		_ = db.Close()
	})

	return db
}

func newRepositoryTestIDs(
	t *testing.T,
	db *bun.DB,
) (string, string) {
	t.Helper()

	var paymentID, orderID string

	err := db.QueryRowContext(
		context.Background(),
		`SELECT gen_random_uuid()::text,
					gen_random_uuid()::text`,
	).Scan(&paymentID, &orderID)

	if err != nil {
		t.Fatal(err)
	}

	return paymentID, orderID
}

func insertRepositoryTestPayment(
	ctx context.Context,
	tx bun.Tx,
	paymentID, orderID string,
) error {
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
				'repository-test-customer',
				'33333333-3333-4333-8333-333333333333'::uuid,
				'EUR',
				2000,
				'FUNDING_PENDING'
			)`,
		paymentID,
		orderID,
	)

	return err
}

func TestPaymentRepositoryIntegration(t *testing.T) {
	db := openPaymentRepositoryTestDB(t)
	repo := NewPaymentRepository()

	ctx, cancel := context.WithTimeout(
		context.Background(),
		30*time.Second,
	)
	defer cancel()

	t.Run("reads updates and rollback", func(t *testing.T) {
		paymentID, orderID := newRepositoryTestIDs(t, db)

		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()

		if err := insertRepositoryTestPayment(
			ctx, tx, paymentID, orderID,
		); err != nil {
			t.Fatal(err)
		}

		byID, err := repo.GetByIDTx(
			ctx, tx, paymentID,
		)
		if err != nil {
			t.Fatal(err)
		}

		byOrder, err := repo.GetByOrderIDTx(
			ctx, tx, orderID,
		)
		if err != nil {
			t.Fatal(err)
		}

		if byID.ID != byOrder.ID ||
			byID.Status != domain.PaymentFundingPending ||
			byID.Revision != 0 ||
			byID.TotalMinorUnits != 2000 {
			t.Fatalf("incorrect Payment mapping: %+v", byID)
		}

		locked, err := repo.LockByIDTx(
			ctx, tx, paymentID,
		)
		if err != nil {
			t.Fatal(err)
		}

		// This tests persistence mechanics only.
		// Real financial authorization is deliberately
		// not simulated by the repository test.
		updated, err := repo.UpdateStatusTx(
			ctx, tx, locked,
			domain.PaymentFunded,
		)
		if err != nil {
			t.Fatal(err)
		}

		if updated.Status != domain.PaymentFunded ||
			updated.Revision != 1 {
			t.Fatalf("incorrect updated Payment: %+v", updated)
		}

		// The original revision-0 snapshot must no
		// longer be accepted.
		_, err = repo.UpdateStatusTx(
			ctx, tx, locked,
			domain.PaymentFunded,
		)
		if !errors.Is(err, ErrPaymentConflict) {
			t.Fatalf(
				"expected stale revision conflict, got %v",
				err,
			)
		}

		missingID, _ := newRepositoryTestIDs(t, db)
		_, err = repo.GetByIDTx(ctx, tx, missingID)
		if !errors.Is(err, ErrPaymentNotFound) {
			t.Fatalf(
				"expected ErrPaymentNotFound, got %v",
				err,
			)
		}

		// All writes were contained in this transaction.
		if err := tx.Rollback(); err != nil {
			t.Fatal(err)
		}

		var count int
		err = db.QueryRowContext(ctx, `
				SELECT COUNT(*)
				FROM public.payments
				WHERE id = ?::uuid`,
			paymentID,
		).Scan(&count)
		if err != nil {
			t.Fatal(err)
		}

		if count != 0 {
			t.Fatal("rolled-back Payment survived")
		}
	})

	t.Run("concurrent writers and row locks", func(t *testing.T) {
		paymentID, orderID := newRepositoryTestIDs(t, db)

		// This fixture is committed so two independent
		// PostgreSQL transactions can see the same row.
		_, err := db.ExecContext(ctx, `
				INSERT INTO public.payments (
					id, order_id, customer_id, restaurant_id,
					currency, total_minor_units, status
				)
				VALUES (
					?::uuid, ?::uuid, 'concurrency-test-customer',
					'33333333-3333-4333-8333-333333333333'::uuid,
					'EUR', 2000, 'FUNDING_PENDING'
				)`, paymentID, orderID)
		if err != nil {
			t.Fatal(err)
		}

		t.Cleanup(func() {
			cleanupCtx, cancel := context.WithTimeout(
				context.Background(), 10*time.Second,
			)
			defer cancel()

			_, cleanupErr := db.ExecContext(
				cleanupCtx,
				"DELETE FROM public.payments WHERE id = ?::uuid",
				paymentID,
			)
			if cleanupErr != nil {
				t.Errorf("cleanup Payment fixture: %v", cleanupErr)
			}
		})

		txA, err := db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer txA.Rollback()

		before, err := repo.LockByIDTx(
			ctx, txA, paymentID,
		)
		if err != nil {
			t.Fatal(err)
		}

		// Worker B acquires a separate transaction
		// and attempts to lock the same Payment.
		type workerResult struct {
			payment  domain.Payment
			conflict error
			err      error
		}

		results := make(chan workerResult, 1)
		attempting := make(chan struct{})

		go func() {
			txB, err := db.BeginTx(ctx, nil)
			if err != nil {
				results <- workerResult{err: err}
				close(attempting)
				return
			}
			defer txB.Rollback()

			close(attempting)

			payment, err := repo.LockByIDTx(
				ctx, txB, paymentID,
			)
			if err != nil {
				results <- workerResult{err: err}
				return
			}

			// Worker B attempts an update with Worker A's
			// outdated snapshot. The database must reject it.
			_, conflict := repo.UpdateStatusTx(
				ctx, txB, before,
				domain.PaymentFunded,
			)

			results <- workerResult{
				payment:  payment,
				conflict: conflict,
			}
		}()

		<-attempting

		// Worker B must not finish while Worker A
		// holds the FOR UPDATE lock.
		select {
		case result := <-results:
			t.Fatalf(
				"second worker completed before unlock: %+v",
				result,
			)
		case <-time.After(150 * time.Millisecond):
			// Expected: second worker is blocked.
		}

		updated, err := repo.UpdateStatusTx(
			ctx, txA, before,
			domain.PaymentFunded,
		)
		if err != nil {
			t.Fatal(err)
		}

		if updated.Revision != 1 {
			t.Fatal("first worker did not advance revision")
		}

		if err := txA.Commit(); err != nil {
			t.Fatal(err)
		}

		// The second transaction can now obtain its
		// lock, but its original snapshot is stale.
		select {
		case result := <-results:
			if result.err != nil {
				t.Fatal(result.err)
			}

			if result.payment.Status != domain.PaymentFunded ||
				result.payment.Revision != 1 {
				t.Fatalf(
					"second worker saw stale state: %+v",
					result.payment,
				)
			}

			if !errors.Is(
				result.conflict, ErrPaymentConflict,
			) {
				t.Fatalf(
					"expected optimistic conflict, got %v",
					result.conflict,
				)
			}
		case <-ctx.Done():
			t.Fatal(fmt.Errorf(
				"second worker did not finish: %w",
				ctx.Err(),
			))
		}

		var status string
		var revision int64

		err = db.QueryRowContext(ctx, `
				SELECT status, payment_revision
				FROM public.payments
				WHERE id = ?::uuid`,
			paymentID,
		).Scan(&status, &revision)
		if err != nil {
			t.Fatal(err)
		}

		if status != "FUNDED" || revision != 1 {
			t.Fatalf(
				"incorrect final Payment: %s revision=%d",
				status, revision,
			)
		}
	})
}
