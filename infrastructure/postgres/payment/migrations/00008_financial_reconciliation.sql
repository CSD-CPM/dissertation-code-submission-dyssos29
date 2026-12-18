-- +goose Up
-- C3-04: Receipt observations and financial recovery/resolution audit.
-- No live transaction attempts exist in this prototype yet. Refuse to invent
-- receipt history if this assumption is false. Do not delete existing data.
-- +goose StatementBegin
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM public.payment_operations) THEN
        RAISE EXCEPTION 'Migration 8 requires empty payment_operations; existing attempts need verified backfill';
    END IF;
END;
$$;
-- +goose StatementEnd

ALTER TABLE public.payment_operations ADD COLUMN current_receipt_id UUID;
ALTER TABLE public.payment_operations ADD CONSTRAINT uq_payment_operation_identity UNIQUE (id, payment_id);
ALTER TABLE public.payment_holds ADD CONSTRAINT uq_payment_hold_identity UNIQUE (id, payment_id);

CREATE TABLE public.payment_operation_receipts (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    operation_id UUID NOT NULL,
    payment_id UUID NOT NULL,
    block_number BIGINT NOT NULL CHECK (block_number >= 0),
    block_hash BYTEA NOT NULL CHECK (octet_length(block_hash) = 32),
    success BOOLEAN NOT NULL,
    included_at TIMESTAMPTZ NOT NULL,
    safe_at TIMESTAMPTZ,
    finalized_at TIMESTAMPTZ,
    invalidated_at TIMESTAMPTZ,
    recorded_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    FOREIGN KEY (operation_id, payment_id) REFERENCES public.payment_operations(id, payment_id)
        DEFERRABLE INITIALLY DEFERRED,
    UNIQUE (id, operation_id, payment_id),
    UNIQUE (id, payment_id),
    -- Same-block recanonicalization deliberately unsupported in this prototype.
    UNIQUE (operation_id, block_hash),
    CHECK (safe_at IS NULL OR safe_at >= included_at),
    CHECK (finalized_at IS NULL OR (safe_at IS NOT NULL AND finalized_at >= safe_at AND invalidated_at IS NULL)),
    CHECK (invalidated_at IS NULL OR (invalidated_at >= included_at AND (safe_at IS NULL OR invalidated_at >= safe_at)))
);
ALTER TABLE public.payment_operation_receipts OWNER TO payment_service_user;
CREATE UNIQUE INDEX ux_payment_receipt_current ON public.payment_operation_receipts(operation_id) WHERE invalidated_at IS NULL;

ALTER TABLE public.payment_operations ADD CONSTRAINT fk_payment_operation_current_receipt
    FOREIGN KEY (current_receipt_id, id, payment_id)
    REFERENCES public.payment_operation_receipts(id, operation_id, payment_id);

-- Confirmation and execution outcome are independent: a reverted transaction
-- can be included, safe or finalized, but never authorizes financial success.
ALTER TABLE public.payment_operations DROP CONSTRAINT chk_payment_op_confirmed_receipt;
ALTER TABLE public.payment_operations ADD CONSTRAINT chk_payment_op_receipt_shape CHECK (
    (status IN ('L2_INCLUDED','L2_SAFE','L1_FINALIZED','REORGED')
        AND current_receipt_id IS NOT NULL AND receipt_block_number IS NOT NULL
        AND receipt_success IS NOT NULL AND submitted_at IS NOT NULL AND l2_included_at IS NOT NULL)
    OR
    (status IN ('PREPARED','SUBMITTED','FAILED') AND current_receipt_id IS NULL
        AND receipt_block_number IS NULL AND receipt_success IS NULL AND l2_included_at IS NULL AND l2_safe_at IS NULL)
);
ALTER TABLE public.payment_operations ADD CONSTRAINT chk_payment_op_submission_shape CHECK (
    (status IN ('PREPARED','FAILED') AND transaction_hash IS NULL AND submitted_at IS NULL)
    OR (status NOT IN ('PREPARED','FAILED') AND transaction_hash IS NOT NULL AND submitted_at IS NOT NULL)
);
ALTER TABLE public.payment_operations ADD CONSTRAINT chk_payment_op_failure_shape CHECK (
    (status = 'FAILED') = (failure_reason IS NOT NULL)
);
ALTER TABLE public.payment_operations ADD CONSTRAINT chk_payment_op_chronology CHECK (
    (l2_included_at IS NULL OR l2_included_at >= submitted_at)
    AND (l2_safe_at IS NULL OR (l2_included_at IS NOT NULL AND l2_safe_at >= l2_included_at))
    AND (status <> 'L2_INCLUDED' OR l2_safe_at IS NULL)
    AND (l1_finalized_at IS NULL OR (l2_safe_at IS NOT NULL AND l1_finalized_at >= l2_safe_at))
    AND (reorg_detected_at IS NULL OR (reorg_detected_at >= l2_included_at AND (l2_safe_at IS NULL OR reorg_detected_at >= l2_safe_at)))
);
DROP INDEX public.ux_payment_operations_canonical;
CREATE UNIQUE INDEX ux_payment_operations_canonical ON public.payment_operations(payment_id, operation_type)
    WHERE is_canonical AND receipt_success IS TRUE;
CREATE INDEX idx_payment_operation_reconcile ON public.payment_operations(receipt_block_number)
    WHERE is_canonical AND status IN ('L2_INCLUDED','L2_SAFE');

CREATE TABLE public.payment_receipt_recoveries (
    receipt_id UUID PRIMARY KEY,
    payment_id UUID NOT NULL,
    hold_id UUID,
    reason TEXT NOT NULL CHECK (length(trim(reason)) > 0),
    event_id UUID UNIQUE,
    payment_revision BIGINT,
    event_json BYTEA,
    created_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    resolved_at TIMESTAMPTZ,
    resolution_note TEXT,
    resolution_evidence JSONB,
    FOREIGN KEY (receipt_id, payment_id) REFERENCES public.payment_operation_receipts(id, payment_id),
    FOREIGN KEY (hold_id, payment_id) REFERENCES public.payment_holds(id, payment_id),
    UNIQUE (payment_id, payment_revision),
    CHECK ((event_id IS NULL AND payment_revision IS NULL AND event_json IS NULL)
        OR (event_id IS NOT NULL AND hold_id IS NOT NULL AND payment_revision IS NOT NULL AND payment_revision > 0 AND event_json IS NOT NULL AND octet_length(event_json) > 0)),
    CHECK ((resolved_at IS NULL AND resolution_note IS NULL AND resolution_evidence IS NULL)
        OR (hold_id IS NOT NULL AND resolved_at IS NOT NULL AND resolved_at >= created_at AND resolution_note IS NOT NULL
            AND length(trim(resolution_note)) > 0 AND resolution_evidence IS NOT NULL AND jsonb_typeof(resolution_evidence) = 'object'))
);
ALTER TABLE public.payment_receipt_recoveries OWNER TO payment_service_user;
CREATE INDEX idx_payment_recovery_open ON public.payment_receipt_recoveries(hold_id) WHERE resolved_at IS NULL AND hold_id IS NOT NULL;

-- The operation projection is the single write interface for receipt evidence.
-- The trigger creates/promotes/invalidates the linked history in the same SQL
-- statement. The Go repository checks caller snapshots and financial policy.
-- +goose StatementBegin
CREATE FUNCTION public.sync_payment_operation_receipt() RETURNS TRIGGER LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP = 'UPDATE' THEN
        IF ROW(NEW.id, NEW.payment_id, NEW.logical_operation_id, NEW.operation_type, NEW.attempt_number, NEW.created_at)
           IS DISTINCT FROM ROW(OLD.id, OLD.payment_id, OLD.logical_operation_id, OLD.operation_type, OLD.attempt_number, OLD.created_at)
           OR (OLD.transaction_hash IS NOT NULL AND NEW.transaction_hash IS DISTINCT FROM OLD.transaction_hash)
           OR (OLD.submitted_at IS NOT NULL AND NEW.submitted_at IS DISTINCT FROM OLD.submitted_at)
           OR NEW.current_receipt_id IS DISTINCT FROM OLD.current_receipt_id THEN
            RAISE EXCEPTION 'Immutable operation identity or managed receipt reference changed' USING ERRCODE = '23514';
        END IF;
        IF NOT ((OLD.status = 'PREPARED' AND NEW.status IN ('SUBMITTED','FAILED'))
            OR (OLD.status = 'SUBMITTED' AND NEW.status = 'L2_INCLUDED')
            OR (OLD.status = 'L2_INCLUDED' AND NEW.status IN ('L2_SAFE','REORGED'))
            OR (OLD.status = 'L2_SAFE' AND NEW.status IN ('L1_FINALIZED','REORGED'))
            OR (OLD.status = 'REORGED' AND NEW.status = 'L2_INCLUDED')) THEN
            RAISE EXCEPTION 'Forbidden operation transition' USING ERRCODE = '23514';
        END IF;
        IF OLD.current_receipt_id IS NOT NULL AND OLD.status <> 'REORGED' THEN
            IF ROW(NEW.receipt_block_number, NEW.receipt_block_hash, NEW.receipt_success, NEW.l2_included_at)
               IS DISTINCT FROM ROW(OLD.receipt_block_number, OLD.receipt_block_hash, OLD.receipt_success, OLD.l2_included_at)
               OR (OLD.l2_safe_at IS NOT NULL AND NEW.l2_safe_at IS DISTINCT FROM OLD.l2_safe_at)
               OR (NEW.status = 'REORGED' AND NEW.l2_safe_at IS DISTINCT FROM OLD.l2_safe_at) THEN
                RAISE EXCEPTION 'Receipt evidence cannot be overwritten' USING ERRCODE = '23514';
            END IF;
            UPDATE public.payment_operation_receipts SET safe_at = NEW.l2_safe_at,
                finalized_at = NEW.l1_finalized_at, invalidated_at = NEW.reorg_detected_at
                WHERE id = OLD.current_receipt_id;
            IF NOT FOUND THEN RAISE EXCEPTION 'Missing current receipt' USING ERRCODE = '23514'; END IF;
            RETURN NEW;
        END IF;
        IF OLD.status = 'REORGED' AND (NEW.l2_included_at < OLD.reorg_detected_at OR NEW.receipt_block_hash = OLD.receipt_block_hash) THEN
            RAISE EXCEPTION 'Unsupported or stale re-inclusion' USING ERRCODE = '23514';
        END IF;
    ELSIF NEW.current_receipt_id IS NOT NULL THEN
        RAISE EXCEPTION 'Receipt reference is database-managed' USING ERRCODE = '23514';
    END IF;

    IF NEW.status IN ('L2_INCLUDED','L2_SAFE','L1_FINALIZED','REORGED') THEN
        INSERT INTO public.payment_operation_receipts(operation_id,payment_id,block_number,block_hash,success,included_at,safe_at,finalized_at,invalidated_at)
        VALUES (NEW.id,NEW.payment_id,NEW.receipt_block_number,NEW.receipt_block_hash,NEW.receipt_success,NEW.l2_included_at,NEW.l2_safe_at,NEW.l1_finalized_at,NEW.reorg_detected_at)
        RETURNING id INTO NEW.current_receipt_id;
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd
CREATE TRIGGER trg_sync_payment_operation_receipt BEFORE INSERT OR UPDATE ON public.payment_operations
FOR EACH ROW EXECUTE FUNCTION public.sync_payment_operation_receipt();

-- Protect recorded evidence; confirmation timestamps can only be appended.
-- +goose StatementBegin
CREATE FUNCTION public.guard_payment_receipt_history() RETURNS TRIGGER LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP = 'DELETE' THEN RAISE EXCEPTION 'Receipt history cannot be deleted' USING ERRCODE = '23514'; END IF;
    IF ROW(NEW.id,NEW.operation_id,NEW.payment_id,NEW.block_number,NEW.block_hash,NEW.success,NEW.included_at,NEW.recorded_at)
       IS DISTINCT FROM ROW(OLD.id,OLD.operation_id,OLD.payment_id,OLD.block_number,OLD.block_hash,OLD.success,OLD.included_at,OLD.recorded_at)
       OR OLD.invalidated_at IS NOT NULL OR OLD.finalized_at IS NOT NULL
       OR (OLD.safe_at IS NOT NULL AND NEW.safe_at IS DISTINCT FROM OLD.safe_at) THEN
        RAISE EXCEPTION 'Historical receipt evidence is immutable' USING ERRCODE = '23514';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd
CREATE TRIGGER trg_guard_payment_receipt_history BEFORE UPDATE OR DELETE ON public.payment_operation_receipts
FOR EACH ROW EXECUTE FUNCTION public.guard_payment_receipt_history();

-- Deferred because history and its financial audit are written before commit
-- in the same coordinator transaction. Validate the final state, not an
-- intermediate projection during the trigger's execution.
-- +goose StatementBegin
CREATE FUNCTION public.check_payment_receipt_consistency() RETURNS TRIGGER LANGUAGE plpgsql AS $$
DECLARE
    receipt public.payment_operation_receipts%ROWTYPE;
    operation public.payment_operations%ROWTYPE;
BEGIN
    SELECT * INTO STRICT receipt FROM public.payment_operation_receipts WHERE id = NEW.id;
    SELECT * INTO STRICT operation FROM public.payment_operations WHERE id = receipt.operation_id;
    IF operation.current_receipt_id = receipt.id THEN
        IF ROW(operation.receipt_block_number,operation.receipt_block_hash,operation.receipt_success,operation.l2_included_at,operation.l2_safe_at,operation.l1_finalized_at,operation.reorg_detected_at)
           IS DISTINCT FROM ROW(receipt.block_number,receipt.block_hash,receipt.success,receipt.included_at,receipt.safe_at,receipt.finalized_at,receipt.invalidated_at) THEN
            RAISE EXCEPTION 'Receipt projection and history disagree' USING ERRCODE = '23514';
        END IF;
    ELSIF receipt.invalidated_at IS NULL THEN
        RAISE EXCEPTION 'Unreferenced active receipt' USING ERRCODE = '23514';
    END IF;
    IF receipt.invalidated_at IS NOT NULL AND NOT EXISTS (SELECT 1 FROM public.payment_receipt_recoveries WHERE receipt_id = receipt.id) THEN
        RAISE EXCEPTION 'Invalidation requires a recovery audit' USING ERRCODE = '23514';
    END IF;
    RETURN NULL;
END;
$$;
-- +goose StatementEnd
CREATE CONSTRAINT TRIGGER trg_check_payment_receipt_consistency AFTER INSERT OR UPDATE ON public.payment_operation_receipts
DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION public.check_payment_receipt_consistency();

-- Original audit fields are immutable. Resolve an attached incident once.
-- +goose StatementBegin
CREATE FUNCTION public.guard_payment_receipt_recovery() RETURNS TRIGGER LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP = 'DELETE' THEN RAISE EXCEPTION 'Recovery audit cannot be deleted' USING ERRCODE = '23514'; END IF;
    IF TG_OP = 'INSERT' THEN
        IF NOT EXISTS (SELECT 1 FROM public.payment_operation_receipts WHERE id = NEW.receipt_id AND payment_id = NEW.payment_id AND invalidated_at IS NOT NULL) THEN
            RAISE EXCEPTION 'Recovery requires an invalidated receipt' USING ERRCODE = '23514';
        END IF;
        IF NEW.resolved_at IS NOT NULL THEN RAISE EXCEPTION 'New recovery cannot already be resolved' USING ERRCODE = '23514'; END IF;
        IF NEW.hold_id IS NOT NULL THEN
            PERFORM 1 FROM public.payment_holds WHERE id = NEW.hold_id AND payment_id = NEW.payment_id AND status = 'ACTIVE' FOR UPDATE;
            IF NOT FOUND THEN RAISE EXCEPTION 'Recovery requires an active hold' USING ERRCODE = '23514'; END IF;
        END IF;
        RETURN NEW;
    END IF;
    IF ROW(NEW.receipt_id,NEW.payment_id,NEW.hold_id,NEW.reason,NEW.event_id,NEW.payment_revision,NEW.event_json,NEW.created_at)
       IS DISTINCT FROM ROW(OLD.receipt_id,OLD.payment_id,OLD.hold_id,OLD.reason,OLD.event_id,OLD.payment_revision,OLD.event_json,OLD.created_at)
       OR OLD.hold_id IS NULL OR OLD.resolved_at IS NOT NULL OR NEW.resolved_at IS NULL THEN
        RAISE EXCEPTION 'Recovery audit is immutable except for one resolution' USING ERRCODE = '23514';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd
CREATE TRIGGER trg_guard_payment_receipt_recovery BEFORE INSERT OR UPDATE OR DELETE ON public.payment_receipt_recoveries
FOR EACH ROW EXECUTE FUNCTION public.guard_payment_receipt_recovery();

-- +goose StatementBegin
CREATE FUNCTION public.guard_payment_hold_release() RETURNS TRIGGER LANGUAGE plpgsql AS $$
BEGIN
    IF NEW.status = 'RESOLVED' AND EXISTS (SELECT 1 FROM public.payment_receipt_recoveries WHERE hold_id = OLD.id AND resolved_at IS NULL) THEN
        RAISE EXCEPTION 'Outstanding recovery incidents prevent hold release' USING ERRCODE = '23514';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd
CREATE TRIGGER trg_guard_payment_hold_release BEFORE UPDATE ON public.payment_holds
FOR EACH ROW EXECUTE FUNCTION public.guard_payment_hold_release();
