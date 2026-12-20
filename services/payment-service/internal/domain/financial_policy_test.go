package domain

import (
	"errors"
	"testing"
	"time"
)

// fundingAt returns structurally valid blockchain evidence
// at the requested canonical confirmation level.
func fundingAt(status OperationStatus) PaymentOperation {
	o := includedOperation()
	o.PaymentID = validPayment().ID

	switch status {
	case OperationL2Included:
		return o
	case OperationL2Safe:
		now := time.Now().UTC()
		o.Status = OperationL2Safe
		o.L2SafeAt = &now
	case OperationL1Finalized:
		now := time.Now().UTC()
		o.Status = OperationL1Finalized
		o.L2SafeAt = &now
		o.L1FinalizedAt = &now
	}

	return o
}

func TestFinancialAuthorization(t *testing.T) {
	included := fundingAt(OperationL2Included)
	safe := fundingAt(OperationL2Safe)
	finalized := fundingAt(OperationL1Finalized)

	tests := []struct {
		name     string
		action   FinancialAction
		status   PaymentStatus
		funding  *PaymentOperation
		refund   *PaymentOperation
		settle   *PaymentOperation
		hold     bool
		reject   bool
		accept   bool
		deliver  bool
		conflict bool
		allowed  bool
	}{
		{
			name:    "funding included permits mark funded",
			action:  ActionMarkFunded,
			status:  PaymentFundingPending,
			funding: &included,
			allowed: true,
		},
		{
			name:    "restaurant accepts at inclusion",
			action:  ActionAcceptOrder,
			status:  PaymentFunded,
			funding: &included,
			allowed: true,
		},
		{
			name:    "courier blocked before L2 safe",
			action:  ActionDispatchCourier,
			status:  PaymentFunded,
			funding: &included,
			accept:  true,
		},
		{
			name:    "courier permitted at L2 safe",
			action:  ActionDispatchCourier,
			status:  PaymentFunded,
			funding: &safe,
			allowed: true,
			accept:  true,
		},
		{
			name:    "courier permitted at finality",
			action:  ActionDispatchCourier,
			status:  PaymentFunded,
			funding: &finalized,
			allowed: true,
			accept:  true,
		},
		{
			name:    "active hold blocks acceptance",
			action:  ActionAcceptOrder,
			status:  PaymentFunded,
			funding: &included,
			hold:    true,
		},
		{
			name:    "refund requires rejection",
			action:  ActionStartRefund,
			status:  PaymentFunded,
			funding: &included,
		},
		{
			name:    "rejected funded order permits refund",
			action:  ActionStartRefund,
			status:  PaymentFunded,
			funding: &included,
			reject:  true,
			allowed: true,
		},
		{
			name:    "active hold blocks refund",
			action:  ActionStartRefund,
			status:  PaymentFunded,
			funding: &included,
			reject:  true,
			hold:    true,
		},
		{
			name:    "settlement requires delivery",
			action:  ActionStartSettlement,
			status:  PaymentFunded,
			funding: &safe,
			accept:  true,
		},
		{
			name:    "settlement blocked below safe",
			action:  ActionStartSettlement,
			status:  PaymentFunded,
			funding: &included,
			deliver: true,
			accept:  true,
		},
		{
			name:    "delivered order permits settlement",
			action:  ActionStartSettlement,
			status:  PaymentFunded,
			funding: &safe,
			deliver: true,
			allowed: true,
			accept:  true,
		},
		{
			name:    "rejected order cannot settle",
			action:  ActionStartSettlement,
			status:  PaymentFunded,
			funding: &safe,
			deliver: true,
			reject:  true,
		},
		{
			name:    "active hold blocks settlement",
			action:  ActionStartSettlement,
			status:  PaymentFunded,
			funding: &safe,
			deliver: true,
			hold:    true,
			accept:  true,
		},
		{
			name:    "delivery alone is insufficient",
			action:  ActionStartSettlement,
			status:  PaymentFunded,
			funding: &safe,
			deliver: true,
		},
		{
			name:     "Saga conflict blocks refund",
			action:   ActionStartRefund,
			status:   PaymentFunded,
			funding:  &included,
			reject:   true,
			conflict: true,
		},
		{
			name:     "Saga conflict blocks settlement",
			action:   ActionStartSettlement,
			status:   PaymentFunded,
			funding:  &safe,
			accept:   true,
			deliver:  true,
			conflict: true,
		},
		{
			name:    "existing settlement operation blocks refund",
			action:  ActionStartRefund,
			status:  PaymentFunded,
			funding: &included,
			settle:  &included,
			reject:  true,
		},
		{
			name:    "existing refund operation blocks settlement",
			action:  ActionStartSettlement,
			status:  PaymentFunded,
			funding: &safe,
			refund:  &included,
			accept:  true,
			deliver: true,
		},
		{
			name:   "refund cannot complete at L2 safe",
			action: ActionCompleteRefund,
			status: PaymentRefundPending,
			refund: func() *PaymentOperation {
				o := fundingAt(OperationL2Safe)
				o.Type = OperationRefund
				return &o
			}(),
		},
		{
			name:     "finalized refund completes despite Saga conflict",
			conflict: true,
			action:   ActionCompleteRefund,
			status:   PaymentRefundPending,
			refund: func() *PaymentOperation {
				o := fundingAt(OperationL1Finalized)
				o.Type = OperationRefund
				return &o
			}(),
			allowed: true,
		},
		{
			name:   "settlement cannot complete at L2 safe",
			action: ActionCompleteSettlement,
			status: PaymentSettlementPending,
			settle: func() *PaymentOperation {
				o := fundingAt(OperationL2Safe)
				o.Type = OperationSettlement
				return &o
			}(),
		},
		{
			name:   "finalized settlement completes",
			action: ActionCompleteSettlement,
			status: PaymentSettlementPending,
			settle: func() *PaymentOperation {
				o := fundingAt(OperationL1Finalized)
				o.Type = OperationSettlement
				return &o
			}(),
			allowed: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			payment := validPayment()
			payment.Status = tt.status

			state := testSagaState()
			if tt.accept {
				state = applySagaObservationForTest(t, state, sagaDecisionObservation(SagaOrderAccepted))
			}
			if tt.reject {
				state = applySagaObservationForTest(t, state, sagaDecisionObservation(SagaOrderRejected))
			}
			if tt.deliver {
				state = applySagaObservationForTest(t, state, sagaDeliveryObservation())
			}

			// Test operations are associated with
			// the same Payment as the context.
			err := AuthorizeFinancialAction(
				tt.action,
				FinancialContext{
					Payment:                   payment,
					FundingOperation:          tt.funding,
					RefundOperation:           tt.refund,
					SettlementOperation:       tt.settle,
					HasActiveHold:             tt.hold,
					SagaState:                 state,
					HasUnresolvedSagaConflict: tt.conflict,
				},
			)

			if tt.allowed {
				if err != nil {
					t.Fatalf("unexpected authorization failure: %v", err)
				}
			} else if !errors.Is(err, ErrFinancialActionBlocked) {
				t.Fatalf("expected action blocked, got %v", err)
			}
		})
	}
}

func TestFinancialAuthorizationRejectsWrongOperation(t *testing.T) {
	payment := validPayment()
	payment.Status = PaymentFunded
	saga := applySagaObservationForTest(t, testSagaState(), sagaDecisionObservation(SagaOrderAccepted))

	t.Run("different Payment", func(t *testing.T) {
		op := fundingAt(OperationL2Safe)
		op.PaymentID = "another-payment"

		err := AuthorizeFinancialAction(
			ActionDispatchCourier,
			FinancialContext{
				Payment:          payment,
				FundingOperation: &op,
				SagaState:        saga,
			},
		)
		if !errors.Is(err, ErrFinancialActionBlocked) {
			t.Fatalf("expected rejection, got %v", err)
		}
	})

	t.Run("wrong operation type", func(t *testing.T) {
		op := fundingAt(OperationL2Safe)
		op.Type = OperationRefund

		err := AuthorizeFinancialAction(
			ActionDispatchCourier,
			FinancialContext{
				Payment:          payment,
				FundingOperation: &op,
				SagaState:        saga,
			},
		)
		if !errors.Is(err, ErrFinancialActionBlocked) {
			t.Fatalf("expected rejection, got %v", err)
		}
	})

	t.Run("reorged funding", func(t *testing.T) {
		op := fundingAt(OperationL2Safe)
		now := time.Now().UTC()
		op.Status = OperationReorged
		op.IsCanonical = false
		op.ReorgDetectedAt = &now

		err := AuthorizeFinancialAction(
			ActionDispatchCourier,
			FinancialContext{
				Payment:          payment,
				FundingOperation: &op,
				SagaState:        saga,
			},
		)
		if !errors.Is(err, ErrFinancialActionBlocked) {
			t.Fatalf("expected rejection, got %v", err)
		}
	})

	t.Run("missing operation", func(t *testing.T) {
		err := AuthorizeFinancialAction(
			ActionDispatchCourier,
			FinancialContext{Payment: payment, SagaState: saga},
		)
		if !errors.Is(err, ErrFinancialActionBlocked) {
			t.Fatalf("expected rejection, got %v", err)
		}
	})
}
