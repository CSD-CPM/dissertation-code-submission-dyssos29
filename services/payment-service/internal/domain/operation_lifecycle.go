package domain

import (
	"bytes"
	"errors"
	"fmt"
	"reflect"
)

var ErrInvalidOperationTransition = errors.New(
	"invalid blockchain operation transition",
)

func (s OperationStatus) CanTransitionTo(next OperationStatus) bool {
	switch s {
	case OperationPrepared:
		return next == OperationSubmitted ||
			next == OperationFailed
	case OperationSubmitted:
		return next == OperationL2Included
	case OperationL2Included:
		return next == OperationL2Safe ||
			next == OperationReorged
	case OperationL2Safe:
		return next == OperationL1Finalized ||
			next == OperationReorged
	case OperationReorged:
		// The same transaction can be observed in a different block.
		return next == OperationL2Included
	default:
		return false
	}
}

// ValidateOperationTransition enforces confirmation progress
// for an individual blockchain transaction attempt.
//
// Replacement/retry transactions use new attempt rows.
// Receipt evidence already observed cannot be silently
// overwritten during promotion or reorganization.
// A re-inclusion creates a new receipt observation; the
// repository retains the original evidence in receipt history.
func ValidateOperationTransition(
	before, after PaymentOperation,
) error {
	invalid := func(message string) error {
		return fmt.Errorf(
			"%w: %s",
			ErrInvalidOperationTransition, message,
		)
	}

	if err := before.Validate(); err != nil {
		return fmt.Errorf(
			"%w: previous operation: %v",
			ErrInvalidOperationTransition, err,
		)
	}
	if err := after.Validate(); err != nil {
		return fmt.Errorf(
			"%w: next operation: %v",
			ErrInvalidOperationTransition, err,
		)
	}

	if before.ID != after.ID ||
		before.PaymentID != after.PaymentID ||
		before.LogicalOperationID != after.LogicalOperationID ||
		before.Type != after.Type ||
		before.AttemptNumber != after.AttemptNumber ||
		!before.CreatedAt.Equal(after.CreatedAt) {
		return invalid("immutable attempt identity changed")
	}

	if !before.Status.CanTransitionTo(after.Status) {
		return invalid(fmt.Sprintf(
			"status %s -> %s is forbidden",
			before.Status, after.Status,
		))
	}

	// The persisted receipt reference is database-managed.
	if !reflect.DeepEqual(before.CurrentReceiptID, after.CurrentReceiptID) {
		return invalid("receipt reference is database-managed")
	}

	// Once a transaction hash is recorded for an attempt,
	// it must remain unchanged.
	if len(before.TransactionHash) != 0 &&
		!bytes.Equal(
			before.TransactionHash,
			after.TransactionHash,
		) {
		return invalid("transaction hash changed")
	}

	// Submission identity remains unchanged across every inclusion.
	if !isPreservedObservation(before.SubmittedAt, after.SubmittedAt) {
		return invalid("submission observation changed")
	}

	if before.Status == OperationReorged {
		if bytes.Equal(before.ReceiptBlockHash, after.ReceiptBlockHash) {
			return invalid("same-block recanonicalization is unsupported")
		}
		if after.L2IncludedAt.Before(*before.ReorgDetectedAt) {
			return invalid("re-inclusion predates invalidation")
		}
	} else {
		// The receipt's original block evidence is preserved,
		// including when an L2 inclusion is later reorganized.
		if before.ReceiptBlockNumber != nil {
			if !reflect.DeepEqual(
				before.ReceiptBlockNumber,
				after.ReceiptBlockNumber,
			) ||
				!bytes.Equal(
					before.ReceiptBlockHash,
					after.ReceiptBlockHash,
				) ||
				!reflect.DeepEqual(
					before.ReceiptSuccess,
					after.ReceiptSuccess,
				) {
				return invalid("observed receipt evidence changed")
			}
		}

		// Historical timestamps may be added as confirmation
		// progresses, but existing observations cannot change.
		timestamps := [][2]any{
			{before.L2IncludedAt, after.L2IncludedAt},
			{before.L2SafeAt, after.L2SafeAt},
		}

		for _, pair := range timestamps {
			if !isPreservedObservation(pair[0], pair[1]) {
				return invalid("recorded observation was overwritten")
			}
		}
	}

	if after.Status == OperationReorged &&
		!reflect.DeepEqual(before.L2SafeAt, after.L2SafeAt) {
		return invalid("invalidation cannot promote confidence")
	}

	if !before.UpdatedAt.IsZero() &&
		after.UpdatedAt.Before(before.UpdatedAt) {
		return invalid("updated timestamp moved backward")
	}

	return nil
}

// An existing *time.Time observation must be preserved.
// A previously absent observation may be added.
func isPreservedObservation(before, after any) bool {
	value := reflect.ValueOf(before)

	// A typed nil pointer inside an interface is
	// not itself a nil interface.
	if !value.IsValid() || value.IsNil() {
		return true
	}

	return reflect.DeepEqual(before, after)
}
