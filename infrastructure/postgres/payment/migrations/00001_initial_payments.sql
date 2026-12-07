-- +goose Up
-- C3-02 first business consumer: initial Payment record from order.placed.
-- Execute against payment_service_db and payment_service_it_db ONLY.
-- The table is service-owned; financial/on-chain operations are added later.
CREATE TABLE IF NOT EXISTS public.payments (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    order_id UUID NOT NULL UNIQUE,
    customer_id TEXT NOT NULL CHECK (length(trim(customer_id)) > 0),
    restaurant_id UUID NOT NULL,
    currency VARCHAR(3) NOT NULL CHECK (currency = 'EUR'),
    total_minor_units BIGINT NOT NULL CHECK (total_minor_units > 0),
    status VARCHAR(32) NOT NULL DEFAULT 'FUNDING_PENDING',
    created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    CONSTRAINT chk_payment_status CHECK (
        status IN ('FUNDING_PENDING', 'FUNDED', 'REFUND_PENDING',
                   'REFUNDED', 'SETTLEMENT_PENDING', 'SETTLED')
    )
);
ALTER TABLE public.payments OWNER TO payment_service_user;
