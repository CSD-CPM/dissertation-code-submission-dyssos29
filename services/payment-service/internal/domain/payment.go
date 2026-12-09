package domain

import (
	"errors"
	"fmt"
	"strings"
	"time"
)

// PaymentStatus represents the Payment business lifecycle.
// Blockchain confirmation levels are modeled separately.
type PaymentStatus string

const (
	PaymentFundingPending    PaymentStatus = "FUNDING_PENDING"
	PaymentFunded            PaymentStatus = "FUNDED"
	PaymentRefundPending     PaymentStatus = "REFUND_PENDING"
	PaymentRefunded          PaymentStatus = "REFUNDED"
	PaymentSettlementPending PaymentStatus = "SETTLEMENT_PENDING"
	PaymentSettled           PaymentStatus = "SETTLED"
)

var (
	ErrInvalidPayment = errors.New("invalid payment")
	ErrInvalidStatus  = errors.New("invalid payment status")
)

func (s PaymentStatus) Valid() bool {
	switch s {
	case PaymentFundingPending,
		PaymentFunded,
		PaymentRefundPending,
		PaymentRefunded,
		PaymentSettlementPending,
		PaymentSettled:
		return true
	default:
		return false
	}
}

// Payment represents the service-owned business record.
// IDs are UUID strings; database adapters will handle encoding.
type Payment struct {
	ID              string
	OrderID         string
	CustomerID      string
	RestaurantID    string
	Currency        string
	TotalMinorUnits int64
	Status          PaymentStatus
	Revision        int64
	CreatedAt       time.Time
	UpdatedAt       time.Time
}

// Validate checks structural business invariants.
// Lifecycle transitions are validated separately.
func (p Payment) Validate() error {
	if strings.TrimSpace(p.ID) == "" ||
		strings.TrimSpace(p.OrderID) == "" ||
		strings.TrimSpace(p.CustomerID) == "" ||
		strings.TrimSpace(p.RestaurantID) == "" {
		return fmt.Errorf("%w: missing required identity", ErrInvalidPayment)
	}

	if p.Currency != "EUR" {
		return fmt.Errorf("%w: currency must be EUR", ErrInvalidPayment)
	}

	if p.TotalMinorUnits <= 0 {
		return fmt.Errorf("%w: amount must be positive", ErrInvalidPayment)
	}

	if !p.Status.Valid() {
		return fmt.Errorf("%w: %q", ErrInvalidStatus, p.Status)
	}

	if p.Revision < 0 {
		return fmt.Errorf("%w: negative revision", ErrInvalidPayment)
	}

	return nil
}
