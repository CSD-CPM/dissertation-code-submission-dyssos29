//go:build integration

package workflow

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/dyssos29/food-delivery-platform/services/payment-service/internal/domain"
	"github.com/dyssos29/food-delivery-platform/services/payment-service/internal/persistence/database"
	"github.com/dyssos29/food-delivery-platform/services/payment-service/internal/persistence/internal/testsupport"
	"github.com/dyssos29/food-delivery-platform/services/payment-service/internal/persistence/repository"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/uptrace/bun"
)

const concurrencyDatabaseName = "payment_service_concurrency_it_db"

// openConcurrencyTestDB is intentionally separate from
// openPaymentRepositoryTestDB.
//
// It refuses every database except the dedicated,
// disposable concurrency integration database.
func openConcurrencyTestDB(t *testing.T) *bun.DB {
	t.Helper()

	dsn := os.Getenv("PAYMENT_CONCURRENCY_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("PAYMENT_CONCURRENCY_TEST_DATABASE_URL not configured")
	}

	config, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}

	if config.ConnConfig.Database != concurrencyDatabaseName {
		t.Fatalf(
			"refusing concurrency tests against %q",
			config.ConnConfig.Database,
		)
	}

	ctx, cancel := context.WithTimeout(
		context.Background(), 10*time.Second,
	)
	defer cancel()

	db, err := database.OpenBun(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}

	var actual string
	err = db.QueryRowContext(
		ctx, "SELECT current_database()",
	).Scan(&actual)

	if err != nil || actual != concurrencyDatabaseName {
		_ = db.Close()
		t.Fatalf(
			"unexpected concurrency database %q: %v",
			actual, err,
		)
	}

	t.Cleanup(func() {
		_ = db.Close()
	})

	return db
}

// concurrencyFixture contains a committed synthetic
// Payment, frozen escrow terms and finalized funding
// operation.
//
// Records remain only in the disposable database;
// that entire database is removed after testing.
type concurrencyFixture struct {
	payment domain.Payment
	flow    *FinancialWorkflow
	db      *bun.DB
}

func newConcurrencyFixture(
	t *testing.T,
	ctx context.Context,
	db *bun.DB,
) concurrencyFixture {
	t.Helper()

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()

	operations := testsupport.NewOperationFixture(
		t, ctx, db, tx,
	)
	operations.PrepareEscrow()

	prepared := operations.NewPrepared(
		domain.OperationFunding, "", 1,
	)
	prepared = operations.InsertPrepared(prepared)

	// Generate a unique synthetic Ethereum transaction
	// hash for each committed concurrency-test fixture.
	//
	// Unlike rollback-only repository tests, these
	// fixtures persist in the disposable database.
	// Reusing a fixed hash would violate the global
	// UNIQUE constraint on transaction_hash.
	txHash := make([]byte, domain.EthereumHashSize)

	if _, err := rand.Read(txHash); err != nil {
		t.Fatalf(
			"generate synthetic transaction hash: %v",
			err,
		)
	}

	now := time.Now().UTC().Truncate(time.Microsecond)

	// PREPARED -> SUBMITTED.
	submitted := prepared
	submitted.Status = domain.OperationSubmitted
	submitted.TransactionHash = txHash
	submitted.SubmittedAt = &now

	submitted = operations.Advance(prepared, submitted)

	// SUBMITTED -> L2_INCLUDED.
	blockNumber := int64(120)
	success := true
	includedAt := now.Add(time.Second)

	included := submitted
	included.Status = domain.OperationL2Included
	included.ReceiptBlockNumber = &blockNumber
	included.ReceiptBlockHash = bytes.Repeat(
		[]byte{0xa1},
		domain.EthereumHashSize,
	)
	included.ReceiptSuccess = &success
	included.IsCanonical = true
	included.L2IncludedAt = &includedAt

	included = operations.Advance(submitted, included)

	// L2_INCLUDED -> L2_SAFE.
	safeAt := includedAt.Add(time.Second)

	safe := included
	safe.Status = domain.OperationL2Safe
	safe.L2SafeAt = &safeAt

	safe = operations.Advance(included, safe)

	// L2_SAFE -> L1_FINALIZED.
	finalizedAt := safeAt.Add(time.Second)

	finalized := safe
	finalized.Status = domain.OperationL1Finalized
	finalized.L1FinalizedAt = &finalizedAt

	finalized = operations.Advance(safe, finalized)

	if finalized.Status != domain.OperationL1Finalized ||
		!finalized.IsCanonical ||
		finalized.L1FinalizedAt == nil {
		t.Fatal("synthetic funding evidence was not finalized")
	}

	payment := operations.Payment

	if err := tx.Commit(); err != nil {
		t.Fatalf("commit concurrency fixture: %v", err)
	}

	client, err := database.NewRiverInsertClient(db)
	if err != nil {
		t.Fatal(err)
	}

	flow, err := NewFinancialWorkflow(db, client)
	if err != nil {
		t.Fatal(err)
	}

	return concurrencyFixture{
		payment: payment,
		flow:    flow,
		db:      db,
	}
}

func (f concurrencyFixture) event(
	t *testing.T,
) (string, []byte) {
	t.Helper()

	eventID, _ := testsupport.NewRepositoryTestIDs(t, f.db)

	body := []byte(fmt.Sprintf(`{
		"eventId":%q,
		"eventType":"payment.escrow-funded",
		"eventVersion":1,
		"producer":"payment-service",
		"aggregateId":%q,
		"payload":{
			"paymentId":%q,
			"orderId":%q
		}
	}`,
		eventID,
		f.payment.ID,
		f.payment.ID,
		f.payment.OrderID,
	))

	return eventID, body
}

func (f concurrencyFixture) assertCommittedState(
	t *testing.T,
	ctx context.Context,
	expectedStatus domain.PaymentStatus,
	expectedRevision int64,
	expectedJobs map[string]int,
) {
	t.Helper()

	var status string
	var revision int64

	err := f.db.QueryRowContext(ctx, `
		SELECT status, payment_revision
		FROM public.payments
		WHERE id = ?::uuid`,
		f.payment.ID,
	).Scan(&status, &revision)
	if err != nil {
		t.Fatal(err)
	}

	if domain.PaymentStatus(status) != expectedStatus ||
		revision != expectedRevision {
		t.Fatalf(
			"unexpected Payment state: %s revision=%d",
			status, revision,
		)
	}

	for eventID, expected := range expectedJobs {
		var count int

		err := f.db.QueryRowContext(ctx, `
			SELECT COUNT(*)
			FROM river.river_job
			WHERE kind = 'publish_domain_event'
				AND args->>'eventId' = ?`,
			eventID,
		).Scan(&count)
		if err != nil {
			t.Fatal(err)
		}

		if count != expected {
			t.Fatalf(
				"event %s: expected %d jobs, got %d",
				eventID, expected, count,
			)
		}
	}
}

// concurrentResult reports the independent second
// transaction's completion.
type concurrentResult struct {
	payment domain.Payment
	err     error
}

// startCompetingWorker starts a real second transaction.
//
// The started channel signals entry into the transaction,
// not successful acquisition of the Payment row lock.
func startCompetingWorker(
	ctx context.Context,
	fixture concurrencyFixture,
	event []byte,
) (
	<-chan struct{},
	<-chan concurrentResult,
) {
	started := make(chan struct{})
	results := make(chan concurrentResult, 1)

	go func() {
		var updated domain.Payment

		err := fixture.db.RunInTx(
			ctx, nil,
			func(ctx context.Context, tx bun.Tx) error {
				close(started)

				var applyErr error
				updated, applyErr = fixture.flow.ApplyTx(
					ctx,
					tx,
					fixture.payment.ID,
					domain.ActionMarkFunded,
					event,
				)
				return applyErr
			},
		)

		results <- concurrentResult{
			payment: updated,
			err:     err,
		}
	}()

	return started, results
}

func assertWorkerBlocked(
	t *testing.T,
	ctx context.Context,
	started <-chan struct{},
	results <-chan concurrentResult,
) {
	t.Helper()

	select {
	case <-started:
	case <-ctx.Done():
		t.Fatalf(
			"second worker did not start: %v",
			ctx.Err(),
		)
	}

	// A second independent transaction must not
	// finish while Worker A owns the Payment row lock.
	select {
	case result := <-results:
		t.Fatalf(
			"second worker finished before lock release: %+v",
			result,
		)
	case <-time.After(200 * time.Millisecond):
		// Expected: the second transaction remains unfinished.
	case <-ctx.Done():
		t.Fatalf(
			"concurrency test timed out: %v",
			ctx.Err(),
		)
	}
}

func awaitWorker(
	t *testing.T,
	ctx context.Context,
	results <-chan concurrentResult,
) concurrentResult {
	t.Helper()

	select {
	case result := <-results:
		return result
	case <-ctx.Done():
		t.Fatalf(
			"second worker did not finish: %v",
			ctx.Err(),
		)
		return concurrentResult{}
	}
}

// TestFinancialWorkflowConcurrentCommit verifies that
// one successful worker prevents a replaying worker
// from committing another financial transition.
func TestFinancialWorkflowConcurrentCommit(t *testing.T) {
	db := openConcurrencyTestDB(t)

	ctx, cancel := context.WithTimeout(
		context.Background(), 35*time.Second,
	)
	defer cancel()

	fixture := newConcurrencyFixture(t, ctx, db)

	eventIDA, eventA := fixture.event(t)
	eventIDB, eventB := fixture.event(t)

	txA, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = txA.Rollback() }()

	// Worker A acquires the Payment lock first.
	_, err = repository.NewPaymentRepository().LockByIDTx(
		ctx, txA, fixture.payment.ID,
	)
	if err != nil {
		t.Fatal(err)
	}

	// Worker B uses a separate database transaction
	// and attempts the same financial confirmation.
	started, results := startCompetingWorker(
		ctx, fixture, eventB,
	)

	assertWorkerBlocked(t, ctx, started, results)

	// Worker A updates the Payment and inserts a
	// publication intent in its own transaction.
	updatedA, err := fixture.flow.ApplyTx(
		ctx,
		txA,
		fixture.payment.ID,
		domain.ActionMarkFunded,
		eventA,
	)
	if err != nil {
		t.Fatal(err)
	}

	if updatedA.Status != domain.PaymentFunded ||
		updatedA.Revision != 1 {
		t.Fatalf(
			"invalid Worker A result: %+v",
			updatedA,
		)
	}

	// Commit releases the lock and makes the new
	// Payment revision visible to Worker B.
	if err := txA.Commit(); err != nil {
		t.Fatal(err)
	}

	resultB := awaitWorker(t, ctx, results)

	if !errors.Is(
		resultB.err,
		domain.ErrFinancialActionBlocked,
	) {
		t.Fatalf(
			"expected Worker B replay rejection, got %v",
			resultB.err,
		)
	}

	fixture.assertCommittedState(
		t,
		ctx,
		domain.PaymentFunded,
		1,
		map[string]int{
			eventIDA: 1,
			eventIDB: 0,
		},
	)
}

// TestFinancialWorkflowConcurrentRollback verifies that
// Worker B can proceed after Worker A aborts.
//
// Worker A's temporary Payment update and River job
// must disappear; only Worker B's transaction commits.
func TestFinancialWorkflowConcurrentRollback(t *testing.T) {
	db := openConcurrencyTestDB(t)

	ctx, cancel := context.WithTimeout(
		context.Background(), 35*time.Second,
	)
	defer cancel()

	fixture := newConcurrencyFixture(t, ctx, db)

	eventIDA, eventA := fixture.event(t)
	eventIDB, eventB := fixture.event(t)

	txA, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = txA.Rollback() }()

	_, err = repository.NewPaymentRepository().LockByIDTx(
		ctx, txA, fixture.payment.ID,
	)
	if err != nil {
		t.Fatal(err)
	}

	started, results := startCompetingWorker(
		ctx, fixture, eventB,
	)

	assertWorkerBlocked(t, ctx, started, results)

	// Worker A temporarily records the confirmed
	// funding state and its River publication intent.
	updatedA, err := fixture.flow.ApplyTx(
		ctx,
		txA,
		fixture.payment.ID,
		domain.ActionMarkFunded,
		eventA,
	)
	if err != nil {
		t.Fatal(err)
	}

	if updatedA.Status != domain.PaymentFunded ||
		updatedA.Revision != 1 {
		t.Fatalf(
			"invalid temporary Payment: %+v",
			updatedA,
		)
	}

	// Aborting A must release the Payment lock and
	// remove both its Payment update and River job.
	if err := txA.Rollback(); err != nil {
		t.Fatal(err)
	}

	resultB := awaitWorker(t, ctx, results)

	if resultB.err != nil {
		t.Fatalf(
			"Worker B failed after rollback: %v",
			resultB.err,
		)
	}

	if resultB.payment.Status != domain.PaymentFunded ||
		resultB.payment.Revision != 1 {
		t.Fatalf(
			"incorrect Worker B transition: %+v",
			resultB.payment,
		)
	}

	fixture.assertCommittedState(
		t,
		ctx,
		domain.PaymentFunded,
		1,
		map[string]int{
			eventIDA: 0,
			eventIDB: 1,
		},
	)
}
