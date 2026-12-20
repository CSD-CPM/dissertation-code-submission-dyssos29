package domain

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
)

var (
	ErrInvalidSagaState       = errors.New("invalid Payment Saga state")
	ErrInvalidSagaObservation = errors.New("invalid Saga observation")
	sagaUUIDPattern           = regexp.MustCompile(`(?i)^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
)

type RestaurantDecision string

const (
	RestaurantUndecided RestaurantDecision = "UNDECIDED"
	RestaurantAccepted  RestaurantDecision = "ACCEPTED"
	RestaurantRejected  RestaurantDecision = "REJECTED"
)

// PaymentSagaState contains the business facts received from other services,
// not the financial status or blockchain confirmation of this Payment.
type PaymentSagaState struct {
	PaymentID           string
	RestaurantDecision  RestaurantDecision
	DecisionEventID     *string
	DecisionOccurredAt  *time.Time
	DeliveryID          *string
	DeliveryEventID     *string
	DeliveryCompletedAt *time.Time
	DeliveryProducer    *string
	CreatedAt           time.Time
	UpdatedAt           time.Time
}

func (s PaymentSagaState) Validate() error {
	if !sagaUUIDPattern.MatchString(s.PaymentID) {
		return fmt.Errorf("%w: invalid Payment ID", ErrInvalidSagaState)
	}

	switch s.RestaurantDecision {
	case RestaurantUndecided:
		if s.DecisionEventID != nil || s.DecisionOccurredAt != nil {
			return fmt.Errorf("%w: undecided order has decision evidence", ErrInvalidSagaState)
		}
	case RestaurantAccepted, RestaurantRejected:
		if s.DecisionEventID == nil || !sagaUUIDPattern.MatchString(*s.DecisionEventID) ||
			s.DecisionOccurredAt == nil || s.DecisionOccurredAt.IsZero() {
			return fmt.Errorf("%w: missing decision evidence", ErrInvalidSagaState)
		}
	default:
		return fmt.Errorf("%w: unknown restaurant decision", ErrInvalidSagaState)
	}

	if s.DeliveryID == nil {
		if s.DeliveryEventID != nil || s.DeliveryCompletedAt != nil || s.DeliveryProducer != nil {
			return fmt.Errorf("%w: incomplete delivery evidence", ErrInvalidSagaState)
		}
	} else if !sagaUUIDPattern.MatchString(*s.DeliveryID) ||
		s.DeliveryEventID == nil || !sagaUUIDPattern.MatchString(*s.DeliveryEventID) ||
		s.DeliveryCompletedAt == nil || s.DeliveryCompletedAt.IsZero() ||
		s.DeliveryProducer == nil || !validDeliveryProducer(*s.DeliveryProducer) {
		return fmt.Errorf("%w: invalid delivery evidence", ErrInvalidSagaState)
	}

	if s.UpdatedAt.Before(s.CreatedAt) {
		return fmt.Errorf("%w: invalid timestamps", ErrInvalidSagaState)
	}

	return nil
}

// HasDeliveryCompletion reports whether a completion event was recorded.
// Authorization must separately verify the decision and unresolved conflicts.
func (s PaymentSagaState) HasDeliveryCompletion() bool {
	return s.DeliveryID != nil
}

// RequiredOperation derives the business requirement from the recorded facts.
// It does not authorize submission or consider existing attempts, holds,
// unresolved conflicts or the current confirmation level.
func (s PaymentSagaState) RequiredOperation() (OperationType, bool) {
	switch s.RestaurantDecision {
	case RestaurantAccepted:
		if s.HasDeliveryCompletion() {
			return OperationSettlement, true
		}
	case RestaurantRejected:
		if !s.HasDeliveryCompletion() {
			return OperationRefund, true
		}
	}

	return "", false
}

// SagaObservation represents a validated incoming business event. The
// messaging layer must additionally authenticate the publisher and validate
// the complete versioned envelope before calling the persistence workflow.
type SagaObservation struct {
	EventID    string
	EventType  string
	OrderID    string
	OccurredAt time.Time
	Producer   string
	DeliveryID *string
}

const (
	SagaOrderAccepted     = "order.accepted"
	SagaOrderRejected     = "order.rejected"
	SagaDeliveryCompleted = "delivery.completed"
)

func validDeliveryProducer(producer string) bool {
	return producer == "delivery-test-simulator" ||
		producer == "delivery-tracking-service"
}

func (o SagaObservation) Validate() error {
	if !sagaUUIDPattern.MatchString(o.EventID) ||
		!sagaUUIDPattern.MatchString(o.OrderID) || o.OccurredAt.IsZero() {
		return ErrInvalidSagaObservation
	}

	switch o.EventType {
	case SagaOrderAccepted, SagaOrderRejected:
		if o.Producer != "order-service" || o.DeliveryID != nil {
			return ErrInvalidSagaObservation
		}
	case SagaDeliveryCompleted:
		if !validDeliveryProducer(o.Producer) ||
			o.DeliveryID == nil || !sagaUUIDPattern.MatchString(*o.DeliveryID) {
			return ErrInvalidSagaObservation
		}
	default:
		return ErrInvalidSagaObservation
	}

	return nil
}

type SagaConflictReason string

const (
	SagaConflictingDecision   SagaConflictReason = "CONFLICTING_RESTAURANT_DECISION"
	SagaConflictingDelivery   SagaConflictReason = "CONFLICTING_DELIVERY"
	SagaRejectedOrderDelivery SagaConflictReason = "REJECTED_ORDER_DELIVERY"
)

func (r SagaConflictReason) Detail() string {
	switch r {
	case SagaConflictingDecision:
		return "Incoming restaurant decision contradicts the recorded decision."
	case SagaConflictingDelivery:
		return "Incoming completion identifies another delivery for the same order."
	case SagaRejectedOrderDelivery:
		return "A rejected order also has delivery-completion evidence."
	default:
		return ""
	}
}

type SagaObservationResult struct {
	State          PaymentSagaState
	Changed        bool
	ConflictReason SagaConflictReason
}

// ApplyObservation never overwrites the first recorded decision or delivery.
// The first independent fact is retained even if it contradicts another fact;
// persistence must atomically record the corresponding conflict.
func (s PaymentSagaState) ApplyObservation(
	observation SagaObservation,
) (SagaObservationResult, error) {
	if err := s.Validate(); err != nil {
		return SagaObservationResult{}, err
	}
	if err := observation.Validate(); err != nil {
		return SagaObservationResult{}, err
	}

	result := SagaObservationResult{State: s}
	eventID := strings.ToLower(observation.EventID)
	occurredAt := observation.OccurredAt.UTC()

	switch observation.EventType {
	case SagaOrderAccepted, SagaOrderRejected:
		decision := RestaurantAccepted
		if observation.EventType == SagaOrderRejected {
			decision = RestaurantRejected
		}

		if s.RestaurantDecision != RestaurantUndecided {
			if s.RestaurantDecision != decision {
				result.ConflictReason = SagaConflictingDecision
			}
			return result, nil
		}

		result.State.RestaurantDecision = decision
		result.State.DecisionEventID = &eventID
		result.State.DecisionOccurredAt = &occurredAt
		result.Changed = true

		if decision == RestaurantRejected && s.HasDeliveryCompletion() {
			result.ConflictReason = SagaRejectedOrderDelivery
		}
	case SagaDeliveryCompleted:
		deliveryID := strings.ToLower(*observation.DeliveryID)
		if s.DeliveryID != nil {
			if !strings.EqualFold(*s.DeliveryID, deliveryID) {
				result.ConflictReason = SagaConflictingDelivery
			}
			return result, nil
		}

		producer := observation.Producer
		result.State.DeliveryID = &deliveryID
		result.State.DeliveryEventID = &eventID
		result.State.DeliveryCompletedAt = &occurredAt
		result.State.DeliveryProducer = &producer
		result.Changed = true

		if s.RestaurantDecision == RestaurantRejected {
			result.ConflictReason = SagaRejectedOrderDelivery
		}
	}

	return result, result.State.Validate()
}
