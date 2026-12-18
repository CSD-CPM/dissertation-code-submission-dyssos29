package com.fooddelivery.order_service.messaging;

import com.rabbitmq.client.Channel;
import java.io.IOException;
import org.springframework.amqp.core.Message;
import org.springframework.amqp.rabbit.annotation.RabbitListener;
import org.springframework.boot.autoconfigure.condition.ConditionalOnProperty;
import org.springframework.stereotype.Component;

@Component
@ConditionalOnProperty(
        prefix = "order.messaging",
        name = "funding-suspended-consumer-enabled",
        havingValue = "true",
        matchIfMissing = false)
public class FundingSuspendedConsumer {
    private final PaymentFundingListenerSupport support;

    public FundingSuspendedConsumer(PaymentFundingListenerSupport support) {
        this.support = support;
    }

    @RabbitListener(
            queues = "fd.order.funding-suspended.v1",
            ackMode = "MANUAL")
    public void receive(Message message, Channel channel)
            throws IOException {
        support.receive(
                PaymentFundingEventHandler.FUNDING_SUSPENDED,
                message,
                channel);
    }
}
