package messaging

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/riverqueue/river"
)

type spyPublisher struct {
	eventType string
	eventID   string
	body      string
	err       error
}

func (p *spyPublisher) PublishConfirmed(_ context.Context, eventType, eventID string, body []byte) error {
	p.eventType, p.eventID, p.body = eventType, eventID, string(body)
	return p.err
}

const paymentFixture = `{"eventId":"11111111-1111-4111-8111-111111111111","eventType":"payment.escrow-funded","eventVersion":1,"producer":"payment-service","payload":{}}`

func TestPreparePaymentEventPreservesOriginalJSON(t *testing.T) {
	args, err := PreparePaymentEvent([]byte(paymentFixture))
	if err != nil {
		t.Fatal(err)
	}
	if args.EventType != "payment.escrow-funded" || args.EventID != "11111111-1111-4111-8111-111111111111" {
		t.Fatalf("unexpected args: %+v", args)
	}
	if string(args.Body) != paymentFixture {
		t.Fatalf("body changed: %s", args.Body)
	}
	if args.Kind() != PublishDomainEventKind || args.InsertOpts().Queue != EventPublicationQueue {
		t.Fatal("wrong River job configuration")
	}
	encoded, err := json.Marshal(args)
	if err != nil || !json.Valid(encoded) {
		t.Fatalf("args must serialize to JSON: %v", err)
	}
	// River persists job arguments in PostgreSQL JSONB. The body must be
	// encoded as a JSON string (Base64), not as a nested JSON object.
	var stored struct {
		Body string `json:"body"`
	}
	if err := json.Unmarshal(encoded, &stored); err != nil || stored.Body == "" {
		t.Fatalf("job arguments must store the event as a Base64 string: %v", err)
	}
	var recovered PublishDomainEventArgs
	if err := json.Unmarshal(encoded, &recovered); err != nil {
		t.Fatalf("decode persisted job arguments: %v", err)
	}
	if !bytes.Equal(recovered.Body, []byte(paymentFixture)) {
		t.Fatalf("the serialized event bytes changed on job argument round-trip")
	}
}

func TestPreparePaymentEventRejectsInvalidInputs(t *testing.T) {
	inputs := []string{
		`{`,
		`{"eventId":"","eventType":"payment.escrow-funded","eventVersion":1,"producer":"payment-service"}`,
		`{"eventId":"x","eventType":"order.placed","eventVersion":1,"producer":"payment-service"}`,
		`{"eventId":"x","eventType":"payment.refunded","eventVersion":2,"producer":"payment-service"}`,
		`{"eventId":"x","eventType":"payment.refunded","eventVersion":1,"producer":"order-service"}`,
	}
	for _, input := range inputs {
		if _, err := PreparePaymentEvent([]byte(input)); err == nil {
			t.Fatalf("expected rejection of %s", input)
		}
	}
}

func TestPublishJobUsesStableEventIdentityAndPropagatesFailures(t *testing.T) {
	publisher := &spyPublisher{}
	worker := &PublishDomainEventWorker{Publisher: publisher}
	job := &river.Job[PublishDomainEventArgs]{Args: PublishDomainEventArgs{
		EventID: "event-1", EventType: "payment.refunded", Body: []byte(`{"eventId":"event-1"}`),
	}}
	if err := worker.Work(context.Background(), job); err != nil {
		t.Fatal(err)
	}
	if publisher.eventID != "event-1" || publisher.eventType != "payment.refunded" || publisher.body != `{"eventId":"event-1"}` {
		t.Fatal("publisher did not receive the original event")
	}
	publisher.err = errors.New("broker unavailable")
	if err := worker.Work(context.Background(), job); err == nil {
		t.Fatal("worker should return publication failures to River")
	}
}
