package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/dyssos29/food-delivery-platform/services/payment-service/internal/domain"
	"github.com/uptrace/bun"
)

var ErrPaymentSagaStateNotFound = errors.New("Payment Saga state not found")

type PaymentSagaRepository struct {
	payments *PaymentRepository
}

func NewPaymentSagaRepository() *PaymentSagaRepository {
	return &PaymentSagaRepository{
		payments: NewPaymentRepository(),
	}
}

func (r *PaymentSagaRepository) GetByPaymentIDTx(
	ctx context.Context,
	tx bun.Tx,
	paymentID string,
) (domain.PaymentSagaState, error) {
	if tx.Tx == nil {
		return domain.PaymentSagaState{}, ErrPaymentTxRequired
	}

	record := new(paymentSagaStateRecord)

	err := tx.NewSelect().
		Model(record).
		ModelTableExpr("public.payment_saga_state AS s").
		Where("s.payment_id = ?::uuid", paymentID).
		Scan(ctx)

	if errors.Is(err, sql.ErrNoRows) {
		return domain.PaymentSagaState{}, ErrPaymentSagaStateNotFound
	}

	if err != nil {
		return domain.PaymentSagaState{}, fmt.Errorf("read Payment Saga state: %w", err)
	}

	return record.toDomain()
}

// HasUnresolvedConflictsTx must be evaluated under the parent Payment lock
// when used to authorize financial operations.
func (r *PaymentSagaRepository) HasUnresolvedConflictsTx(
	ctx context.Context,
	tx bun.Tx,
	paymentID string,
) (bool, error) {
	if tx.Tx == nil {
		return false, ErrPaymentTxRequired
	}

	return tx.NewSelect().
		Model((*paymentSagaConflictRecord)(nil)).
		ModelTableExpr("public.payment_saga_conflicts AS c").
		Where("c.payment_id = ?::uuid", paymentID).
		Where("c.resolved_at IS NULL").
		Exists(ctx)
}

// ReadAuthorizationEvidenceTx locks the same parent Payment row as the
// existing financial workflows. Keep the transaction open until the
// authorization decision and any resulting business changes are committed.
func (r *PaymentSagaRepository) ReadAuthorizationEvidenceTx(
	ctx context.Context,
	tx bun.Tx,
	paymentID string,
) (domain.PaymentSagaState, bool, error) {
	if _, err := r.payments.LockByIDTx(ctx, tx, paymentID); err != nil {
		return domain.PaymentSagaState{}, false, err
	}

	state, err := r.GetByPaymentIDTx(ctx, tx, paymentID)
	if err != nil {
		return domain.PaymentSagaState{}, false, err
	}

	hasConflict, err := r.HasUnresolvedConflictsTx(ctx, tx, paymentID)
	return state, hasConflict, err
}

type PersistedSagaObservation struct {
	State    domain.PaymentSagaState
	Changed  bool
	Conflict *domain.PaymentSagaConflict
}

// ApplyObservationTx commits neither the processed-message marker nor this
// update itself. The caller owns the transaction and must roll it back if
// any error occurs, or commit all business effects before acknowledging.
func (r *PaymentSagaRepository) ApplyObservationTx(
	ctx context.Context,
	tx bun.Tx,
	paymentID string,
	observation domain.SagaObservation,
) (PersistedSagaObservation, error) {
	if err := observation.Validate(); err != nil {
		return PersistedSagaObservation{}, err
	}

	payment, err := r.payments.LockByIDTx(ctx, tx, paymentID)
	if err != nil {
		return PersistedSagaObservation{}, err
	}

	if !strings.EqualFold(payment.OrderID, observation.OrderID) {
		return PersistedSagaObservation{}, fmt.Errorf(
			"%w: observation references another order",
			domain.ErrInvalidSagaObservation,
		)
	}

	before, err := r.GetByPaymentIDTx(ctx, tx, payment.ID)
	if err != nil {
		return PersistedSagaObservation{}, err
	}

	// A replay of an already-audited conflict returns the original record.
	existing, err := r.findConflictTx(ctx, tx, payment.ID, observation.EventID)
	if err != nil {
		return PersistedSagaObservation{}, err
	}
	if existing != nil {
		return PersistedSagaObservation{
			State:    before,
			Conflict: existing,
		}, nil
	}

	observationResult, err := before.ApplyObservation(observation)
	if err != nil {
		return PersistedSagaObservation{}, err
	}

	after := observationResult.State

	if observationResult.Changed {
		_, err = tx.NewUpdate().
			Model((*paymentSagaStateRecord)(nil)).
			ModelTableExpr("public.payment_saga_state AS s").
			Set("restaurant_decision = ?", string(after.RestaurantDecision)).
			Set("decision_event_id = ?::uuid", after.DecisionEventID).
			Set("decision_occurred_at = ?", after.DecisionOccurredAt).
			Set("delivery_id = ?::uuid", after.DeliveryID).
			Set("delivery_event_id = ?::uuid", after.DeliveryEventID).
			Set("delivery_completed_at = ?", after.DeliveryCompletedAt).
			Set("delivery_producer = ?", after.DeliveryProducer).
			Set("updated_at = GREATEST(clock_timestamp(), updated_at)").
			Where("s.payment_id = ?::uuid", after.PaymentID).
			Exec(ctx)
		if err != nil {
			return PersistedSagaObservation{}, fmt.Errorf("update Payment Saga state: %w", err)
		}

		after, err = r.GetByPaymentIDTx(ctx, tx, payment.ID)
		if err != nil {
			return PersistedSagaObservation{}, err
		}
	}

	result := PersistedSagaObservation{
		State:   after,
		Changed: observationResult.Changed,
	}

	if observationResult.ConflictReason != "" {
		result.Conflict, err = r.recordConflictTx(
			ctx,
			tx,
			before,
			observation,
			observationResult.ConflictReason,
		)
		if err != nil {
			return PersistedSagaObservation{}, err
		}
	}

	return result, nil
}

func (r *PaymentSagaRepository) findConflictTx(
	ctx context.Context,
	tx bun.Tx,
	paymentID string,
	eventID string,
) (*domain.PaymentSagaConflict, error) {
	record := new(paymentSagaConflictRecord)
	err := tx.NewSelect().
		Model(record).
		ModelTableExpr("public.payment_saga_conflicts AS c").
		Where("c.payment_id = ?::uuid", paymentID).
		Where("c.event_id = ?::uuid", eventID).
		Scan(ctx)

	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read Saga conflict: %w", err)
	}

	conflict, err := record.toDomain()
	return &conflict, err
}

func (r *PaymentSagaRepository) recordConflictTx(
	ctx context.Context,
	tx bun.Tx,
	before domain.PaymentSagaState,
	observation domain.SagaObservation,
	reason domain.SagaConflictReason,
) (*domain.PaymentSagaConflict, error) {
	evidence, err := json.Marshal(struct {
		Previous domain.PaymentSagaState `json:"previousState"`
		Incoming domain.SagaObservation  `json:"incomingObservation"`
	}{
		Previous: before,
		Incoming: observation,
	})
	if err != nil {
		return nil, err
	}

	record := paymentSagaConflictRecord{
		PaymentID:    before.PaymentID,
		EventID:      observation.EventID,
		EventType:    observation.EventType,
		ReasonCode:   string(reason),
		ReasonDetail: reason.Detail(),
		Evidence:     evidence,
	}

	_, err = tx.NewInsert().
		Model(&record).
		ModelTableExpr("public.payment_saga_conflicts").
		Column(
			"payment_id",
			"event_id",
			"event_type",
			"reason_code",
			"reason_detail",
			"evidence",
		).
		On("CONFLICT (payment_id, event_id) DO NOTHING").
		Returning("NULL").
		Exec(ctx)

	if err != nil {
		return nil, fmt.Errorf("record Saga conflict: %w", err)
	}

	recorded, err := r.findConflictTx(
		ctx,
		tx,
		before.PaymentID,
		observation.EventID,
	)
	if err == nil && recorded == nil {
		return nil, errors.New("Saga conflict was not recorded")
	}

	return recorded, err
}
