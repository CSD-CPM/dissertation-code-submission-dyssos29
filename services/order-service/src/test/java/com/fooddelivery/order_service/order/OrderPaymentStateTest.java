
package com.fooddelivery.order_service.order;

import static org.junit.jupiter.api.Assertions.*;
import java.util.List;
import org.junit.jupiter.api.Test;

class OrderPaymentStateTest {
    private OrderEntity newOrder() {
        return new OrderEntity(
                "customer-1",
                "restaurant-1",
                "owner-1",
                List.of(new OrderItemSnapshot(
                        "item-1", "Test Item", 1, 1000, 1000)),
                1000);
    }

    @Test
    void fundingConfirmationGrantsEligibility() {
        OrderEntity order = newOrder();

        assertTrue(order.applyFundingConfirmed(1));
        assertTrue(order.isFundingEligible());
        assertFalse(order.isFinancialHold());
        assertEquals(1, order.getPaymentRevision());
    }

    @Test
    void fundingSuspensionRevokesEligibility() {
        OrderEntity order = newOrder();

        order.applyFundingConfirmed(1);
        assertTrue(order.applyFundingSuspended(2));
        assertFalse(order.isFundingEligible());
        assertTrue(order.isFinancialHold());
        assertEquals(2, order.getPaymentRevision());
    }

    @Test
    void olderAndDuplicateRevisionsAreIgnored() {
        OrderEntity order = newOrder();

        order.applyFundingSuspended(3);

        assertFalse(order.applyFundingConfirmed(2));
        assertFalse(order.applyFundingConfirmed(3));
        assertFalse(order.isFundingEligible());
        assertTrue(order.isFinancialHold());
        assertEquals(3, order.getPaymentRevision());
    }

    @Test
    void newerFundingConfirmationRestoresEligibility() {
        OrderEntity order = newOrder();

        order.applyFundingConfirmed(1);
        order.applyFundingSuspended(2);

        assertTrue(order.applyFundingConfirmed(3));
        assertTrue(order.isFundingEligible());
        assertFalse(order.isFinancialHold());
        assertEquals(3, order.getPaymentRevision());
    }

    @Test
    void rejectedOrderCannotRegainEligibility() {
        OrderEntity order = newOrder();

        order.setStatus(OrderState.REJECTED);

        assertTrue(order.applyFundingConfirmed(1));
        assertFalse(order.isFundingEligible());
        assertTrue(order.isFinancialHold());
        assertEquals(OrderState.REJECTED, order.getStatus());
    }

    @Test
    void invalidRevisionIsRejected() {
        OrderEntity order = newOrder();

        assertThrows(IllegalArgumentException.class,
                () -> order.applyFundingConfirmed(0));
        assertThrows(IllegalArgumentException.class,
                () -> order.applyFundingSuspended(-1));
    }
}
