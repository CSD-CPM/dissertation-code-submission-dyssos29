//go:build integration

package messaging

import (
	"context"
	"fmt"
	"os"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

// TestRiverInsertTxAtomicity runs only against a disposable, named integration database.
// This tests Postgres transactional atomicity, not a live payment or blockchain operation.
func TestRiverInsertTxAtomicity(t *testing.T) {
	dsn := os.Getenv("PAYMENT_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("PAYMENT_TEST_DATABASE_URL not set; integration test not executed")
	}

	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.ConnConfig.Database != "payment_service_it_db" {
		t.Fatalf("refusing to alter database %q; expected payment_service_it_db", cfg.ConnConfig.Database)
	}

	ctx := context.Background()
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()

	// Verify the live connection target as a second protection.
	var currentDatabase string
	if err := pool.QueryRow(ctx, "SELECT current_database()").Scan(&currentDatabase); err != nil {
		t.Fatal(err)
	}
	if currentDatabase != "payment_service_it_db" {
		t.Fatalf("connected to unexpected database %q", currentDatabase)
	}

	_, err = pool.Exec(ctx, `CREATE TABLE IF NOT EXISTS public.c302_payment_transition_test (
        marker TEXT PRIMARY KEY
    )`)
	if err != nil {
		t.Fatal(err)
	}

	const rolledBack = "1b122cb9-cc7f-4efb-948a-fd4626e8df21"
	const committed = "48b90f0b-9a9f-420f-b837-de4961a052ad"
	defer func() {
		// Clean up any remnants from a previous failed run and this run.
		_, _ = pool.Exec(ctx, `DELETE FROM river.river_job
            WHERE kind=$1 AND args->>'eventId' IN ($2,$3)`,
			PublishDomainEventKind, rolledBack, committed)
		_, _ = pool.Exec(ctx, `DROP TABLE IF EXISTS public.c302_payment_transition_test`)
	}()

	client, err := NewRiverClient(pool, "amqp://not-used-for-this-test")
	if err != nil {
		t.Fatal(err)
	}
	// Intentionally don't call client.Start(): no broker messages are emitted.

	count := func(marker string) (int, int) {
		t.Helper()
		var business, jobs int
		err := pool.QueryRow(ctx,
			`SELECT count(*) FROM public.c302_payment_transition_test WHERE marker=$1`,
			marker).Scan(&business)
		if err != nil {
			t.Fatal(err)
		}
		err = pool.QueryRow(ctx,
			`SELECT count(*) FROM river.river_job WHERE kind=$1 AND args->>'eventId'=$2`,
			PublishDomainEventKind, marker).Scan(&jobs)
		if err != nil {
			t.Fatal(err)
		}
		return business, jobs
	}

	event := func(id string) []byte {
		return []byte(fmt.Sprintf(
			`{"eventId":%q,"eventType":"payment.refunded","eventVersion":1,"producer":"payment-service","payload":{}}`,
			id,
		))
	}

	rollbackTx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer rollbackTx.Rollback(ctx)
	if _, err := rollbackTx.Exec(ctx,
		`INSERT INTO public.c302_payment_transition_test(marker) VALUES ($1)`, rolledBack); err != nil {
		t.Fatal(err)
	}
	if err := EnqueuePaymentEventTx(ctx, client, rollbackTx, event(rolledBack)); err != nil {
		t.Fatal(err)
	}
	if err := rollbackTx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if b, j := count(rolledBack); b != 0 || j != 0 {
		t.Fatalf("rollback leaked business data or job: business=%d jobs=%d", b, j)
	}

	commitTx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer commitTx.Rollback(ctx)
	if _, err := commitTx.Exec(ctx,
		`INSERT INTO public.c302_payment_transition_test(marker) VALUES ($1)`, committed); err != nil {
		t.Fatal(err)
	}
	if err := EnqueuePaymentEventTx(ctx, client, commitTx, event(committed)); err != nil {
		t.Fatal(err)
	}
	if err := commitTx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if b, j := count(committed); b != 1 || j != 1 {
		t.Fatalf("commit did not atomically store state and job: business=%d jobs=%d", b, j)
	}
}
