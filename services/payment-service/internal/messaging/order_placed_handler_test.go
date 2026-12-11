package messaging

import (
	"errors"
	"strings"
	"testing"
)

const sampleOrderPlaced = `{"eventId":"15f96973-de1b-5272-9370-39859e202325","eventType":"order.placed","eventVersion":1,"occurredAt":"2026-11-16T12:00:00Z","correlationId":"11111111-1111-4111-8111-111111111111","aggregateId":"11111111-1111-4111-8111-111111111111","producer":"order-service","payload":{"orderId":"11111111-1111-4111-8111-111111111111","customerId":"identity-platform-subject","restaurantId":"33333333-3333-4333-8333-333333333333","currency":"EUR","totalMinorUnits":"2000"}}`

func TestParseOrderPlaced(t *testing.T) {
	event, amount, err := parseOrderPlaced("order.placed", []byte(sampleOrderPlaced))
	if err != nil {
		t.Fatal(err)
	}
	if amount != 2000 || event.Payload.CustomerID != "identity-platform-subject" {
		t.Fatalf("unexpected event: %#v amount=%d", event, amount)
	}
}

func TestParseOrderPlacedRejectsInvalidOrUnhandled(t *testing.T) {
	if _, _, err := parseOrderPlaced("order.accepted", []byte(sampleOrderPlaced)); !errors.Is(err, ErrUnhandledEvent) {
		t.Fatalf("expected unhandled: %v", err)
	}
	invalid := strings.Replace(sampleOrderPlaced, `"totalMinorUnits":"2000"`, `"totalMinorUnits":"0"`, 1)
	if _, _, err := parseOrderPlaced("order.placed", []byte(invalid)); !errors.Is(err, ErrInvalidOrderPlaced) {
		t.Fatalf("expected invalid: %v", err)
	}
	invalid = strings.Replace(sampleOrderPlaced, `"producer":"order-service"`, `"producer":"payment-service"`, 1)
	if _, _, err := parseOrderPlaced("order.placed", []byte(invalid)); !errors.Is(err, ErrInvalidOrderPlaced) {
		t.Fatalf("expected invalid producer: %v", err)
	}
}
