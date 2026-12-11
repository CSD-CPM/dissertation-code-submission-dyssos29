
-- +goose Up

-- C3-04: Payment lifecycle revision tracking.
-- The Payment Service owns the authoritative revision.
-- New payments begin at revision 0.

ALTER TABLE public.payments
    ADD COLUMN payment_revision BIGINT NOT NULL DEFAULT 0;

-- Revisions must never be negative.
ALTER TABLE public.payments
    ADD CONSTRAINT chk_payment_revision_nonnegative
    CHECK (payment_revision >= 0);
