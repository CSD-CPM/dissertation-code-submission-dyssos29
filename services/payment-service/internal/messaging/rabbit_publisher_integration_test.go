//go:build integration

package messaging

import (
	"context"
	urlpkg "net/url"
	"os"
	"testing"
	"time"

	amqp "github.com/rabbitmq/amqp091-go"
)

// Run ONLY in the isolated c302-payment-it RabbitMQ vhost.
func TestRabbitPublisherConfirmAndUnroutable(t *testing.T) {
	rawURL := os.Getenv("PAYMENT_TEST_RABBITMQ_URL")
	if rawURL == "" {
		t.Skip("PAYMENT_TEST_RABBITMQ_URL not set")
	}
	parsedURL, err := urlpkg.Parse(rawURL)
	if err != nil {
		t.Fatal(err)
	}
	if parsedURL.Path != "/c302-payment-it" {
		t.Fatal("refusing to publish in a non-test RabbitMQ vhost")
	}

	conn, err := amqp.Dial(rawURL)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	ch, err := conn.Channel()
	if err != nil {
		t.Fatal(err)
	}
	defer ch.Close()
	if err := ch.ExchangeDeclare(EventExchange, "topic", true, false, false, false, nil); err != nil {
		t.Fatal(err)
	}
	q, err := ch.QueueDeclare("", false, true, true, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := ch.QueueBind(q.Name, "payment.refunded", EventExchange, false, nil); err != nil {
		t.Fatal(err)
	}

	publisher := NewRabbitPublisher(rawURL)
	body := []byte(`{"eventId":"c302-rabbit-test","eventType":"payment.refunded"}`)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := publisher.PublishConfirmed(ctx, "payment.refunded", "c302-rabbit-test", body); err != nil {
		t.Fatalf("expected confirmed and routed event: %v", err)
	}
	msg, ok, err := ch.Get(q.Name, false)
	if err != nil || !ok {
		t.Fatalf("expected one routed message: ok=%v err=%v", ok, err)
	}
	if msg.MessageId != "c302-rabbit-test" || string(msg.Body) != string(body) {
		t.Fatalf("message identity or body changed: id=%q body=%s", msg.MessageId, msg.Body)
	}
	if err := msg.Ack(false); err != nil {
		t.Fatal(err)
	}

	// Only refund events have a binding in the test vhost.
	if err := publisher.PublishConfirmed(ctx, "payment.settled", "c302-unroutable", body); err == nil {
		t.Fatal("unroutable event must fail despite an exchange-level confirmation")
	}
}
