package domain

import (
	"errors"
	"testing"
	"time"
)

func TestHoldLifecycle(t *testing.T) {
	before := validPaymentHold()
	now := before.CreatedAt.Add(time.Minute)
	note := "Canonical receipt independently verified"

	after := before
	after.Status = HoldResolved
	after.ResolvedAt = &now
	after.ResolutionNote = &note
	after.ResolutionEvidence = []byte(`{"verified":true}`)

	t.Run("active to resolved", func(t *testing.T) {
		if err := ValidateHoldTransition(before, after); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("semantic JSON equality", func(t *testing.T) {
		original := before
		original.Evidence = []byte(`{"a":1,"b":2}`)
		resolved := after
		resolved.Evidence = []byte(`{"b":2,"a":1}`)

		if err := ValidateHoldTransition(
			original, resolved,
		); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("original evidence changed", func(t *testing.T) {
		changed := after
		changed.Evidence = []byte(`{"source":"modified"}`)

		if err := ValidateHoldTransition(
			before, changed,
		); !errors.Is(err, ErrInvalidHoldTransition) {
			t.Fatalf("expected rejection, got %v", err)
		}
	})

	t.Run("original reason changed", func(t *testing.T) {
		changed := after
		changed.ReasonCode = HoldManualReview

		if err := ValidateHoldTransition(
			before, changed,
		); !errors.Is(err, ErrInvalidHoldTransition) {
			t.Fatalf("expected rejection, got %v", err)
		}
	})

	t.Run("resolved hold cannot be reopened", func(t *testing.T) {
		reopened := before

		if err := ValidateHoldTransition(
			after, reopened,
		); !errors.Is(err, ErrInvalidHoldTransition) {
			t.Fatalf("expected rejection, got %v", err)
		}
	})

	t.Run("active hold cannot be silently edited", func(t *testing.T) {
		edited := before
		edited.ReasonDetail = "Rewritten incident"

		if err := ValidateHoldTransition(
			before, edited,
		); !errors.Is(err, ErrInvalidHoldTransition) {
			t.Fatalf("expected rejection, got %v", err)
		}
	})
}
