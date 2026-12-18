package workflow

import (
	"context"
	"encoding/json"
	"reflect"
	"sort"
	"strings"
	"time"

	"github.com/dyssos29/food-delivery-platform/services/payment-service/internal/domain"
	"github.com/dyssos29/food-delivery-platform/services/payment-service/internal/messaging/events"
	"github.com/dyssos29/food-delivery-platform/services/payment-service/internal/messaging/publisher"
	"github.com/dyssos29/food-delivery-platform/services/payment-service/internal/persistence/repository"
	"github.com/uptrace/bun"
)

// RecoveryResolution binds an external investigation to the exact Payment
// revision, active hold, outstanding receipts and current funding observation.
// Before requesting resolution, the monitor or authorized operator must
// independently investigate and verify sufficient evidence to resolve every
// outstanding incident, including the original reason for the active hold.
type RecoveryResolution struct {
	PaymentID                string
	HoldID                   string
	ExpectedPaymentRevision  int64
	ReceiptIDs               []string
	ExpectedOperations       []domain.PaymentOperation
	ExpectedFundingReceiptID string
	Note                     string
	Evidence                 json.RawMessage
}

func (w *FinancialWorkflow) ResolveRecoveryHold(
	ctx context.Context,
	input RecoveryResolution,
) (domain.Payment, error) {
	if w == nil || w.db == nil {
		return domain.Payment{}, ErrFinancialWorkflowConfiguration
	}

	var payment domain.Payment

	err := w.db.RunInTx(
		ctx,
		nil,
		func(ctx context.Context, tx bun.Tx) error {
			var err error

			payment, err = w.ResolveRecoveryHoldTx(
				ctx,
				tx,
				input,
			)

			return err
		},
	)

	if err != nil {
		return domain.Payment{}, err
	}

	return payment, nil
}

// ResolveRecoveryHoldTx resolves all verified outstanding incidents and the
// hold atomically. Funding restoration (including a new safe notification when
// appropriate) is part of the same transaction, not a second RPC or job.
// Terminal recovery resolution does not assert refund/settlement completion.
// The caller must roll back on every error.
func (w *FinancialWorkflow) ResolveRecoveryHoldTx(
	ctx context.Context,
	tx bun.Tx,
	input RecoveryResolution,
) (domain.Payment, error) {
	if w == nil || w.river == nil || w.enqueue == nil {
		return domain.Payment{}, ErrFinancialWorkflowConfiguration
	}
	if tx.Tx == nil {
		return domain.Payment{}, repository.ErrPaymentTxRequired
	}

	var evidence map[string]any

	if !recoveryUUID.MatchString(input.PaymentID) ||
		!recoveryUUID.MatchString(input.HoldID) ||
		!recoveryUUID.MatchString(input.ExpectedFundingReceiptID) ||
		strings.TrimSpace(input.Note) == "" ||
		len(input.ReceiptIDs) == 0 ||
		json.Unmarshal(input.Evidence, &evidence) != nil ||
		len(evidence) == 0 {
		return domain.Payment{}, repository.ErrPaymentHoldConflict
	}

	payment, err := w.payments.LockByIDTx(ctx, tx, input.PaymentID)
	if err != nil {
		return domain.Payment{}, err
	}

	if payment.Revision != input.ExpectedPaymentRevision {
		return domain.Payment{}, repository.ErrPaymentConflict
	}

	hold, err := w.holds.GetActiveByPaymentIDTx(ctx, tx, payment.ID)
	if err != nil {
		return domain.Payment{}, err
	}

	if hold == nil || hold.ID != input.HoldID {
		return domain.Payment{}, repository.ErrPaymentHoldConflict
	}

	ids, restoreFunding, err := outstandingRecoveriesTx(ctx, tx, hold.ID)
	if err != nil {
		return domain.Payment{}, err
	}

	provided := append([]string(nil), input.ReceiptIDs...)
	sort.Strings(provided)

	if len(ids) != len(provided) {
		return domain.Payment{}, repository.ErrPaymentHoldConflict
	}

	for i := range ids {
		if ids[i] != provided[i] {
			return domain.Payment{}, repository.ErrPaymentHoldConflict
		}
	}

	// Each affected operation must still match the investigated snapshot.
	// A later re-inclusion or competing attempt is not silently treated as
	// the previously verified incident. The monitor supplies fresh evidence.
	expected := make(
		map[string]domain.PaymentOperation,
		len(input.ExpectedOperations),
	)
	for _, op := range input.ExpectedOperations {
		if _, ok := expected[op.ID]; ok || op.PaymentID != payment.ID {
			return domain.Payment{}, repository.ErrPaymentHoldConflict
		}
		expected[op.ID] = op
	}

	checked := make(map[string]bool)
	for _, id := range ids {
		receipt, err := w.operations.GetReceiptByIDTx(ctx, tx, id)
		if err != nil {
			return domain.Payment{}, err
		}
		if checked[receipt.OperationID] {
			continue
		}
		current, err := w.operations.GetByIDTx(ctx, tx, receipt.OperationID)
		if err != nil {
			return domain.Payment{}, err
		}
		if before, ok := expected[current.ID]; !ok ||
			!reflect.DeepEqual(before, current) {
			return domain.Payment{}, repository.ErrOperationConflict
		}
		checked[current.ID] = true
	}

	if len(checked) != len(expected) {
		return domain.Payment{}, repository.ErrPaymentHoldConflict
	}

	funding, err := w.canonicalOperationTx(
		ctx,
		tx,
		payment.ID,
		domain.OperationFunding,
	)

	if err != nil {
		return domain.Payment{}, err
	}

	fundingVerified := domain.CanRestoreFunding(payment, funding)
	if payment.Status == domain.PaymentFundingPending {
		fundingVerified = domain.AuthorizeFinancialAction(
			domain.ActionMarkFunded,
			domain.FinancialContext{
				Payment:          payment,
				FundingOperation: funding,
			},
		) == nil
	}

	if !fundingVerified ||
		funding == nil ||
		funding.CurrentReceiptID == nil ||
		*funding.CurrentReceiptID != input.ExpectedFundingReceiptID {
		return domain.Payment{}, domain.ErrFinancialActionBlocked
	}

	// Verify the currently persisted receipt identity. The caller verifies
	// external retry safety and every terminal incident before requesting release.
	terms, err := w.escrows.GetByPaymentIDTx(ctx, tx, payment.ID)
	if err != nil {
		return domain.Payment{}, err
	}
	if err := terms.ValidateFrozen(payment); err != nil {
		return domain.Payment{}, err
	}

	for _, id := range ids {
		result, err := tx.ExecContext(
			ctx,
			`
			UPDATE public.payment_receipt_recoveries
			SET resolved_at = clock_timestamp(),
			    resolution_note = ?,
			    resolution_evidence = ?::jsonb
			WHERE receipt_id = ?::uuid
			  AND hold_id = ?::uuid
			  AND resolved_at IS NULL`,
			input.Note,
			string(input.Evidence),
			id,
			hold.ID,
		)
		if err != nil {
			return domain.Payment{}, err
		}
		count, err := result.RowsAffected()
		if err != nil {
			return domain.Payment{}, err
		}
		if count != 1 {
			return domain.Payment{}, repository.ErrPaymentHoldConflict
		}
	}

	if _, err := w.holds.ResolveTx(
		ctx,
		tx,
		*hold,
		input.Note,
		input.Evidence,
	); err != nil {
		return domain.Payment{}, err
	}

	// Advance the revision even for a terminal-only resolution, preventing
	// reuse of the investigated snapshot for a later hold.
	payment, err = w.payments.BumpFinancialRevisionTx(ctx, tx, payment)
	if err != nil {
		return domain.Payment{}, err
	}

	if restoreFunding {
		if err := w.enqueueConfirmationTx(
			ctx,
			tx,
			"payment.escrow-funded",
			payment,
			terms,
			*funding,
		); err != nil {
			return domain.Payment{}, err
		}
		if funding.Status == domain.OperationL2Safe ||
			funding.Status == domain.OperationL1Finalized {
			payment, err = w.payments.BumpFinancialRevisionTx(ctx, tx, payment)
			if err != nil {
				return domain.Payment{}, err
			}
			if err := w.enqueueConfirmationTx(
				ctx,
				tx,
				"payment.escrow-safe",
				payment,
				terms,
				*funding,
			); err != nil {
				return domain.Payment{}, err
			}
		}
	}

	return payment, nil
}

// outstandingRecoveriesTx returns sorted unresolved incident identities.
// Original funding suspension is read from the immutable serialized event.
func outstandingRecoveriesTx(
	ctx context.Context,
	tx bun.Tx,
	holdID string,
) ([]string, bool, error) {
	rows, err := tx.QueryContext(
		ctx,
		`
		SELECT receipt_id::text, event_json
		FROM public.payment_receipt_recoveries
		WHERE hold_id = ?::uuid
		  AND resolved_at IS NULL
		ORDER BY receipt_id`,
		holdID,
	)

	if err != nil {
		return nil, false, err
	}
	defer rows.Close()

	var ids []string
	var restoreFunding bool

	for rows.Next() {
		var id string
		var body []byte
		if err := rows.Scan(&id, &body); err != nil {
			return nil, false, err
		}
		ids = append(ids, id)
		if len(body) != 0 {
			event, err := publisher.PreparePaymentEvent(body)
			if err != nil {
				return nil, false, err
			}
			if event.EventType == "payment.funding-suspended" {
				restoreFunding = true
			}
		}
	}

	return ids, restoreFunding, rows.Err()
}

func (w *FinancialWorkflow) enqueueConfirmationTx(
	ctx context.Context,
	tx bun.Tx,
	eventType string,
	payment domain.Payment,
	terms domain.EscrowTerms,
	operation domain.PaymentOperation,
) error {
	id, err := newFinancialUUID(ctx, tx)
	if err != nil {
		return err
	}

	body, err := (events.PaymentEventFactory{}).Build(
		eventType,
		id,
		payment,
		terms,
		operation,
		nil,
		time.Now(),
	)

	if err != nil {
		return err
	}

	return w.enqueue(ctx, w.river, tx, body)
}

// PromoteFundingSafeTx couples the inclusion -> safe transition to its event.
// The monitor marks funding at inclusion first. A hold blocks publication;
// it may record confirmation separately and restore it during hold resolution.
// The expected operation snapshot prevents duplicate safe promotion.
func (w *FinancialWorkflow) PromoteFundingSafeTx(
	ctx context.Context,
	tx bun.Tx,
	before domain.PaymentOperation,
	safeAt time.Time,
) (domain.Payment, error) {
	if w == nil || w.river == nil || w.enqueue == nil {
		return domain.Payment{}, ErrFinancialWorkflowConfiguration
	}
	if tx.Tx == nil {
		return domain.Payment{}, repository.ErrPaymentTxRequired
	}

	payment, err := w.payments.LockByIDTx(ctx, tx, before.PaymentID)
	if err != nil {
		return domain.Payment{}, err
	}

	if before.Status != domain.OperationL2Included ||
		!domain.CanRestoreFunding(payment, &before) {
		return domain.Payment{}, domain.ErrFinancialActionBlocked
	}

	hold, err := w.holds.GetActiveByPaymentIDTx(ctx, tx, payment.ID)
	if err != nil {
		return domain.Payment{}, err
	}

	if hold != nil {
		return domain.Payment{}, domain.ErrFinancialActionBlocked
	}

	terms, err := w.escrows.GetByPaymentIDTx(ctx, tx, payment.ID)
	if err != nil {
		return domain.Payment{}, err
	}

	after := before
	after.Status = domain.OperationL2Safe
	after.L2SafeAt = &safeAt

	after, err = w.operations.AdvanceTx(ctx, tx, before, after)
	if err != nil {
		return domain.Payment{}, err
	}

	payment, err = w.payments.BumpFinancialRevisionTx(ctx, tx, payment)
	if err != nil {
		return domain.Payment{}, err
	}

	if err := w.enqueueConfirmationTx(
		ctx,
		tx,
		"payment.escrow-safe",
		payment,
		terms,
		after,
	); err != nil {
		return domain.Payment{}, err
	}

	return payment, nil
}
