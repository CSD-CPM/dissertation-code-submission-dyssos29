//go:build integration

package workflow

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/dyssos29/food-delivery-platform/services/payment-service/internal/domain"
	"github.com/dyssos29/food-delivery-platform/services/payment-service/internal/persistence/internal/testsupport"
	"github.com/dyssos29/food-delivery-platform/services/payment-service/internal/persistence/repository"
	"github.com/riverqueue/river"
	"github.com/uptrace/bun"
)

// Synthetic receipts isolate database coordination from live blockchain RPC.
func recoveryIncluded(t *testing.T, f *financialWorkflowFixture, kind domain.OperationType, success bool, height int64) domain.PaymentOperation {
	t.Helper()
	opf := &testsupport.OperationFixture{
		T:       t,
		Ctx:     f.ctx,
		DB:      f.db,
		Tx:      f.tx,
		Repo:    f.workflow.operations,
		Payment: f.payment,
	}
	prepared := opf.InsertPrepared(opf.NewPrepared(kind, "", 1))
	now := time.Now().UTC().Truncate(time.Microsecond)
	submitted := prepared
	submitted.Status = domain.OperationSubmitted
	submitted.SubmittedAt = &now
	submitted.TransactionHash = make([]byte, 32)
	if _, err := rand.Read(submitted.TransactionHash); err != nil {
		t.Fatal(err)
	}
	submitted = opf.Advance(prepared, submitted)
	included := submitted
	included.Status = domain.OperationL2Included
	included.IsCanonical = true
	included.ReceiptBlockNumber = &height
	included.ReceiptBlockHash = bytes.Repeat([]byte{0xa1}, 32)
	included.ReceiptSuccess = &success
	included.L2IncludedAt = &now
	return opf.Advance(submitted, included)
}

func recoveryCheckpoint(t *testing.T, f *financialWorkflowFixture) domain.ChainCheckpoint {
	t.Helper()
	repo := repository.NewChainCheckpointRepository()
	id, _ := testsupport.NewRepositoryTestIDs(t, f.db)
	cp, err := repo.InitializeTx(f.ctx, f.tx, domain.BaseSepoliaChainID, "recovery-"+id, 99, bytes.Repeat([]byte{0x99}, 32))
	if err != nil {
		t.Fatal(err)
	}
	cp, err = repo.AdvanceTx(f.ctx, f.tx, cp, 125, bytes.Repeat([]byte{0x25}, 32), &repository.FinalizedAnchor{BlockNumber: 115, BlockHash: bytes.Repeat([]byte{0x15}, 32)})
	if err != nil {
		t.Fatal(err)
	}
	return cp
}

func recoveryManifest(cp domain.ChainCheckpoint, ops ...domain.PaymentOperation) ChainReorgBatchInput {
	input := ChainReorgBatchInput{Checkpoint: cp, RecoveryBlockNumber: 115, RecoveryBlockHash: bytes.Repeat([]byte{0x15}, 32), Reason: "Verified synthetic reorganization"}
	for _, op := range ops {
		input.Affected = append(input.Affected, ChainReorgItem{PaymentID: op.PaymentID, ReceiptID: *op.CurrentReceiptID, Outcome: ReceiptInvalidated})
	}
	return input
}

func recoveryReconcile(cp domain.ChainCheckpoint, item ChainReorgItem) ChainReorgBatchInput {
	return ChainReorgBatchInput{Checkpoint: cp, RecoveryBlockNumber: cp.LastProcessedBlockNumber, RecoveryBlockHash: cp.LastProcessedBlockHash, Reason: "Verified receipt reconciliation", Affected: []ChainReorgItem{item}, ReconcileOnly: true}
}

func TestChainReorgWorkflowIntegration(t *testing.T) {
	db := testsupport.OpenPaymentRepositoryTestDB(t)
	t.Run("funding invalidation historical replay and restoration", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		f := newFinancialWorkflowFixture(t, ctx, db, false)
		funding := recoveryIncluded(t, f, domain.OperationFunding, true, 122)
		_, body := f.event()
		if _, err := f.workflow.ApplyTx(ctx, f.tx, f.payment.ID, domain.ActionMarkFunded, body); err != nil {
			t.Fatal(err)
		}
		cp := recoveryCheckpoint(t, f)
		input := recoveryManifest(cp, funding)
		result, err := f.workflow.RecoverChainReorgBatchTx(ctx, f.tx, input)
		if err != nil {
			t.Fatal(err)
		}
		if len(result.Recoveries) != 1 || result.Checkpoint.LastProcessedBlockNumber != 115 {
			t.Fatal("invalid recovery result")
		}
		recovery := result.Recoveries[0]
		if recovery.HoldID == "" || recovery.EventID == "" || recovery.PaymentRevision != 2 || f.outboxCount(recovery.EventID) != 1 {
			t.Fatalf("missing suspension: %+v", recovery)
		}
		var event struct {
			EventType   string `json:"eventType"`
			AggregateID string `json:"aggregateId"`
			Payload     struct {
				PaymentRevision    int64  `json:"paymentRevision"`
				ReasonCode         string `json:"reasonCode"`
				OperationID        string `json:"operationId"`
				HoldID             string `json:"holdId"`
				TransactionHash    string `json:"transactionHash"`
				ReceiptBlockNumber int64  `json:"receiptBlockNumber"`
				ReceiptBlockHash   string `json:"receiptBlockHash"`
			} `json:"payload"`
		}
		if err := json.Unmarshal(recovery.EventJSON, &event); err != nil || event.EventType != "payment.funding-suspended" || event.AggregateID != f.payment.ID || event.Payload.PaymentRevision != 2 {
			t.Fatalf("invalid event: %s", recovery.EventJSON)
		}
		if event.Payload.ReasonCode != "REORG_CONFIRMED" ||
			event.Payload.OperationID != funding.ID ||
			event.Payload.HoldID != recovery.HoldID ||
			event.Payload.TransactionHash != "0x"+hex.EncodeToString(funding.TransactionHash) ||
			event.Payload.ReceiptBlockNumber != *funding.ReceiptBlockNumber ||
			event.Payload.ReceiptBlockHash != "0x"+hex.EncodeToString(funding.ReceiptBlockHash) {
			t.Fatalf("incorrect persisted funding suspension evidence: %s", recovery.EventJSON)
		}
		old, err := f.workflow.operations.GetByIDTx(ctx, f.tx, funding.ID)
		if err != nil {
			t.Fatal(err)
		}
		replacement := old
		height := int64(123)
		at := old.ReorgDetectedAt.Add(time.Second)
		replacement.ReceiptBlockNumber = &height
		replacement.ReceiptBlockHash = bytes.Repeat([]byte{0xa2}, 32)
		replacement.L2IncludedAt = &at
		item := input.Affected[0]
		item.Outcome, item.Replacement = ReceiptReincluded, &replacement
		if _, err := f.workflow.RecoverChainReorgBatchTx(ctx, f.tx, recoveryReconcile(result.Checkpoint, item)); err != nil {
			t.Fatal(err)
		}
		current, err := f.workflow.operations.GetByIDTx(ctx, f.tx, funding.ID)
		if err != nil {
			t.Fatal(err)
		}
		if current.CurrentReceiptID == nil || *current.CurrentReceiptID == recovery.ReceiptID {
			t.Fatal("re-inclusion not recorded")
		}
		replay, err := f.workflow.RecoverChainReorgBatchTx(ctx, f.tx, recoveryReconcile(result.Checkpoint, input.Affected[0]))
		if err != nil {
			t.Fatal(err)
		}
		if !replay.Recoveries[0].AlreadyApplied || replay.Recoveries[0].EventID != recovery.EventID || !bytes.Equal(replay.Recoveries[0].EventJSON, recovery.EventJSON) || f.outboxCount(recovery.EventID) != 1 || f.paymentState().Revision != 2 {
			t.Fatal("historical replay changed state")
		}
		resolution := RecoveryResolution{PaymentID: f.payment.ID, HoldID: recovery.HoldID, ExpectedPaymentRevision: 1, ReceiptIDs: []string{recovery.ReceiptID}, ExpectedFundingReceiptID: *current.CurrentReceiptID, ExpectedOperations: []domain.PaymentOperation{current}, Note: "Verified restored funding", Evidence: json.RawMessage(`{"verified":true}`)}
		if _, err := f.workflow.ResolveRecoveryHoldTx(ctx, f.tx, resolution); !errors.Is(err, repository.ErrPaymentConflict) {
			t.Fatalf("stale resolution accepted: %v", err)
		}
		resolution.ExpectedPaymentRevision = 2
		payment, err := f.workflow.ResolveRecoveryHoldTx(ctx, f.tx, resolution)
		if err != nil {
			t.Fatal(err)
		}
		if payment.Status != domain.PaymentFunded || payment.Revision != 3 {
			t.Fatalf("wrong restored Payment: %+v", payment)
		}
		hold, err := f.workflow.holds.GetActiveByPaymentIDTx(ctx, f.tx, payment.ID)
		if err != nil || hold != nil {
			t.Fatalf("hold was not resolved: %v", err)
		}
		var count int
		if err := f.tx.QueryRowContext(ctx, `SELECT count(*) FROM river.river_job WHERE kind='publish_domain_event' AND args->>'eventType'='payment.escrow-funded' AND (convert_from(decode(args->>'body','base64'),'UTF8')::jsonb->'payload'->>'paymentId')=?`, payment.ID).Scan(&count); err != nil || count != 2 {
			t.Fatalf("restoration job missing: %d %v", count, err)
		}
		if _, err := f.tx.ExecContext(ctx, "SET CONSTRAINTS ALL IMMEDIATE"); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("multiple incidents prevent stale or partial release", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		f := newFinancialWorkflowFixture(t, ctx, db, false)
		funding := recoveryIncluded(t, f, domain.OperationFunding, true, 122)
		spec := completionCases()[0]
		f.prepareCompletionPayment(spec)
		refund := recoveryIncluded(t, f, domain.OperationRefund, true, 123)
		cp := recoveryCheckpoint(t, f)
		if _, err := f.workflow.RecoverChainReorgBatchTx(ctx, f.tx, recoveryManifest(cp, funding)); !errors.Is(err, ErrChainReorgManifest) {
			t.Fatalf("incomplete manifest accepted: %v", err)
		}
		first := recoveryReconcile(cp, ChainReorgItem{PaymentID: f.payment.ID, ReceiptID: *funding.CurrentReceiptID, Outcome: ReceiptInvalidated})
		result, err := f.workflow.RecoverChainReorgBatchTx(ctx, f.tx, first)
		if err != nil {
			t.Fatal(err)
		}
		old := result.Recoveries[0]
		second := recoveryReconcile(cp, ChainReorgItem{PaymentID: f.payment.ID, ReceiptID: *refund.CurrentReceiptID, Outcome: ReceiptInvalidated})
		result, err = f.workflow.RecoverChainReorgBatchTx(ctx, f.tx, second)
		if err != nil {
			t.Fatal(err)
		}
		if result.Recoveries[0].HoldID != old.HoldID || f.paymentState().Revision != 4 {
			t.Fatal("new incident must reuse the hold and advance its revision")
		}
		resolution := RecoveryResolution{PaymentID: f.payment.ID, HoldID: old.HoldID,
			ExpectedPaymentRevision: 3, ReceiptIDs: []string{old.ReceiptID},
			ExpectedFundingReceiptID: *funding.CurrentReceiptID, Note: "Synthetic investigation",
			Evidence: json.RawMessage(`{"verified":true}`)}
		if _, err := f.workflow.ResolveRecoveryHoldTx(ctx, f.tx, resolution); !errors.Is(err, repository.ErrPaymentConflict) {
			t.Fatalf("stale resolution accepted: %v", err)
		}
		resolution.ExpectedPaymentRevision = 4
		if _, err := f.workflow.ResolveRecoveryHoldTx(ctx, f.tx, resolution); !errors.Is(err, repository.ErrPaymentHoldConflict) {
			t.Fatalf("partial resolution accepted: %v", err)
		}
		if _, err := f.tx.ExecContext(ctx, "SET CONSTRAINTS ALL IMMEDIATE"); err != nil {
			t.Fatal(err)
		}
	})
	for _, spec := range completionCases() {
		t.Run(spec.name+" suspension and rollback", func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			f := newFinancialWorkflowFixture(t, ctx, db, false)
			f.prepareCompletionPayment(spec)
			operation := recoveryIncluded(t, f, spec.operationType, false, 123)
			cp := recoveryCheckpoint(t, f)
			input := recoveryManifest(cp, operation)
			if _, err := f.tx.ExecContext(ctx, "SAVEPOINT failed_recovery"); err != nil {
				t.Fatal(err)
			}
			original := f.workflow.enqueue
			f.workflow.enqueue = func(context.Context, *river.Client[*sql.Tx], bun.Tx, []byte) error { return errInjectedOutbox }
			if _, err := f.workflow.RecoverChainReorgBatchTx(ctx, f.tx, input); !errors.Is(err, errInjectedOutbox) {
				t.Fatalf("expected injected failure: %v", err)
			}
			if _, err := f.tx.ExecContext(ctx, "ROLLBACK TO SAVEPOINT failed_recovery"); err != nil {
				t.Fatal(err)
			}
			f.workflow.enqueue = original
			current, err := f.workflow.operations.GetByIDTx(ctx, f.tx, operation.ID)
			if err != nil {
				t.Fatal(err)
			}
			if !current.IsCanonical || f.paymentState().Revision != 2 {
				t.Fatal("rollback left partial state")
			}
			result, err := f.workflow.RecoverChainReorgBatchTx(ctx, f.tx, input)
			if err != nil {
				t.Fatal(err)
			}
			recovery := result.Recoveries[0]
			if recovery.EventID == "" || recovery.HoldID == "" || recovery.PaymentRevision != 3 || f.outboxCount(recovery.EventID) != 1 {
				t.Fatalf("missing terminal suspension: %+v", recovery)
			}
			if _, err := f.tx.ExecContext(ctx, "SET CONSTRAINTS ALL IMMEDIATE"); err != nil {
				t.Fatal(err)
			}
		})
	}
}
