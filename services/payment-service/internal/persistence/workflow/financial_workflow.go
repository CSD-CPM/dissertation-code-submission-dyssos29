package workflow

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/dyssos29/food-delivery-platform/services/payment-service/internal/domain"
	"github.com/dyssos29/food-delivery-platform/services/payment-service/internal/messaging/events"
	"github.com/dyssos29/food-delivery-platform/services/payment-service/internal/messaging/publisher"
	"github.com/dyssos29/food-delivery-platform/services/payment-service/internal/persistence/database"
	"github.com/dyssos29/food-delivery-platform/services/payment-service/internal/persistence/repository"
	"github.com/riverqueue/river"
	"github.com/uptrace/bun"
)

var (
	ErrFinancialWorkflowConfiguration = errors.New(
		"financial workflow is not configured",
	)
	ErrFinancialWorkflowEvent = errors.New(
		"invalid financial workflow event",
	)
	ErrAmbiguousFinancialEvidence = errors.New(
		"ambiguous financial operation evidence",
	)
)

// FinancialWorkflow coordinates persisted financial state
// and River outbox insertion.
//
// It does not:
//   - Verify Ethereum RPC receipts.
//   - Submit blockchain transactions.
//   - Accept untrusted order/delivery status flags.
//   - Publish RabbitMQ messages synchronously.
//
// Its operations are intended for trusted internal callers.
type FinancialWorkflow struct {
	db         *bun.DB
	river      *river.Client[*sql.Tx]
	payments   *repository.PaymentRepository
	holds      *repository.PaymentHoldRepository
	escrows    *repository.EscrowTermsRepository
	operations *repository.PaymentOperationRepository
	enqueue    func(
		context.Context,
		*river.Client[*sql.Tx],
		bun.Tx,
		[]byte,
	) error
}

func NewFinancialWorkflow(
	db *bun.DB,
	riverClient *river.Client[*sql.Tx],
) (*FinancialWorkflow, error) {
	if db == nil || riverClient == nil {
		return nil, ErrFinancialWorkflowConfiguration
	}

	return &FinancialWorkflow{
		db:         db,
		river:      riverClient,
		payments:   repository.NewPaymentRepository(),
		holds:      repository.NewPaymentHoldRepository(),
		escrows:    repository.NewEscrowTermsRepository(),
		operations: repository.NewPaymentOperationRepository(),
		enqueue:    database.EnqueuePaymentEventBunTx,
	}, nil
}

// Apply commits a verified, already-persisted financial
// confirmation and its publication intent atomically.
//
// The supplied event identifies the requested publication. Its type and
// aggregate identity are checked, but its payload is never published.
// The factory constructs the complete event from persisted state.
func (w *FinancialWorkflow) Apply(
	ctx context.Context,
	paymentID string,
	action domain.FinancialAction,
	eventJSON []byte,
) (domain.Payment, error) {
	if w == nil || w.db == nil || w.river == nil {
		return domain.Payment{},
			ErrFinancialWorkflowConfiguration
	}

	var updated domain.Payment

	err := w.db.RunInTx(
		ctx, nil,
		func(ctx context.Context, tx bun.Tx) error {
			var err error

			updated, err = w.ApplyTx(
				ctx, tx, paymentID, action, eventJSON,
			)
			return err
		},
	)

	if err != nil {
		return domain.Payment{}, err
	}

	return updated, nil
}

// ApplyTx performs the same operation within an
// EXISTING caller-owned Bun transaction.
//
// This is necessary when a blockchain monitor must
// atomically persist receipt observations, Payment
// changes, scanner checkpoints and River jobs.
//
// If this returns an error, the caller must roll back
// the enclosing transaction or a suitable savepoint.
func (w *FinancialWorkflow) ApplyTx(
	ctx context.Context,
	tx bun.Tx,
	paymentID string,
	action domain.FinancialAction,
	eventJSON []byte,
) (domain.Payment, error) {
	if w == nil || w.river == nil {
		return domain.Payment{}, ErrFinancialWorkflowConfiguration
	}
	if tx.Tx == nil {
		return domain.Payment{}, repository.ErrPaymentTxRequired
	}

	expectedType, nextStatus, eventType, err :=
		financialTransitionSpec(action)
	if err != nil {
		return domain.Payment{}, err
	}

	// 1. Lock parent Payment FIRST.
	payment, err := w.payments.LockByIDTx(
		ctx, tx, paymentID,
	)
	if err != nil {
		return domain.Payment{}, err
	}

	// 2. Require the existing immutable escrow terms.
	terms, err := w.escrows.GetByPaymentIDTx(
		ctx, tx, payment.ID,
	)
	if err != nil {
		return domain.Payment{}, err
	}

	if err := terms.ValidateFrozen(payment); err != nil {
		return domain.Payment{},
			fmt.Errorf("invalid frozen escrow configuration: %w", err)
	}

	// 3. Check holds while the Payment lock is owned.
	active, err := w.holds.GetActiveByPaymentIDTx(
		ctx, tx, payment.ID,
	)
	if err != nil {
		return domain.Payment{}, err
	}

	// 4. Read the one canonical operation of the type
	// required for this financial action.
	operation, err := w.canonicalOperationTx(
		ctx, tx, payment.ID, expectedType,
	)
	if err != nil {
		return domain.Payment{}, err
	}

	financial := domain.FinancialContext{
		Payment:       payment,
		HasActiveHold: active != nil,
	}

	switch expectedType {
	case domain.OperationFunding:
		financial.FundingOperation = operation
	case domain.OperationRefund:
		financial.RefundOperation = operation
	case domain.OperationSettlement:
		financial.SettlementOperation = operation
	}

	// 5. Evaluate the existing domain financial rules.
	if err := domain.AuthorizeFinancialAction(
		action, financial,
	); err != nil {
		return domain.Payment{}, err
	}

	// 6. Check the publication identity before writing.
	if err := validateFinancialEvent(
		eventJSON, eventType, payment,
	); err != nil {
		return domain.Payment{}, err
	}

	// 7. Perform the revision-checked lifecycle update.
	updated, err := w.payments.UpdateStatusTx(
		ctx, tx, payment, nextStatus,
	)
	if err != nil {
		return domain.Payment{}, err
	}

	// 8. Construct the actual event from the updated Payment and frozen evidence.
	intent, err := publisher.PreparePaymentEvent(eventJSON)
	if err != nil {
		return domain.Payment{}, err
	}
	body, err := (events.PaymentEventFactory{}).Build(
		eventType, intent.EventID, updated, terms, *operation, nil, time.Now(),
	)
	if err != nil {
		return domain.Payment{}, err
	}

	// 9. Persist publication intent in the SAME
	// PostgreSQL transaction.
	if w.enqueue == nil {
		return domain.Payment{},
			ErrFinancialWorkflowConfiguration
	}

	if err := w.enqueue(
		ctx, w.river, tx, body,
	); err != nil {
		return domain.Payment{},
			fmt.Errorf("enqueue financial event: %w", err)
	}

	return updated, nil
}

func financialTransitionSpec(
	action domain.FinancialAction,
) (
	domain.OperationType,
	domain.PaymentStatus,
	string,
	error,
) {
	switch action {
	case domain.ActionMarkFunded:
		return domain.OperationFunding,
			domain.PaymentFunded,
			"payment.escrow-funded", nil

	case domain.ActionCompleteRefund:
		return domain.OperationRefund,
			domain.PaymentRefunded,
			"payment.refunded", nil

	case domain.ActionCompleteSettlement:
		return domain.OperationSettlement,
			domain.PaymentSettled,
			"payment.settled", nil

	default:
		return "", "", "",
			fmt.Errorf(
				"%w: unsupported action %s",
				domain.ErrFinancialActionBlocked,
				action,
			)
	}
}

// canonicalOperationTx selects persisted canonical
// successful operation evidence while holding the Payment lock.
//
// The explicit limit and count reject contradictory
// evidence instead of selecting an arbitrary row.
//
// PostgreSQL's partial unique index independently
// enforces at most one currently canonical
// successful attempt per Payment and operation type.
func (w *FinancialWorkflow) canonicalOperationTx(
	ctx context.Context,
	tx bun.Tx,
	paymentID string,
	operationType domain.OperationType,
) (*domain.PaymentOperation, error) {
	rows, err := tx.QueryContext(ctx, `
		SELECT id::text
		FROM public.payment_operations
		WHERE payment_id = ?::uuid
			AND operation_type = ?
			AND is_canonical = TRUE
			AND receipt_success IS TRUE
		ORDER BY id
		LIMIT 2`,
		paymentID, string(operationType),
	)
	if err != nil {
		return nil, fmt.Errorf(
			"select canonical financial attempt: %w", err,
		)
	}

	var ids []string

	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close()
			return nil, err
		}
		ids = append(ids, id)
	}

	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, err
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}

	if len(ids) == 0 {
		return nil, nil
	}
	if len(ids) != 1 {
		return nil, ErrAmbiguousFinancialEvidence
	}

	operation, err := w.operations.GetByIDTx(
		ctx, tx, ids[0],
	)
	if err != nil {
		return nil, err
	}

	return &operation, nil
}

// validateFinancialEvent checks essential agreement
// between an application-supplied event and the locked
// Payment. The supplied bytes are not the published event; the
// factory builds that event using the authoritative revision.
func validateFinancialEvent(
	data []byte,
	expectedType string,
	payment domain.Payment,
) error {
	args, err := publisher.PreparePaymentEvent(data)
	if err != nil {
		return fmt.Errorf("%w: %w",
			ErrFinancialWorkflowEvent, err)
	}

	if args.EventType != expectedType {
		return fmt.Errorf(
			"%w: expected %s, received %s",
			ErrFinancialWorkflowEvent,
			expectedType,
			args.EventType,
		)
	}

	var envelope struct {
		AggregateID string `json:"aggregateId"`
		Payload     struct {
			PaymentID string `json:"paymentId"`
			OrderID   string `json:"orderId"`
		} `json:"payload"`
	}

	if err := json.Unmarshal(data, &envelope); err != nil {
		return fmt.Errorf("%w: %w",
			ErrFinancialWorkflowEvent, err)
	}

	if envelope.AggregateID != payment.ID ||
		envelope.Payload.PaymentID != payment.ID ||
		envelope.Payload.OrderID != payment.OrderID {
		return fmt.Errorf(
			"%w: Payment or Order identity mismatch",
			ErrFinancialWorkflowEvent,
		)
	}

	return nil
}
