package persistence

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/dyssos29/food-delivery-platform/services/payment-service/internal/domain"
	"github.com/uptrace/bun"
)

func validHoldRepositoryInput() domain.PaymentHold {
	return domain.PaymentHold{
		ID:           "11111111-1111-4111-8111-111111111111",
		PaymentID:    "22222222-2222-4222-8222-222222222222",
		Status:       domain.HoldActive,
		ReasonCode:   domain.HoldFundingReorg,
		ReasonDetail: "Funding receipt became noncanonical",
		Evidence:     json.RawMessage(`{"block":120}`),
	}
}

func TestPaymentHoldRepositoryRequiresTransaction(t *testing.T) {
	repo := NewPaymentHoldRepository()
	ctx := context.Background()
	var tx bun.Tx

	hold := validHoldRepositoryInput()

	tests := []struct {
		name string
		run  func() error
	}{
		{
			name: "create",
			run: func() error {
				_, err := repo.CreateActiveTx(ctx, tx, hold)
				return err
			},
		},
		{
			name: "get by ID",
			run: func() error {
				_, err := repo.GetByIDTx(ctx, tx, hold.ID)
				return err
			},
		},
		{
			name: "get active",
			run: func() error {
				_, err := repo.GetActiveByPaymentIDTx(
					ctx, tx, hold.PaymentID,
				)
				return err
			},
		},
		{
			name: "list history",
			run: func() error {
				_, err := repo.ListByPaymentIDTx(
					ctx, tx, hold.PaymentID,
				)
				return err
			},
		},
		{
			name: "resolve",
			run: func() error {
				_, err := repo.ResolveTx(
					ctx, tx, hold, "Verified", nil,
				)
				return err
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := tt.run(); !errors.Is(
				err, ErrPaymentTxRequired,
			) {
				t.Fatalf(
					"expected transaction requirement, got %v",
					err,
				)
			}
		})
	}
}

func TestPaymentHoldRepositoryValidatesNewIncident(t *testing.T) {
	hold := validHoldRepositoryInput()

	if err := hold.Validate(); err != nil {
		t.Fatalf("valid hold rejected: %v", err)
	}

	tests := []struct {
		name   string
		modify func(*domain.PaymentHold)
	}{
		{
			name: "invalid status",
			modify: func(h *domain.PaymentHold) {
				h.Status = domain.HoldStatus("UNKNOWN")
			},
		},
		{
			name: "invalid reason",
			modify: func(h *domain.PaymentHold) {
				h.ReasonCode = domain.HoldReason("UNKNOWN")
			},
		},
		{
			name: "invalid evidence",
			modify: func(h *domain.PaymentHold) {
				h.Evidence = json.RawMessage(`[]`)
			},
		},
		{
			name: "missing explanation",
			modify: func(h *domain.PaymentHold) {
				h.ReasonDetail = " "
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			invalid := hold
			tt.modify(&invalid)

			if !errors.Is(
				invalid.Validate(),
				domain.ErrInvalidPaymentHold,
			) {
				t.Fatal("invalid incident was accepted")
			}
		})
	}
}
