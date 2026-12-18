//go:build integration

package testsupport

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/dyssos29/food-delivery-platform/services/payment-service/internal/persistence/database"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/uptrace/bun"
)

// Open only the dedicated Payment integration database.
func OpenPaymentRepositoryTestDB(t *testing.T) *bun.DB {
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

	db, err := database.OpenBun(ctx, dsn)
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

func NewRepositoryTestIDs(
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

func InsertRepositoryTestPayment(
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
