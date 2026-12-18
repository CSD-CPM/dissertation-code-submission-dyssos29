
package com.fooddelivery.order_service.messaging;

import io.namastack.outbox.Outbox;
import org.springframework.stereotype.Service;
import org.springframework.transaction.annotation.Propagation;
import org.springframework.transaction.annotation.Transactional;

@Service
public class OrderSagaEventScheduler {
    private final Outbox outbox;
    private final OrderEventFactory eventFactory;

    public OrderSagaEventScheduler(Outbox outbox, OrderEventFactory eventFactory) {
        this.outbox = outbox;
        this.eventFactory = eventFactory;
    }

    @Transactional(propagation = Propagation.MANDATORY)
    public void schedulePlaced(
            String orderId,
            String customerId,
            String restaurantId,
            long totalMinorUnits
    ) {
        schedule(eventFactory.placed(
                orderId,
                customerId,
                restaurantId,
                totalMinorUnits
        ));
    }

    @Transactional(propagation = Propagation.MANDATORY)
    public void scheduleAccepted(String orderId) {
        schedule(eventFactory.accepted(orderId));
    }

    @Transactional(propagation = Propagation.MANDATORY)
    public void scheduleRejected(String orderId, String reason) {
        schedule(eventFactory.rejected(orderId, reason));
    }

    private void schedule(SagaEvent event) {
        outbox.schedule(
                event,
                "order-" + event.aggregateId()
        );
    }
}
