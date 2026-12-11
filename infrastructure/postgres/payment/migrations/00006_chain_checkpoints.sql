
-- +goose Up

-- C3-04: Persistent blockchain monitor checkpoints.
--
-- One checkpoint per chain and monitor identity.
-- Normal scan progress advances the block position.
-- Rewinds and same-height hash replacements require
-- explicit reorganization metadata.
--
-- Checkpoints are not a substitute for canonical-chain
-- verification by the Payment Service.

CREATE TABLE public.chain_checkpoints (
    chain_id BIGINT NOT NULL
        CHECK (chain_id = 84532),

    monitor_name TEXT NOT NULL
        CHECK (length(trim(monitor_name)) > 0),

    last_processed_block_number BIGINT NOT NULL
        CHECK (last_processed_block_number >= 0),

    last_processed_block_hash BYTEA NOT NULL
        CHECK (octet_length(last_processed_block_hash) = 32),

    revision BIGINT NOT NULL DEFAULT 0
        CHECK (revision >= 0),

    reorg_count BIGINT NOT NULL DEFAULT 0
        CHECK (reorg_count >= 0),

    last_reorg_at TIMESTAMPTZ,

    last_reorg_reason TEXT,

    last_reorg_previous_block_number BIGINT
        CHECK (
            last_reorg_previous_block_number IS NULL
            OR last_reorg_previous_block_number >= 0
        ),

    last_reorg_previous_block_hash BYTEA
        CHECK (
            last_reorg_previous_block_hash IS NULL
            OR octet_length(last_reorg_previous_block_hash) = 32
        ),

    updated_at TIMESTAMPTZ NOT NULL
        DEFAULT CURRENT_TIMESTAMP,

    CONSTRAINT pk_chain_checkpoints
        PRIMARY KEY (chain_id, monitor_name),

    -- Before the first reorganization, all reorg
    -- metadata is absent. Afterward, it is complete.
    CONSTRAINT chk_checkpoint_reorg_metadata
        CHECK (
            (
                reorg_count = 0
                AND last_reorg_at IS NULL
                AND last_reorg_reason IS NULL
                AND last_reorg_previous_block_number IS NULL
                AND last_reorg_previous_block_hash IS NULL
            )
            OR
            (
                reorg_count > 0
                AND last_reorg_at IS NOT NULL
                AND last_reorg_reason IS NOT NULL
                AND length(trim(last_reorg_reason)) > 0
                AND last_reorg_previous_block_number IS NOT NULL
                AND last_reorg_previous_block_hash IS NOT NULL
            )
        )
);

ALTER TABLE public.chain_checkpoints
    OWNER TO payment_service_user;

-- Enforce checkpoint lifecycle and explicit rewinds.

-- +goose StatementBegin
CREATE FUNCTION public.enforce_chain_checkpoint_lifecycle()
RETURNS TRIGGER
LANGUAGE plpgsql
AS $$
DECLARE
    is_rewind BOOLEAN;
BEGIN
    IF TG_OP = 'DELETE' THEN
        RAISE EXCEPTION
            'Chain checkpoints cannot be deleted'
            USING ERRCODE = '23514';
    END IF;

    IF TG_OP = 'INSERT' THEN
        IF NEW.revision <> 0
            OR NEW.reorg_count <> 0
            OR NEW.last_reorg_at IS NOT NULL
            OR NEW.last_reorg_reason IS NOT NULL
            OR NEW.last_reorg_previous_block_number IS NOT NULL
            OR NEW.last_reorg_previous_block_hash IS NOT NULL THEN
            RAISE EXCEPTION
                'New checkpoints require initial revision and no reorg history'
                USING ERRCODE = '23514';
        END IF;

        NEW.updated_at := CURRENT_TIMESTAMP;
        RETURN NEW;
    END IF;

    -- From here onward, TG_OP is UPDATE.

    IF NEW.chain_id IS DISTINCT FROM OLD.chain_id
        OR NEW.monitor_name IS DISTINCT FROM OLD.monitor_name THEN
        RAISE EXCEPTION
            'Checkpoint identity cannot be changed'
            USING ERRCODE = '23514';
    END IF;

    IF NEW.revision <> OLD.revision + 1 THEN
        RAISE EXCEPTION
            'Checkpoint revision must increase by exactly one'
            USING ERRCODE = '23514';
    END IF;

    IF NEW.last_processed_block_number =
        OLD.last_processed_block_number
        AND NEW.last_processed_block_hash =
            OLD.last_processed_block_hash THEN
        RAISE EXCEPTION
            'Checkpoint position must change'
            USING ERRCODE = '23514';
    END IF;

    -- A rewind is a lower block height or a different
    -- block hash at the same height.
    is_rewind := (
        NEW.last_processed_block_number <
            OLD.last_processed_block_number
        OR (
            NEW.last_processed_block_number =
                OLD.last_processed_block_number
            AND NEW.last_processed_block_hash <>
                OLD.last_processed_block_hash
        )
    );

    IF is_rewind THEN
        IF NEW.reorg_count <> OLD.reorg_count + 1
            OR NEW.last_reorg_reason IS NULL
            OR length(trim(NEW.last_reorg_reason)) = 0 THEN
            RAISE EXCEPTION
                'Checkpoint rewind requires explicit reorg metadata'
                USING ERRCODE = '23514';
        END IF;

        -- Preserve the checkpoint being replaced.
        NEW.last_reorg_previous_block_number :=
            OLD.last_processed_block_number;

        NEW.last_reorg_previous_block_hash :=
            OLD.last_processed_block_hash;

        NEW.last_reorg_at := CURRENT_TIMESTAMP;
    ELSE
        -- Normal forward progress must not rewrite
        -- the previous reorganization evidence.
        IF NEW.reorg_count IS DISTINCT FROM OLD.reorg_count
            OR NEW.last_reorg_at IS DISTINCT FROM OLD.last_reorg_at
            OR NEW.last_reorg_reason IS DISTINCT FROM OLD.last_reorg_reason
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

CREATE TRIGGER trg_chain_checkpoint_lifecycle
BEFORE INSERT OR UPDATE OR DELETE
ON public.chain_checkpoints
FOR EACH ROW
EXECUTE FUNCTION public.enforce_chain_checkpoint_lifecycle();
