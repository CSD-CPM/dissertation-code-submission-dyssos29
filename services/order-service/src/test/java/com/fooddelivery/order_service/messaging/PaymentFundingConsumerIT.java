
package com.fooddelivery.order_service.messaging;

import static org.junit.jupiter.api.Assertions.*;
import com.fooddelivery.order_service.order.OrderEntity;
import com.fooddelivery.order_service.order.OrderItemSnapshot;
import com.fooddelivery.order_service.order.OrderRepository;
import com.fooddelivery.order_service.order.OrderService;
import com.fooddelivery.order_service.order.OrderState;
import java.nio.charset.StandardCharsets;
import java.time.Duration;
import java.util.List;
import java.util.Map;
import java.util.UUID;
import java.util.function.BooleanSupplier;
import java.util.concurrent.CountDownLatch;
import java.util.concurrent.ExecutorService;
import java.util.concurrent.Executors;
import java.util.concurrent.Future;
import java.util.concurrent.TimeUnit;
import org.junit.jupiter.api.Test;
import org.springframework.amqp.core.BindingBuilder;
import org.springframework.amqp.core.Declarables;
import org.springframework.amqp.core.DirectExchange;
import org.springframework.amqp.core.Queue;
import org.springframework.amqp.core.TopicExchange;
import org.springframework.amqp.core.Message;
import org.springframework.amqp.core.MessageProperties;
import org.springframework.amqp.rabbit.core.RabbitTemplate;
import org.springframework.beans.factory.annotation.Autowired;
import org.springframework.boot.test.context.SpringBootTest;
import org.springframework.boot.test.context.TestConfiguration;
import org.springframework.context.annotation.Bean;
import org.springframework.jdbc.core.JdbcTemplate;
import org.springframework.test.annotation.DirtiesContext;
import org.springframework.test.context.DynamicPropertyRegistry;
import org.springframework.test.context.DynamicPropertySource;
import org.springframework.transaction.PlatformTransactionManager;
import org.springframework.transaction.support.TransactionTemplate;
import org.testcontainers.junit.jupiter.Container;
import org.testcontainers.junit.jupiter.Testcontainers;
import org.testcontainers.postgresql.PostgreSQLContainer;
import org.testcontainers.rabbitmq.RabbitMQContainer;
import tools.jackson.databind.JsonNode;
import tools.jackson.databind.json.JsonMapper;
import java.util.concurrent.atomic.AtomicInteger;
import org.springframework.test.context.bean.override.mockito.MockitoSpyBean;
import static org.mockito.ArgumentMatchers.any;
import static org.mockito.ArgumentMatchers.anyString;
import static org.mockito.ArgumentMatchers.eq;
import static org.mockito.Mockito.doAnswer;

@Testcontainers
@DirtiesContext(classMode = DirtiesContext.ClassMode.AFTER_CLASS)
@SpringBootTest(
        webEnvironment = SpringBootTest.WebEnvironment.NONE,
        properties = {
            "spring.flyway.enabled=true",
            "spring.jpa.hibernate.ddl-auto=validate",
            "spring.datasource.driver-class-name=org.postgresql.Driver",
            "spring.grpc.server.port=0",
            "order.messaging.escrow-funded-consumer-enabled=true",
            "order.messaging.funding-suspended-consumer-enabled=true",
            "namastack.outbox.processing.delete-completed-records=false"
        })
class PaymentFundingConsumerIT {
    private static final String EXCHANGE = "fd.events.v1";
    private static final String FUNDED_QUEUE =
            "fd.order.escrow-funded.v1";
    private static final String SUSPENDED_QUEUE =
            "fd.order.funding-suspended.v1";
    private static final String DLQ =
            "fd.order.events.dlq.v1";
    private static final String ACCEPTED_QUEUE =
            "fd.test.order-accepted.v1";
    private static final JsonMapper JSON =
            JsonMapper.builder().build();

    @Container
    static final PostgreSQLContainer postgres =
            new PostgreSQLContainer("postgres:16-alpine")
                    .withDatabaseName("order_service_db")
                    .withUsername("order_test")
                    .withPassword("order_test_password");

    @Container
    static final RabbitMQContainer rabbit =
            new RabbitMQContainer("rabbitmq:4-management-alpine")
                    .withAdminUser("order_consumer_test")
                    .withAdminPassword("order_consumer_test_password");

    @DynamicPropertySource
    static void containers(DynamicPropertyRegistry registry) {
        registry.add("spring.datasource.url",
                postgres::getJdbcUrl);
        registry.add("spring.datasource.username",
                postgres::getUsername);
        registry.add("spring.datasource.password",
                postgres::getPassword);
        registry.add("spring.rabbitmq.host",
                rabbit::getHost);
        registry.add("spring.rabbitmq.port",
                rabbit::getAmqpPort);
        registry.add("spring.rabbitmq.username",
                rabbit::getAdminUsername);
        registry.add("spring.rabbitmq.password",
                rabbit::getAdminPassword);
    }

    @TestConfiguration
    static class TestBrokerTopology {
        @Bean
        Declarables fundingTopology() {
            TopicExchange events =
                    new TopicExchange(EXCHANGE, true, false);

            DirectExchange dlx =
                    new DirectExchange("fd.events.dlx.v1",
                            true, false);

            Map<String, Object> args = Map.of(
                    "x-queue-type", "quorum",
                    "x-delivery-limit", 5,
                    "x-dead-letter-exchange",
                    "fd.events.dlx.v1",
                    "x-dead-letter-routing-key",
                    "order.failed");

            Queue funded =
                    new Queue(FUNDED_QUEUE, true,
                            false, false, args);

            Queue suspended =
                    new Queue(SUSPENDED_QUEUE, true,
                            false, false, args);

            Queue deadLetters = new Queue(
                    DLQ, true, false, false,
                    Map.of("x-queue-type", "quorum"));

            Queue accepted = new Queue(
                    ACCEPTED_QUEUE, true, false, false,
                    Map.of("x-queue-type", "quorum"));

            return new Declarables(
                    events,
                    dlx,
                    funded,
                    suspended,
                    deadLetters,
                    accepted,
                    BindingBuilder.bind(funded)
                            .to(events)
                            .with("payment.escrow-funded"),
                    BindingBuilder.bind(suspended)
                            .to(events)
                            .with("payment.funding-suspended"),
                    BindingBuilder.bind(deadLetters)
                            .to(dlx)
                            .with("order.failed"),
                    BindingBuilder.bind(accepted)
                            .to(events)
                            .with("order.accepted"));
        }
    }

    @Autowired
    private OrderRepository orders;
    @Autowired
    private OrderService orderService;
    @Autowired
    private RabbitTemplate rabbitTemplate;
    @Autowired
    private JdbcTemplate jdbc;
    @Autowired
    private PaymentFundingEventHandler fundingHandler;
    @Autowired
    private PlatformTransactionManager transactionManager;
    @MockitoSpyBean
    private PaymentEventSchemaValidator schemaValidator;

    private OrderEntity createOrder() {
        OrderEntity order = new OrderEntity(
                "test-customer",
                UUID.randomUUID().toString(),
                "test-owner",
                List.of(new OrderItemSnapshot(
                        "item-1", "Test Item",
                        1, 1500L, 1500L)),
                1500L);

        return orders.saveAndFlush(order);
    }

    private String event(
            String type,
            String orderId,
            UUID eventId,
            long revision) {
        return event(
                type,
                orderId,
                UUID.randomUUID(),
                eventId,
                revision);
    }

    private String event(
            String type,
            String orderId,
            UUID paymentId,
            UUID eventId,
            long revision) {
        String specificFields = switch (type) {
            case "payment.escrow-funded" -> """
                    "confirmationLevel":"L2_INCLUDED",
                    "fundingTxHash":"%s",
                    "eurcBaseUnits":"15000000"
                    """.formatted("0x" + "a".repeat(64));
            case "payment.funding-suspended" -> """
                    "reasonCode":"REORG_SUSPECTED"
                    """;

            default -> throw new IllegalArgumentException(type);
        };

        return """
                {
                    "eventId":"%s",
                    "eventType":"%s",
                    "eventVersion":1,
                    "occurredAt":"2026-12-06T00:00:00Z",
                    "correlationId":"%s",
                    "aggregateId":"%s",
                    "producer":"payment-service",
                    "payload":{
                        "paymentId":"%s",
                        "orderId":"%s",
                        "escrowId":"%s",
                        "paymentRevision":%d,
                        %s
                    }
                }
                """.formatted(
                eventId,
                type,
                orderId,
                paymentId,
                paymentId,
                orderId,
                "0x" + "ab".repeat(32),
                revision,
                specificFields);
    }

    private String confirmedSuspension(
            String orderId,
            UUID paymentId,
            UUID eventId,
            long revision) {
        return event("payment.funding-suspended", orderId,
                paymentId, eventId, revision).replace(
                "\"reasonCode\":\"REORG_SUSPECTED\"",
                """
                "reasonCode":"REORG_CONFIRMED",
                "operationId":"%s",
                "holdId":"%s",
                "transactionHash":"%s",
                "receiptBlockNumber":122,
                "receiptBlockHash":"%s"
                """.formatted(UUID.randomUUID(), UUID.randomUUID(),
                        "0x" + "a".repeat(64),
                        "0x" + "b".repeat(64)));
    }

    private void publish(String type, String payload) {
        MessageProperties properties = new MessageProperties();
        properties.setContentType(MessageProperties.CONTENT_TYPE_JSON);
        Message message = new Message(
                payload.getBytes(StandardCharsets.UTF_8),
                properties);

        rabbitTemplate.send(EXCHANGE, type, message);
    }

    private void await(BooleanSupplier condition)
            throws InterruptedException {
        long deadline = System.nanoTime()
                + Duration.ofSeconds(20).toNanos();

        while (System.nanoTime() < deadline) {
            if (condition.getAsBoolean()) {
                return;
            }
            Thread.sleep(100);
        }

        fail("Timed out waiting for consumer state change");
    }

    private long revision(String orderId) {
        return jdbc.queryForObject(
                "SELECT payment_revision FROM public.orders WHERE id = ?",
                Long.class,
                orderId);
    }

    private boolean eligible(String orderId) {
        return jdbc.queryForObject(
                "SELECT funding_eligible FROM public.orders WHERE id = ?",
                Boolean.class,
                orderId);
    }

    private boolean held(String orderId) {
        return jdbc.queryForObject(
                "SELECT financial_hold FROM public.orders WHERE id = ?",
                Boolean.class,
                orderId);
    }

    private int processed(UUID eventId) {
        return jdbc.queryForObject("""
                SELECT count(*)
                FROM public.processed_messages
                WHERE event_id = ?::uuid
                """, Integer.class, eventId.toString());
    }

    private void assertDeadLettered(String eventType, String payload) {
        byte[] expected = payload.getBytes(StandardCharsets.UTF_8);

        publish(eventType, payload);

        Message deadLetter = rabbitTemplate.receive(DLQ, 20_000);

        assertNotNull(deadLetter,
                "Expected schema-invalid event in DLQ");
        assertArrayEquals(expected, deadLetter.getBody());
    }

    private void observeConcurrentValidation(CountDownLatch bothValidated) {
        doAnswer(invocation -> {
            Object result = invocation.callRealMethod();
            bothValidated.countDown();
            return result;
        }).when(schemaValidator).validate(
                anyString(),
                any(byte[].class));
    }

    private void publishFundingEvents(
            String orderId,
            UUID paymentId,
            UUID fundedEventId,
            UUID suspendedEventId) {
        publish(
                "payment.escrow-funded",
                event(
                        "payment.escrow-funded",
                        orderId,
                        paymentId,
                        fundedEventId,
                        10));

        publish(
                "payment.funding-suspended",
                event(
                        "payment.funding-suspended",
                        orderId,
                        paymentId,
                        suspendedEventId,
                        11));
    }

    private HeldOrderLock holdOrderLock(String orderId)
            throws Exception {
        ExecutorService executor = Executors.newSingleThreadExecutor();
        CountDownLatch acquired = new CountDownLatch(1);
        CountDownLatch release = new CountDownLatch(1);
        TransactionTemplate tx = new TransactionTemplate(transactionManager);

        Future<?> future = executor.submit(() ->
                tx.executeWithoutResult(status -> {
                    jdbc.queryForObject(
                            """
                            SELECT id
                            FROM public.orders
                            WHERE id = ?
                            FOR UPDATE
                            """,
                            String.class,
                            orderId);

                    acquired.countDown();

                    try {
                        if (!release.await(25, TimeUnit.SECONDS)) {
                            throw new IllegalStateException(
                                    "Timed out holding order row lock");
                        }
                    } catch (InterruptedException e) {
                        Thread.currentThread().interrupt();
                        throw new IllegalStateException(
                                "Row-lock holder interrupted", e);
                    }
                }));

        if (!acquired.await(10, TimeUnit.SECONDS)) {
            release.countDown();
            executor.shutdownNow();
            throw new IllegalStateException(
                    "Test transaction failed to acquire row lock");
        }

        return new HeldOrderLock(executor, future, release);
    }

    private record HeldOrderLock(
            ExecutorService executor,
            Future<?> future,
            CountDownLatch release)
            implements AutoCloseable {
        @Override
        public void close() throws Exception {
            release.countDown();

            try {
                future.get(30, TimeUnit.SECONDS);
            } finally {
                executor.shutdownNow();
            }
        }
    }

    private void assertDeadLetterReason(Message message, String expectedReason) {
        Object reason = message.getMessageProperties()
                .getHeaders()
                .get("x-first-death-reason");

        assertNotNull(reason, "Missing dead-letter reason");
        assertEquals(expectedReason, reason.toString());
    }

    @Test
    void confirmedFundingPermitsRestaurantAcceptance()
            throws Exception {
        OrderEntity order = createOrder();
        UUID eventId = UUID.randomUUID();

        publish("payment.escrow-funded",
                event("payment.escrow-funded",
                        order.getId(), eventId, 1));

        await(() -> revision(order.getId()) == 1);

        assertTrue(eligible(order.getId()));
        assertFalse(held(order.getId()));
        assertEquals(1, processed(eventId));

        OrderEntity accepted = orderService.updateStatus(
                "test-owner",
                order.getId(),
                OrderState.ACCEPTED);

        assertEquals(OrderState.ACCEPTED,
                accepted.getStatus());

        var message = rabbitTemplate.receive(
                ACCEPTED_QUEUE, 20_000);

        assertNotNull(message,
                "order.accepted event was not published");

        JsonNode published =
                JSON.readTree(message.getBody());

        assertEquals("order.accepted",
                published.path("eventType").asText());
        assertEquals(order.getId(),
                published.path("payload")
                        .path("orderId").asText());
    }

    @Test
    void suspensionRevokesEligibilityAndBlocksAcceptance()
            throws Exception {
        OrderEntity order = createOrder();
        UUID paymentId = UUID.randomUUID();

        publish("payment.escrow-funded",
                event("payment.escrow-funded",
                        order.getId(),
                        paymentId,
                        UUID.randomUUID(),
                        1));

        await(() -> revision(order.getId()) == 1);

        publish("payment.funding-suspended",
                confirmedSuspension(order.getId(), paymentId,
                        UUID.randomUUID(), 2));

        await(() -> revision(order.getId()) == 2);

        assertFalse(eligible(order.getId()));
        assertTrue(held(order.getId()));

        var exception = assertThrows(
                io.grpc.StatusRuntimeException.class,
                () -> orderService.updateStatus(
                        "test-owner",
                        order.getId(),
                        OrderState.ACCEPTED));

        assertEquals(
                io.grpc.Status.Code.FAILED_PRECONDITION,
                exception.getStatus().getCode());
    }

    @Test
    void duplicateAndOlderEventsDoNotOverwriteNewerState()
            throws Exception {
        OrderEntity order = createOrder();
        UUID paymentId = UUID.randomUUID();
        UUID suspensionId = UUID.randomUUID();

        String suspension = event(
                "payment.funding-suspended",
                order.getId(),
                paymentId,
                suspensionId,
                5);

        publish("payment.funding-suspended", suspension);
        await(() -> revision(order.getId()) == 5);

        // Same event ID: consumer idempotency.
        publish("payment.funding-suspended", suspension);

        // Different event ID, but older revision.
        UUID staleId = UUID.randomUUID();

        publish("payment.escrow-funded",
                event("payment.escrow-funded",
                        order.getId(),
                        paymentId,
                        staleId,
                        4));

        await(() -> processed(staleId) == 1);

        assertEquals(5, revision(order.getId()));
        assertFalse(eligible(order.getId()));
        assertTrue(held(order.getId()));
        assertEquals(1, processed(suspensionId));
    }

    @Test
    void invalidJsonIsDeadLettered() throws Exception {
        byte[] invalid = "not-json"
                .getBytes(StandardCharsets.UTF_8);

        MessageProperties properties = new MessageProperties();
        properties.setContentType(MessageProperties.CONTENT_TYPE_JSON);
        rabbitTemplate.send(
                EXCHANGE,
                "payment.escrow-funded",
                new Message(invalid, properties));

        var deadLetter = rabbitTemplate.receive(
                DLQ, 20_000);

        assertNotNull(deadLetter,
                "Invalid event did not reach Order Service DLQ");
        assertArrayEquals(invalid,
                deadLetter.getBody());
    }

    @Test
    void invalidUuidIsRejectedBySchema() {
        OrderEntity order = createOrder();

        String valid = event(
                "payment.escrow-funded",
                order.getId(),
                UUID.randomUUID(),
                1);

        String invalid = valid.replace(
                "\"paymentId\":\"",
                "\"paymentId\":\"not-a-uuid-");

        assertDeadLettered("payment.escrow-funded", invalid);
        assertEquals(0, revision(order.getId()));
    }

    @Test
    void invalidTimestampIsRejectedBySchema() {
        OrderEntity order = createOrder();

        String valid = event(
                "payment.escrow-funded",
                order.getId(),
                UUID.randomUUID(),
                1);

        String invalid = valid.replace(
                "2026-12-06T00:00:00Z",
                "2026-99-99T00:00:00Z");

        assertDeadLettered("payment.escrow-funded", invalid);
        assertEquals(0, revision(order.getId()));
    }

    @Test
    void duplicateJsonPropertiesAreRejected() {
        OrderEntity order = createOrder();

        String valid = event(
                "payment.escrow-funded",
                order.getId(),
                UUID.randomUUID(),
                1);

        String invalid = valid.replace(
                "\"paymentRevision\":1",
                "\"paymentRevision\":1,\"paymentRevision\":2");

        assertDeadLettered("payment.escrow-funded", invalid);
        assertEquals(0, revision(order.getId()));
    }

    @Test
    void missingRequiredFieldIsRejectedBySchema() {
        OrderEntity order = createOrder();

        String valid = event(
                "payment.funding-suspended",
                order.getId(),
                UUID.randomUUID(),
                1);

        String invalid = valid.replace(
                "\"reasonCode\":\"REORG_SUSPECTED\"",
                "\"unknownField\":\"example\"");

        assertDeadLettered("payment.funding-suspended", invalid);
        assertEquals(0, revision(order.getId()));
    }

    @Test
    void confirmedSuspensionRequiresReceiptEvidence() {
        OrderEntity order = createOrder();
        UUID eventId = UUID.randomUUID();

        String invalid = event("payment.funding-suspended",
                order.getId(), eventId, 1).replace(
                "REORG_SUSPECTED", "REORG_CONFIRMED");

        assertDeadLettered("payment.funding-suspended", invalid);
        assertEquals(0, revision(order.getId()));
        assertEquals(0, processed(eventId));
    }

    @Test
    void invalidEscrowIdentifierIsRejectedBySchema() {
        OrderEntity order = createOrder();
        UUID eventId = UUID.randomUUID();
        String invalid = event("payment.escrow-funded",
                order.getId(), eventId, 1).replace(
                "0x" + "ab".repeat(32), "test-escrow");

        assertDeadLettered("payment.escrow-funded", invalid);
        assertEquals(0, revision(order.getId()));
        assertEquals(0, processed(eventId));
    }

    @Test
    void failedDatabaseUpdateRollsBackProcessedMessage() {
        OrderEntity order = createOrder();
        UUID eventId = UUID.randomUUID();

        byte[] body = event(
                "payment.escrow-funded",
                order.getId(),
                eventId,
                1).getBytes(StandardCharsets.UTF_8);

        // Reject the funding eligibility update at the database level.
        jdbc.execute("""
                ALTER TABLE public.orders
                ADD CONSTRAINT test_reject_funding
                CHECK (
                    id <> '%s'
                    OR funding_eligible = FALSE
                ) NOT VALID
                """.formatted(order.getId()));

        try {
            // The transaction must fail when PostgreSQL rejects
            // the updated order row.
            assertThrows(RuntimeException.class, () ->
                    fundingHandler.process(
                            "payment.escrow-funded",
                            body));

            // Neither the payment state nor the idempotency
            // record should have been committed.
            assertEquals(0, revision(order.getId()));
            assertFalse(eligible(order.getId()));
            assertFalse(held(order.getId()));
            assertEquals(0, processed(eventId));
        } finally {
            // Restore the database regardless of test outcome.
            jdbc.execute("""
                    ALTER TABLE public.orders
                    DROP CONSTRAINT test_reject_funding
                    """);
        }
    }

    @Test
    void transientConsumerFailureIsRedeliveredAndProcessed()
            throws Exception {
        OrderEntity order = createOrder();
        UUID eventId = UUID.randomUUID();
        AtomicInteger attempts = new AtomicInteger();

        // On the first attempt, validate normally, then simulate
        // a transient exception. Subsequent attempts succeed.
        doAnswer(invocation -> {
            Object result = invocation.callRealMethod();

            if (attempts.incrementAndGet() == 1) {
                throw new IllegalStateException(
                        "Simulated transient consumer failure");
            }

            return result;
        }).when(schemaValidator).validate(
                eq("payment.escrow-funded"),
                any(byte[].class));

        publish(
                "payment.escrow-funded",
                event(
                        "payment.escrow-funded",
                        order.getId(),
                        eventId,
                        1));

        // Wait until the redelivered message has committed.
        await(() ->
                attempts.get() >= 2
                && revision(order.getId()) == 1
                && processed(eventId) == 1);
        assertEquals(2, attempts.get());
        assertEquals(1, revision(order.getId()));
        assertTrue(eligible(order.getId()));
        assertFalse(held(order.getId()));
        assertEquals(1, processed(eventId));
    }

    @Test
    void concurrentFundingAndSuspensionPreserveNewestRevision()
            throws Exception {
        OrderEntity order = createOrder();
        String orderId = order.getId();

        UUID paymentId = UUID.randomUUID();
        UUID fundedEventId = UUID.randomUUID();
        UUID suspendedEventId = UUID.randomUUID();

        CountDownLatch bothValidated = new CountDownLatch(2);
        observeConcurrentValidation(bothValidated);

        try (HeldOrderLock lock = holdOrderLock(orderId)) {
            publishFundingEvents(
                    orderId,
                    paymentId,
                    fundedEventId,
                    suspendedEventId);

            assertTrue(
                    bothValidated.await(15, TimeUnit.SECONDS),
                    "Both consumers did not reach validation");
            assertEquals(0, revision(orderId));
            assertEquals(0, processed(fundedEventId));
            assertEquals(0, processed(suspendedEventId));
        }

        await(() ->
                processed(fundedEventId) == 1
                && processed(suspendedEventId) == 1);
        assertEquals(11, revision(orderId));
        assertFalse(eligible(orderId));
        assertTrue(held(orderId));
        assertEquals(1, processed(fundedEventId));
        assertEquals(1, processed(suspendedEventId));
    }

    @Test
    void unknownOrderIsDeadLetteredAfterRetryExhaustion() {
        String unknownOrderId = UUID.randomUUID().toString();
        UUID eventId = UUID.randomUUID();

        String payload = event(
                "payment.escrow-funded",
                unknownOrderId,
                eventId,
                1);

        // Publish a structurally valid event for a nonexistent order.
        publish("payment.escrow-funded", payload);

        // The consumer retries until the quorum queue's
        // configured delivery limit is exhausted.
        Message deadLetter = rabbitTemplate.receive(
                DLQ, 20_000);

        assertNotNull(deadLetter,
                "Unknown-order event was not dead-lettered");
        assertEquals(
                payload,
                new String(
                        deadLetter.getBody(),
                        StandardCharsets.UTF_8));
        // Verify that the broker, rather than the consumer's
        // invalid-event path, exhausted the retries.
        assertDeadLetterReason(deadLetter, "delivery_limit");
        // Processing must not create an idempotency record
        // when the referenced order does not exist.
        assertEquals(0, processed(eventId));
    }

    @Test
    void invalidEventIsDeadLetteredWithoutRetry() {
        OrderEntity order = createOrder();
        UUID eventId = UUID.randomUUID();

        String valid = event(
                "payment.escrow-funded",
                order.getId(),
                eventId,
                1);

        // Introduce a property forbidden by additionalProperties:false.
        String invalid = valid.replaceFirst(
                "\"eventVersion\":1",
                "\"unexpected\":true,\"eventVersion\":1");

        assertNotEquals(valid, invalid,
                "Test fixture was not modified");

        publish("payment.escrow-funded", invalid);

        Message deadLetter = rabbitTemplate.receive(
                DLQ, 20_000);

        assertNotNull(deadLetter,
                "Invalid event was not dead-lettered");
        assertEquals(
                invalid,
                new String(
                        deadLetter.getBody(),
                        StandardCharsets.UTF_8));
        assertDeadLetterReason(deadLetter, "rejected");
        // Invalid events must never update financial state
        // or create processed-message records.
        assertEquals(0, revision(order.getId()));
        assertFalse(eligible(order.getId()));
        assertEquals(0, processed(eventId));
    }

    @Test
    void aggregateIdMustMatchPaymentId() throws Exception {
        for (String type : List.of(
                "payment.escrow-funded",
                "payment.funding-suspended")) {
            OrderEntity order = createOrder();

            String valid = event(
                    type,
                    order.getId(),
                    UUID.randomUUID(),
                    1);

            JsonNode parsed = JSON.readTree(valid);
            String originalAggregateId =
                    parsed.path("aggregateId").asText();

            String invalid = valid.replace(
                    "\"aggregateId\":\"" + originalAggregateId + "\"",
                    "\"aggregateId\":\"" + UUID.randomUUID() + "\"");

            assertNotEquals(valid, invalid);
            assertDeadLettered(type, invalid);
            assertEquals(0, revision(order.getId()));
            assertFalse(eligible(order.getId()));
        }
    }

    @Test
    void correlationIdMustMatchOrderId() throws Exception {
        for (String type : List.of(
                "payment.escrow-funded",
                "payment.funding-suspended")) {
            OrderEntity order = createOrder();

            String valid = event(
                    type,
                    order.getId(),
                    UUID.randomUUID(),
                    1);

            String invalid = valid.replace(
                    "\"correlationId\":\"" + order.getId() + "\"",
                    "\"correlationId\":\"" + UUID.randomUUID() + "\"");

            assertNotEquals(valid, invalid);
            assertDeadLettered(type, invalid);
            assertEquals(0, revision(order.getId()));
            assertFalse(eligible(order.getId()));
        }
    }
}
