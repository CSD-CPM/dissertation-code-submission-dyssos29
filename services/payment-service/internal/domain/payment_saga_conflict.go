package domain

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// PaymentSagaConflict preserves a contradictory business observation.
// Automatic investigation or resolution is not part of this prototype.
type PaymentSagaConflict struct {
	ID           string
	PaymentID    string
	EventID      string
	EventType    string
	ReasonCode   SagaConflictReason
	ReasonDetail string
	Evidence     json.RawMessage
	DetectedAt   time.Time
	ResolvedAt   *time.Time
}

func (c PaymentSagaConflict) Validate() error {
	if !sagaUUIDPattern.MatchString(c.ID) ||
		!sagaUUIDPattern.MatchString(c.PaymentID) ||
		!sagaUUIDPattern.MatchString(c.EventID) {
		return fmt.Errorf("%w: invalid conflict identity", ErrInvalidSagaState)
	}

	switch c.EventType {
	case SagaOrderAccepted, SagaOrderRejected, SagaDeliveryCompleted:
	default:
		return fmt.Errorf("%w: invalid conflict event type", ErrInvalidSagaState)
	}

	if c.ReasonCode.Detail() == "" || strings.TrimSpace(c.ReasonDetail) == "" {
		return fmt.Errorf("%w: invalid conflict reason", ErrInvalidSagaState)
	}

	var evidence map[string]json.RawMessage
	if err := json.Unmarshal(c.Evidence, &evidence); err != nil || len(evidence) == 0 {
		return fmt.Errorf("%w: invalid conflict evidence", ErrInvalidSagaState)
	}

	if c.DetectedAt.IsZero() ||
		(c.ResolvedAt != nil && c.ResolvedAt.Before(c.DetectedAt)) {
		return fmt.Errorf("%w: invalid conflict chronology", ErrInvalidSagaState)
	}

	return nil
}
