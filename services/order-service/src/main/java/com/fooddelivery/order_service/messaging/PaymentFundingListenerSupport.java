
package com.fooddelivery.order_service.messaging;

import com.rabbitmq.client.Channel;
import java.io.IOException;
import org.slf4j.Logger;
import org.slf4j.LoggerFactory;
import org.springframework.amqp.core.Message;
import org.springframework.stereotype.Component;

@Component
public class PaymentFundingListenerSupport {
    private static final Logger log =
            LoggerFactory.getLogger(PaymentFundingListenerSupport.class);
    private final PaymentFundingEventHandler handler;

    public PaymentFundingListenerSupport(PaymentFundingEventHandler handler) {
        this.handler = handler;
    }

    public void receive(
            String expectedType,
            Message message,
            Channel channel) throws IOException {
        long tag = message.getMessageProperties().getDeliveryTag();

        // Never acknowledge before the database transaction returns.
        try {
            handler.process(expectedType, message.getBody());
        } catch (InvalidPaymentEventException e) {
            log.warn("Dead-lettering invalid {} event: {}",
                    expectedType, e.getMessage());

            channel.basicReject(tag, false);
            return;
        } catch (RuntimeException e) {
            log.error("Retrying {} event after processing failure",
                    expectedType, e);

            channel.basicReject(tag, true);
            return;
        }

        channel.basicAck(tag, false);
    }
}
