
-- +goose Up

-- C3-04: Blockchain operation attempts and receipt evidence.
--
-- Each row represents one blockchain transaction attempt.
-- Multiple attempts can belong to the same logical operation.
-- Blockchain confirmation is separate from Payment business status.
--
-- Receipt block evidence is stored here, not in payments.
-- Historical receipt evidence is retained after reorganizations.
--
-- Confirmation progression:
-- PREPARED -> SUBMITTED -> L2_INCLUDED -> L2_SAFE
-- -> L1_FINALIZED
--
-- FAILED and REORGED are exceptional outcomes.
-- Valid transitions are enforced by the Payment Service.

CREATE TABLE public.payment_operations (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),

    payment_id UUID NOT NULL
        REFERENCES public.payments(id)
        ON DELETE RESTRICT,

    -- Groups retries/replacements of the same logical operation.
    logical_operation_id UUID NOT NULL,

    operation_type VARCHAR(16) NOT NULL
        CHECK (
            operation_type IN (
                'FUNDING',
                'REFUND',
                'SETTLEMENT'
            )
        ),

    attempt_number INTEGER NOT NULL
        CHECK (attempt_number >= 1),

    status VARCHAR(24) NOT NULL DEFAULT 'PREPARED'
        CHECK (
            status IN (
                'PREPARED',
                'SUBMITTED',
                'L2_INCLUDED',
                'L2_SAFE',
                'L1_FINALIZED',
                'REORGED',
                'FAILED'
            )
        ),

    -- Ethereum transaction hash, when known.
    transaction_hash BYTEA UNIQUE
        CHECK (
            transaction_hash IS NULL
            OR octet_length(transaction_hash) = 32
        ),

    -- Authoritative observed receipt evidence.
    receipt_block_number BIGINT
        CHECK (
            receipt_block_number IS NULL
            OR receipt_block_number >= 0
        ),

    receipt_block_hash BYTEA
        CHECK (
            receipt_block_hash IS NULL
            OR octet_length(receipt_block_hash) = 32
        ),

    receipt_success BOOLEAN,

    -- Latest recorded assessment of chain canonicality.
    is_canonical BOOLEAN NOT NULL DEFAULT FALSE,

    submitted_at TIMESTAMPTZ,

    l2_included_at TIMESTAMPTZ,

    l2_safe_at TIMESTAMPTZ,

    l1_finalized_at TIMESTAMPTZ,

    reorg_detected_at TIMESTAMPTZ,

    failure_reason TEXT
        CHECK (
            failure_reason IS NULL
            OR length(trim(failure_reason)) > 0
        ),

    created_at TIMESTAMPTZ NOT NULL
        DEFAULT CURRENT_TIMESTAMP,

    updated_at TIMESTAMPTZ NOT NULL
        DEFAULT CURRENT_TIMESTAMP,

    -- A logical operation cannot reuse an attempt number.
    CONSTRAINT uq_payment_operation_attempt
        UNIQUE (logical_operation_id, attempt_number),

    -- A submitted or observed attempt requires a tx hash.
    CONSTRAINT chk_payment_op_tx_required
        CHECK (
            status NOT IN (
                'SUBMITTED',
                'L2_INCLUDED',
                'L2_SAFE',
                'L1_FINALIZED',
                'REORGED'
            )
            OR transaction_hash IS NOT NULL
        ),

    -- Receipt block number and hash must be paired.
    CONSTRAINT chk_payment_op_receipt_pair
        CHECK (
            (receipt_block_number IS NULL)
            = (receipt_block_hash IS NULL)
        ),

    -- Receipt outcome requires recorded block evidence.
    CONSTRAINT chk_payment_op_receipt_outcome
        CHECK (
            receipt_success IS NULL
            OR receipt_block_number IS NOT NULL
        ),

    -- Included, safe, finalized and reorganized attempts
    -- must retain successful observed receipt evidence.
    CONSTRAINT chk_payment_op_confirmed_receipt
        CHECK (
            status NOT IN (
                'L2_INCLUDED',
                'L2_SAFE',
                'L1_FINALIZED',
                'REORGED'
            )
            OR (
                receipt_block_number IS NOT NULL
                AND receipt_success IS TRUE
            )
        ),

    -- Canonicality corresponds to a currently confirmed
    -- chain state, not failed or reorganized attempts.
    CONSTRAINT chk_payment_op_canonical_state
        CHECK (
            is_canonical = (
                status IN (
                    'L2_INCLUDED',
                    'L2_SAFE',
                    'L1_FINALIZED'
                )
            )
        ),

    -- Current L2-included/safe/finalized states require
    -- the original L2 inclusion observation timestamp.
    CONSTRAINT chk_payment_op_included_at
        CHECK (
            status NOT IN (
                'L2_INCLUDED',
                'L2_SAFE',
                'L1_FINALIZED'
            )
            OR l2_included_at IS NOT NULL
        ),

    -- Safe and finalized operations must have reached L2_SAFE.
    -- The timestamp is retained if a later reorganization
    -- invalidates the previously observed confirmation.
    CONSTRAINT chk_payment_op_safe_at
        CHECK (
            status NOT IN ('L2_SAFE', 'L1_FINALIZED')
            OR l2_safe_at IS NOT NULL
        ),

    -- Current finality state and finality timestamp agree.
    CONSTRAINT chk_payment_op_finalized_at
        CHECK (
            (l1_finalized_at IS NOT NULL)
            = (status = 'L1_FINALIZED')
        ),

    -- Reorganization time is recorded for REORGED attempts.
    CONSTRAINT chk_payment_op_reorg_at
        CHECK (
            (reorg_detected_at IS NOT NULL)
            = (status = 'REORGED')
        ),

    -- A prepared attempt has no tx hash or receipt evidence.
    CONSTRAINT chk_payment_op_prepared
        CHECK (
            status <> 'PREPARED'
            OR (
                transaction_hash IS NULL
                AND receipt_block_number IS NULL
                AND receipt_success IS NULL
            )
        )
);

ALTER TABLE public.payment_operations
    OWNER TO payment_service_user;

-- Efficiently retrieve operation history by Payment and type.
CREATE INDEX idx_payment_operations_payment
    ON public.payment_operations (
        payment_id,
        operation_type,
        created_at
    );

-- Allow only one currently canonical attempt per
-- Payment and operation type.
CREATE UNIQUE INDEX ux_payment_operations_canonical
    ON public.payment_operations (
        payment_id,
        operation_type
    )
    WHERE is_canonical = TRUE;
