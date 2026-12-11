package messaging

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	amqp "github.com/rabbitmq/amqp091-go"
)

const PaymentOrderPlacedQueue = "fd.payment.order-placed.v1"

// RunOrderPlacedConsumer intentionally handles ONE event type. Do not enable
// it on the shared fd.payment.events.v1 queue until the remaining event types
// have real handlers; unsupported events remain unacknowledged on exit.
func RunOrderPlacedConsumer(ctx context.Context, pool *pgxpool.Pool, rabbitURL, queue string) error {
	if queue == "" || rabbitURL == "" {
		return errors.New("RabbitMQ queue and URL are required")
	}
	conn, err := amqp.Dial(rabbitURL)
	if err != nil {
		return fmt.Errorf("connect Payment consumer: %w", err)
	}
	defer conn.Close()
	ch, err := conn.Channel()
	if err != nil {
		return fmt.Errorf("open Payment consumer channel: %w", err)
	}
	defer ch.Close()
	if err := ch.Qos(1, 0, false); err != nil {
		return fmt.Errorf("configure prefetch: %w", err)
	}
	deliveries, err := ch.Consume(queue, "", false, false, false, false, nil)
	if err != nil {
		return fmt.Errorf("consume Payment queue %s: %w", queue, err)
	}
	slog.Info("Payment consumer subscribed", "queue", queue)
	for {
		select {
		case <-ctx.Done():
			return nil
		case msg, ok := <-deliveries:
			if !ok {
				return errors.New("Payment consumer delivery channel closed")
			}
			handleCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
			handleErr := ProcessOrderPlaced(handleCtx, pool, msg.RoutingKey, msg.MessageId, msg.Body)
			cancel()
			switch {
			case handleErr == nil:
				if err := msg.Ack(false); err != nil {
					return fmt.Errorf("ack committed Payment message: %w", err)
				}
			case errors.Is(handleErr, ErrInvalidOrderPlaced):
				slog.Warn("rejecting invalid order.placed event", "error", handleErr)
				if err := msg.Reject(false); err != nil {
					return fmt.Errorf("reject malformed event: %w", err)
				}
			default:
				// On an unhandled valid event or a transient DB failure, close
				// this channel without acking. RabbitMQ will redeliver later.
				// This avoids immediate requeue loops and false business success.
				return fmt.Errorf("Payment consumer stopped with unacked event: %w", handleErr)
			}
		}
	}
}
