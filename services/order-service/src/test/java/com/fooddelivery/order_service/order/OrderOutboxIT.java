package com.fooddelivery.order_service.order;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertNotNull;
import static org.junit.jupiter.api.Assertions.assertThrows;
import static org.junit.jupiter.api.Assertions.assertTrue;
import static org.junit.jupiter.api.Assertions.fail;
import static org.mockito.ArgumentMatchers.anyList;
import static org.mockito.ArgumentMatchers.eq;
import static org.mockito.Mockito.when;

import java.nio.file.Files;
import java.nio.file.Path;
import java.time.Duration;
import java.util.List;
import java.util.Map;
import java.util.UUID;
import java.util.concurrent.atomic.AtomicReference;

import org.junit.jupiter.api.BeforeEach;
import org.junit.jupiter.api.MethodOrderer;
import org.junit.jupiter.api.Order;
import org.junit.jupiter.api.Test;
import org.junit.jupiter.api.TestMethodOrder;
import org.springframework.amqp.core.Message;
import org.springframework.amqp.rabbit.core.RabbitTemplate;
import org.springframework.beans.factory.annotation.Autowired;
import org.springframework.boot.test.context.SpringBootTest;
import org.springframework.jdbc.core.JdbcTemplate;
import org.springframework.test.context.DynamicPropertyRegistry;
import org.springframework.test.context.DynamicPropertySource;
import org.springframework.test.context.bean.override.mockito.MockitoBean;
import org.springframework.transaction.PlatformTransactionManager;
import org.springframework.transaction.support.TransactionTemplate;
import org.springframework.test.annotation.DirtiesContext;
import org.testcontainers.junit.jupiter.Container;
import org.testcontainers.junit.jupiter.Testcontainers;
import org.testcontainers.postgresql.PostgreSQLContainer;
import org.testcontainers.rabbitmq.RabbitMQContainer;

import com.fooddelivery.order_service.grpc.client.RestaurantQuotationGrpcClient;
import com.fooddelivery.order_service.grpc.client.RestaurantQuotationGrpcClient.Quote;
import com.fooddelivery.order_service.grpc.client.RestaurantQuotationGrpcClient.QuotedLine;
import tools.jackson.databind.JsonNode;
import tools.jackson.databind.json.JsonMapper;

@Testcontainers
@TestMethodOrder(MethodOrderer.OrderAnnotation.class)
@DirtiesContext(classMode = DirtiesContext.ClassMode.AFTER_CLASS)
@SpringBootTest(
        webEnvironment = SpringBootTest.WebEnvironment.NONE,
        properties = {
            "spring.flyway.enabled=true",
            "spring.jpa.hibernate.ddl-auto=validate",
            "spring.datasource.driver-class-name=org.postgresql.Driver",
            "spring.grpc.server.port=0",
            "namastack.outbox.enabled=true",
            "namastack.outbox.jdbc.schema-name=order_service",
            "namastack.outbox.jdbc.schema-initialization.enabled=false",
            "namastack.outbox.processing.delete-completed-records=false",
            "namastack.outbox.retry.max-retries=20",
            "spring.rabbitmq.publisher-confirm-type=correlated",
            "spring.rabbitmq.publisher-returns=true",
            "spring.rabbitmq.template.mandatory=true"
        }
)
class OrderOutboxIT {
    private static final String EXCHANGE = "fd.events.v1";
    private static final String PAYMENT_QUEUE = "fd.payment.order-placed.v1";
    private static final String EVENT = "order.placed";
    private static final JsonMapper JSON = JsonMapper.builder().build();

    @Container
    static final PostgreSQLContainer postgres =
            new PostgreSQLContainer("postgres:16-alpine")
                    .withDatabaseName("order_service_db")
                    .withUsername("order_test")
                    .withPassword("order_test_password");

    @Container
    static final RabbitMQContainer rabbit =
            new RabbitMQContainer("rabbitmq:4-management-alpine")
                    .withAdminUser("outbox_test")
                    .withAdminPassword("outbox_test_password");

    @DynamicPropertySource
    static void containers(DynamicPropertyRegistry registry) {
        registry.add("spring.datasource.url", postgres::getJdbcUrl);
        registry.add("spring.datasource.username", postgres::getUsername);
        registry.add("spring.datasource.password", postgres::getPassword);
        registry.add("spring.rabbitmq.host", rabbit::getHost);
        registry.add("spring.rabbitmq.port", rabbit::getAmqpPort);
        registry.add("spring.rabbitmq.username", rabbit::getAdminUsername);
        registry.add("spring.rabbitmq.password", rabbit::getAdminPassword);
    }

    @Autowired private OrderService orderService;
    @Autowired private JdbcTemplate jdbc;
    @Autowired private RabbitTemplate rabbitTemplate;
    @Autowired private PlatformTransactionManager transactionManager;

    @MockitoBean
    private RestaurantQuotationGrpcClient quotationClient;

    @BeforeEach
    void configureBroker() {
        rabbitTemplate.execute(channel -> {
            channel.exchangeDeclare(EXCHANGE, "topic", true);
            channel.queueDeclare(PAYMENT_QUEUE, true, false, false,
                    Map.of("x-queue-type", "quorum"));
            channel.queueBind(PAYMENT_QUEUE, EXCHANGE, EVENT);
            channel.queuePurge(PAYMENT_QUEUE);
            return null;
        });
    }

    private OrderEntity createOrder() {
        String restaurantId = UUID.randomUUID().toString();
        when(quotationClient.quote(eq(restaurantId), anyList())).thenReturn(
                new Quote(
                        restaurantId,
                        "test-restaurant-owner-sub",
                        List.of(new QuotedLine(
                                "soup-1", "Soup", 1, 1500L, 1500L)),
                        1500L));

        return orderService.create(
                "test-customer-sub",
                restaurantId,
                List.of(new OrderService.CreateLine("soup-1", 1)));
    }

    private int countOrder(String orderId) {
        return jdbc.queryForObject(
                "SELECT COUNT(*) FROM public.orders WHERE id = ?",
                Integer.class, orderId);
    }

    private int countOutbox(String orderId) {
        return jdbc.queryForObject(
                "SELECT COUNT(*) FROM order_service.outbox_record WHERE record_key = ?",
                Integer.class, "order-" + orderId);
    }

    private String outboxStatus(String orderId) {
        return jdbc.queryForObject(
                "SELECT status FROM order_service.outbox_record WHERE record_key = ?",
                String.class, "order-" + orderId);
    }

    private void awaitCompleted(String orderId) throws InterruptedException {
        long deadline = System.nanoTime() + Duration.ofSeconds(100).toNanos();
        while (System.nanoTime() < deadline) {
            if ("COMPLETED".equals(outboxStatus(orderId))) {
                return;
            }
            Thread.sleep(500);
        }
        fail("Outbox record did not complete; final status=" + outboxStatus(orderId));
    }

    private void assertEvent(Message message, OrderEntity order, String artifactName)
            throws Exception {
        assertNotNull(message, "No message received by Payment queue");
        assertEquals(EVENT, message.getMessageProperties().getReceivedRoutingKey());

        JsonNode event = JSON.readTree(message.getBody());
        assertEquals(EVENT, event.path("eventType").asText());
        assertEquals(1, event.path("eventVersion").asInt());
        assertEquals("order-service", event.path("producer").asText());
        assertEquals(order.getId(), event.path("correlationId").asText());
        assertEquals(order.getId(), event.path("aggregateId").asText());
        assertEquals(order.getId(), event.path("payload").path("orderId").asText());
        assertEquals(order.getRestaurantId(),
                event.path("payload").path("restaurantId").asText());
        assertEquals(order.getCustomerSub(),
                event.path("payload").path("customerId").asText());
        assertEquals("EUR", event.path("payload").path("currency").asText());
        assertEquals("1500", event.path("payload").path("totalMinorUnits").asText());
        UUID.fromString(event.path("eventId").asText());
        UUID.fromString(event.path("payload").path("restaurantId").asText());
        assertTrue(event.path("occurredAt").asText().endsWith("Z"));

        Path output = Path.of("target", artifactName);
        Files.createDirectories(output.getParent());
        Files.write(output, message.getBody());
    }

    @Test
    @Order(1)
    void rollbackRemovesBothOrderAndOutboxRecord() {
        AtomicReference<String> id = new AtomicReference<>();
        TransactionTemplate tx = new TransactionTemplate(transactionManager);

        assertThrows(DeliberateRollback.class, () ->
                tx.executeWithoutResult(status -> {
                    OrderEntity saved = createOrder();
                    id.set(saved.getId());
                    throw new DeliberateRollback();
                }));

        assertNotNull(id.get());
        assertEquals(0, countOrder(id.get()));
        assertEquals(0, countOutbox(id.get()));
    }

    @Test
    @Order(2)
    void committedOrderIsPublishedToRabbitMQ() throws Exception {
        OrderEntity saved = createOrder();
        assertEquals(1, countOrder(saved.getId()));
        assertEquals(1, countOutbox(saved.getId()));
        awaitCompleted(saved.getId());

        Message delivered = rabbitTemplate.receive(PAYMENT_QUEUE, 30_000);
        assertEvent(delivered, saved, "order-placed-published.json");
    }

    @Test
    @Order(3)
    void committedEventSurvivesBrokerOutageAndRecovers() throws Exception {
        var stopped = rabbit.execInContainer("rabbitmqctl", "stop_app");
        assertEquals(0, stopped.getExitCode(), stopped.getStderr());

        OrderEntity saved;
        try {
            saved = createOrder();
            assertEquals(1, countOrder(saved.getId()));
            assertEquals(1, countOutbox(saved.getId()));
        } finally {
            var restarted = rabbit.execInContainer("rabbitmqctl", "start_app");
            assertEquals(0, restarted.getExitCode(), restarted.getStderr());
        }

        awaitCompleted(saved.getId());
        Message recovered = rabbitTemplate.receive(PAYMENT_QUEUE, 30_000);
        assertEvent(recovered, saved, "order-placed-recovered.json");
    }

    private static final class DeliberateRollback extends RuntimeException { }
}
