
package com.fooddelivery.order_service.messaging;

import io.namastack.outbox.rabbit.RabbitOutboxRouting;
import org.springframework.context.annotation.Bean;
import org.springframework.context.annotation.Configuration;

@Configuration
public class RabbitOutboxConfiguration {
    @Bean
    public RabbitOutboxRouting rabbitOutboxRouting() {
        return RabbitOutboxRouting.builder()
                .defaults(route -> {
                    route.target("fd.events.v1");

                    route.key((payload, metadata) -> {
                        if (!(payload instanceof SagaEvent event)) {
                            throw new IllegalArgumentException(
                                    "Unsupported RabbitMQ outbox payload: "
                                            + payload.getClass().getName()
                            );
                        }

                        return event.eventType();
                    });
                })
                .build();
    }
}
