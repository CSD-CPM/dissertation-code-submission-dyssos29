package persistence

import (
	"encoding/json"
	"errors"
	"fmt"
	"testing"

	"github.com/dyssos29/food-delivery-platform/services/payment-service/internal/domain"
)

func TestNewFinancialWorkflowRequiresDependencies(t *testing.T) {
	_, err := NewFinancialWorkflow(nil, nil)

	if !errors.Is(err, ErrFinancialWorkflowConfiguration) {
		t.Fatalf("expected configuration error, got %v", err)
	}
}

func TestFinancialTransitionSpec(t *testing.T) {
	tests := []struct {
		action domain.FinancialAction
		kind   domain.OperationType
		status domain.PaymentStatus
		event  string
	}{
		{
			domain.ActionMarkFunded,
			domain.OperationFunding,
			domain.PaymentFunded,
			"payment.escrow-funded",
		},
		{
			domain.ActionCompleteRefund,
			domain.OperationRefund,
			domain.PaymentRefunded,
			"payment.refunded",
		},
		{
			domain.ActionCompleteSettlement,
			domain.OperationSettlement,
			domain.PaymentSettled,
			"payment.settled",
		},
	}

	for _, tt := range tests {
		t.Run(string(tt.action), func(t *testing.T) {
			kind, status, event, err :=
				financialTransitionSpec(tt.action)

			if err != nil {
				t.Fatal(err)
			}

			if kind != tt.kind ||
				status != tt.status ||
				event != tt.event {
				t.Fatal("incorrect financial transition mapping")
			}
		})
	}

	_, _, _, err := financialTransitionSpec(
		domain.ActionStartRefund,
	)
	if !errors.Is(err, domain.ErrFinancialActionBlocked) {
		t.Fatalf("expected unsupported-action rejection: %v", err)
	}
}

func TestFinancialEventIdentity(t *testing.T) {
	payment := domain.Payment{
		ID:              "11111111-1111-4111-8111-111111111111",
		OrderID:         "22222222-2222-4222-8222-222222222222",
		CustomerID:      "test-customer",
		RestaurantID:    "33333333-3333-4333-8333-333333333333",
		Currency:        "EUR",
		TotalMinorUnits: 2000,
		Status:          domain.PaymentFundingPending,
	}

	event := func(paymentID string) []byte {
		return []byte(fmt.Sprintf(`{
			"eventId":"44444444-4444-4444-8444-444444444444",
			"eventType":"payment.escrow-funded",
			"eventVersion":1,
			"producer":"payment-service",
			"aggregateId":%q,
			"payload":{
				"paymentId":%q,
				"orderId":%q
			}
		}`, paymentID, paymentID, payment.OrderID))
	}

	if err := validateFinancialEvent(
		event(payment.ID),
		"payment.escrow-funded",
		payment,
	); err != nil {
		t.Fatalf("valid event identity rejected: %v", err)
	}

	if err := validateFinancialEvent(
		event("55555555-5555-4555-8555-555555555555"),
		"payment.escrow-funded",
		payment,
	); !errors.Is(err, ErrFinancialWorkflowEvent) {
		t.Fatalf("mismatched Payment identity accepted: %v", err)
	}

	if err := validateFinancialEvent(
		event(payment.ID),
		"payment.refunded",
		payment,
	); !errors.Is(err, ErrFinancialWorkflowEvent) {
		t.Fatalf("incorrect event type accepted: %v", err)
	}

	if json.Valid(event(payment.ID)) == false {
		t.Fatal("test event is not valid JSON")
	}
}

func TestFinancialEventAggregateIdentityRegression(t *testing.T) {
	payment := domain.Payment{
		ID:      "11111111-1111-4111-8111-111111111111",
		OrderID: "22222222-2222-4222-8222-222222222222",
	}

	event := func(aggregateID, paymentID, orderID string) []byte {
		return []byte(fmt.Sprintf(`{
			"eventId":"33333333-3333-4333-8333-333333333333",
			"eventType":"payment.funding-suspended",
			"eventVersion":1,
			"producer":"payment-service",
			"aggregateId":%q,
			"payload":{
				"paymentId":%q,
				"orderId":%q
			}
		}`, aggregateID, paymentID, orderID))
	}

	tests := []struct {
		name      string
		aggregate string
		paymentID string
		orderID   string
		wantError bool
	}{
		{
			name:      "correct Payment aggregate",
			aggregate: payment.ID,
			paymentID: payment.ID,
			orderID:   payment.OrderID,
		},
		{
			name:      "Order ID cannot be Payment aggregate",
			aggregate: payment.OrderID,
			paymentID: payment.ID,
			orderID:   payment.OrderID,
			wantError: true,
		},
		{
			name:      "incorrect payload Payment ID",
			aggregate: payment.ID,
			paymentID: payment.OrderID,
			orderID:   payment.OrderID,
			wantError: true,
		},
		{
			name:      "incorrect payload Order ID",
			aggregate: payment.ID,
			paymentID: payment.ID,
			orderID:   payment.ID,
			wantError: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := validateFinancialEvent(
				event(tt.aggregate, tt.paymentID, tt.orderID),
				"payment.funding-suspended",
				payment,
			)

			if tt.wantError {
				if !errors.Is(err, ErrFinancialWorkflowEvent) {
					t.Fatalf(
						"expected event identity rejection, got %v",
						err,
					)
				}
			} else if err != nil {
				t.Fatalf("valid Payment event rejected: %v", err)
			}
		})
	}
}
