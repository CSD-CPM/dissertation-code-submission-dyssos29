package domain

import (
	"errors"
	"reflect"
	"testing"
	"time"
)

func testSagaState() PaymentSagaState {
	return PaymentSagaState{
		PaymentID:          validPayment().ID,
		RestaurantDecision: RestaurantUndecided,
	}
}

func sagaDecisionObservation(eventType string) SagaObservation {
	return SagaObservation{
		EventID:    "44444444-4444-4444-8444-444444444444",
		EventType:  eventType,
		OrderID:    validPayment().OrderID,
		Producer:   "order-service",
		OccurredAt: time.Date(2026, 12, 19, 0, 0, 0, 0, time.UTC),
	}
}

func sagaDeliveryObservation() SagaObservation {
	deliveryID := "55555555-5555-4555-8555-555555555555"
	return SagaObservation{
		EventID:    "66666666-6666-4666-8666-666666666666",
		EventType:  SagaDeliveryCompleted,
		OrderID:    validPayment().OrderID,
		Producer:   "delivery-test-simulator",
		DeliveryID: &deliveryID,
		OccurredAt: time.Date(2026, 12, 19, 1, 0, 0, 0, time.UTC),
	}
}

func applySagaObservationForTest(
	t *testing.T,
	state PaymentSagaState,
	observation SagaObservation,
) PaymentSagaState {
	t.Helper()

	result, err := state.ApplyObservation(observation)
	if err != nil {
		t.Fatal(err)
	}
	return result.State
}

func TestSagaObservationOrderIndependence(t *testing.T) {
	decision := sagaDecisionObservation(SagaOrderAccepted)
	delivery := sagaDeliveryObservation()

	accepted := applySagaObservationForTest(t, testSagaState(), decision)
	accepted = applySagaObservationForTest(t, accepted, delivery)
	delivered := applySagaObservationForTest(t, testSagaState(), delivery)
	delivered = applySagaObservationForTest(t, delivered, decision)

	if !reflect.DeepEqual(accepted, delivered) ||
		accepted.RestaurantDecision != RestaurantAccepted ||
		!accepted.HasDeliveryCompletion() {
		t.Fatalf("valid events produced different facts: %+v / %+v", accepted, delivered)
	}
}

func TestSagaObservationDuplicatesAndConflicts(t *testing.T) {
	accepted := applySagaObservationForTest(t, testSagaState(), sagaDecisionObservation(SagaOrderAccepted))
	delivered := applySagaObservationForTest(t, accepted, sagaDeliveryObservation())
	rejected := applySagaObservationForTest(t, testSagaState(), sagaDecisionObservation(SagaOrderRejected))

	duplicateDecision := sagaDecisionObservation(SagaOrderAccepted)
	duplicateDecision.EventID = "77777777-7777-4777-8777-777777777777"
	contradictoryDecision := sagaDecisionObservation(SagaOrderRejected)
	contradictoryDecision.EventID = duplicateDecision.EventID
	duplicateDelivery := sagaDeliveryObservation()
	duplicateDelivery.EventID = "88888888-8888-4888-8888-888888888888"
	otherDelivery := duplicateDelivery
	otherID := "99999999-9999-4999-8999-999999999999"
	otherDelivery.DeliveryID = &otherID

	tests := []struct {
		name     string
		before   PaymentSagaState
		incoming SagaObservation
		reason   SagaConflictReason
		changed  bool
	}{
		{"exact duplicate decision", accepted, sagaDecisionObservation(SagaOrderAccepted), "", false},
		{"semantic duplicate decision", accepted, duplicateDecision, "", false},
		{"contradictory decision", accepted, contradictoryDecision, SagaConflictingDecision, false},
		{"semantic duplicate delivery", delivered, duplicateDelivery, "", false},
		{"another delivery", delivered, otherDelivery, SagaConflictingDelivery, false},
		{"delivery after rejection", rejected, sagaDeliveryObservation(), SagaRejectedOrderDelivery, true},
		{"rejection after delivery", applySagaObservationForTest(t, testSagaState(), sagaDeliveryObservation()), contradictoryDecision, SagaRejectedOrderDelivery, true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result, err := tt.before.ApplyObservation(tt.incoming)
			if err != nil || result.ConflictReason != tt.reason || result.Changed != tt.changed {
				t.Fatalf("unexpected result %+v, %v", result, err)
			}
			if !tt.changed && !reflect.DeepEqual(tt.before, result.State) {
				t.Fatal("original business evidence overwritten")
			}
			if tt.reason == SagaRejectedOrderDelivery &&
				(result.State.RestaurantDecision != RestaurantRejected || !result.State.HasDeliveryCompletion()) {
				t.Fatal("both independent contradictory facts must be preserved")
			}
		})
	}
}

func TestSagaObservationRejectsIncompleteEvidence(t *testing.T) {
	incomplete := sagaDeliveryObservation()
	incomplete.DeliveryID = nil

	_, err := testSagaState().ApplyObservation(incomplete)
	if !errors.Is(err, ErrInvalidSagaObservation) {
		t.Fatalf("expected invalid observation, got %v", err)
	}

	incomplete = sagaDeliveryObservation()
	incomplete.Producer = "order-service"
	_, err = testSagaState().ApplyObservation(incomplete)
	if !errors.Is(err, ErrInvalidSagaObservation) {
		t.Fatalf("expected invalid producer, got %v", err)
	}

	invalid := testSagaState()
	invalid.RestaurantDecision = RestaurantAccepted
	if !errors.Is(invalid.Validate(), ErrInvalidSagaState) {
		t.Fatal("accepted decision without event evidence must fail")
	}

	invalid = testSagaState()
	invalid.DeliveryID = sagaDeliveryObservation().DeliveryID
	if !errors.Is(invalid.Validate(), ErrInvalidSagaState) {
		t.Fatal("partial delivery evidence must fail")
	}
}

func TestFinancialAuthorizationRejectsUnboundSagaEvidence(t *testing.T) {
	payment := validPayment()
	payment.Status = PaymentFunded
	funding := fundingAt(OperationL2Included)
	state := applySagaObservationForTest(t, testSagaState(), sagaDecisionObservation(SagaOrderRejected))
	state.PaymentID = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"

	err := AuthorizeFinancialAction(
		ActionStartRefund,
		FinancialContext{
			Payment:          payment,
			FundingOperation: &funding,
			SagaState:        state,
		},
	)
	if !errors.Is(err, ErrFinancialActionBlocked) {
		t.Fatalf("expected mismatched Payment rejection, got %v", err)
	}
}

func TestSagaRequiredOperation(t *testing.T) {
	undecided := testSagaState()
	accepted := applySagaObservationForTest(t, undecided, sagaDecisionObservation(SagaOrderAccepted))
	rejected := applySagaObservationForTest(t, undecided, sagaDecisionObservation(SagaOrderRejected))

	for _, tt := range []struct {
		name     string
		state    PaymentSagaState
		required OperationType
	}{
		{"undecided", undecided, ""},
		{"delivery alone", applySagaObservationForTest(t, undecided, sagaDeliveryObservation()), ""},
		{"acceptance alone", accepted, ""},
		{"accepted and delivered", applySagaObservationForTest(t, accepted, sagaDeliveryObservation()), OperationSettlement},
		{"rejected", rejected, OperationRefund},
		{"rejected and delivered", applySagaObservationForTest(t, rejected, sagaDeliveryObservation()), ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, exists := tt.state.RequiredOperation()
			if got != tt.required || exists != (tt.required != "") {
				t.Fatalf("got %q (%t), expected %q", got, exists, tt.required)
			}
		})
	}
}
