package repository

import (
	"encoding/json"
	"time"

	"github.com/dyssos29/food-delivery-platform/services/payment-service/internal/domain"
	"github.com/uptrace/bun"
)

type paymentSagaStateRecord struct {
	bun.BaseModel `bun:"table:payment_saga_state,alias:s"`

	PaymentID           string     `bun:"payment_id,pk,type:uuid"`
	RestaurantDecision  string     `bun:"restaurant_decision"`
	DecisionEventID     *string    `bun:"decision_event_id,type:uuid"`
	DecisionOccurredAt  *time.Time `bun:"decision_occurred_at"`
	DeliveryID          *string    `bun:"delivery_id,type:uuid"`
	DeliveryEventID     *string    `bun:"delivery_event_id,type:uuid"`
	DeliveryCompletedAt *time.Time `bun:"delivery_completed_at"`
	DeliveryProducer    *string    `bun:"delivery_producer"`
	CreatedAt           time.Time  `bun:"created_at"`
	UpdatedAt           time.Time  `bun:"updated_at"`
}

func (r paymentSagaStateRecord) toDomain() (domain.PaymentSagaState, error) {
	state := domain.PaymentSagaState{
		PaymentID:           r.PaymentID,
		RestaurantDecision:  domain.RestaurantDecision(r.RestaurantDecision),
		DecisionEventID:     r.DecisionEventID,
		DecisionOccurredAt:  r.DecisionOccurredAt,
		DeliveryID:          r.DeliveryID,
		DeliveryEventID:     r.DeliveryEventID,
		DeliveryCompletedAt: r.DeliveryCompletedAt,
		DeliveryProducer:    r.DeliveryProducer,
		CreatedAt:           r.CreatedAt,
		UpdatedAt:           r.UpdatedAt,
	}

	return state, state.Validate()
}

type paymentSagaConflictRecord struct {
	bun.BaseModel `bun:"table:payment_saga_conflicts,alias:c"`

	ID           string          `bun:"id,pk,type:uuid"`
	PaymentID    string          `bun:"payment_id,type:uuid"`
	EventID      string          `bun:"event_id,type:uuid"`
	EventType    string          `bun:"event_type"`
	ReasonCode   string          `bun:"reason_code"`
	ReasonDetail string          `bun:"reason_detail"`
	Evidence     json.RawMessage `bun:"evidence,type:jsonb"`
	DetectedAt   time.Time       `bun:"detected_at"`
	ResolvedAt   *time.Time      `bun:"resolved_at"`
}

func (r paymentSagaConflictRecord) toDomain() (domain.PaymentSagaConflict, error) {
	conflict := domain.PaymentSagaConflict{
		ID:           r.ID,
		PaymentID:    r.PaymentID,
		EventID:      r.EventID,
		EventType:    r.EventType,
		ReasonCode:   domain.SagaConflictReason(r.ReasonCode),
		ReasonDetail: r.ReasonDetail,
		Evidence:     r.Evidence,
		DetectedAt:   r.DetectedAt,
		ResolvedAt:   r.ResolvedAt,
	}

	return conflict, conflict.Validate()
}
