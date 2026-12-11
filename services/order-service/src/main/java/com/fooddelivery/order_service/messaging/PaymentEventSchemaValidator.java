
package com.fooddelivery.order_service.messaging;

import com.networknt.schema.InputFormat;
import com.networknt.schema.Schema;
import com.networknt.schema.SchemaLocation;
import com.networknt.schema.SchemaRegistry;
import com.networknt.schema.SpecificationVersion;
import java.nio.charset.StandardCharsets;
import java.util.Map;
import org.springframework.stereotype.Component;
import tools.jackson.core.JacksonException;
import tools.jackson.core.StreamReadFeature;
import tools.jackson.databind.JsonNode;
import tools.jackson.databind.json.JsonMapper;

@Component
public class PaymentEventSchemaValidator {
    private static final String SCHEMA_DIRECTORY =
            "classpath:schemas/events/v1/";

    private final JsonMapper strictMapper =
            JsonMapper.builder()
                    .enable(StreamReadFeature.STRICT_DUPLICATE_DETECTION)
                    .build();

    private final Map<String, Schema> schemas;

    public PaymentEventSchemaValidator() {
        SchemaRegistry registry =
                SchemaRegistry.withDefaultDialect(
                        SpecificationVersion.DRAFT_2020_12);

        Schema funded = registry.getSchema(
                SchemaLocation.of(
                        SCHEMA_DIRECTORY
                        + "payment.escrow-funded.schema.json"));

        Schema suspended = registry.getSchema(
                SchemaLocation.of(
                        SCHEMA_DIRECTORY
                        + "payment.funding-suspended.schema.json"));

        // Fail during startup if the schemas cannot be initialized.
        funded.initializeValidators();
        suspended.initializeValidators();

        schemas = Map.of(
                PaymentFundingEventHandler.ESCROW_FUNDED,
                funded,
                PaymentFundingEventHandler.FUNDING_SUSPENDED,
                suspended);
    }

    public JsonNode validate(String eventType, byte[] body) {
        Schema schema = schemas.get(eventType);

        if (schema == null) {
            throw new IllegalArgumentException(
                    "Unsupported payment event type: " + eventType);
        }

        final JsonNode root;

        try {
            root = strictMapper.readTree(body);
        } catch (JacksonException e) {
            throw new InvalidPaymentEventException(
                    "Invalid event JSON or duplicate property", e);
        }

        if (root == null || !root.isObject()) {
            throw new InvalidPaymentEventException(
                    "Payment event must be a JSON object");
        }

        String json = new String(body, StandardCharsets.UTF_8);

        var errors = schema.validate(
                json,
                InputFormat.JSON,
                executionContext -> executionContext.executionConfig(
                        config -> config.formatAssertionsEnabled(true)));

        if (!errors.isEmpty()) {
            throw new InvalidPaymentEventException(
                    "Payment event violates JSON Schema: "
                    + errors.getFirst());
        }

        return root;
    }
}
