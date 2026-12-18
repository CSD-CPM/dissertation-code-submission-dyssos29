
-- +goose Up

-- C3-04: Payment financial holds.
--
-- Holds are independent of Payment business status.
-- A Payment may have multiple resolved historical holds,
-- but at most one ACTIVE hold at any time.
--
-- Allowed hold lifecycle:
-- ACTIVE -> RESOLVED
--
-- Resolved incidents cannot be reopened, rewritten
-- or deleted through ordinary SQL operations.

CREATE TABLE public.payment_holds (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),

    payment_id UUID NOT NULL
        REFERENCES public.payments(id)
        ON DELETE RESTRICT,

    status VARCHAR(16) NOT NULL DEFAULT 'ACTIVE'
        CHECK (status IN ('ACTIVE', 'RESOLVED')),

    reason_code VARCHAR(40) NOT NULL
        CHECK (
            reason_code IN (
                'FUNDING_REORG',
                'RECEIPT_CONFLICT',
                'RPC_UNAVAILABLE',
                'AMBIGUOUS_TRANSACTION',
                'MANUAL_REVIEW',
                'OTHER'
            )
        ),

    reason_detail TEXT NOT NULL
        CHECK (length(trim(reason_detail)) > 0),

    -- JSON object containing evidence available when
    -- the financial hold was created.
    evidence JSONB NOT NULL DEFAULT '{}'::JSONB
        CHECK (jsonb_typeof(evidence) = 'object'),

    created_at TIMESTAMPTZ NOT NULL
        DEFAULT CURRENT_TIMESTAMP,

    resolved_at TIMESTAMPTZ,

    resolution_note TEXT,

    resolution_evidence JSONB,

    updated_at TIMESTAMPTZ NOT NULL
        DEFAULT CURRENT_TIMESTAMP,

    -- Active holds cannot have resolution metadata.
    -- Resolved holds require a resolution timestamp
    -- and a non-empty explanation.
    CONSTRAINT chk_payment_hold_resolution
        CHECK (
            (
                status = 'ACTIVE'
                AND resolved_at IS NULL
                AND resolution_note IS NULL
                AND resolution_evidence IS NULL
            )
            OR
            (
                status = 'RESOLVED'
                AND resolved_at IS NOT NULL
                AND resolution_note IS NOT NULL
                AND length(trim(resolution_note)) > 0
            )
        ),

    -- A resolution cannot predate the incident.
    CONSTRAINT chk_payment_hold_resolution_time
        CHECK (
            resolved_at IS NULL
            OR resolved_at >= created_at
        ),

    -- Resolution evidence, when supplied, must be
    -- a JSON object rather than an array or scalar.
    CONSTRAINT chk_payment_hold_resolution_evidence
        CHECK (
            resolution_evidence IS NULL
            OR jsonb_typeof(resolution_evidence) = 'object'
        )
);

ALTER TABLE public.payment_holds
    OWNER TO payment_service_user;

-- Exactly zero or one ACTIVE hold may exist
-- per Payment. Resolved holds are excluded.
CREATE UNIQUE INDEX ux_payment_holds_one_active
    ON public.payment_holds (payment_id)
    WHERE status = 'ACTIVE';

-- Efficient incident-history retrieval.
CREATE INDEX idx_payment_holds_history
    ON public.payment_holds (
        payment_id,
        created_at DESC
    );

-- Enforce the one-way hold lifecycle and
-- preserve the original incident evidence.

-- +goose StatementBegin
CREATE FUNCTION public.enforce_payment_hold_lifecycle()
RETURNS TRIGGER
LANGUAGE plpgsql
AS $$
BEGIN
    IF TG_OP = 'DELETE' THEN
        RAISE EXCEPTION
            'Financial hold records cannot be deleted'
            USING ERRCODE = '23514';
    END IF;

    IF TG_OP = 'INSERT' THEN
        IF NEW.status <> 'ACTIVE' THEN
            RAISE EXCEPTION
                'Financial holds must begin ACTIVE'
                USING ERRCODE = '23514';
        END IF;

        RETURN NEW;
    END IF;

    -- From here onward, TG_OP is UPDATE.

    IF OLD.status <> 'ACTIVE' THEN
        RAISE EXCEPTION
            'Resolved financial holds cannot be modified'
            USING ERRCODE = '23514';
    END IF;

    IF NEW.status <> 'RESOLVED' THEN
        RAISE EXCEPTION
            'Financial holds may only transition to RESOLVED'
            USING ERRCODE = '23514';
    END IF;

    -- Preserve incident identity and original evidence.
    IF NEW.id IS DISTINCT FROM OLD.id
        OR NEW.payment_id IS DISTINCT FROM OLD.payment_id
        OR NEW.reason_code IS DISTINCT FROM OLD.reason_code
        OR NEW.reason_detail IS DISTINCT FROM OLD.reason_detail
        OR NEW.evidence IS DISTINCT FROM OLD.evidence
        OR NEW.created_at IS DISTINCT FROM OLD.created_at THEN
        RAISE EXCEPTION
            'Original financial hold evidence is immutable'
            USING ERRCODE = '23514';
    END IF;

    -- Record the actual time of the resolution update.
    NEW.updated_at := CURRENT_TIMESTAMP;

    RETURN NEW;
END;
$$;
-- +goose StatementEnd

CREATE TRIGGER trg_payment_hold_lifecycle
BEFORE INSERT OR UPDATE OR DELETE
ON public.payment_holds
FOR EACH ROW
EXECUTE FUNCTION public.enforce_payment_hold_lifecycle();
