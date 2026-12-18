package domain

import (
	"errors"
	"testing"
)

func validPayment() Payment {
	return Payment{
		ID:              "11111111-1111-4111-8111-111111111111",
		OrderID:         "22222222-2222-4222-8222-222222222222",
		CustomerID:      "customer-test",
		RestaurantID:    "33333333-3333-4333-8333-333333333333",
		Currency:        "EUR",
		TotalMinorUnits: 2000,
		Status:          PaymentFundingPending,
		Revision:        0,
	}
}

func TestPaymentStatuses(t *testing.T) {
	statuses := []PaymentStatus{
		PaymentFundingPending,
		PaymentFunded,
		PaymentRefundPending,
		PaymentRefunded,
		PaymentSettlementPending,
		PaymentSettled,
	}

	for _, status := range statuses {
		if !status.Valid() {
			t.Errorf("expected valid status %q", status)
		}
	}

	if PaymentStatus("SUSPENDED").Valid() {
		t.Fatal("SUSPENDED must not be a Payment business state")
	}
}

func TestPaymentValidate(t *testing.T) {
	tests := []struct {
		name      string
		modify    func(*Payment)
		wantError error
	}{
		{
			name:   "valid initial payment",
			modify: func(*Payment) {},
		},
		{
			name: "missing order ID",
			modify: func(p *Payment) {
				p.OrderID = ""
			},
			wantError: ErrInvalidPayment,
		},
		{
			name: "unsupported currency",
			modify: func(p *Payment) {
				p.Currency = "USD"
			},
			wantError: ErrInvalidPayment,
		},
		{
			name: "zero amount",
			modify: func(p *Payment) {
				p.TotalMinorUnits = 0
			},
			wantError: ErrInvalidPayment,
		},
		{
			name: "negative revision",
			modify: func(p *Payment) {
				p.Revision = -1
			},
			wantError: ErrInvalidPayment,
		},
		{
			name: "invalid status",
			modify: func(p *Payment) {
				p.Status = "UNKNOWN"
			},
			wantError: ErrInvalidStatus,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := validPayment()
			tt.modify(&p)

			err := p.Validate()

			if tt.wantError == nil {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				return
			}

			if !errors.Is(err, tt.wantError) {
				t.Fatalf("got %v, want %v", err, tt.wantError)
			}
		})
	}
}
