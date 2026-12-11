
package com.fooddelivery.order_service.messaging;

import java.util.Map;
import java.util.Objects;

/**
 * Shared JSON envelope for versioned Saga events.
 *
 * The field names must match contracts/events/v1.
 */
public record SagaEvent(
        String eventId,
        String eventType,
        int eventVersion,
        String occurredAt,
        String correlationId,
        String aggregateId,
        String producer,
        Map<String, Object> payload
) {
    public SagaEvent {
        Objects.requireNonNull(eventId);
        Objects.requireNonNull(eventType);
        Objects.requireNonNull(occurredAt);
        Objects.requireNonNull(correlationId);
        Objects.requireNonNull(aggregateId);
        Objects.requireNonNull(producer);
        payload = Map.copyOf(Objects.requireNonNull(payload));
    }
}
