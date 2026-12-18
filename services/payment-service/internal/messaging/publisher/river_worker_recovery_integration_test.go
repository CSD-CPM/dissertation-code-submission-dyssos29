//go:build integration

package publisher

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	amqp "github.com/rabbitmq/amqp091-go"
	"github.com/riverqueue/river"
)

// TestRiverWorkerPublicationAndRecovery checks the actual River worker lifecycle.
// It requires the disposable payment_service_it_db and c302-payment-it RabbitMQ vhost.
// The unreachable publisher is intentional; the shared RabbitMQ broker is never stopped.
func TestRiverWorkerPublicationAndRecovery(t *testing.T) {
	databaseURL := os.Getenv("PAYMENT_TEST_DATABASE_URL")
	rabbitURL := os.Getenv("PAYMENT_TEST_RABBITMQ_URL")
	if databaseURL == "" || rabbitURL == "" {
		t.Fatal("set both PAYMENT_TEST_DATABASE_URL and PAYMENT_TEST_RABBITMQ_URL; refusing to skip this reliability test")
	}

	config, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	if config.ConnConfig.Database != "payment_service_it_db" {
		t.Fatalf("refusing to alter database %q", config.ConnConfig.Database)
	}
	parsedRabbitURL, err := url.Parse(rabbitURL)
	if err != nil || parsedRabbitURL == nil || parsedRabbitURL.Scheme != "amqp" || parsedRabbitURL.Path != "/c302-payment-it" {
		t.Fatalf("refusing to publish outside the c302-payment-it AMQP vhost")
	}

	ctx := context.Background()
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)

	var currentDatabase string
	if err := pool.QueryRow(ctx, "SELECT current_database()").Scan(&currentDatabase); err != nil {
		t.Fatal(err)
	}
	if currentDatabase != "payment_service_it_db" {
		t.Fatalf("connected to unexpected database %q", currentDatabase)
	}

	// Create a scoped business-state fixture to prove the same committed transaction
	// contains both a business row and the River publication job.
	_, err = pool.Exec(ctx, `CREATE TABLE IF NOT EXISTS public.c302_worker_recovery_test (
        event_id text PRIMARY KEY
    )`)
	if err != nil {
		t.Fatal(err)
	}

	rabbitConn, err := amqp.Dial(rabbitURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = rabbitConn.Close() })
	ch, err := rabbitConn.Channel()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ch.Close() })
	if err := ch.ExchangeDeclare(EventExchange, "topic", true, false, false, false, nil); err != nil {
		t.Fatal(err)
	}
	queue, err := ch.QueueDeclare("", false, true, true, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := ch.QueueBind(queue.Name, "payment.refunded", EventExchange, false, nil); err != nil {
		t.Fatal(err)
	}

	id1, event1 := syntheticRefundEvent(t)
	id2, event2 := syntheticRefundEvent(t)

	// Cleanup affects only this test's jobs and business rows in the test DB.
	t.Cleanup(func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_, err := pool.Exec(cleanupCtx,
			`DELETE FROM river.river_job WHERE kind=$1 AND args->>'eventId' IN ($2,$3)`,
			PublishDomainEventKind, id1, id2)
		if err != nil {
			t.Errorf("delete test River jobs: %v", err)
		}
		_, err = pool.Exec(cleanupCtx,
			`DELETE FROM public.c302_worker_recovery_test WHERE event_id IN ($1,$2)`, id1, id2)
		if err != nil {
			t.Errorf("delete test business rows: %v", err)
		}
		_, err = pool.Exec(cleanupCtx, `DROP TABLE IF EXISTS public.c302_worker_recovery_test`)
		if err != nil {
			t.Errorf("drop test business table: %v", err)
		}
	})

	t.Log("Scenario 1: a committed job is retained until its worker starts")
	// Insert without starting any River worker. This is the durable commit boundary.
	insertionClient, err := NewRiverClient(pool, rabbitURL)
	if err != nil {
		t.Fatal(err)
	}
	insertCommittedJob(t, ctx, pool, insertionClient, id1, event1)
	assertJob(t, pool, id1, "available", 0)

	// A: A newly started worker publishes the committed event and completes its job.
	workerA := startTestRiverClient(t, pool, rabbitURL)
	waitForJob(t, pool, id1, 35*time.Second, func(state string, attempt int) bool {
		return state == "completed" && attempt >= 1
	})
	assertAMQPMessage(t, ch, queue.Name, id1, event1)
	workerA() // Stop before starting a new worker client.

	t.Log("Scenario 2: simulate publication failure with unreachable AMQP endpoint")
	// B: The event commits while no worker is running.
	insertCommittedJob(t, ctx, pool, insertionClient, id2, event2)
	assertJob(t, pool, id2, "available", 0)

	// Simulate an unreachable RabbitMQ endpoint WITHOUT stopping the shared broker.
	// The test vhost and eventual delivery remain isolated from real service queues.
	brokenURL := "amqp://unused:unused@127.0.0.1:1/c302-payment-it"
	workerBroken := startTestRiverClient(t, pool, brokenURL)
	waitForJob(t, pool, id2, 35*time.Second, func(state string, attempt int) bool {
		return state == "retryable" && attempt >= 1
	})
	workerBroken()

	state, attempts := readJob(t, pool, id2)
	if (state != "retryable" && state != "available") || attempts < 1 {
		t.Fatalf("job not preserved for retry: state=%s attempts=%d", state, attempts)
	}
	assertNoAMQPMessage(t, ch, queue.Name)

	t.Log("Scenario 3: restart River client, recover previously failed job, preserve event identity")
	// C: Construct a NEW River client, mirroring a restarted worker process.
	// River's standard retry schedule makes the persisted job eligible again.
	workerRecovered := startTestRiverClient(t, pool, rabbitURL)
	waitForJob(t, pool, id2, 45*time.Second, func(state string, attempt int) bool {
		return state == "completed" && attempt >= 2
	})
	assertAMQPMessage(t, ch, queue.Name, id2, event2)
	workerRecovered()
}

func syntheticRefundEvent(t *testing.T) (string, []byte) {
	t.Helper()
	eventID := randomTestUUID(t)
	orderID := randomTestUUID(t)
	paymentID := randomTestUUID(t)
	// Synthetic example ONLY: the test does not claim that a real refund occurred.
	envelope := map[string]any{
		"eventId":       eventID,
		"eventType":     "payment.refunded",
		"eventVersion":  1,
		"occurredAt":    time.Now().UTC().Format(time.RFC3339Nano),
		"correlationId": orderID,
		"aggregateId":   paymentID,
		"producer":      "payment-service",
		"payload": map[string]any{
			"orderId":           orderID,
			"paymentId":         paymentID,
			"escrowId":          "0x" + strings.Repeat("ab", 32),
			"paymentRevision":   1,
			"refundTxHash":      "0x" + strings.Repeat("a", 64),
			"confirmationLevel": "L1_FINALIZED",
			"eurcBaseUnits":     "1500",
		},
	}
	data, err := json.Marshal(envelope)
	if err != nil {
		t.Fatal(err)
	}
	return eventID, data
}

func randomTestUUID(t *testing.T) string {
	t.Helper()
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		t.Fatal(err)
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	h := hex.EncodeToString(b[:])
	return fmt.Sprintf("%s-%s-%s-%s-%s", h[:8], h[8:12], h[12:16], h[16:20], h[20:])
}

func insertCommittedJob(t *testing.T, ctx context.Context, pool *pgxpool.Pool, client *river.Client[pgx.Tx], eventID string, body []byte) {
	t.Helper()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if _, err := tx.Exec(ctx,
		`INSERT INTO public.c302_worker_recovery_test(event_id) VALUES ($1)`, eventID); err != nil {
		t.Fatal(err)
	}
	if err := EnqueuePaymentEventTx(ctx, client, tx, body); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	var businessRows int
	if err := pool.QueryRow(ctx,
		`SELECT count(*) FROM public.c302_worker_recovery_test WHERE event_id=$1`,
		eventID).Scan(&businessRows); err != nil {
		t.Fatal(err)
	}
	if businessRows != 1 {
		t.Fatalf("committed business row missing: %s", eventID)
	}
}

func readJob(t *testing.T, pool *pgxpool.Pool, eventID string) (string, int) {
	t.Helper()
	var state string
	var attempt int
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	err := pool.QueryRow(ctx,
		`SELECT state::text, attempt FROM river.river_job WHERE kind=$1 AND args->>'eventId'=$2`,
		PublishDomainEventKind, eventID).Scan(&state, &attempt)
	if err != nil {
		t.Fatalf("read job %s: %v", eventID, err)
	}
	return state, attempt
}

func assertJob(t *testing.T, pool *pgxpool.Pool, eventID, expectedState string, expectedAttempts int) {
	t.Helper()
	state, attempt := readJob(t, pool, eventID)
	if state != expectedState || attempt != expectedAttempts {
		t.Fatalf("unexpected job %s: state=%q attempt=%d; want %q/%d", eventID, state, attempt, expectedState, expectedAttempts)
	}
}

func waitForJob(t *testing.T, pool *pgxpool.Pool, eventID string, timeout time.Duration, ready func(string, int) bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	var state string
	var attempts int
	for time.Now().Before(deadline) {
		state, attempts = readJob(t, pool, eventID)
		if ready(state, attempts) {
			return
		}
		if state == "discarded" || state == "cancelled" {
			t.Fatalf("job %s entered terminal failure state %s (attempt=%d)", eventID, state, attempts)
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for job %s: state=%s attempts=%d", eventID, state, attempts)
}

func startTestRiverClient(t *testing.T, pool *pgxpool.Pool, rabbitURL string) func() {
	t.Helper()
	client, err := NewRiverClient(pool, rabbitURL)
	if err != nil {
		t.Fatal(err)
	}
	if err := client.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	var once sync.Once
	stop := func() {
		once.Do(func() {
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			if err := client.Stop(ctx); err != nil {
				t.Errorf("stop River client: %v", err)
			}
		})
	}
	t.Cleanup(stop)
	return stop
}

func assertAMQPMessage(t *testing.T, ch *amqp.Channel, queueName, eventID string, body []byte) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		message, ok, err := ch.Get(queueName, false)
		if err != nil {
			t.Fatal(err)
		}
		if ok {
			if message.MessageId != eventID || message.Type != "payment.refunded" || !bytes.Equal(message.Body, body) {
				t.Fatalf("published event mismatch: messageId=%q type=%q body=%s", message.MessageId, message.Type, message.Body)
			}
			if err := message.Ack(false); err != nil {
				t.Fatal(err)
			}
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("RabbitMQ did not deliver event %s", eventID)
}

func assertNoAMQPMessage(t *testing.T, ch *amqp.Channel, queueName string) {
	t.Helper()
	message, ok, err := ch.Get(queueName, false)
	if err != nil {
		t.Fatal(err)
	}
	if ok {
		_ = message.Nack(false, true)
		t.Fatalf("unexpected message during unreachable-broker phase: %s", message.MessageId)
	}
}
