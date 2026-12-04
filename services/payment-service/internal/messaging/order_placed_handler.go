package messaging

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

var (
	ErrInvalidOrderPlaced = errors.New("invalid order.placed event")
	ErrUnhandledEvent     = errors.New("event type has no business handler yet")
	uuidPattern           = regexp.MustCompile(`(?i)^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
)

const OrderPlacedConsumerName = "payment.order.placed"

type orderPlacedEnvelope struct {
	EventID       string `json:"eventId"`
	EventType     string `json:"eventType"`
	EventVersion  int    `json:"eventVersion"`
	OccurredAt    string `json:"occurredAt"`
	CorrelationID string `json:"correlationId"`
	AggregateID   string `json:"aggregateId"`
	Producer      string `json:"producer"`
	Payload       struct {
		OrderID         string `json:"orderId"`
		CustomerID      string `json:"customerId"`
		RestaurantID    string `json:"restaurantId"`
		Currency        string `json:"currency"`
		TotalMinorUnits string `json:"totalMinorUnits"`
	} `json:"payload"`
}

// parseOrderPlaced rejects unsupported types without consuming them. The
// consumer remains disabled on the shared queue until other handlers exist.
func parseOrderPlaced(routingKey string, body []byte) (orderPlacedEnvelope, int64, error) {
	var event orderPlacedEnvelope
	if routingKey != "order.placed" {
		return event, 0, fmt.Errorf("%w: routing key %q", ErrUnhandledEvent, routingKey)
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&event); err != nil {
		return event, 0, fmt.Errorf("%w: decode: %v", ErrInvalidOrderPlaced, err)
	}
	var extra any
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		return event, 0, fmt.Errorf("%w: extra JSON data", ErrInvalidOrderPlaced)
	}
	if event.EventType != routingKey || event.EventVersion != 1 || event.Producer != "order-service" {
		return event, 0, fmt.Errorf("%w: type, version or producer mismatch", ErrInvalidOrderPlaced)
	}
	for _, value := range []string{event.EventID, event.CorrelationID, event.AggregateID, event.Payload.OrderID, event.Payload.RestaurantID} {
		if !uuidPattern.MatchString(value) {
			return event, 0, fmt.Errorf("%w: malformed UUID", ErrInvalidOrderPlaced)
		}
	}
	if event.CorrelationID != event.Payload.OrderID || event.AggregateID != event.Payload.OrderID {
		return event, 0, fmt.Errorf("%w: order identifiers disagree", ErrInvalidOrderPlaced)
	}
	if !strings.HasSuffix(event.OccurredAt, "Z") {
		return event, 0, fmt.Errorf("%w: event timestamp is not UTC", ErrInvalidOrderPlaced)
	}
	if _, err := time.Parse(time.RFC3339, event.OccurredAt); err != nil {
		return event, 0, fmt.Errorf("%w: invalid timestamp", ErrInvalidOrderPlaced)
	}
	if strings.TrimSpace(event.Payload.CustomerID) == "" || event.Payload.Currency != "EUR" {
		return event, 0, fmt.Errorf("%w: invalid customer or currency", ErrInvalidOrderPlaced)
	}
	amount, err := strconv.ParseInt(event.Payload.TotalMinorUnits, 10, 64)
	if err != nil || amount <= 0 || event.Payload.TotalMinorUnits[0] == '0' || event.Payload.TotalMinorUnits[0] == '+' {
		return event, 0, fmt.Errorf("%w: invalid amount", ErrInvalidOrderPlaced)
	}
	return event, amount, nil
}

// ProcessOrderPlaced commits the processed ID and the Payment row together.
// A duplicate event is a successful no-op. No blockchain operation occurs here.
func ProcessOrderPlaced(ctx context.Context, pool *pgxpool.Pool, routingKey, messageID string, body []byte) error {
	if pool == nil {
		return errors.New("Payment database pool is required")
	}
	event, amount, err := parseOrderPlaced(routingKey, body)
	if err != nil {
		return err
	}
	if messageID != "" && messageID != event.EventID {
		return fmt.Errorf("%w: AMQP message ID does not match event ID", ErrInvalidOrderPlaced)
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin Payment transaction: %w", err)
	}
	defer tx.Rollback(ctx)

	isNew, err := MarkProcessedTx(ctx, tx, OrderPlacedConsumerName, event.EventID)
	if err != nil {
		return err
	}
	if isNew {
		result, err := tx.Exec(ctx, `
INSERT INTO public.payments (order_id, customer_id, restaurant_id, currency, total_minor_units, status)
VALUES ($1::uuid, $2, $3::uuid, $4, $5, 'FUNDING_PENDING')
ON CONFLICT (order_id) DO NOTHING`,
			event.Payload.OrderID, event.Payload.CustomerID, event.Payload.RestaurantID, event.Payload.Currency, amount)
		if err != nil {
			return fmt.Errorf("insert initial Payment: %w", err)
		}
		if result.RowsAffected() == 0 {
			// Same order with a new eventId: accept only an identical order snapshot.
			var customerID, restaurantID, currency string
			var existingAmount int64
			err := tx.QueryRow(ctx, `
SELECT customer_id, restaurant_id::text, currency, total_minor_units
FROM public.payments WHERE order_id = $1::uuid`, event.Payload.OrderID).
				Scan(&customerID, &restaurantID, &currency, &existingAmount)
			if err != nil {
				return fmt.Errorf("read existing Payment: %w", err)
			}
			if customerID != event.Payload.CustomerID || !strings.EqualFold(restaurantID, event.Payload.RestaurantID) || currency != event.Payload.Currency || existingAmount != amount {
				return fmt.Errorf("%w: conflicting initial Payment details for order", ErrInvalidOrderPlaced)
			}
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit Payment transaction: %w", err)
	}
	return nil
}
