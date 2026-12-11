package persistence

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"reflect"
	"strings"
	"time"

	"github.com/dyssos29/food-delivery-platform/services/payment-service/internal/domain"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/uptrace/bun"
)

var (
	ErrCheckpointNotFound = errors.New("chain checkpoint not found")
	ErrCheckpointExists   = errors.New("chain checkpoint already exists")
	ErrCheckpointConflict = errors.New("chain checkpoint conflict")
)

// FinalizedAnchor represents independently verified
// finalized block evidence supplied by the monitor.
//
// The repository validates structural constraints;
// it does not verify Ethereum finality or ancestry.
type FinalizedAnchor struct {
	BlockNumber int64
	BlockHash   []byte
}

// ChainCheckpointRepository stores the durable cursor
// of one logical blockchain event scanner.
//
// All transactions belong to the caller. The repository
// never commits, rolls back, or performs Ethereum RPC.
type ChainCheckpointRepository struct{}

func NewChainCheckpointRepository() *ChainCheckpointRepository {
	return &ChainCheckpointRepository{}
}

const checkpointColumnsSQL = `
	chain_id,
	monitor_name,
	last_processed_block_number,
	last_processed_block_hash,
	revision,
	reorg_count,
	last_reorg_at,
	last_reorg_reason,
	last_reorg_previous_block_number,
	last_reorg_previous_block_hash,
	updated_at,
	deployment_boundary_block_number,
	deployment_boundary_block_hash,
	last_finalized_block_number,
	last_finalized_block_hash
`

type checkpointRow interface {
	Scan(dest ...any) error
}

func scanCheckpoint(row checkpointRow) (
	domain.ChainCheckpoint,
	error,
) {
	var c domain.ChainCheckpoint

	err := row.Scan(
		&c.ChainID,
		&c.MonitorName,
		&c.LastProcessedBlockNumber,
		&c.LastProcessedBlockHash,
		&c.Revision,
		&c.ReorgCount,
		&c.LastReorgAt,
		&c.LastReorgReason,
		&c.LastReorgPreviousBlockNumber,
		&c.LastReorgPreviousBlockHash,
		&c.UpdatedAt,
		&c.DeploymentBoundaryBlockNumber,
		&c.DeploymentBoundaryBlockHash,
		&c.LastFinalizedBlockNumber,
		&c.LastFinalizedBlockHash,
	)
	if err != nil {
		return domain.ChainCheckpoint{}, err
	}

	// Do not return binary slices aliased to driver buffers.
	c.LastProcessedBlockHash = bytes.Clone(
		c.LastProcessedBlockHash,
	)
	c.DeploymentBoundaryBlockHash = bytes.Clone(
		c.DeploymentBoundaryBlockHash,
	)
	c.LastFinalizedBlockHash = bytes.Clone(
		c.LastFinalizedBlockHash,
	)
	c.LastReorgPreviousBlockHash = bytes.Clone(
		c.LastReorgPreviousBlockHash,
	)

	if err := c.Validate(); err != nil {
		return domain.ChainCheckpoint{},
			fmt.Errorf("invalid persisted checkpoint: %w", err)
	}

	return c, nil
}

func (r *ChainCheckpointRepository) GetTx(
	ctx context.Context,
	tx bun.Tx,
	chainID int64,
	monitorName string,
) (domain.ChainCheckpoint, error) {
	return r.getTx(ctx, tx, chainID, monitorName, false)
}

func (r *ChainCheckpointRepository) getTx(
	ctx context.Context,
	tx bun.Tx,
	chainID int64,
	monitorName string,
	lock bool,
) (domain.ChainCheckpoint, error) {
	if tx.Tx == nil {
		return domain.ChainCheckpoint{}, ErrPaymentTxRequired
	}
	if chainID != domain.BaseSepoliaChainID ||
		strings.TrimSpace(monitorName) == "" {
		return domain.ChainCheckpoint{},
			fmt.Errorf("%w: invalid checkpoint identity",
				ErrCheckpointConflict)
	}

	query := `SELECT ` + checkpointColumnsSQL + `
		FROM public.chain_checkpoints
		WHERE chain_id = ?
			AND monitor_name = ?`

	if lock {
		query += " FOR UPDATE"
	}

	c, err := scanCheckpoint(
		tx.QueryRowContext(ctx, query, chainID, monitorName),
	)

	if errors.Is(err, sql.ErrNoRows) {
		return domain.ChainCheckpoint{}, ErrCheckpointNotFound
	}
	if err != nil {
		return domain.ChainCheckpoint{},
			fmt.Errorf("read chain checkpoint: %w", err)
	}

	return c, nil
}

// InitializeTx creates an initial checkpoint at the
// escrow contract's verified predeployment boundary.
//
// A new checkpoint always starts with:
//
//	cursor = boundary
//	revision = 0
//	reorg_count = 0
//	finalized anchor = NULL
//
// The caller must independently verify the supplied
// boundary height and block hash through Ethereum RPC.
func (r *ChainCheckpointRepository) InitializeTx(
	ctx context.Context,
	tx bun.Tx,
	chainID int64,
	monitorName string,
	boundaryNumber int64,
	boundaryHash []byte,
) (domain.ChainCheckpoint, error) {
	if tx.Tx == nil {
		return domain.ChainCheckpoint{}, ErrPaymentTxRequired
	}

	initial := domain.ChainCheckpoint{
		ChainID:                       chainID,
		MonitorName:                   monitorName,
		DeploymentBoundaryBlockNumber: boundaryNumber,
		DeploymentBoundaryBlockHash:   bytes.Clone(boundaryHash),
		LastProcessedBlockNumber:      boundaryNumber,
		LastProcessedBlockHash:        bytes.Clone(boundaryHash),
	}

	if err := initial.Validate(); err != nil {
		return domain.ChainCheckpoint{}, err
	}

	_, err := tx.ExecContext(ctx, `
		INSERT INTO public.chain_checkpoints (
			chain_id,
			monitor_name,
			last_processed_block_number,
			last_processed_block_hash,
			deployment_boundary_block_number,
			deployment_boundary_block_hash
		)
		VALUES (?, ?, ?, ?, ?, ?)`,
		initial.ChainID,
		initial.MonitorName,
		initial.LastProcessedBlockNumber,
		initial.LastProcessedBlockHash,
		initial.DeploymentBoundaryBlockNumber,
		initial.DeploymentBoundaryBlockHash,
	)
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) &&
			pgErr.Code == "23505" {
			return domain.ChainCheckpoint{},
				fmt.Errorf("%w: %w", ErrCheckpointExists, err)
		}
		return domain.ChainCheckpoint{},
			fmt.Errorf("initialize checkpoint: %w", err)
	}

	return r.GetTx(ctx, tx, chainID, monitorName)
}

// AdvanceTx persists forward scanner progress.
//
// A finalized anchor may optionally be advanced in
// the SAME transaction as the scanner cursor.
//
// The blockchain monitor must verify that the entire
// processed batch is canonical and its effects have
// been persisted before the transaction commits.
func (r *ChainCheckpointRepository) AdvanceTx(
	ctx context.Context,
	tx bun.Tx,
	before domain.ChainCheckpoint,
	nextBlock int64,
	nextHash []byte,
	anchor *FinalizedAnchor,
) (domain.ChainCheckpoint, error) {
	current, err := r.lockExpectedTx(ctx, tx, before)
	if err != nil {
		return domain.ChainCheckpoint{}, err
	}

	if nextBlock <= current.LastProcessedBlockNumber {
		return domain.ChainCheckpoint{},
			fmt.Errorf("%w: scanner must move forward",
				domain.ErrInvalidCheckpointTransition)
	}

	next := current
	next.LastProcessedBlockNumber = nextBlock
	next.LastProcessedBlockHash = bytes.Clone(nextHash)

	if anchor != nil {
		height := anchor.BlockNumber
		next.LastFinalizedBlockNumber = &height
		next.LastFinalizedBlockHash = bytes.Clone(anchor.BlockHash)
	}

	return r.persistTransitionTx(ctx, tx, current, next)
}

// PromoteFinalizedAnchorTx advances the finalized
// recovery anchor without changing the scanner cursor.
//
// This is useful when an already-processed checkpoint
// itself becomes finalized later.
//
// The caller must verify that the proposed block
// belongs to previously processed canonical history.
func (r *ChainCheckpointRepository) PromoteFinalizedAnchorTx(
	ctx context.Context,
	tx bun.Tx,
	before domain.ChainCheckpoint,
	anchor FinalizedAnchor,
) (domain.ChainCheckpoint, error) {
	current, err := r.lockExpectedTx(ctx, tx, before)
	if err != nil {
		return domain.ChainCheckpoint{}, err
	}

	next := current
	height := anchor.BlockNumber
	next.LastFinalizedBlockNumber = &height
	next.LastFinalizedBlockHash = bytes.Clone(anchor.BlockHash)

	return r.persistTransitionTx(ctx, tx, current, next)
}

// RewindTx records an explicitly verified recovery
// position after detection of a chain reorganization.
//
// The finalized anchor is never changed by a rewind.
// The existing SQL trigger records the previous cursor,
// the reorganization reason, and the reorganization time.
//
// The application service must also coordinate affected
// Payment holds and compensation/outbox effects.
func (r *ChainCheckpointRepository) RewindTx(
	ctx context.Context,
	tx bun.Tx,
	before domain.ChainCheckpoint,
	recoveryBlock int64,
	recoveryHash []byte,
	reason string,
) (domain.ChainCheckpoint, error) {
	current, err := r.lockExpectedTx(ctx, tx, before)
	if err != nil {
		return domain.ChainCheckpoint{}, err
	}

	if strings.TrimSpace(reason) == "" ||
		current.ReorgCount == math.MaxInt64 {
		return domain.ChainCheckpoint{},
			fmt.Errorf("%w: invalid reorganization metadata",
				domain.ErrInvalidCheckpointTransition)
	}

	isRewind := recoveryBlock < current.LastProcessedBlockNumber ||
		(recoveryBlock == current.LastProcessedBlockNumber &&
			!bytes.Equal(recoveryHash, current.LastProcessedBlockHash))

	if !isRewind {
		return domain.ChainCheckpoint{},
			fmt.Errorf("%w: recovery must rewind the cursor",
				domain.ErrInvalidCheckpointTransition)
	}

	next := current
	next.LastProcessedBlockNumber = recoveryBlock
	next.LastProcessedBlockHash = bytes.Clone(recoveryHash)
	next.ReorgCount++
	next.LastReorgReason = &reason

	// These fields are ultimately assigned by the
	// PostgreSQL lifecycle trigger. Supply the expected
	// next shape for domain pre-validation.
	now := time.Now().UTC()
	previous := current.LastProcessedBlockNumber
	next.LastReorgAt = &now
	next.LastReorgPreviousBlockNumber = &previous
	next.LastReorgPreviousBlockHash = bytes.Clone(
		current.LastProcessedBlockHash,
	)

	return r.persistTransitionTx(ctx, tx, current, next)
}

// lockExpectedTx serializes checkpoint modifications and
// rejects caller snapshots that no longer match the
// authoritative PostgreSQL row.
func (r *ChainCheckpointRepository) lockExpectedTx(
	ctx context.Context,
	tx bun.Tx,
	before domain.ChainCheckpoint,
) (domain.ChainCheckpoint, error) {
	if tx.Tx == nil {
		return domain.ChainCheckpoint{}, ErrPaymentTxRequired
	}

	if err := before.Validate(); err != nil {
		return domain.ChainCheckpoint{}, err
	}

	current, err := r.getTx(
		ctx, tx, before.ChainID, before.MonitorName, true,
	)
	if err != nil {
		return domain.ChainCheckpoint{}, err
	}

	if !reflect.DeepEqual(current, before) {
		return domain.ChainCheckpoint{}, ErrCheckpointConflict
	}

	return current, nil
}

// persistTransitionTx validates a proposed transition,
// enforces the expected checkpoint revision in SQL,
// then validates the resulting trigger-produced snapshot.
//
// IMPORTANT: If this method returns an error AFTER an
// UPDATE, the caller must roll back the transaction.
func (r *ChainCheckpointRepository) persistTransitionTx(
	ctx context.Context,
	tx bun.Tx,
	before, next domain.ChainCheckpoint,
) (domain.ChainCheckpoint, error) {
	if before.Revision == math.MaxInt64 {
		return domain.ChainCheckpoint{}, ErrCheckpointConflict
	}

	next.Revision = before.Revision + 1

	if err := next.Validate(); err != nil {
		return domain.ChainCheckpoint{}, err
	}

	if err := domain.ValidateCheckpointTransition(
		before, next,
	); err != nil {
		return domain.ChainCheckpoint{}, err
	}

	// SQL trigger owns last_reorg_at and the previous
	// cursor fields. It also enforces boundary, anchor
	// and revision invariants.
	result, err := tx.ExecContext(ctx, `
		UPDATE public.chain_checkpoints
		SET
			last_processed_block_number = ?,
			last_processed_block_hash = ?,
			last_finalized_block_number = ?,
			last_finalized_block_hash = ?,
			revision = ?,
			reorg_count = ?,
			last_reorg_reason = ?
		WHERE chain_id = ?
			AND monitor_name = ?
			AND revision = ?`,
		next.LastProcessedBlockNumber,
		next.LastProcessedBlockHash,
		next.LastFinalizedBlockNumber,
		next.LastFinalizedBlockHash,
		next.Revision,
		next.ReorgCount,
		next.LastReorgReason,
		before.ChainID,
		before.MonitorName,
		before.Revision,
	)
	if err != nil {
		return domain.ChainCheckpoint{},
			fmt.Errorf("persist checkpoint transition: %w", err)
	}

	affected, err := result.RowsAffected()
	if err != nil {
		return domain.ChainCheckpoint{}, err
	}
	if affected != 1 {
		return domain.ChainCheckpoint{}, ErrCheckpointConflict
	}

	updated, err := r.GetTx(
		ctx, tx, before.ChainID, before.MonitorName,
	)
	if err != nil {
		return domain.ChainCheckpoint{}, err
	}

	if err := domain.ValidateCheckpointTransition(
		before, updated,
	); err != nil {
		return domain.ChainCheckpoint{}, err
	}

	return updated, nil
}
