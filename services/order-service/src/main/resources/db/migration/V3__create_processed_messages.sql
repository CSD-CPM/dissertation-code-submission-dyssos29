-- C3-02: idempotent message processing marker.
-- Flyway applies this migration ONLY to order_service_db.
-- The marker and its associated Order business changes must commit together.
CREATE TABLE public.processed_messages (
    consumer_name VARCHAR(80) NOT NULL,
    event_id UUID NOT NULL,
    processed_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    PRIMARY KEY (consumer_name, event_id)
);
