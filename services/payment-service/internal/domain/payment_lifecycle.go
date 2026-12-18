package domain

import (
	"errors"
	"fmt"
)

var ErrInvalidPaymentTransition = errors.New(
	"invalid payment lifecycle transition",
)

// CanTransitionTo checks the permitted business-state
// transitions, independently of financial authorization.
func (s PaymentStatus) CanTransitionTo(next PaymentStatus) bool {
	switch s {
	case PaymentFundingPending:
		return next == PaymentFunded
	case PaymentFunded:
		return next == PaymentRefundPending ||
			next == PaymentSettlementPending
	case PaymentRefundPending:
		return next == PaymentRefunded
	case PaymentSettlementPending:
		return next == PaymentSettled
	default:
		// REFUNDED and SETTLED are terminal states.
		return false
	}
}

// ValidatePaymentTransition compares persisted before/after
// Payment snapshots. Financial-policy authorization must
// be checked separately before committing a transition.
func ValidatePaymentTransition(before, after Payment) error {
	if err := before.Validate(); err != nil {
		return fmt.Errorf(
			"%w: invalid previous Payment: %v",
			ErrInvalidPaymentTransition, err,
		)
	}

	if err := after.Validate(); err != nil {
		return fmt.Errorf(
			"%w: invalid next Payment: %v",
			ErrInvalidPaymentTransition, err,
		)
	}

	if before.ID != after.ID ||
		before.OrderID != after.OrderID ||
		before.CustomerID != after.CustomerID ||
		before.RestaurantID != after.RestaurantID ||
		before.Currency != after.Currency ||
		before.TotalMinorUnits != after.TotalMinorUnits ||
		!before.CreatedAt.Equal(after.CreatedAt) {
		return fmt.Errorf(
			"%w: immutable Payment fields changed",
			ErrInvalidPaymentTransition,
		)
	}

	if !before.Status.CanTransitionTo(after.Status) {
		return fmt.Errorf(
			"%w: %s -> %s",
			ErrInvalidPaymentTransition,
			before.Status, after.Status,
		)
	}

	if after.Revision != before.Revision+1 {
		return fmt.Errorf(
			"%w: revision must increase by exactly one",
			ErrInvalidPaymentTransition,
		)
	}

	if !before.UpdatedAt.IsZero() &&
		after.UpdatedAt.Before(before.UpdatedAt) {
		return fmt.Errorf(
			"%w: updated timestamp moved backward",
			ErrInvalidPaymentTransition,
		)
	}

	return nil
}
