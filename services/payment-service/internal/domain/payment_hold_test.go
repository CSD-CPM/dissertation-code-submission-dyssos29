package domain

import (
	"errors"
	"testing"
	"time"
)

func validPaymentHold() PaymentHold {
	return PaymentHold{
		ID:           "11111111-1111-4111-8111-111111111111",
		PaymentID:    "22222222-2222-4222-8222-222222222222",
		Status:       HoldActive,
		ReasonCode:   HoldFundingReorg,
		ReasonDetail: "Previously observed funding was reorged",
		Evidence:     []byte(`{"source":"test"}`),
		CreatedAt:    time.Now().UTC(),
	}
}

func TestPaymentHoldValidate(t *testing.T) {
	t.Run("valid active hold", func(t *testing.T) {
		if err := validPaymentHold().Validate(); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("valid resolved hold", func(t *testing.T) {
		hold := validPaymentHold()
		now := hold.CreatedAt.Add(time.Minute)
		note := "Canonical receipt verified"

		hold.Status = HoldResolved
		hold.ResolvedAt = &now
		hold.ResolutionNote = &note
		hold.ResolutionEvidence = []byte(`{"canonical":true}`)

		if err := hold.Validate(); err != nil {
			t.Fatal(err)
		}
	})

	tests := []struct {
		name   string
		modify func(*PaymentHold)
	}{
		{
			name: "invalid status",
			modify: func(h *PaymentHold) {
				h.Status = "FAILED"
			},
		},
		{
			name: "invalid reason",
			modify: func(h *PaymentHold) {
				h.ReasonCode = "UNKNOWN"
			},
		},
		{
			name: "empty reason detail",
			modify: func(h *PaymentHold) {
				h.ReasonDetail = " "
			},
		},
		{
			name: "array evidence",
			modify: func(h *PaymentHold) {
				h.Evidence = []byte(`[]`)
			},
		},
		{
			name: "invalid JSON evidence",
			modify: func(h *PaymentHold) {
				h.Evidence = []byte(`{invalid}`)
			},
		},
		{
			name: "premature resolution metadata",
			modify: func(h *PaymentHold) {
				now := time.Now().UTC()
				h.ResolvedAt = &now
			},
		},
		{
			name: "resolved without explanation",
			modify: func(h *PaymentHold) {
				now := time.Now().UTC()
				h.Status = HoldResolved
				h.ResolvedAt = &now
			},
		},
		{
			name: "resolution predates creation",
			modify: func(h *PaymentHold) {
				earlier := h.CreatedAt.Add(-time.Hour)
				note := "Resolved"
				h.Status = HoldResolved
				h.ResolvedAt = &earlier
				h.ResolutionNote = &note
			},
		},
		{
			name: "invalid resolution evidence",
			modify: func(h *PaymentHold) {
				now := h.CreatedAt.Add(time.Minute)
				note := "Resolved"
				h.Status = HoldResolved
				h.ResolvedAt = &now
				h.ResolutionNote = &note
				h.ResolutionEvidence = []byte(`"not-object"`)
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			hold := validPaymentHold()
			tt.modify(&hold)

			if err := hold.Validate(); !errors.Is(
				err, ErrInvalidPaymentHold,
			) {
				t.Fatalf(
					"got %v, want ErrInvalidPaymentHold",
					err,
				)
			}
		})
	}
}
