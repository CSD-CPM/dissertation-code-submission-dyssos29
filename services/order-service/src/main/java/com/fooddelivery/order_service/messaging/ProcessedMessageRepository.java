package com.fooddelivery.order_service.messaging;

import java.util.Objects;
import java.util.UUID;
import org.springframework.jdbc.core.JdbcTemplate;
import org.springframework.stereotype.Repository;
import org.springframework.transaction.support.TransactionSynchronizationManager;

/**
 * A small helper for the Idempotent Consumer pattern.
 * Call from a business handler that already has an active @Transactional boundary.
 * Never call this as a replacement for business processing.
 */
@Repository
public class ProcessedMessageRepository {
    private final JdbcTemplate jdbc;

    public ProcessedMessageRepository(JdbcTemplate jdbc) {
        this.jdbc = jdbc;
    }

    /**
     * @return true if this event has not been processed by this consumer before.
     * The calling transaction must perform business changes before committing.
     */
    public boolean markInCurrentTransaction(String consumerName, UUID eventId) {
        if (!TransactionSynchronizationManager.isActualTransactionActive()) {
            throw new IllegalStateException("A business transaction is required");
        }
        if (consumerName == null || consumerName.isBlank()) {
            throw new IllegalArgumentException("consumerName must not be blank");
        }
        Objects.requireNonNull(eventId, "eventId");
        int inserted = jdbc.update("""
                INSERT INTO public.processed_messages (consumer_name, event_id)
                VALUES (?, ?::uuid)
                ON CONFLICT (consumer_name, event_id) DO NOTHING
                """, consumerName, eventId.toString());
        return inserted == 1;
    }
}
