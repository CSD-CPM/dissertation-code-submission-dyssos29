
package com.fooddelivery.order_service.messaging;

import static org.junit.jupiter.api.Assertions.*;
import java.time.Instant;
import java.util.UUID;
import org.junit.jupiter.api.Test;

class OrderEventFactoryTest {
    private final OrderEventFactory factory = new OrderEventFactory();

    private static final String ORDER_ID =
            "11111111-1111-4111-8111-111111111111";

    private static final String RESTAURANT_ID =
            "33333333-3333-4333-8333-333333333333";

    @Test
    void createsValidPlacedEnvelope() {
        SagaEvent event = factory.placed(
                ORDER_ID,
                "customer-123",
                RESTAURANT_ID,
                2000L
        );

        assertEquals("order.placed", event.eventType());
        assertEquals(1, event.eventVersion());
        assertEquals("order-service", event.producer());
        assertEquals(ORDER_ID, event.correlationId());
        assertEquals(ORDER_ID, event.aggregateId());

        assertDoesNotThrow(
                () -> UUID.fromString(event.eventId())
        );

        assertTrue(
                event.occurredAt().endsWith("Z")
        );

        assertDoesNotThrow(
                () -> Instant.parse(event.occurredAt())
        );

        assertEquals(
                "EUR",
                event.payload().get("currency")
        );

        assertEquals(
                "2000",
                event.payload().get("totalMinorUnits")
        );

        assertEquals(
                RESTAURANT_ID,
                event.payload().get("restaurantId")
        );
    }

    @Test
    void createsAcceptedEvent() {
        SagaEvent event = factory.accepted(ORDER_ID);

        assertEquals("order.accepted", event.eventType());
        assertEquals(ORDER_ID, event.payload().get("orderId"));
        assertEquals(1, event.payload().size());
    }

    @Test
    void createsRejectedEvent() {
        SagaEvent event = factory.rejected(
                ORDER_ID,
                "Restaurant cannot fulfill the order"
        );

        assertEquals("order.rejected", event.eventType());
        assertEquals(
                "Restaurant cannot fulfill the order",
                event.payload().get("reason")
        );
    }

    @Test
    void rejectsNonPositiveOrderTotals() {
        assertThrows(
                IllegalArgumentException.class,
                () -> factory.placed(
                        ORDER_ID,
                        "customer-123",
                        RESTAURANT_ID,
                        0L
                )
        );
    }

    @Test
    void generatesDifferentEventIds() {
        SagaEvent first = factory.accepted(ORDER_ID);
        SagaEvent second = factory.accepted(ORDER_ID);

        assertNotEquals(first.eventId(), second.eventId());
    }

    @Test
    void rejectsNullOrderId() {
        assertThrows(
                IllegalArgumentException.class,
                () -> factory.accepted(null)
        );
    }

    @Test
    void rejectsBlankOrderId() {
        assertThrows(
                IllegalArgumentException.class,
                () -> factory.accepted("   ")
        );
    }

    @Test
    void rejectsMalformedOrderId() {
        assertThrows(
                IllegalArgumentException.class,
                () -> factory.accepted("invalid-uuid")
        );
    }

    @Test
    void rejectsNullRestaurantId() {
        assertThrows(
                IllegalArgumentException.class,
                () -> factory.placed(
                        ORDER_ID,
                        "customer-123",
                        null,
                        2000L
                )
        );
    }
}
