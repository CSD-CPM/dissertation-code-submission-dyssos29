
-- +goose Up

-- C3-04: Immutable deployment boundary and finalized recovery anchor.
--
-- Each logical blockchain event monitor stores:
--   B: immutable predeployment recovery boundary
--   A: latest previously verified finalized anchor (optional)
--   C: last durably processed block
--
-- Initial state:
--   C = B, with identical hashes; A is NULL.
--
-- After establishing A:
--   B <= A <= C.
--
-- The Go blockchain monitor verifies the actual chain
-- identities, canonical hashes and finality levels.
-- PostgreSQL enforces structural and lifecycle rules.
--
-- Previously applied migrations are intentionally unchanged.

-- No live checkpoints should exist yet in this prototype.
-- Never invent deployment boundary hashes to backfill rows.
-- Abort if existing checkpoints require a proper data migration.

-- +goose StatementBegin
DO $$
BEGIN
    IF EXISTS (
        SELECT 1
        FROM public.chain_checkpoints
    ) THEN
        RAISE EXCEPTION
            'Migration 7 requires an empty chain_checkpoints table; existing checkpoints need verified backfill';
    END IF;
END;
$$;
-- +goose StatementEnd

ALTER TABLE public.chain_checkpoints
    ADD COLUMN deployment_boundary_block_number BIGINT NOT NULL,
    ADD COLUMN deployment_boundary_block_hash BYTEA NOT NULL,
    ADD COLUMN last_finalized_block_number BIGINT,
    ADD COLUMN last_finalized_block_hash BYTEA;

-- The immutable boundary is a valid block position
-- with a 32-byte Ethereum block hash.
ALTER TABLE public.chain_checkpoints
    ADD CONSTRAINT chk_checkpoint_deployment_boundary
    CHECK (
        deployment_boundary_block_number >= 0
        AND octet_length(deployment_boundary_block_hash) = 32
    );

-- The scanner cannot move before the deployment boundary.
-- At the boundary, the scanner hash must equal its hash.
ALTER TABLE public.chain_checkpoints
    ADD CONSTRAINT chk_checkpoint_position_boundary
    CHECK (
        last_processed_block_number
            >= deployment_boundary_block_number
        AND (
            last_processed_block_number
                <> deployment_boundary_block_number
            OR last_processed_block_hash
                = deployment_boundary_block_hash
        )
    );

-- The finalized anchor is either completely absent
-- or has a valid height/hash pair in the processed range.
--
-- If anchor and cursor share a block height,
-- their hashes must also be identical.
--
-- If anchor and boundary share a block height,
-- their hashes must also be identical.
ALTER TABLE public.chain_checkpoints
    ADD CONSTRAINT chk_checkpoint_finalized_anchor
    CHECK (
        (
            last_finalized_block_number IS NULL
            AND last_finalized_block_hash IS NULL
        )
        OR
        (
            last_finalized_block_number IS NOT NULL
            AND last_finalized_block_hash IS NOT NULL
            AND octet_length(last_finalized_block_hash) = 32
            AND last_finalized_block_number
                >= deployment_boundary_block_number
            AND last_finalized_block_number
                <= last_processed_block_number
            AND (
                last_finalized_block_number
                    <> deployment_boundary_block_number
                OR last_finalized_block_hash
                    = deployment_boundary_block_hash
            )
            AND (
                last_finalized_block_number
                    <> last_processed_block_number
                OR last_finalized_block_hash
                    = last_processed_block_hash
            )
        )
    );

-- Replace the function already referenced by
-- trg_chain_checkpoint_lifecycle.
-- No need to recreate the trigger.

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION
    public.enforce_chain_checkpoint_lifecycle()
RETURNS TRIGGER
LANGUAGE plpgsql
AS $$
DECLARE
    position_changed BOOLEAN;
    anchor_changed BOOLEAN;
    is_rewind BOOLEAN;
BEGIN
    IF TG_OP = 'DELETE' THEN
        RAISE EXCEPTION
            'Chain checkpoints cannot be deleted'
            USING ERRCODE = '23514';
    END IF;

    IF TG_OP = 'INSERT' THEN
        -- A newly initialized checkpoint must begin
        -- exactly at its immutable deployment boundary.
        IF NEW.last_processed_block_number
                <> NEW.deployment_boundary_block_number
            OR NEW.last_processed_block_hash
                <> NEW.deployment_boundary_block_hash THEN
            RAISE EXCEPTION
                'Initial checkpoint must equal deployment boundary'
                USING ERRCODE = '23514';
        END IF;

        -- Initial revision and reorg history must be empty.
        IF NEW.revision <> 0
            OR NEW.reorg_count <> 0
            OR NEW.last_reorg_at IS NOT NULL
            OR NEW.last_reorg_reason IS NOT NULL
            OR NEW.last_reorg_previous_block_number IS NOT NULL
            OR NEW.last_reorg_previous_block_hash IS NOT NULL
            OR NEW.last_finalized_block_number IS NOT NULL
            OR NEW.last_finalized_block_hash IS NOT NULL THEN
            RAISE EXCEPTION
                'New checkpoints require initial revision and no reorg history or finalized anchor'
                USING ERRCODE = '23514';
        END IF;

        NEW.updated_at := CURRENT_TIMESTAMP;
        RETURN NEW;
    END IF;

    -- From here onward, TG_OP is UPDATE.

    -- Chain, monitor and deployment recovery boundary
    -- are immutable for the lifetime of the checkpoint.
    IF NEW.chain_id IS DISTINCT FROM OLD.chain_id
        OR NEW.monitor_name IS DISTINCT FROM OLD.monitor_name
        OR NEW.deployment_boundary_block_number
            IS DISTINCT FROM OLD.deployment_boundary_block_number
        OR NEW.deployment_boundary_block_hash
            IS DISTINCT FROM OLD.deployment_boundary_block_hash THEN
        RAISE EXCEPTION
            'Checkpoint identity and deployment boundary are immutable'
            USING ERRCODE = '23514';
    END IF;

    -- Exactly one revision per successful update.
    IF NEW.revision <> OLD.revision + 1 THEN
        RAISE EXCEPTION
            'Checkpoint revision must increase by exactly one'
            USING ERRCODE = '23514';
    END IF;

    position_changed := (
        NEW.last_processed_block_number
            IS DISTINCT FROM OLD.last_processed_block_number
        OR NEW.last_processed_block_hash
            IS DISTINCT FROM OLD.last_processed_block_hash
    );

    anchor_changed := (
        NEW.last_finalized_block_number
            IS DISTINCT FROM OLD.last_finalized_block_number
        OR NEW.last_finalized_block_hash
            IS DISTINCT FROM OLD.last_finalized_block_hash
    );

    -- Forbid meaningless revisions that change neither
    -- scanner progress nor the finalized anchor.
    IF NOT position_changed AND NOT anchor_changed THEN
        RAISE EXCEPTION
            'Checkpoint position or finalized anchor must change'
            USING ERRCODE = '23514';
    END IF;

    -- A recorded finalized anchor can only advance.
    -- It cannot disappear or be reassigned to a new
    -- hash at the same height.
    IF OLD.last_finalized_block_number IS NOT NULL THEN
        IF NEW.last_finalized_block_number IS NULL
            OR NEW.last_finalized_block_number
                < OLD.last_finalized_block_number THEN
            RAISE EXCEPTION
                'Finalized anchor cannot move backward or be removed'
                USING ERRCODE = '23514';
        END IF;

        IF NEW.last_finalized_block_number
                = OLD.last_finalized_block_number
            AND NEW.last_finalized_block_hash
                IS DISTINCT FROM OLD.last_finalized_block_hash THEN
            RAISE EXCEPTION
                'Finalized anchor hash is immutable at the same height'
                USING ERRCODE = '23514';
        END IF;
    END IF;

    -- A rewind means a lower block height or a
    -- different block hash at the same height.
    is_rewind := (
        NEW.last_processed_block_number
            < OLD.last_processed_block_number
        OR (
            NEW.last_processed_block_number
                = OLD.last_processed_block_number
            AND NEW.last_processed_block_hash
                <> OLD.last_processed_block_hash
        )
    );

    IF is_rewind THEN
        -- A reorganization cannot rewrite an anchor.
        IF anchor_changed THEN
            RAISE EXCEPTION
                'Checkpoint rewind cannot modify finalized anchor'
                USING ERRCODE = '23514';
        END IF;

        -- Require explicit reorg metadata.
        IF NEW.reorg_count <> OLD.reorg_count + 1
            OR NEW.last_reorg_reason IS NULL
            OR length(trim(NEW.last_reorg_reason)) = 0 THEN
            RAISE EXCEPTION
                'Checkpoint rewind requires explicit reorg metadata'
                USING ERRCODE = '23514';
        END IF;

        -- Preserve the previous checkpoint being replaced.
        NEW.last_reorg_previous_block_number :=
            OLD.last_processed_block_number;

        NEW.last_reorg_previous_block_hash :=
            OLD.last_processed_block_hash;

        NEW.last_reorg_at := CURRENT_TIMESTAMP;

    ELSE
        -- Forward scanning or anchor-only advancement
        -- must not rewrite earlier reorg evidence.
        IF NEW.reorg_count IS DISTINCT FROM OLD.reorg_count
            OR NEW.last_reorg_at IS DISTINCT FROM OLD.last_reorg_at
            OR NEW.last_reorg_reason
                  IS DISTINCT FROM OLD.last_reorg_reason
            OR NEW.last_reorg_previous_block_number
                  IS DISTINCT FROM OLD.last_reorg_previous_block_number
            OR NEW.last_reorg_previous_block_hash
                IS DISTINCT FROM OLD.last_reorg_previous_block_hash THEN
            RAISE EXCEPTION
                'Normal checkpoint progress cannot modify reorg history'
                USING ERRCODE = '23514';
        END IF;
    END IF;

    NEW.updated_at := CURRENT_TIMESTAMP;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd
