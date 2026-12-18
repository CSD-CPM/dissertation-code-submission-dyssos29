
package com.fooddelivery.order_service.messaging;

import com.fooddelivery.order_service.order.OrderRepository;
import java.util.UUID;
import org.springframework.stereotype.Service;
import org.springframework.transaction.annotation.Transactional;
import tools.jackson.databind.JsonNode;

@Service
public class PaymentFundingEventHandler {
    public static final String ESCROW_FUNDED = "payment.escrow-funded";
    public static final String FUNDING_SUSPENDED = "payment.funding-suspended";

    private final OrderRepository orders;
    private final ProcessedMessageRepository processedMessages;
    private final PaymentEventSchemaValidator schemaValidator;

    public PaymentFundingEventHandler(
            OrderRepository orders,
            ProcessedMessageRepository processedMessages,
            PaymentEventSchemaValidator schemaValidator) {
        this.orders = orders;
        this.processedMessages = processedMessages;
        this.schemaValidator = schemaValidator;
    }

    @Transactional
    public void process(String expectedType, byte[] body) {
        PaymentEvent event = parse(expectedType, body);

        // Serialize concurrent updates to the same order.
        var order = orders.findByIdForUpdate(event.orderId())
                .orElseThrow(() -> new IllegalStateException(
                        "Payment event references an unknown order: "
                                + event.orderId()));

        // Deduplication and order state update share one transaction.
        boolean firstDelivery = processedMessages
                .markInCurrentTransaction(
                        "order-service." + event.type(),
                        event.eventId());

        if (!firstDelivery) {
            return;
        }

        // Stale payment revisions are ignored by OrderEntity.
        if (ESCROW_FUNDED.equals(event.type())) {
            order.applyFundingConfirmed(event.revision());
        } else {
            order.applyFundingSuspended(event.revision());
        }
    }

    private PaymentEvent parse(String expectedType, byte[] body) {
        // Validate against the corresponding Draft 2020-12 schema.
        JsonNode root = schemaValidator.validate(expectedType, body);

        JsonNode payload = root.path("payload");

        UUID eventId = UUID.fromString(
                root.path("eventId").asText());
        UUID aggregateId = UUID.fromString(
                root.path("aggregateId").asText());
        UUID correlationId = UUID.fromString(
                root.path("correlationId").asText());
        UUID paymentId = UUID.fromString(
                payload.path("paymentId").asText());
        UUID orderId = UUID.fromString(
                payload.path("orderId").asText());

        // Payment events identify the Payment aggregate, not the Order aggregate.
        if (!aggregateId.equals(paymentId)) {
            throw new InvalidPaymentEventException(
                    "Aggregate ID does not match payment ID");
        }

        // The Order ID correlates the events belonging to the same Saga.
        if (!correlationId.equals(orderId)) {
            throw new InvalidPaymentEventException(
                    "Correlation ID does not match order ID");
        }

        // Check the event really corresponds to the listener's queue.
        if (!expectedType.equals(root.path("eventType").asText())) {
            throw new InvalidPaymentEventException(
                    "Unexpected payment event type");
        }

        long revision = payload.path("paymentRevision").longValue();

        return new PaymentEvent(
                eventId,
                expectedType,
                orderId.toString(),
                revision);
    }

    private record PaymentEvent(
            UUID eventId,
            String type,
            String orderId,
            long revision) {}
}
