//go:build integration

package repository_test

import (
	"bytes"
	"context"
	"errors"
	"testing"
	"time"

	"github.com/dyssos29/food-delivery-platform/services/payment-service/internal/domain"
	"github.com/dyssos29/food-delivery-platform/services/payment-service/internal/persistence/internal/testsupport"
	"github.com/dyssos29/food-delivery-platform/services/payment-service/internal/persistence/repository"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/uptrace/bun"
)

type operationTestFixture struct {
	*testsupport.OperationFixture
}

func newOperationTestFixture(
	t *testing.T,
	ctx context.Context,
	db *bun.DB,
	tx bun.Tx,
) *operationTestFixture {
	t.Helper()

	return &operationTestFixture{
		OperationFixture: testsupport.NewOperationFixture(
			t, ctx, db, tx,
		),
	}
}

// assertEscrowPrerequisite verifies that a transaction
// attempt cannot be inserted before frozen terms exist.
func (f *operationTestFixture) assertEscrowPrerequisite(
	prepared domain.PaymentOperation,
) {
	f.T.Helper()

	_, err := f.Repo.InsertPreparedTx(
		f.Ctx, f.Tx, prepared,
	)
	if !errors.Is(err, repository.ErrEscrowTermsNotFound) {
		f.T.Fatalf(
			"expected missing escrow rejection, got %v",
			err,
		)
	}
}

// assertUnresolvedAttemptConflict verifies the repository
// rejects another attempt while one is already active
// or canonical.
func (f *operationTestFixture) assertUnresolvedAttemptConflict(
	existing domain.PaymentOperation,
) {
	f.T.Helper()

	second := f.NewPrepared(
		existing.Type,
		existing.LogicalOperationID,
		existing.AttemptNumber+1,
	)

	_, err := f.Repo.InsertPreparedTx(
		f.Ctx, f.Tx, second,
	)
	if !errors.Is(err, repository.ErrOperationConflict) {
		f.T.Fatalf(
			"expected unresolved-attempt conflict, got %v",
			err,
		)
	}
}

// assertAttemptNumberUnique tests PostgreSQL's actual
// UNIQUE(logical_operation_id, attempt_number) constraint.
//
// The direct insert intentionally bypasses the repository
// so we also verify database-level protection.
func (f *operationTestFixture) assertAttemptNumberUnique(
	existing domain.PaymentOperation,
) {
	f.T.Helper()

	const savepoint = "operation_attempt_unique_test"

	if _, err := f.Tx.ExecContext(
		f.Ctx, "SAVEPOINT "+savepoint,
	); err != nil {
		f.T.Fatal(err)
	}

	duplicate := f.NewPrepared(
		domain.OperationRefund,
		existing.LogicalOperationID,
		existing.AttemptNumber,
	)

	_, err := f.Tx.ExecContext(f.Ctx, `
		INSERT INTO public.payment_operations (
			id, payment_id, logical_operation_id,
			operation_type, attempt_number, status
		)
		VALUES (?::uuid, ?::uuid, ?::uuid, ?, ?, 'PREPARED')`,
		duplicate.ID,
		duplicate.PaymentID,
		duplicate.LogicalOperationID,
		string(duplicate.Type),
		duplicate.AttemptNumber,
	)

	assertConstraintViolation(
		f.T, err, "uq_payment_operation_attempt",
	)

	f.rollbackSavepoint(savepoint)
}

// assertStaleOperationRejected verifies that old
// snapshots cannot overwrite a finalized operation.
func (f *operationTestFixture) assertStaleOperationRejected(
	history testsupport.FundingHistory,
) {
	f.T.Helper()

	_, err := f.Repo.AdvanceTx(
		f.Ctx, f.Tx,
		history.Submitted,
		history.Included,
	)

	if !errors.Is(err, repository.ErrOperationConflict) {
		f.T.Fatalf(
			"expected stale snapshot conflict, got %v",
			err,
		)
	}
}

// assertFinalizedTerminal verifies an L1_FINALIZED
// attempt cannot be changed to REORGED.
func (f *operationTestFixture) assertFinalizedTerminal(
	finalized domain.PaymentOperation,
) {
	f.T.Helper()

	now := time.Now().UTC()

	reorged := finalized
	reorged.Status = domain.OperationReorged
	reorged.IsCanonical = false
	reorged.L1FinalizedAt = nil
	reorged.ReorgDetectedAt = &now

	_, err := f.Repo.AdvanceTx(
		f.Ctx, f.Tx, finalized, reorged,
	)

	if !errors.Is(
		err, domain.ErrInvalidOperationTransition,
	) {
		f.T.Fatalf(
			"expected terminal-state rejection, got %v",
			err,
		)
	}
}

// assertCanonicalAttemptUnique tests PostgreSQL's
// partial unique index on canonical attempts.
//
// This intentionally bypasses the repository guard,
// demonstrating that the database independently rejects
// a second canonical FUNDING attempt.
func (f *operationTestFixture) assertCanonicalAttemptUnique(
	finalized domain.PaymentOperation,
) {
	f.T.Helper()

	const savepoint = "canonical_operation_unique_test"

	if _, err := f.Tx.ExecContext(
		f.Ctx, "SAVEPOINT "+savepoint,
	); err != nil {
		f.T.Fatal(err)
	}

	second := f.NewPrepared(
		domain.OperationFunding,
		finalized.LogicalOperationID,
		finalized.AttemptNumber+1,
	)

	_, err := f.Tx.ExecContext(f.Ctx, `
		INSERT INTO public.payment_operations (
			id,
			payment_id,
			logical_operation_id,
			operation_type,
			attempt_number,
			status,
			transaction_hash,
			receipt_block_number,
			receipt_block_hash,
			receipt_success,
			is_canonical,
			submitted_at,
			l2_included_at
		)
		VALUES (
			?::uuid,
			?::uuid,
			?::uuid,
			?,
			?,
			'L2_INCLUDED',
			?,
			?,
			?,
			TRUE,
			TRUE,
			CURRENT_TIMESTAMP,
			CURRENT_TIMESTAMP
		)`,
		second.ID,
		second.PaymentID,
		second.LogicalOperationID,
		string(second.Type),
		second.AttemptNumber,
		bytes.Repeat([]byte{0x92}, 32),
		int64(121),
		bytes.Repeat([]byte{0xa2}, 32),
	)

	assertConstraintViolation(
		f.T, err, "ux_payment_operations_canonical",
	)

	f.rollbackSavepoint(savepoint)
}

// reorgRefund verifies that an observed refund receipt
// cannot be invalidated through ordinary AdvanceTx.
// The original transaction and receipt remain unchanged.
func (f *operationTestFixture) reorgRefund() domain.PaymentOperation {
	f.T.Helper()

	prepared := f.NewPrepared(
		domain.OperationRefund, "", 1,
	)
	prepared = f.InsertPrepared(prepared)

	now := time.Now().UTC().Truncate(time.Microsecond)

	submitted := prepared
	submitted.Status = domain.OperationSubmitted
	submitted.TransactionHash =
		bytes.Repeat([]byte{0x93}, 32)
	submitted.SubmittedAt = &now
	submitted = f.Advance(prepared, submitted)

	block := int64(122)
	success := true
	includedAt := now.Add(time.Second)
	included := submitted
	included.Status = domain.OperationL2Included
	included.ReceiptBlockNumber = &block
	included.ReceiptBlockHash =
		bytes.Repeat([]byte{0xa3}, 32)
	included.ReceiptSuccess = &success
	included.IsCanonical = true
	included.L2IncludedAt = &includedAt
	included = f.Advance(submitted, included)

	reorgTime := includedAt.Add(time.Second)
	reorged := included
	reorged.Status = domain.OperationReorged
	reorged.IsCanonical = false
	reorged.ReorgDetectedAt = &reorgTime
	_, err := f.Repo.AdvanceTx(f.Ctx, f.Tx, included, reorged)
	if !errors.Is(err, domain.ErrInvalidOperationTransition) {
		f.T.Fatalf("direct invalidation must be rejected: %v", err)
	}
	return included
}

// rollbackSavepoint restores the transaction after
// an expected database constraint violation.
func (f *operationTestFixture) rollbackSavepoint(
	name string,
) {
	f.T.Helper()

	if _, err := f.Tx.ExecContext(
		f.Ctx, "ROLLBACK TO SAVEPOINT "+name,
	); err != nil {
		f.T.Fatal(err)
	}

	if _, err := f.Tx.ExecContext(
		f.Ctx, "RELEASE SAVEPOINT "+name,
	); err != nil {
		f.T.Fatal(err)
	}
}

// assertConstraintViolation verifies that PostgreSQL
// raised the intended named constraint/index error.
func assertConstraintViolation(
	t *testing.T,
	err error,
	constraintName string,
) {
	t.Helper()

	var pgErr *pgconn.PgError

	if !errors.As(err, &pgErr) {
		t.Fatalf(
			"expected PostgreSQL constraint violation %q, got %v",
			constraintName, err,
		)
	}

	if pgErr.Code != "23505" ||
		pgErr.ConstraintName != constraintName {
		t.Fatalf(
			"unexpected constraint error: code=%s constraint=%s",
			pgErr.Code, pgErr.ConstraintName,
		)
	}
}

// assertNoOperationFixture verifies that the enclosing
// transaction rollback removed all synthetic records.
func (f *operationTestFixture) assertNoOperationFixture() {
	f.T.Helper()

	checks := []struct {
		name  string
		query string
	}{
		{
			name: "Payment",
			query: `SELECT COUNT(*)
				FROM public.payments
				WHERE id = ?::uuid`,
		},
		{
			name: "escrow terms",
			query: `SELECT COUNT(*)
				FROM public.payment_escrow_terms
				WHERE payment_id = ?::uuid`,
		},
		{
			name: "operation attempts",
			query: `SELECT COUNT(*)
				FROM public.payment_operations
				WHERE payment_id = ?::uuid`,
		},
	}

	for _, check := range checks {
		var remaining int

		err := f.DB.QueryRowContext(
			f.Ctx, check.query, f.Payment.ID,
		).Scan(&remaining)

		if err != nil {
			f.T.Fatalf(
				"verify %s rollback: %v",
				check.name, err,
			)
		}

		if remaining != 0 {
			f.T.Fatalf(
				"%s records survived rollback: %d",
				check.name, remaining,
			)
		}
	}
}

// TestPaymentOperationRepositoryIntegration exercises
// PostgreSQL-backed financial attempt persistence.
//
// All blockchain evidence is synthetic; no Ethereum RPC
// calls or external financial transactions are performed.
func TestPaymentOperationRepositoryIntegration(t *testing.T) {
	db := testsupport.OpenPaymentRepositoryTestDB(t)

	ctx, cancel := context.WithTimeout(
		context.Background(),
		45*time.Second,
	)
	defer cancel()

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()

	fixture := newOperationTestFixture(t, ctx, db, tx)

	// Escrow terms are required before any operation.
	funding := fixture.NewPrepared(
		domain.OperationFunding, "", 1,
	)
	fixture.assertEscrowPrerequisite(funding)
	fixture.PrepareEscrow()

	// PREPARED attempts are durable and uniquely identified.
	funding = fixture.InsertPrepared(funding)
	fixture.assertUnresolvedAttemptConflict(funding)
	fixture.assertAttemptNumberUnique(funding)

	// Confirm funding through the entire lifecycle.
	history := fixture.FinalizeFunding(funding)
	fixture.assertStaleOperationRejected(history)
	fixture.assertFinalizedTerminal(history.Finalized)

	// A confirmed funding operation blocks another funding
	// attempt; PostgreSQL also protects canonical uniqueness.
	fixture.assertUnresolvedAttemptConflict(history.Finalized)
	fixture.assertCanonicalAttemptUnique(history.Finalized)

	// Direct invalidation must use the financial recovery coordinator.
	fixture.reorgRefund()

	// All synthetic rows must disappear on rollback.
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	fixture.assertNoOperationFixture()
}
