package messaging

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"
)

const (
	EventPublicationQueue  = "event_publication"
	PublishDomainEventKind = "publish_domain_event"
)

// PublishDomainEventArgs retains the exact serialized event bytes.
// River stores job arguments in a PostgreSQL JSONB column. A []byte field
// is JSON-encoded as a Base64 string, avoiding JSONB reformatting the event.
// The worker decodes it back to the original bytes before publication.
type PublishDomainEventArgs struct {
	EventID   string `json:"eventId"`
	EventType string `json:"eventType"`
	Body      []byte `json:"body"`
}

func (PublishDomainEventArgs) Kind() string { return PublishDomainEventKind }

func (PublishDomainEventArgs) InsertOpts() river.InsertOpts {
	return river.InsertOpts{Queue: EventPublicationQueue, MaxAttempts: 25}
}

type ConfirmedPublisher interface {
	PublishConfirmed(ctx context.Context, eventType, eventID string, body []byte) error
}

type PublishDomainEventWorker struct {
	river.WorkerDefaults[PublishDomainEventArgs]
	Publisher ConfirmedPublisher
}

func (w *PublishDomainEventWorker) Work(ctx context.Context, job *river.Job[PublishDomainEventArgs]) error {
	if w.Publisher == nil {
		return errors.New("payment event publisher is not configured")
	}
	return w.Publisher.PublishConfirmed(ctx, job.Args.EventType, job.Args.EventID, job.Args.Body)
}

// PreparePaymentEvent performs a lightweight envelope check, not full JSON Schema validation.
// The domain transition must construct and validate its complete event before enqueueing.
func PreparePaymentEvent(eventJSON []byte) (PublishDomainEventArgs, error) {
	var envelope struct {
		EventID      string `json:"eventId"`
		EventType    string `json:"eventType"`
		EventVersion int    `json:"eventVersion"`
		Producer     string `json:"producer"`
	}

	if err := json.Unmarshal(eventJSON, &envelope); err != nil {
		return PublishDomainEventArgs{}, fmt.Errorf("decode payment event: %w", err)
	}
	if envelope.EventID == "" {
		return PublishDomainEventArgs{}, errors.New("missing eventId")
	}
	if envelope.EventVersion != 1 || envelope.Producer != "payment-service" {
		return PublishDomainEventArgs{}, errors.New("invalid payment event version or producer")
	}

	switch envelope.EventType {
	case "payment.escrow-funded", "payment.escrow-safe", "payment.funding-suspended",
		"payment.refund-suspended", "payment.settlement-suspended", "payment.refunded", "payment.settled":
	default:
		return PublishDomainEventArgs{}, fmt.Errorf("unsupported payment event type %q", envelope.EventType)
	}

	return PublishDomainEventArgs{
		EventID:   envelope.EventID,
		EventType: envelope.EventType,
		Body:      append([]byte(nil), eventJSON...),
	}, nil
}

// EnqueuePaymentEventTx must run with the SAME pgx transaction used to update payment state.
// It intentionally does not commit the transaction or contact RabbitMQ.
func EnqueuePaymentEventTx(ctx context.Context, client *river.Client[pgx.Tx], tx pgx.Tx, eventJSON []byte) error {
	args, err := PreparePaymentEvent(eventJSON)
	if err != nil {
		return err
	}
	if client == nil || tx == nil {
		return errors.New("River client and database transaction are required")
	}
	if _, err := client.InsertTx(ctx, tx, args, nil); err != nil {
		return fmt.Errorf("enqueue payment publication: %w", err)
	}
	return nil
}
