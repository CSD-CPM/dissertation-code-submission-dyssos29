//go:build integration

package testsupport

import (
	"bytes"
	"context"
	"crypto/rand"
	"testing"
	"time"

	"github.com/dyssos29/food-delivery-platform/services/payment-service/internal/domain"
	"github.com/dyssos29/food-delivery-platform/services/payment-service/internal/persistence/repository"
	"github.com/uptrace/bun"
)

// OperationFixture owns a synthetic Payment and
// the transaction used for repository integration tests.
//
// The caller owns the transaction and its cleanup. Most tests
// roll back their fixtures; concurrency tests deliberately commit them.
type OperationFixture struct {
	T       *testing.T
	Ctx     context.Context
	DB      *bun.DB
	Tx      bun.Tx
	Repo    *repository.PaymentOperationRepository
	Payment domain.Payment
}

// NewOperationFixture creates one Payment in the
// existing Payment integration database.
//
// It reuses the database safety checks and fixture
// helpers established in Stage 4.2.
func NewOperationFixture(
	t *testing.T,
	ctx context.Context,
	db *bun.DB,
	tx bun.Tx,
) *OperationFixture {
	t.Helper()

	paymentID, orderID := NewRepositoryTestIDs(t, db)

	if err := InsertRepositoryTestPayment(
		ctx, tx, paymentID, orderID,
	); err != nil {
		t.Fatal(err)
	}

	payment, err := repository.NewPaymentRepository().LockByIDTx(
		ctx, tx, paymentID,
	)
	if err != nil {
		t.Fatal(err)
	}

	return &OperationFixture{
		T:       t,
		Ctx:     ctx,
		DB:      db,
		Tx:      tx,
		Repo:    repository.NewPaymentOperationRepository(),
		Payment: payment,
	}
}

// NewPrepared creates a domain-only PREPARED attempt
// with a new UUID.
//
// An empty logicalID generates a new logical operation;
// a supplied logicalID allows us to test retries.
func (f *OperationFixture) NewPrepared(
	kind domain.OperationType,
	logicalID string,
	attemptNumber int32,
) domain.PaymentOperation {
	f.T.Helper()

	operationID, generatedLogicalID :=
		NewRepositoryTestIDs(f.T, f.DB)

	if logicalID == "" {
		logicalID = generatedLogicalID
	}

	return domain.PaymentOperation{
		ID:                 operationID,
		PaymentID:          f.Payment.ID,
		LogicalOperationID: logicalID,
		Type:               kind,
		AttemptNumber:      attemptNumber,
		Status:             domain.OperationPrepared,
	}
}

// InsertPrepared inserts an attempt and returns the
// authoritative PostgreSQL snapshot.
func (f *OperationFixture) InsertPrepared(
	operation domain.PaymentOperation,
) domain.PaymentOperation {
	f.T.Helper()

	stored, err := f.Repo.InsertPreparedTx(
		f.Ctx, f.Tx, operation,
	)
	if err != nil {
		f.T.Fatalf("insert PREPARED attempt: %v", err)
	}

	if stored.Status != domain.OperationPrepared ||
		stored.ID != operation.ID ||
		stored.AttemptNumber != operation.AttemptNumber {
		f.T.Fatalf(
			"incorrect PREPARED attempt: %+v",
			stored,
		)
	}

	return stored
}

// Advance persists one lifecycle transition and
// returns the database snapshot.
func (f *OperationFixture) Advance(
	before, after domain.PaymentOperation,
) domain.PaymentOperation {
	f.T.Helper()

	stored, err := f.Repo.AdvanceTx(
		f.Ctx, f.Tx, before, after,
	)
	if err != nil {
		f.T.Fatalf(
			"advance %s -> %s: %v",
			before.Status,
			after.Status,
			err,
		)
	}

	if stored.Status != after.Status {
		f.T.Fatalf(
			"incorrect persisted status: got %s, want %s",
			stored.Status,
			after.Status,
		)
	}

	return stored
}

// PrepareEscrow inserts valid immutable
// escrow terms for the synthetic Payment.
func (f *OperationFixture) PrepareEscrow() {
	f.T.Helper()

	total, err := domain.ExpectedEURCBaseUnits(
		f.Payment.TotalMinorUnits,
	)
	if err != nil {
		f.T.Fatal(err)
	}

	allocations, err :=
		domain.CalculateEscrowAllocations(total)
	if err != nil {
		f.T.Fatal(err)
	}

	escrowID := make([]byte, domain.EthereumHashSize)
	if _, err := rand.Read(escrowID); err != nil {
		f.T.Fatal(err)
	}

	terms := domain.EscrowTerms{
		PaymentID: f.Payment.ID,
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

	if _, err := repository.NewEscrowTermsRepository().InsertTx(
		f.Ctx, f.Tx, terms,
	); err != nil {
		f.T.Fatalf("prepare escrow terms: %v", err)
	}
}

// FundingHistory retains snapshots used to test
// confirmation progression and stale-write rejection.
type FundingHistory struct {
	Submitted domain.PaymentOperation
	Included  domain.PaymentOperation
	Finalized domain.PaymentOperation
}

// FinalizeFunding performs the normal successful
// lifecycle using synthetic blockchain evidence:
//
// PREPARED -> SUBMITTED -> L2_INCLUDED
//
//	-> L2_SAFE -> L1_FINALIZED.
func (f *OperationFixture) FinalizeFunding(
	prepared domain.PaymentOperation,
) FundingHistory {
	f.T.Helper()

	now := time.Now().UTC().Truncate(time.Microsecond)

	submitted := prepared
	submitted.Status = domain.OperationSubmitted
	submitted.TransactionHash = bytes.Repeat([]byte{0x91}, 32)
	submitted.SubmittedAt = &now
	submitted = f.Advance(prepared, submitted)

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
	included = f.Advance(submitted, included)

	safeAt := includedAt.Add(time.Second)

	safe := included
	safe.Status = domain.OperationL2Safe
	safe.L2SafeAt = &safeAt
	safe = f.Advance(included, safe)

	finalizedAt := safeAt.Add(time.Second)

	finalized := safe
	finalized.Status = domain.OperationL1Finalized
	finalized.L1FinalizedAt = &finalizedAt
	finalized = f.Advance(safe, finalized)

	if !finalized.IsCanonical ||
		finalized.L1FinalizedAt == nil ||
		finalized.ReceiptBlockNumber == nil ||
		*finalized.ReceiptBlockNumber != block {
		f.T.Fatal("finalized funding evidence is incomplete")
	}

	return FundingHistory{
		Submitted: submitted,
		Included:  included,
		Finalized: finalized,
	}
}
