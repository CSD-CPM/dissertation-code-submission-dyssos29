//go:build integration

package consumer

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/dyssos29/food-delivery-platform/services/payment-service/internal/messaging/publisher"
	"github.com/jackc/pgx/v5/pgxpool"
	amqp "github.com/rabbitmq/amqp091-go"
)

func testUUID(t *testing.T) string {
	t.Helper()
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		t.Fatal(err)
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x", b[:4], b[4:6], b[6:8], b[8:10], b[10:])
}

func TestOrderPlacedConsumerEndToEnd(t *testing.T) {
	dbURL := os.Getenv("PAYMENT_TEST_DATABASE_URL")
	rabbitURL := os.Getenv("PAYMENT_TEST_RABBITMQ_URL")
	if dbURL == "" || rabbitURL == "" {
		t.Fatal("both PAYMENT_TEST_* URLs are required")
	}
	parsedRabbit, err := url.Parse(rabbitURL)
	if err != nil || parsedRabbit.Path != "/c302-payment-it" {
		t.Fatal("Rabbit URL must target c302-payment-it test vhost")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 35*time.Second)
	defer cancel()
	pool, err := pgxpool.New(ctx, dbURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	var database string
	if err := pool.QueryRow(ctx, "SELECT current_database()").Scan(&database); err != nil {
		t.Fatal(err)
	}
	if database != "payment_service_it_db" {
		t.Fatalf("unsafe database: %s", database)
	}

	conn, err := amqp.Dial(rabbitURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	channel, err := conn.Channel()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = channel.Close() })
	if err := channel.ExchangeDeclare(publisher.EventExchange, "topic", true, false, false, false, nil); err != nil {
		t.Fatal(err)
	}
	queue := "c302.order.placed.it." + testUUID(t)
	if _, err := channel.QueueDeclare(queue, true, false, false, false, nil); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { channel.QueueDelete(queue, false, false, false) })
	if err := channel.QueueBind(queue, "order.placed", publisher.EventExchange, false, nil); err != nil {
		t.Fatal(err)
	}

	consumerCtx, consumerCancel := context.WithCancel(ctx)
	consumerStopped := make(chan error, 1)
	go func() { consumerStopped <- RunOrderPlacedConsumer(consumerCtx, pool, rabbitURL, queue) }()
	t.Cleanup(func() {
		consumerCancel()
		select {
		case <-consumerStopped:
		case <-time.After(5 * time.Second):
		}
	})
	until := time.Now().Add(5 * time.Second)
	for {
		inspect, inspectErr := channel.QueueInspect(queue)
		if inspectErr != nil {
			t.Fatal(inspectErr)
		}
		if inspect.Consumers > 0 {
			break
		}
		if time.Now().After(until) {
			t.Fatal("consumer did not subscribe")
		}
		time.Sleep(50 * time.Millisecond)
	}

	orderID, eventID := testUUID(t), testUUID(t)
	restaurantID := testUUID(t)
	envelope := map[string]any{
		"eventId": eventID, "eventType": "order.placed", "eventVersion": 1,
		"occurredAt": "2026-12-04T12:00:00Z", "correlationId": orderID,
		"aggregateId": orderID, "producer": "order-service",
		"payload": map[string]any{
			"orderId": orderID, "customerId": "it-customer", "restaurantId": restaurantID,
			"currency": "EUR", "totalMinorUnits": "1500",
		},
	}
	body, err := json.Marshal(envelope)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		cleanupCtx, done := context.WithTimeout(context.Background(), 5*time.Second)
		defer done()
		pool.Exec(cleanupCtx, "DELETE FROM public.payments WHERE order_id=$1::uuid", orderID)
		pool.Exec(cleanupCtx, "DELETE FROM public.processed_messages WHERE consumer_name=$1 AND event_id=$2::uuid", OrderPlacedConsumerName, eventID)
	}()
	for range 2 { // publish identical event twice to exercise deduplication
		if err := channel.PublishWithContext(ctx, publisher.EventExchange, "order.placed", true, false,
			amqp.Publishing{ContentType: "application/json", DeliveryMode: amqp.Persistent, Type: "order.placed", MessageId: eventID, Body: body}); err != nil {
			t.Fatal(err)
		}
	}
	until = time.Now().Add(12 * time.Second)
	for {
		var payments, markers int
		err1 := pool.QueryRow(ctx, "SELECT COUNT(*) FROM public.payments WHERE order_id=$1::uuid", orderID).Scan(&payments)
		err2 := pool.QueryRow(ctx, "SELECT COUNT(*) FROM public.processed_messages WHERE consumer_name=$1 AND event_id=$2::uuid", OrderPlacedConsumerName, eventID).Scan(&markers)
		inspect, inspectErr := channel.QueueInspect(queue)
		if err1 != nil || err2 != nil || inspectErr != nil {
			t.Fatalf("database/queue check: %v %v %v", err1, err2, inspectErr)
		}
		if payments == 1 && markers == 1 && inspect.Messages == 0 {
			break
		}
		select {
		case err := <-consumerStopped:
			t.Fatalf("consumer exited: %v", err)
		default:
		}
		if time.Now().After(until) {
			t.Fatalf("expected one Payment and marker with empty ready queue, got payments=%d markers=%d queued=%d", payments, markers, inspect.Messages)
		}
		time.Sleep(100 * time.Millisecond)
	}
	// Verify the exact initial status, without blockchain changes.
	var status string
	if err := pool.QueryRow(ctx, "SELECT status FROM public.payments WHERE order_id=$1::uuid", orderID).Scan(&status); err != nil {
		t.Fatal(err)
	}
	if !strings.EqualFold(status, "FUNDING_PENDING") {
		t.Fatalf("unexpected Payment status %q", status)
	}

	// Different eventId, conflicting amount: reject AND rollback the marker.
	conflictingID := testUUID(t)
	t.Cleanup(func() {
		cleanupCtx, done := context.WithTimeout(context.Background(), 5*time.Second)
		defer done()
		_, _ = pool.Exec(cleanupCtx, "DELETE FROM public.processed_messages WHERE consumer_name=$1 AND event_id=$2::uuid", OrderPlacedConsumerName, conflictingID)
	})
	envelope["eventId"] = conflictingID
	envelope["payload"].(map[string]any)["totalMinorUnits"] = "1700"
	conflictingBody, err := json.Marshal(envelope)
	if err != nil {
		t.Fatal(err)
	}
	if err := ProcessOrderPlaced(ctx, pool, "order.placed", conflictingID, conflictingBody); err == nil {
		t.Fatal("conflicting order snapshot unexpectedly accepted")
	}
	var conflictingMarkers int
	if err := pool.QueryRow(ctx, "SELECT COUNT(*) FROM public.processed_messages WHERE consumer_name=$1 AND event_id=$2::uuid", OrderPlacedConsumerName, conflictingID).Scan(&conflictingMarkers); err != nil {
		t.Fatal(err)
	}
	if conflictingMarkers != 0 {
		t.Fatal("failed transaction committed a processed marker")
	}
}
