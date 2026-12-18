package workflow

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/dyssos29/food-delivery-platform/services/payment-service/internal/domain"
	"github.com/dyssos29/food-delivery-platform/services/payment-service/internal/messaging/events"
	"github.com/dyssos29/food-delivery-platform/services/payment-service/internal/persistence/repository"
	"github.com/uptrace/bun"
)

var (
	ErrChainReorgManifest  = errors.New("invalid or incomplete chain reconciliation manifest")
	ErrChainReorgFinalized = errors.New("reconciliation contradicts finalized evidence")
)

var recoveryUUID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

type ReceiptReconciliationOutcome string

const (
	ReceiptUnchanged   ReceiptReconciliationOutcome = "UNCHANGED"
	ReceiptInvalidated ReceiptReconciliationOutcome = "INVALIDATED"
	ReceiptReincluded  ReceiptReconciliationOutcome = "REINCLUDED"
)

// ChainReorgItem identifies an exact receipt observation, including historical
// observations. A replacement is permitted only for REINCLUDED and must
// represent the same transaction in a different verified block.
type ChainReorgItem struct {
	PaymentID   string
	ReceiptID   string
	Outcome     ReceiptReconciliationOutcome
	Replacement *domain.PaymentOperation
}

// A rewind must classify every current receipt in the affected block range.
// ReconcileOnly supports late observations and historical retries without
// changing the cursor. The monitor independently verifies chain evidence.
type ChainReorgBatchInput struct {
	Checkpoint          domain.ChainCheckpoint
	RecoveryBlockNumber int64
	RecoveryBlockHash   []byte
	Reason              string
	Affected            []ChainReorgItem
	ReconcileOnly       bool
}

// Historical results return the ORIGINAL recovery identity and event bytes,
// never a misleading snapshot of the operation's newest receipt or hold.
type ChainReorgRecovery struct {
	ReceiptID       string
	HoldID          string
	EventID         string
	EventJSON       []byte
	PaymentRevision int64
	AlreadyApplied  bool
	Retained        bool
}

type ChainReorgBatchResult struct {
	Checkpoint domain.ChainCheckpoint
	Recoveries []ChainReorgRecovery
}

func (w *FinancialWorkflow) RecoverChainReorgBatch(
	ctx context.Context, input ChainReorgBatchInput,
) (ChainReorgBatchResult, error) {
	if w == nil || w.db == nil {
		return ChainReorgBatchResult{}, ErrFinancialWorkflowConfiguration
	}
	var result ChainReorgBatchResult
	err := w.db.RunInTx(ctx, nil, func(ctx context.Context, tx bun.Tx) error {
		var err error
		result, err = w.RecoverChainReorgBatchTx(ctx, tx, input)
		return err
	})
	if err != nil {
		return ChainReorgBatchResult{}, err
	}
	return result, nil
}

// RecoverChainReorgBatchTx is the sole financial invalidation coordinator.
// Lock order: sorted parent Payments, checkpoint, then child records.
// Any error requires rollback of the enclosing transaction or savepoint.
func (w *FinancialWorkflow) RecoverChainReorgBatchTx(
	ctx context.Context, tx bun.Tx, input ChainReorgBatchInput,
) (ChainReorgBatchResult, error) {
	if w == nil || w.river == nil || w.enqueue == nil {
		return ChainReorgBatchResult{}, ErrFinancialWorkflowConfiguration
	}
	if tx.Tx == nil {
		return ChainReorgBatchResult{}, repository.ErrPaymentTxRequired
	}
	items, err := validateReconciliationManifest(input)
	if err != nil {
		return ChainReorgBatchResult{}, err
	}
	payments := make(map[string]domain.Payment)
	for _, item := range items {
		if _, ok := payments[item.PaymentID]; ok {
			continue
		}
		payment, err := w.payments.LockByIDTx(ctx, tx, item.PaymentID)
		if err != nil {
			return ChainReorgBatchResult{}, err
		}
		payments[item.PaymentID] = payment
	}
	checkpoints := repository.NewChainCheckpointRepository()
	checkpoint, err := checkpoints.LockExpectedTx(ctx, tx, input.Checkpoint)
	if err != nil {
		return ChainReorgBatchResult{}, err
	}
	if !input.ReconcileOnly {
		if err := checkReconciliationCoverage(ctx, tx, input, items); err != nil {
			return ChainReorgBatchResult{}, err
		}
	}
	result := ChainReorgBatchResult{Checkpoint: checkpoint}
	for _, item := range items {
		payment := payments[item.PaymentID]
		recovery, updated, err := w.recoverReceiptTx(ctx, tx, input, item, payment)
		if err != nil {
			return ChainReorgBatchResult{}, err
		}
		payments[item.PaymentID] = updated
		result.Recoveries = append(result.Recoveries, recovery)
	}
	if !input.ReconcileOnly {
		result.Checkpoint, err = checkpoints.RewindTx(ctx, tx, checkpoint,
			input.RecoveryBlockNumber, input.RecoveryBlockHash, input.Reason)
		if err != nil {
			return ChainReorgBatchResult{}, err
		}
	}
	return result, nil
}

func validateReconciliationManifest(input ChainReorgBatchInput) ([]ChainReorgItem, error) {
	c := input.Checkpoint
	if err := c.Validate(); err != nil {
		return nil, err
	}
	if strings.TrimSpace(input.Reason) == "" || len(input.RecoveryBlockHash) != domain.EthereumHashSize {
		return nil, ErrChainReorgManifest
	}
	samePosition := input.RecoveryBlockNumber == c.LastProcessedBlockNumber && bytes.Equal(input.RecoveryBlockHash, c.LastProcessedBlockHash)
	if input.ReconcileOnly {
		if !samePosition || len(input.Affected) == 0 {
			return nil, ErrChainReorgManifest
		}
	} else if samePosition || input.RecoveryBlockNumber < c.DeploymentBoundaryBlockNumber || input.RecoveryBlockNumber > c.LastProcessedBlockNumber {
		return nil, ErrChainReorgManifest
	}
	if input.RecoveryBlockNumber == c.DeploymentBoundaryBlockNumber && !bytes.Equal(input.RecoveryBlockHash, c.DeploymentBoundaryBlockHash) {
		return nil, ErrChainReorgManifest
	}
	if c.LastFinalizedBlockNumber != nil && (input.RecoveryBlockNumber < *c.LastFinalizedBlockNumber || (input.RecoveryBlockNumber == *c.LastFinalizedBlockNumber && !bytes.Equal(input.RecoveryBlockHash, c.LastFinalizedBlockHash))) {
		return nil, ErrChainReorgFinalized
	}
	items := append([]ChainReorgItem(nil), input.Affected...)
	seen := make(map[string]bool)
	for _, item := range items {
		if !recoveryUUID.MatchString(item.PaymentID) || !recoveryUUID.MatchString(item.ReceiptID) || seen[item.ReceiptID] {
			return nil, ErrChainReorgManifest
		}
		seen[item.ReceiptID] = true
		switch item.Outcome {
		case ReceiptUnchanged, ReceiptInvalidated:
			if item.Replacement != nil {
				return nil, ErrChainReorgManifest
			}
		case ReceiptReincluded:
			if item.Replacement == nil {
				return nil, ErrChainReorgManifest
			}
		default:
			return nil, ErrChainReorgManifest
		}
	}
	sort.Slice(items, func(i, j int) bool {
		if items[i].PaymentID != items[j].PaymentID {
			return items[i].PaymentID < items[j].PaymentID
		}
		return items[i].ReceiptID < items[j].ReceiptID
	})
	return items, nil
}

func checkReconciliationCoverage(ctx context.Context, tx bun.Tx, input ChainReorgBatchInput, items []ChainReorgItem) error {
	lower := input.RecoveryBlockNumber
	if lower == input.Checkpoint.LastProcessedBlockNumber {
		lower--
	}
	rows, err := tx.QueryContext(ctx, `
		SELECT current_receipt_id::text, payment_id::text
		FROM public.payment_operations
		WHERE is_canonical AND receipt_block_number > ? AND receipt_block_number <= ?`,
		lower, input.Checkpoint.LastProcessedBlockNumber)
	if err != nil {
		return err
	}
	defer rows.Close()
	expected := make(map[string]string, len(items))
	for _, item := range items {
		expected[item.ReceiptID] = item.PaymentID
	}
	for rows.Next() {
		var receiptID, paymentID string
		if err := rows.Scan(&receiptID, &paymentID); err != nil {
			return err
		}
		if expected[receiptID] != paymentID {
			return ErrChainReorgManifest
		}
		delete(expected, receiptID)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if len(expected) != 0 {
		return ErrChainReorgManifest
	}
	return rows.Close()
}

// Known block identities are checked even in reconciliation-only mode.
// Invalidation cannot contradict the selected canonical recovery block,
// deployment boundary, finalized anchor, or a finalized receipt.
func validateReceiptClassification(input ChainReorgBatchInput, receipt domain.ReceiptObservation, invalidate bool) error {
	c := input.Checkpoint
	if receipt.BlockNumber <= c.DeploymentBoundaryBlockNumber {
		return ErrChainReorgManifest
	}
	if c.LastFinalizedBlockNumber != nil {
		anchor := *c.LastFinalizedBlockNumber
		if (invalidate && receipt.BlockNumber <= anchor) ||
			(receipt.BlockNumber == anchor && !bytes.Equal(receipt.BlockHash, c.LastFinalizedBlockHash)) {
			return ErrChainReorgFinalized
		}
	}
	if invalidate && receipt.FinalizedAt != nil {
		return ErrChainReorgFinalized
	}
	if receipt.BlockNumber == input.RecoveryBlockNumber {
		matches := bytes.Equal(receipt.BlockHash, input.RecoveryBlockHash)
		if invalidate == matches {
			return ErrChainReorgManifest
		}
	}
	return nil
}

func (w *FinancialWorkflow) recoverReceiptTx(ctx context.Context, tx bun.Tx, input ChainReorgBatchInput, item ChainReorgItem, payment domain.Payment) (ChainReorgRecovery, domain.Payment, error) {
	result := ChainReorgRecovery{ReceiptID: item.ReceiptID}
	receipt, err := w.operations.GetReceiptByIDTx(ctx, tx, item.ReceiptID)
	if err != nil {
		return result, payment, err
	}
	if receipt.PaymentID != payment.ID {
		return result, payment, ErrChainReorgManifest
	}
	if receipt.InvalidatedAt != nil {
		// Check the audit BEFORE the latest operation projection. A retry of
		// an old invalidation remains valid after a new inclusion.
		if !input.ReconcileOnly || item.Outcome == ReceiptUnchanged {
			return result, payment, ErrChainReorgManifest
		}
		result, err = readRecoveryTx(ctx, tx, receipt.ID, payment.ID)
		if err != nil {
			return result, payment, err
		}
		if item.Outcome == ReceiptReincluded {
			operation, err := w.operations.GetByIDTx(ctx, tx, receipt.OperationID)
			if err != nil {
				return result, payment, err
			}
			if operation.CurrentReceiptID == nil {
				return result, payment, ErrChainReorgManifest
			}
			if *operation.CurrentReceiptID == receipt.ID && operation.Status == domain.OperationReorged {
				if err := w.reincludeReceiptTx(ctx, tx, input, operation, *item.Replacement); err != nil {
					return result, payment, err
				}
			} else {
				// The replacement receipt may already have been recorded and
				// subsequently reached a higher confirmation status (L2_SAFE
				// or FINALIZED). Accept the retry if it describes the same
				// canonical transaction inclusion, regardless of its
				// confirmation status. Reject requests describing a different
				// inclusion, which must be reconciled using newly verified
				// blockchain evidence.
				replacement := item.Replacement
				if replacement.ID != operation.ID || replacement.PaymentID != payment.ID ||
					!bytes.Equal(replacement.TransactionHash, operation.TransactionHash) ||
					!operation.IsCanonical || operation.ReceiptBlockNumber == nil || replacement.ReceiptBlockNumber == nil ||
					*operation.ReceiptBlockNumber != *replacement.ReceiptBlockNumber ||
					!bytes.Equal(operation.ReceiptBlockHash, replacement.ReceiptBlockHash) ||
					operation.ReceiptSuccess == nil || replacement.ReceiptSuccess == nil || *operation.ReceiptSuccess != *replacement.ReceiptSuccess {
					return result, payment, ErrChainReorgManifest
				}
				current, err := w.operations.GetReceiptByIDTx(ctx, tx, *operation.CurrentReceiptID)
				if err != nil {
					return result, payment, err
				}
				if err := validateReceiptClassification(input, current, false); err != nil {
					return result, payment, err
				}
			}
		}
		return result, payment, nil
	}
	operation, err := w.operations.GetByIDTx(ctx, tx, receipt.OperationID)
	if err != nil {
		return result, payment, err
	}
	if operation.CurrentReceiptID == nil || *operation.CurrentReceiptID != receipt.ID || !operation.IsCanonical {
		return result, payment, ErrChainReorgManifest
	}
	if err := validateReceiptClassification(input, receipt, item.Outcome != ReceiptUnchanged); err != nil {
		return result, payment, err
	}
	if item.Outcome == ReceiptUnchanged {
		result.Retained = true
		return result, payment, nil
	}
	policy, err := domain.FinancialRecoveryPolicy(payment, operation)
	if err != nil {
		return result, payment, err
	}
	// Use the latest recorded observation time as a floor for the audit.
	at := time.Now().UTC().Truncate(time.Microsecond)
	if at.Before(receipt.IncludedAt) {
		at = receipt.IncludedAt
	}
	if receipt.SafeAt != nil && at.Before(*receipt.SafeAt) {
		at = *receipt.SafeAt
	}
	after := operation
	after.Status = domain.OperationReorged
	after.IsCanonical = false
	after.ReorgDetectedAt = &at
	after, err = w.operations.AdvanceReconciliationTx(ctx, tx, operation, after)
	if err != nil {
		return result, payment, err
	}
	hold, err := w.holds.GetActiveByPaymentIDTx(ctx, tx, payment.ID)
	if err != nil {
		return result, payment, err
	}
	if policy.EventType != "" && hold == nil {
		holdID, err := newFinancialUUID(ctx, tx)
		if err != nil {
			return result, payment, err
		}
		evidence, err := json.Marshal(map[string]string{"receiptId": receipt.ID, "source": "chain-recovery"})
		if err != nil {
			return result, payment, err
		}
		created, err := w.holds.CreateActiveTx(ctx, tx, domain.PaymentHold{
			ID: holdID, PaymentID: payment.ID, Status: domain.HoldActive,
			ReasonCode: policy.HoldReason, ReasonDetail: input.Reason, Evidence: evidence,
		})
		if err != nil {
			return result, payment, err
		}
		hold = &created
	}
	if hold != nil {
		result.HoldID = hold.ID
		// Every newly attached incident invalidates an older resolution
		// snapshot, even if it does not produce a suspension event.
		payment, err = w.payments.BumpFinancialRevisionTx(ctx, tx, payment)
		if err != nil {
			return result, payment, err
		}
	}
	if policy.EventType != "" {
		terms, err := w.escrows.GetByPaymentIDTx(ctx, tx, payment.ID)
		if err != nil {
			return result, payment, err
		}
		result.EventID, err = newFinancialUUID(ctx, tx)
		if err != nil {
			return result, payment, err
		}
		result.PaymentRevision = payment.Revision
		result.EventJSON, err = (events.PaymentEventFactory{}).Build(policy.EventType, result.EventID, payment, terms, after, hold, time.Now())
		if err != nil {
			return result, payment, err
		}
		if err := w.enqueue(ctx, w.river, tx, result.EventJSON); err != nil {
			return result, payment, err
		}
	}
	if err := insertRecoveryTx(ctx, tx, payment.ID, input.Reason, result); err != nil {
		return result, payment, err
	}
	if item.Outcome == ReceiptReincluded {
		if err := w.reincludeReceiptTx(ctx, tx, input, after, *item.Replacement); err != nil {
			return result, payment, err
		}
	}
	return result, payment, nil
}

// reincludeReceiptTx records a verified different inclusion of the same
// transaction. Identity and historical data are retained from the DB.
func (w *FinancialWorkflow) reincludeReceiptTx(ctx context.Context, tx bun.Tx, input ChainReorgBatchInput, after, replacement domain.PaymentOperation) error {
	if replacement.ID != after.ID || replacement.PaymentID != after.PaymentID ||
		!bytes.Equal(replacement.TransactionHash, after.TransactionHash) ||
		replacement.ReceiptBlockNumber == nil || replacement.ReceiptSuccess == nil || replacement.L2IncludedAt == nil ||
		replacement.L2IncludedAt.IsZero() || len(replacement.ReceiptBlockHash) != domain.EthereumHashSize || after.ReorgDetectedAt == nil {
		return ErrChainReorgManifest
	}
	next := after
	next.Status = domain.OperationL2Included
	next.IsCanonical = true
	next.ReceiptBlockNumber = replacement.ReceiptBlockNumber
	next.ReceiptBlockHash = replacement.ReceiptBlockHash
	next.ReceiptSuccess = replacement.ReceiptSuccess
	next.L2IncludedAt = replacement.L2IncludedAt
	next.L2SafeAt = nil
	next.ReorgDetectedAt = nil
	// These are local lifecycle observation timestamps, not block timestamps.
	// The new episode cannot be recorded before its predecessor was invalidated.
	if next.L2IncludedAt.Before(*after.ReorgDetectedAt) {
		next.L2IncludedAt = after.ReorgDetectedAt
	}
	if err := validateReceiptClassification(input, domain.ReceiptObservation{BlockNumber: *next.ReceiptBlockNumber, BlockHash: next.ReceiptBlockHash}, false); err != nil {
		return err
	}
	_, err := w.operations.AdvanceReconciliationTx(ctx, tx, after, next)
	return err
}

func newFinancialUUID(ctx context.Context, tx bun.Tx) (string, error) {
	var id string
	err := tx.QueryRowContext(ctx, "SELECT gen_random_uuid()::text").Scan(&id)
	return id, err
}

func insertRecoveryTx(ctx context.Context, tx bun.Tx, paymentID, reason string, recovery ChainReorgRecovery) error {
	var revision, body any
	if recovery.EventID != "" {
		revision = recovery.PaymentRevision
		body = recovery.EventJSON
	}
	_, err := tx.ExecContext(ctx, `
		INSERT INTO public.payment_receipt_recoveries
			(receipt_id,payment_id,hold_id,reason,event_id,payment_revision,event_json)
		VALUES (?::uuid,?::uuid,NULLIF(?, '')::uuid,?,NULLIF(?, '')::uuid,?,?)`,
		recovery.ReceiptID, paymentID, recovery.HoldID, reason,
		recovery.EventID, revision, body)
	return err
}

func readRecoveryTx(ctx context.Context, tx bun.Tx, receiptID, paymentID string) (ChainReorgRecovery, error) {
	result := ChainReorgRecovery{ReceiptID: receiptID, AlreadyApplied: true}
	err := tx.QueryRowContext(ctx, `
		SELECT COALESCE(hold_id::text,''), COALESCE(event_id::text,''),
			COALESCE(payment_revision,0), event_json
		FROM public.payment_receipt_recoveries
		WHERE receipt_id = ?::uuid AND payment_id = ?::uuid`, receiptID, paymentID,
	).Scan(&result.HoldID, &result.EventID, &result.PaymentRevision, &result.EventJSON)
	if errors.Is(err, sql.ErrNoRows) {
		return ChainReorgRecovery{}, fmt.Errorf("%w: missing recovery audit", ErrChainReorgManifest)
	}
	return result, err
}
