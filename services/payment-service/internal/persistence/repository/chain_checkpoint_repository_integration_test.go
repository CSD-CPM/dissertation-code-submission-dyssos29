//go:build integration

package repository_test

import (
	"bytes"
	"context"
	"errors"
	"testing"
	"time"

	"github.com/dyssos29/food-delivery-platform/services/payment-service/internal/domain"
	"github.com/dyssos29/food-delivery-platform/services/payment-service/internal/persistence/internal/testsupport"
	"github.com/dyssos29/food-delivery-platform/services/payment-service/internal/persistence/repository"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/uptrace/bun"
)

type checkpointFixture struct {
	t       *testing.T
	ctx     context.Context
	db      *bun.DB
	tx      bun.Tx
	repo    *repository.ChainCheckpointRepository
	current domain.ChainCheckpoint
}

func checkpointHash(value byte) []byte {
	return bytes.Repeat(
		[]byte{value},
		domain.EthereumHashSize,
	)
}

func newCheckpointFixture(
	t *testing.T,
	ctx context.Context,
	db *bun.DB,
) *checkpointFixture {
	t.Helper()

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		_ = tx.Rollback()
	})

	// Unique monitor identity prevents interaction
	// with any other integration-test checkpoint.
	id, _ := testsupport.NewRepositoryTestIDs(t, db)

	f := &checkpointFixture{
		t:    t,
		ctx:  ctx,
		db:   db,
		tx:   tx,
		repo: repository.NewChainCheckpointRepository(),
	}

	f.current, err = f.repo.InitializeTx(
		ctx,
		tx,
		domain.BaseSepoliaChainID,
		"payment-events-test-"+id,
		99,
		checkpointHash(0xaa),
	)
	if err != nil {
		t.Fatalf("initialize checkpoint: %v", err)
	}

	return f
}

func (f *checkpointFixture) advance(
	block int64,
	hash byte,
	anchor *repository.FinalizedAnchor,
) {
	f.t.Helper()

	updated, err := f.repo.AdvanceTx(
		f.ctx,
		f.tx,
		f.current,
		block,
		checkpointHash(hash),
		anchor,
	)
	if err != nil {
		f.t.Fatalf("advance checkpoint: %v", err)
	}

	if updated.Revision != f.current.Revision+1 {
		f.t.Fatal("revision did not increase")
	}

	f.current = updated
}

func (f *checkpointFixture) promote(
	block int64,
	hash byte,
) {
	f.t.Helper()

	updated, err := f.repo.PromoteFinalizedAnchorTx(
		f.ctx,
		f.tx,
		f.current,
		repository.FinalizedAnchor{
			BlockNumber: block,
			BlockHash:   checkpointHash(hash),
		},
	)
	if err != nil {
		f.t.Fatalf("promote anchor: %v", err)
	}

	if updated.Revision != f.current.Revision+1 {
		f.t.Fatal("anchor promotion did not advance revision")
	}

	f.current = updated
}

func (f *checkpointFixture) assertRecovery(
	expectedBlock int64,
	expectedHash byte,
) {
	f.t.Helper()

	block, hash, err := f.current.RecoveryBoundary()
	if err != nil {
		f.t.Fatal(err)
	}

	if block != expectedBlock ||
		!bytes.Equal(hash, checkpointHash(expectedHash)) {
		f.t.Fatalf(
			"wrong recovery boundary: block=%d hash=%x",
			block, hash,
		)
	}
}

func (f *checkpointFixture) assertConflict(
	stale domain.ChainCheckpoint,
) {
	f.t.Helper()

	_, err := f.repo.AdvanceTx(
		f.ctx, f.tx,
		stale,
		f.current.LastProcessedBlockNumber+1,
		checkpointHash(0xdd),
		nil,
	)

	if !errors.Is(err, repository.ErrCheckpointConflict) {
		f.t.Fatalf("expected stale checkpoint conflict: %v", err)
	}
}

func (f *checkpointFixture) assertInvalidRewind() {
	f.t.Helper()

	// Rewind below a stored finalized anchor.
	_, err := f.repo.RewindTx(
		f.ctx, f.tx, f.current,
		119, checkpointHash(0xee),
		"Invalid recovery below finalized anchor",
	)

	if !errors.Is(err, domain.ErrInvalidChainCheckpoint) &&
		!errors.Is(err, domain.ErrInvalidCheckpointTransition) {
		f.t.Fatalf(
			"expected invalid rewind rejection, got %v",
			err,
		)
	}
}

func (f *checkpointFixture) rewind(
	block int64,
	hash byte,
) {
	f.t.Helper()

	before := f.current

	updated, err := f.repo.RewindTx(
		f.ctx,
		f.tx,
		before,
		block,
		checkpointHash(hash),
		"Verified synthetic chain reorganization",
	)
	if err != nil {
		f.t.Fatalf("rewind checkpoint: %v", err)
	}

	if updated.Revision != before.Revision+1 ||
		updated.ReorgCount != before.ReorgCount+1 {
		f.t.Fatal("rewind revision or reorg count incorrect")
	}

	if updated.LastReorgPreviousBlockNumber == nil ||
		*updated.LastReorgPreviousBlockNumber !=
			before.LastProcessedBlockNumber ||
		!bytes.Equal(
			updated.LastReorgPreviousBlockHash,
			before.LastProcessedBlockHash,
		) {
		f.t.Fatal("previous checkpoint evidence not retained")
	}

	if updated.LastReorgAt == nil ||
		updated.LastReorgReason == nil {
		f.t.Fatal("reorganization metadata missing")
	}

	if (updated.LastFinalizedBlockNumber == nil) !=
		(before.LastFinalizedBlockNumber == nil) {
		f.t.Fatal("rewind changed finalized anchor presence")
	}

	if before.LastFinalizedBlockNumber != nil &&
		*updated.LastFinalizedBlockNumber !=
			*before.LastFinalizedBlockNumber {
		f.t.Fatal("rewind changed finalized anchor height")
	}

	if !bytes.Equal(
		updated.LastFinalizedBlockHash,
		before.LastFinalizedBlockHash,
	) {
		f.t.Fatal("rewind changed finalized anchor hash")
	}

	f.current = updated
}

func (f *checkpointFixture) assertDatabaseRejects(
	query string,
	args ...any,
) {
	f.t.Helper()

	const savepoint = "checkpoint_constraint_test"

	if _, err := f.tx.ExecContext(
		f.ctx, "SAVEPOINT "+savepoint,
	); err != nil {
		f.t.Fatal(err)
	}

	_, err := f.tx.ExecContext(f.ctx, query, args...)

	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) ||
		pgErr.Code != "23514" {
		f.t.Fatalf(
			"expected checkpoint constraint rejection, got %v",
			err,
		)
	}

	if _, err := f.tx.ExecContext(
		f.ctx, "ROLLBACK TO SAVEPOINT "+savepoint,
	); err != nil {
		f.t.Fatal(err)
	}

	if _, err := f.tx.ExecContext(
		f.ctx, "RELEASE SAVEPOINT "+savepoint,
	); err != nil {
		f.t.Fatal(err)
	}
}

func (f *checkpointFixture) rollbackAndVerify() {
	f.t.Helper()

	if err := f.tx.Rollback(); err != nil {
		f.t.Fatal(err)
	}

	var count int

	err := f.db.QueryRowContext(f.ctx, `
		SELECT COUNT(*)
		FROM public.chain_checkpoints
		WHERE chain_id = ?
			AND monitor_name = ?`,
		f.current.ChainID,
		f.current.MonitorName,
	).Scan(&count)
	if err != nil {
		f.t.Fatal(err)
	}

	if count != 0 {
		f.t.Fatal("checkpoint fixture survived rollback")
	}
}

// B is the immutable verified predeployment boundary, A is the optional previously verified finalized recovery anchor, and C is the last durably processed block.
func TestChainCheckpointRepositoryIntegration(t *testing.T) {
	db := testsupport.OpenPaymentRepositoryTestDB(t)

	ctx, cancel := context.WithTimeout(
		context.Background(),
		30*time.Second,
	)
	defer cancel()

	f := newCheckpointFixture(t, ctx, db)

	// A newly initialized checkpoint must equal B.
	if f.current.Revision != 0 ||
		f.current.ReorgCount != 0 ||
		f.current.LastFinalizedBlockNumber != nil {
		t.Fatal("incorrect initial checkpoint state")
	}

	f.assertRecovery(99, 0xaa)

	// Establish the scanner cursor at C = 120.
	f.advance(120, 0xbb, nil)

	// Establish A = 115 without changing C.
	f.promote(115, 0xcc)
	f.assertRecovery(115, 0xcc)

	// Advance cursor and anchor in one transaction.
	// Now A = 120 and C = 125.
	previous := f.current

	f.advance(
		125,
		0xdd,
		&repository.FinalizedAnchor{
			BlockNumber: 120,
			BlockHash:   checkpointHash(0xbb),
		},
	)

	f.assertRecovery(120, 0xbb)
	f.assertConflict(previous)

	// No rewind may cross the finalized anchor.
	f.assertInvalidRewind()

	// Rewind to the previously verified anchor.
	f.rewind(120, 0xbb)
	f.assertRecovery(120, 0xbb)

	// Subsequent forward processing must retain
	// previous reorganization evidence.
	reorgCount := f.current.ReorgCount
	previousReorg := f.current.LastReorgPreviousBlockNumber

	f.advance(121, 0xee, nil)

	if f.current.ReorgCount != reorgCount ||
		f.current.LastReorgPreviousBlockNumber == nil ||
		previousReorg == nil ||
		*f.current.LastReorgPreviousBlockNumber != *previousReorg {
		t.Fatal("forward progress rewrote reorganization history")
	}

	// Database protection: immutable boundary.
	f.assertDatabaseRejects(`
		UPDATE public.chain_checkpoints
		SET deployment_boundary_block_number = 98,
			revision = revision + 1
		WHERE chain_id = ?
			AND monitor_name = ?`,
		f.current.ChainID,
		f.current.MonitorName,
	)

	// Database protection: checkpoints cannot be deleted.
	f.assertDatabaseRejects(`
		DELETE FROM public.chain_checkpoints
		WHERE chain_id = ?
			AND monitor_name = ?`,
		f.current.ChainID,
		f.current.MonitorName,
	)

	f.rollbackAndVerify()
}

// Ensure a same-height hash replacement is treated as
// an explicit reorganization, not normal forward scanning.
func TestCheckpointSameHeightReorganization(t *testing.T) {
	db := testsupport.OpenPaymentRepositoryTestDB(t)

	ctx, cancel := context.WithTimeout(
		context.Background(),
		15*time.Second,
	)
	defer cancel()

	f := newCheckpointFixture(t, ctx, db)
	f.advance(110, 0xbb, nil)

	f.rewind(110, 0xcc)

	if f.current.ReorgCount != 1 ||
		f.current.LastProcessedBlockNumber != 110 ||
		!bytes.Equal(
			f.current.LastProcessedBlockHash,
			checkpointHash(0xcc),
		) {
		t.Fatal("same-height reorganization was not persisted")
	}

	f.rollbackAndVerify()
}
