package domain

import (
	"bytes"
	"errors"
	"fmt"
)

var ErrInvalidHoldTransition = errors.New(
	"invalid financial hold transition",
)

// ValidateHoldTransition enforces the one-way hold
// lifecycle and preserves the original incident evidence.
func ValidateHoldTransition(before, after PaymentHold) error {
	invalid := func(message string) error {
		return fmt.Errorf("%w: %s", ErrInvalidHoldTransition, message)
	}

	if err := before.Validate(); err != nil {
		return invalid("invalid previous hold: " + err.Error())
	}

	if err := after.Validate(); err != nil {
		return invalid("invalid next hold: " + err.Error())
	}

	if before.Status != HoldActive || after.Status != HoldResolved {
		return invalid("only ACTIVE -> RESOLVED is permitted")
	}

	if before.ID != after.ID ||
		before.PaymentID != after.PaymentID ||
		before.ReasonCode != after.ReasonCode ||
		before.ReasonDetail != after.ReasonDetail ||
		!before.CreatedAt.Equal(after.CreatedAt) {
		return invalid("original incident fields changed")
	}

	// JSONB comparison in PostgreSQL is semantic:
	// whitespace and object-key order are insignificant.
	if !jsonObjectsEqual(before.Evidence, after.Evidence) {
		return invalid("original incident evidence changed")
	}

	if !before.UpdatedAt.IsZero() &&
		after.UpdatedAt.Before(before.UpdatedAt) {
		return invalid("updated timestamp moved backward")
	}

	return nil
}

// Compare JSON objects semantically, not as serialized
// byte sequences.
func jsonObjectsEqual(a, b []byte) bool {
	var first, second any

	if err := decodeJSONObject(a, &first); err != nil {
		return false
	}
	if err := decodeJSONObject(b, &second); err != nil {
		return false
	}

	canonicalA, errA := canonicalJSON(first)
	canonicalB, errB := canonicalJSON(second)

	return errA == nil && errB == nil &&
		bytes.Equal(canonicalA, canonicalB)
}
