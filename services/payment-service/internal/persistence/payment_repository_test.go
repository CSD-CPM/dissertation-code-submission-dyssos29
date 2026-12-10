package persistence

import (
	"context"
	"errors"
	"testing"

	"github.com/dyssos29/food-delivery-platform/services/payment-service/internal/domain"
	"github.com/uptrace/bun"
)

func TestPaymentRepositoryRequiresTransaction(t *testing.T) {
	repo := NewPaymentRepository()
	var tx bun.Tx
	ctx := context.Background()

	if _, err := repo.GetByIDTx(
		ctx, tx, "payment-id",
	); !errors.Is(err, ErrPaymentTxRequired) {
		t.Fatalf("GetByIDTx: %v", err)
	}

	if _, err := repo.GetByOrderIDTx(
		ctx, tx, "order-id",
	); !errors.Is(err, ErrPaymentTxRequired) {
		t.Fatalf("GetByOrderIDTx: %v", err)
	}

	if _, err := repo.LockByIDTx(
		ctx, tx, "payment-id",
	); !errors.Is(err, ErrPaymentTxRequired) {
		t.Fatalf("LockByIDTx: %v", err)
	}

	if _, err := repo.UpdateStatusTx(
		ctx,
		tx,
		domain.Payment{},
		domain.PaymentFunded,
	); !errors.Is(err, ErrPaymentTxRequired) {
		t.Fatalf("UpdateStatusTx: %v", err)
	}
}

func TestPaymentRecordToDomain(t *testing.T) {
	record := paymentRecord{
		ID:              "11111111-1111-4111-8111-111111111111",
		OrderID:         "22222222-2222-4222-8222-222222222222",
		CustomerID:      "test-customer",
		RestaurantID:    "33333333-3333-4333-8333-333333333333",
		Currency:        "EUR",
		TotalMinorUnits: 2000,
		Status:          "FUNDING_PENDING",
		Revision:        0,
	}

	payment, err := record.toDomain()
	if err != nil {
		t.Fatal(err)
	}

	if payment.Status != domain.PaymentFundingPending ||
		payment.TotalMinorUnits != 2000 ||
		payment.Revision != 0 {
		t.Fatalf("incorrect domain mapping: %+v", payment)
	}

	record.Status = "UNKNOWN"

	if _, err := record.toDomain(); err == nil {
		t.Fatal("invalid persisted status was accepted")
	}
}
