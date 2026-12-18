
-- +goose Up

-- C3-04: Immutable per-payment escrow terms.
--
-- One complete, frozen escrow configuration per Payment.
-- Escrow IDs use 32 bytes, compatible with Solidity bytes32.
-- Ethereum addresses are stored as 20 raw bytes.
-- Monetary values use exact EURC integer base units.
--
-- The customer's original funding wallet is also the refund
-- recipient. No separate refund wallet is permitted.

CREATE TABLE public.payment_escrow_terms (
    payment_id UUID PRIMARY KEY
        REFERENCES public.payments(id)
        ON DELETE RESTRICT,

    escrow_id BYTEA NOT NULL UNIQUE
        CHECK (octet_length(escrow_id) = 32),

    chain_id BIGINT NOT NULL
        CHECK (chain_id = 84532),

    token_address BYTEA NOT NULL
        CHECK (octet_length(token_address) = 20),

    escrow_contract_address BYTEA NOT NULL
        CHECK (octet_length(escrow_contract_address) = 20),

    customer_wallet BYTEA NOT NULL
        CHECK (octet_length(customer_wallet) = 20),

    restaurant_wallet BYTEA NOT NULL
        CHECK (octet_length(restaurant_wallet) = 20),

    courier_wallet BYTEA NOT NULL
        CHECK (octet_length(courier_wallet) = 20),

    treasury_wallet BYTEA NOT NULL
        CHECK (octet_length(treasury_wallet) = 20),

    gas_reserve_wallet BYTEA NOT NULL
        CHECK (octet_length(gas_reserve_wallet) = 20),

    eurc_base_units NUMERIC(78,0) NOT NULL
        CHECK (eurc_base_units > 0),

    restaurant_base_units NUMERIC(78,0) NOT NULL
        CHECK (restaurant_base_units >= 0),

    courier_base_units NUMERIC(78,0) NOT NULL
        CHECK (courier_base_units >= 0),

    treasury_base_units NUMERIC(78,0) NOT NULL
        CHECK (treasury_base_units >= 0),

    gas_reserve_base_units NUMERIC(78,0) NOT NULL
        CHECK (gas_reserve_base_units >= 0),

    terms_frozen_at TIMESTAMPTZ NOT NULL
        DEFAULT CURRENT_TIMESTAMP,

    CONSTRAINT chk_escrow_allocations_sum
        CHECK (
            restaurant_base_units
            + courier_base_units
            + treasury_base_units
            + gas_reserve_base_units
            = eurc_base_units
        ),

    CONSTRAINT chk_escrow_allocations_policy
        CHECK (
            restaurant_base_units =
                floor(eurc_base_units * 75 / 100)

            AND courier_base_units =
                floor(eurc_base_units * 10 / 100)

            AND treasury_base_units =
                floor((
                    eurc_base_units
                    - restaurant_base_units
                    - courier_base_units
                ) * 70 / 100)

            AND gas_reserve_base_units =
                eurc_base_units
                - restaurant_base_units
                - courier_base_units
                - treasury_base_units
        )
);

ALTER TABLE public.payment_escrow_terms
    OWNER TO payment_service_user;

-- Ensure the escrow terms match the authoritative Payment.
-- Prepared terms can only be inserted while funding is pending.

-- +goose StatementBegin
CREATE FUNCTION public.validate_payment_escrow_terms()
RETURNS TRIGGER
LANGUAGE plpgsql
AS $$
DECLARE
    payment_amount BIGINT;
    payment_currency VARCHAR(3);
    payment_status VARCHAR(32);
BEGIN
    SELECT
        total_minor_units,
        currency,
        status
    INTO
        payment_amount,
        payment_currency,
        payment_status
    FROM public.payments
    WHERE id = NEW.payment_id
    FOR SHARE;

    IF NOT FOUND THEN
        RAISE EXCEPTION 'Payment does not exist'
            USING ERRCODE = '23503';
    END IF;

    IF payment_currency <> 'EUR'
        OR payment_status <> 'FUNDING_PENDING' THEN
        RAISE EXCEPTION
            'Escrow terms require a pending EUR payment'
            USING ERRCODE = '23514';
    END IF;

    -- EUR minor units are cents (2 decimals).
    -- EURC has 6 token decimals:
    -- 1 EUR cent = 10,000 EURC base units.
    IF NEW.eurc_base_units <>
       payment_amount::NUMERIC * 10000 THEN
        RAISE EXCEPTION
            'Escrow amount does not match Payment amount'
            USING ERRCODE = '23514';
    END IF;

    RETURN NEW;
END;
$$;
-- +goose StatementEnd

CREATE TRIGGER trg_validate_payment_escrow_terms
BEFORE INSERT ON public.payment_escrow_terms
FOR EACH ROW
EXECUTE FUNCTION public.validate_payment_escrow_terms();

-- Frozen escrow terms cannot be updated or deleted.

-- +goose StatementBegin
CREATE FUNCTION public.prevent_payment_escrow_terms_mutation()
RETURNS TRIGGER
LANGUAGE plpgsql
AS $$
BEGIN
    RAISE EXCEPTION
        'Frozen escrow terms cannot be updated or deleted'
        USING ERRCODE = '23514';
END;
$$;
-- +goose StatementEnd

CREATE TRIGGER trg_immutable_payment_escrow_terms
BEFORE UPDATE OR DELETE
ON public.payment_escrow_terms
FOR EACH ROW
EXECUTE FUNCTION public.prevent_payment_escrow_terms_mutation();
