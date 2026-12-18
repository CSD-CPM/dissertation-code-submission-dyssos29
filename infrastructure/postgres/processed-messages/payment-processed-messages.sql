-- Execute against payment_service_db and disposable payment_service_it_db ONLY.
-- Requires the database role payment_service_user to exist.
-- A committed marker MUST be accompanied by the associated business change.
CREATE TABLE IF NOT EXISTS public.processed_messages (
    consumer_name VARCHAR(80) NOT NULL,
    event_id UUID NOT NULL,
    processed_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    PRIMARY KEY (consumer_name, event_id)
);
ALTER TABLE public.processed_messages OWNER TO payment_service_user;
