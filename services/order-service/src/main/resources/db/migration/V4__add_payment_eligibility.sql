ALTER TABLE orders
    ADD COLUMN funding_eligible BOOLEAN NOT NULL DEFAULT FALSE,
    ADD COLUMN payment_revision BIGINT NOT NULL DEFAULT 0,
    ADD COLUMN financial_hold BOOLEAN NOT NULL DEFAULT FALSE;

ALTER TABLE orders
    ADD CONSTRAINT chk_orders_payment_revision
    CHECK (payment_revision >= 0);
