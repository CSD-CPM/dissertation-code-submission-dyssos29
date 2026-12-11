package messaging

import (
	"context"
	"errors"
	"fmt"
	"net"
	"time"

	amqp "github.com/rabbitmq/amqp091-go"
)

const EventExchange = "fd.events.v1"

// RabbitPublisher publishes one event per channel with mandatory routing and
// publisher confirmation. It is intentionally simple for the prototype.
type RabbitPublisher struct {
	url string
}

func NewRabbitPublisher(url string) *RabbitPublisher {
	return &RabbitPublisher{url: url}
}

func (p *RabbitPublisher) PublishConfirmed(ctx context.Context, eventType, eventID string, body []byte) error {
	if p.url == "" || eventType == "" || eventID == "" || len(body) == 0 {
		return errors.New("missing RabbitMQ URL or event fields")
	}

	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	conn, err := amqp.DialConfig(p.url, amqp.Config{
		Heartbeat: 10 * time.Second,
		Dial: func(network, address string) (net.Conn, error) {
			return (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, network, address)
		},
	})
	if err != nil {
		return fmt.Errorf("connect to RabbitMQ: %w", err)
	}
	defer conn.Close()

	channel, err := conn.Channel()
	if err != nil {
		return fmt.Errorf("open RabbitMQ channel: %w", err)
	}
	defer channel.Close()

	if err := channel.Confirm(false); err != nil {
		return fmt.Errorf("enable RabbitMQ publisher confirms: %w", err)
	}

	// Use a buffered return channel so an unroutable basic.return cannot block
	// the client's delivery of the subsequent basic.ack.
	returns := channel.NotifyReturn(make(chan amqp.Return, 1))

	confirmation, err := channel.PublishWithDeferredConfirmWithContext(
		ctx,
		EventExchange,
		eventType, // topic routing key
		true,      // mandatory: detect unroutable messages
		false,
		amqp.Publishing{
			ContentType:  "application/json",
			DeliveryMode: amqp.Persistent,
			MessageId:    eventID,
			Type:         eventType,
			Body:         body,
		},
	)
	if err != nil {
		return fmt.Errorf("publish payment event: %w", err)
	}
	if confirmation == nil {
		return errors.New("RabbitMQ publisher confirmation not enabled")
	}

	acknowledged, err := confirmation.WaitContext(ctx)
	if err != nil {
		return fmt.Errorf("wait for RabbitMQ confirmation: %w", err)
	}
	if !acknowledged {
		return errors.New("RabbitMQ negatively acknowledged payment event")
	}

	// On one channel with one outstanding message, RabbitMQ sends basic.return
	// (when unroutable) before its publisher confirmation.
	select {
	case returned := <-returns:
		return fmt.Errorf("RabbitMQ unroutable event: code=%d reason=%s", returned.ReplyCode, returned.ReplyText)
	default:
		return nil
	}
}
