//go:build integration

package persistence

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"testing"
	"time"

	"github.com/dyssos29/food-delivery-platform/services/payment-service/internal/domain"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/uptrace/bun"
)

// operationTestFixture owns a synthetic Payment and
// the transaction used for repository integration tests.
//
// All financial records created through this fixture
// are rolled back when the test completes.
type operationTestFixture struct {
	t       *testing.T
	ctx     context.Context
	db      *bun.DB
	tx      bun.Tx
	repo    *PaymentOperationRepository
	payment domain.Payment
}

// newOperationTestFixture creates one Payment in the
// existing Payment integration database.
//
// It reuses the database safety checks and fixture
// helpers established in Stage 4.2.
func newOperationTestFixture(
	t *testing.T,
	ctx context.Context,
	db *bun.DB,
	tx bun.Tx,
) *operationTestFixture {
	t.Helper()

	paymentID, orderID := newRepositoryTestIDs(t, db)

	if err := insertRepositoryTestPayment(
		ctx, tx, paymentID, orderID,
	); err != nil {
		t.Fatal(err)
	}

	payment, err := NewPaymentRepository().LockByIDTx(
		ctx, tx, paymentID,
	)
	if err != nil {
		t.Fatal(err)
	}

	return &operationTestFixture{
		t:       t,
		ctx:     ctx,
		db:      db,
		tx:      tx,
		repo:    NewPaymentOperationRepository(),
		payment: payment,
	}
}

// newPrepared creates a domain-only PREPARED attempt
// with a new UUID.
//
// An empty logicalID generates a new logical operation;
// a supplied logicalID allows us to test retries.
func (f *operationTestFixture) newPrepared(
	kind domain.OperationType,
	logicalID string,
	attemptNumber int32,
) domain.PaymentOperation {
	f.t.Helper()

	operationID, generatedLogicalID :=
		newRepositoryTestIDs(f.t, f.db)

	if logicalID == "" {
		logicalID = generatedLogicalID
	}

	return domain.PaymentOperation{
		ID:                 operationID,
		PaymentID:          f.payment.ID,
		LogicalOperationID: logicalID,
		Type:               kind,
		AttemptNumber:      attemptNumber,
		Status:             domain.OperationPrepared,
	}
}

// insertPrepared inserts an attempt and returns the
// authoritative PostgreSQL snapshot.
func (f *operationTestFixture) insertPrepared(
	operation domain.PaymentOperation,
) domain.PaymentOperation {
	f.t.Helper()

	stored, err := f.repo.InsertPreparedTx(
		f.ctx, f.tx, operation,
	)
	if err != nil {
		f.t.Fatalf("insert PREPARED attempt: %v", err)
	}

	if stored.Status != domain.OperationPrepared ||
		stored.ID != operation.ID ||
		stored.AttemptNumber != operation.AttemptNumber {
		f.t.Fatalf(
			"incorrect PREPARED attempt: %+v",
			stored,
		)
	}

	return stored
}

// advance persists one lifecycle transition and
// returns the database snapshot.
func (f *operationTestFixture) advance(
	before, after domain.PaymentOperation,
) domain.PaymentOperation {
	f.t.Helper()

	stored, err := f.repo.AdvanceTx(
		f.ctx, f.tx, before, after,
	)
	if err != nil {
		f.t.Fatalf(
			"advance %s -> %s: %v",
			before.Status,
			after.Status,
			err,
		)
	}

	if stored.Status != after.Status {
		f.t.Fatalf(
			"incorrect persisted status: got %s, want %s",
			stored.Status,
			after.Status,
		)
	}

	return stored
}

// prepareEscrow inserts valid immutable
// escrow terms for the synthetic Payment.
func (f *operationTestFixture) prepareEscrow() {
	f.t.Helper()

	total, err := domain.ExpectedEURCBaseUnits(
		f.payment.TotalMinorUnits,
	)
	if err != nil {
		f.t.Fatal(err)
	}

	allocations, err :=
		domain.CalculateEscrowAllocations(total)
	if err != nil {
		f.t.Fatal(err)
	}

	escrowID := make([]byte, domain.EthereumHashSize)
	if _, err := rand.Read(escrowID); err != nil {
		f.t.Fatal(err)
	}

	terms := domain.EscrowTerms{
		PaymentID: f.payment.ID,
		EscrowID:  escrowID,
		ChainID:   domain.BaseSepoliaChainID,

		TokenAddress: bytes.Repeat(
			[]byte{0x11}, domain.EthereumAddressSize,
		),
		EscrowContractAddress: bytes.Repeat(
			[]byte{0x22}, domain.EthereumAddressSize,
		),
		CustomerWallet: bytes.Repeat(
			[]byte{0x33}, domain.EthereumAddressSize,
		),
		RestaurantWallet: bytes.Repeat(
			[]byte{0x44}, domain.EthereumAddressSize,
		),
		CourierWallet: bytes.Repeat(
			[]byte{0x55}, domain.EthereumAddressSize,
		),
		TreasuryWallet: bytes.Repeat(
			[]byte{0x66}, domain.EthereumAddressSize,
		),
		GasReserveWallet: bytes.Repeat(
			[]byte{0x77}, domain.EthereumAddressSize,
		),

		EURCBaseUnits:       total,
		RestaurantBaseUnits: allocations.Restaurant,
		CourierBaseUnits:    allocations.Courier,
		TreasuryBaseUnits:   allocations.Treasury,
		GasReserveBaseUnits: allocations.GasReserve,
	}

	if _, err := NewEscrowTermsRepository().InsertTx(
		f.ctx, f.tx, terms,
	); err != nil {
		f.t.Fatalf("prepare escrow terms: %v", err)
	}
}

// assertEscrowPrerequisite verifies that a transaction
// attempt cannot be inserted before frozen terms exist.
func (f *operationTestFixture) assertEscrowPrerequisite(
	prepared domain.PaymentOperation,
) {
	f.t.Helper()

	_, err := f.repo.InsertPreparedTx(
		f.ctx, f.tx, prepared,
	)
	if !errors.Is(err, ErrEscrowTermsNotFound) {
		f.t.Fatalf(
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
	f.t.Helper()

	second := f.newPrepared(
		existing.Type,
		existing.LogicalOperationID,
		existing.AttemptNumber+1,
	)

	_, err := f.repo.InsertPreparedTx(
		f.ctx, f.tx, second,
	)
	if !errors.Is(err, ErrOperationConflict) {
		f.t.Fatalf(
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
	f.t.Helper()

	const savepoint = "operation_attempt_unique_test"

	if _, err := f.tx.ExecContext(
		f.ctx, "SAVEPOINT "+savepoint,
	); err != nil {
		f.t.Fatal(err)
	}

	duplicate := f.newPrepared(
		domain.OperationRefund,
		existing.LogicalOperationID,
		existing.AttemptNumber,
	)

	_, err := f.tx.ExecContext(f.ctx, `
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
		f.t, err, "uq_payment_operation_attempt",
	)

	f.rollbackSavepoint(savepoint)
}

// fundingHistory retains snapshots used to test
// confirmation progression and stale-write rejection.
type fundingHistory struct {
	Submitted domain.PaymentOperation
	Included  domain.PaymentOperation
	Finalized domain.PaymentOperation
}

// finalizeFunding performs the normal successful
// lifecycle using synthetic blockchain evidence:
//
// PREPARED -> SUBMITTED -> L2_INCLUDED
//
//	-> L2_SAFE -> L1_FINALIZED.
func (f *operationTestFixture) finalizeFunding(
	prepared domain.PaymentOperation,
) fundingHistory {
	f.t.Helper()

	now := time.Now().UTC().Truncate(time.Microsecond)

	submitted := prepared
	submitted.Status = domain.OperationSubmitted
	submitted.TransactionHash = bytes.Repeat([]byte{0x91}, 32)
	submitted.SubmittedAt = &now
	submitted = f.advance(prepared, submitted)

	block := int64(120)
	success := true
	includedAt := now.Add(time.Second)

	included := submitted
	included.Status = domain.OperationL2Included
	included.ReceiptBlockNumber = &block
	included.ReceiptBlockHash =
		bytes.Repeat([]byte{0xa1}, 32)
	included.ReceiptSuccess = &success
	included.IsCanonical = true
	included.L2IncludedAt = &includedAt
	included = f.advance(submitted, included)

	safeAt := includedAt.Add(time.Second)

	safe := included
	safe.Status = domain.OperationL2Safe
	safe.L2SafeAt = &safeAt
	safe = f.advance(included, safe)

	finalizedAt := safeAt.Add(time.Second)

	finalized := safe
	finalized.Status = domain.OperationL1Finalized
	finalized.L1FinalizedAt = &finalizedAt
	finalized = f.advance(safe, finalized)

	if !finalized.IsCanonical ||
		finalized.L1FinalizedAt == nil ||
		finalized.ReceiptBlockNumber == nil ||
		*finalized.ReceiptBlockNumber != block {
		f.t.Fatal("finalized funding evidence is incomplete")
	}

	return fundingHistory{
		Submitted: submitted,
		Included:  included,
		Finalized: finalized,
	}
}

// assertStaleOperationRejected verifies that old
// snapshots cannot overwrite a finalized operation.
func (f *operationTestFixture) assertStaleOperationRejected(
	history fundingHistory,
) {
	f.t.Helper()

	_, err := f.repo.AdvanceTx(
		f.ctx, f.tx,
		history.Submitted,
		history.Included,
	)

	if !errors.Is(err, ErrOperationConflict) {
		f.t.Fatalf(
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
	f.t.Helper()

	now := time.Now().UTC()

	reorged := finalized
	reorged.Status = domain.OperationReorged
	reorged.IsCanonical = false
	reorged.L1FinalizedAt = nil
	reorged.ReorgDetectedAt = &now

	_, err := f.repo.AdvanceTx(
		f.ctx, f.tx, finalized, reorged,
	)

	if !errors.Is(
		err, domain.ErrInvalidOperationTransition,
	) {
		f.t.Fatalf(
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
	f.t.Helper()

	const savepoint = "canonical_operation_unique_test"

	if _, err := f.tx.ExecContext(
		f.ctx, "SAVEPOINT "+savepoint,
	); err != nil {
		f.t.Fatal(err)
	}

	second := f.newPrepared(
		domain.OperationFunding,
		finalized.LogicalOperationID,
		finalized.AttemptNumber+1,
	)

	_, err := f.tx.ExecContext(f.ctx, `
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
		f.t, err, "ux_payment_operations_canonical",
	)

	f.rollbackSavepoint(savepoint)
}

// reorgRefund verifies that an observed refund receipt
// may become noncanonical while retaining the original
// transaction and receipt evidence.
func (f *operationTestFixture) reorgRefund() domain.PaymentOperation {
	f.t.Helper()

	prepared := f.newPrepared(
		domain.OperationRefund, "", 1,
	)
	prepared = f.insertPrepared(prepared)

	now := time.Now().UTC().Truncate(time.Microsecond)

	submitted := prepared
	submitted.Status = domain.OperationSubmitted
	submitted.TransactionHash =
		bytes.Repeat([]byte{0x93}, 32)
	submitted.SubmittedAt = &now
	submitted = f.advance(prepared, submitted)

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
	included = f.advance(submitted, included)

	reorgTime := includedAt.Add(time.Second)
	reorged := included
	reorged.Status = domain.OperationReorged
	reorged.IsCanonical = false
	reorged.ReorgDetectedAt = &reorgTime
	reorged = f.advance(included, reorged)

	if reorged.IsCanonical ||
		!bytes.Equal(
			reorged.TransactionHash,
			included.TransactionHash,
		) ||
		!bytes.Equal(
			reorged.ReceiptBlockHash,
			included.ReceiptBlockHash,
		) {
		f.t.Fatal("reorganization did not preserve receipt history")
	}

	return reorged
}

// assertRetryAfterReorg verifies the repository may
// persist a new PREPARED attempt after the old attempt
// has become REORGED.
//
// This tests persistence eligibility ONLY.
// It does not authorize an external Ethereum retry.
func (f *operationTestFixture) assertRetryAfterReorg(
	reorged domain.PaymentOperation,
) {
	f.t.Helper()

	retry := f.newPrepared(
		reorged.Type,
		reorged.LogicalOperationID,
		reorged.AttemptNumber+1,
	)

	stored := f.insertPrepared(retry)

	if stored.AttemptNumber != 2 ||
		stored.LogicalOperationID != reorged.LogicalOperationID {
		f.t.Fatal("incorrect retry attempt identity")
	}
}

// rollbackSavepoint restores the transaction after
// an expected database constraint violation.
func (f *operationTestFixture) rollbackSavepoint(
	name string,
) {
	f.t.Helper()

	if _, err := f.tx.ExecContext(
		f.ctx, "ROLLBACK TO SAVEPOINT "+name,
	); err != nil {
		f.t.Fatal(err)
	}

	if _, err := f.tx.ExecContext(
		f.ctx, "RELEASE SAVEPOINT "+name,
	); err != nil {
		f.t.Fatal(err)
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
	f.t.Helper()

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

		err := f.db.QueryRowContext(
			f.ctx, check.query, f.payment.ID,
		).Scan(&remaining)

		if err != nil {
			f.t.Fatalf(
				"verify %s rollback: %v",
				check.name, err,
			)
		}

		if remaining != 0 {
			f.t.Fatalf(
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
	db := openPaymentRepositoryTestDB(t)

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
	funding := fixture.newPrepared(
		domain.OperationFunding, "", 1,
	)
	fixture.assertEscrowPrerequisite(funding)
	fixture.prepareEscrow()

	// PREPARED attempts are durable and uniquely identified.
	funding = fixture.insertPrepared(funding)
	fixture.assertUnresolvedAttemptConflict(funding)
	fixture.assertAttemptNumberUnique(funding)

	// Confirm funding through the entire lifecycle.
	history := fixture.finalizeFunding(funding)
	fixture.assertStaleOperationRejected(history)
	fixture.assertFinalizedTerminal(history.Finalized)

	// A confirmed funding operation blocks another funding
	// attempt; PostgreSQL also protects canonical uniqueness.
	fixture.assertUnresolvedAttemptConflict(history.Finalized)
	fixture.assertCanonicalAttemptUnique(history.Finalized)

	// Verify receipt history is preserved after a reorg.
	reorged := fixture.reorgRefund()
	fixture.assertRetryAfterReorg(reorged)

	// All synthetic rows must disappear on rollback.
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	fixture.assertNoOperationFixture()
}
