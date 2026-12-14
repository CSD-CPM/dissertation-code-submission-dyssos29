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
)

// This is a rollback-only Stage A persistence test. It exercises the private
// invalidation primitive with a synthetic no-hold recovery (pending funding).
// Stage B will supply the actual coordinator and financial side effects.
func TestPaymentReceiptReconciliationIntegration(t *testing.T) {
	db := openPaymentRepositoryTestDB(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()

	f := newOperationTestFixture(t, ctx, db, tx)
	f.prepareEscrow()
	prepared := f.insertPrepared(
		f.newPrepared(domain.OperationFunding, "", 1),
	)

	now := time.Now().UTC().Truncate(time.Microsecond)
	submitted := prepared
	submitted.Status = domain.OperationSubmitted
	submitted.SubmittedAt = &now
	submitted.TransactionHash = make([]byte, 32)
	if _, err = rand.Read(submitted.TransactionHash); err != nil {
		t.Fatal(err)
	}
	submitted = f.advance(prepared, submitted)

	included := submitted
	included.Status = domain.OperationL2Included
	included.IsCanonical = true
	height := int64(122)
	failed := false
	at := now.Add(time.Second)
	included.ReceiptBlockNumber = &height
	included.ReceiptBlockHash = bytes.Repeat([]byte{0x81}, 32)
	included.ReceiptSuccess = &failed
	included.L2IncludedAt = &at
	included = f.advance(submitted, included)
	if included.CurrentReceiptID == nil {
		t.Fatal("missing current receipt reference")
	}
	id := *included.CurrentReceiptID
	original, err := f.repo.GetReceiptByIDTx(ctx, tx, id)
	if err != nil {
		t.Fatal(err)
	}
	if original.Success || original.InvalidatedAt != nil {
		t.Fatal("reverted receipt must remain a current observation")
	}
	f.assertUnresolvedAttemptConflict(included)

	reorg := included
	reorg.Status = domain.OperationReorged
	reorg.IsCanonical = false
	reorgTime := at.Add(time.Second)
	reorg.ReorgDetectedAt = &reorgTime

	if _, err = f.repo.AdvanceTx(
		ctx, tx, included, reorg,
	); !errors.Is(err, domain.ErrInvalidOperationTransition) {
		t.Fatalf("direct invalidation must be rejected: %v", err)
	}

	// The deferred database guard rejects invalidation without a recovery audit.
	if _, err = tx.ExecContext(ctx, "SAVEPOINT unaudited_recovery"); err != nil {
		t.Fatal(err)
	}

	if _, err = f.repo.advanceTx(ctx, tx, included, reorg); err != nil {
		t.Fatal(err)
	}

	if _, err = tx.ExecContext(ctx, "SET CONSTRAINTS ALL IMMEDIATE"); err == nil {
		t.Fatal("unaudited invalidation accepted")
	}
	f.rollbackSavepoint("unaudited_recovery")
	reorg, err = f.repo.advanceTx(ctx, tx, included, reorg)
	if err != nil {
		t.Fatal(err)
	}

	if _, err = tx.ExecContext(ctx, `
		INSERT INTO public.payment_receipt_recoveries (
			receipt_id, payment_id, reason
		)
		VALUES (?::uuid, ?::uuid, ?)`,
		id, f.payment.ID,
		"Synthetic invalidated reverted funding receipt",
	); err != nil {
		t.Fatal(err)
	}

	reincluded := reorg
	reincluded.Status = domain.OperationL2Included
	reincluded.IsCanonical = true
	reincluded.ReorgDetectedAt = nil
	reincluded.L2SafeAt = nil
	nextHeight := height + 1
	success := true
	nextAt := reorgTime.Add(time.Second)
	reincluded.ReceiptBlockNumber = &nextHeight
	reincluded.ReceiptBlockHash = bytes.Repeat([]byte{0x82}, 32)
	reincluded.ReceiptSuccess = &success
	reincluded.L2IncludedAt = &nextAt
	reincluded = f.advance(reorg, reincluded)

	if reincluded.CurrentReceiptID == nil ||
		*reincluded.CurrentReceiptID == id ||
		!bytes.Equal(reincluded.TransactionHash, submitted.TransactionHash) {
		t.Fatal("incorrect re-inclusion identity")
	}

	old, err := f.repo.GetReceiptByIDTx(ctx, tx, id)
	if err != nil {
		t.Fatal(err)
	}
	if old.InvalidatedAt == nil ||
		old.Success ||
		!bytes.Equal(old.BlockHash, original.BlockHash) {
		t.Fatal("original receipt history was lost")
	}

	current, err := f.repo.GetReceiptByIDTx(ctx, tx, *reincluded.CurrentReceiptID)
	if err != nil {
		t.Fatal(err)
	}

	if !current.Success || current.InvalidatedAt != nil {
		t.Fatal("replacement receipt incorrect")
	}

	if _, err = tx.ExecContext(ctx, "SET CONSTRAINTS ALL IMMEDIATE"); err != nil {
		t.Fatalf("final deferred constraints: %v", err)
	}
}
