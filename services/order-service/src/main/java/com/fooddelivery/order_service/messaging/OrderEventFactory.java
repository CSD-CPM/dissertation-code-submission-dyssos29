
package com.fooddelivery.order_service.messaging;

import java.time.Instant;
import java.util.LinkedHashMap;
import java.util.Map;
import java.util.UUID;
import org.springframework.stereotype.Component;

@Component
public final class OrderEventFactory {
    private static final String PRODUCER = "order-service";
    private static final int EVENT_VERSION = 1;

    public SagaEvent placed(
            String orderId,
            String customerId,
            String restaurantId,
            long totalMinorUnits
    ) {
        String id = validateUuid(orderId, "orderId");
        String restaurant = validateUuid(restaurantId, "restaurantId");

        if (customerId == null || customerId.isBlank()) {
            throw new IllegalArgumentException(
                    "customerId must not be null or blank"
            );
        }

        if (totalMinorUnits <= 0) {
            throw new IllegalArgumentException(
                    "totalMinorUnits must be positive"
            );
        }

        return create(
                "order.placed",
                id,
                Map.of(
                        "orderId", id,
                        "customerId", customerId,
                        "restaurantId", restaurant,
                        "currency", "EUR",
                        "totalMinorUnits",
                        Long.toString(totalMinorUnits)
                )
        );
    }

    public SagaEvent accepted(String orderId) {
        String id = validateUuid(orderId, "orderId");

        return create(
                "order.accepted",
                id,
                Map.of("orderId", id)
        );
    }

    public SagaEvent rejected(String orderId, String reason) {
        String id = validateUuid(orderId, "orderId");

        Map<String, Object> payload =
                new LinkedHashMap<>();

        payload.put("orderId", id);

        if (reason != null) {
            if (reason.isBlank() || reason.length() > 256) {
                throw new IllegalArgumentException(
                        "reason must contain 1 to 256 characters"
                );
            }
            payload.put("reason", reason);
        }

        return create(
                "order.rejected",
                id,
                payload
        );
    }

    private SagaEvent create(
            String eventType,
            String orderId,
            Map<String, Object> payload
    ) {
        return new SagaEvent(
                UUID.randomUUID().toString(),
                eventType,
                EVENT_VERSION,
                Instant.now().toString(),
                orderId,
                orderId,
                PRODUCER,
                payload
        );
    }

    private String validateUuid(String value, String fieldName) {
        if (value == null || value.isBlank()) {
            throw new IllegalArgumentException(
                    fieldName + " must not be null or blank"
            );
        }

        try {
            return UUID.fromString(value).toString();
        } catch (IllegalArgumentException e) {
            throw new IllegalArgumentException(
                    fieldName + " must be a valid UUID", e
            );
        }
    }
}
