package repository

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"reflect"

	"github.com/dyssos29/food-delivery-platform/services/payment-service/internal/domain"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/uptrace/bun"
)

var (
	ErrOperationNotFound = errors.New("payment operation not found")
	ErrOperationConflict = errors.New(
		"payment operation conflict",
	)
)

// PaymentOperationRepository stores blockchain transaction
// attempts using the caller-owned Bun transaction.
//
// One row represents one attempt, not the entire logical
// operation. A retry or replacement uses a new attempt row.
// Re-inclusion of the same transaction retains its attempt row
// and creates a new observation in payment_operation_receipts.
//
// The repository never commits, rolls back, signs or
// submits blockchain transactions.
type PaymentOperationRepository struct {
	payments *PaymentRepository
}

func NewPaymentOperationRepository() *PaymentOperationRepository {
	return &PaymentOperationRepository{
		payments: NewPaymentRepository(),
	}
}

// GetByIDTx retrieves an attempt without taking an
// explicit FOR UPDATE lock.
func (r *PaymentOperationRepository) GetByIDTx(
	ctx context.Context,
	tx bun.Tx,
	operationID string,
) (domain.PaymentOperation, error) {
	return r.getByIDTx(ctx, tx, operationID, false)
}

// getByIDTx retrieves an operation and optionally locks
// its row for a lifecycle transition.
//
// Financial writers must lock the parent Payment first,
// before locking an individual operation.
func (r *PaymentOperationRepository) getByIDTx(
	ctx context.Context,
	tx bun.Tx,
	operationID string,
	lock bool,
) (domain.PaymentOperation, error) {
	if tx.Tx == nil {
		return domain.PaymentOperation{}, ErrPaymentTxRequired
	}

	record := new(operationRecord)

	query := tx.NewSelect().
		Model(record).
		ModelTableExpr("public.payment_operations AS op").
		Where("op.id = ?::uuid", operationID)

	if lock {
		query = query.For("UPDATE")
	}

	if err := query.Scan(ctx); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return domain.PaymentOperation{}, ErrOperationNotFound
		}

		return domain.PaymentOperation{},
			fmt.Errorf("read payment operation: %w", err)
	}

	operation, err := record.toDomain()
	if err != nil {
		return domain.PaymentOperation{},
			fmt.Errorf("invalid persisted operation: %w", err)
	}

	return operation, nil
}

// InsertPreparedTx creates one PREPARED transaction attempt.
//
// Requirements:
//   - The parent Payment exists and can be locked.
//   - Frozen escrow terms already exist.
//   - The operation is structurally valid and PREPARED.
//   - There is no unresolved or successful canonical attempt for
//     the same Payment and operation type.
//   - Database uniqueness constraints are satisfied.
//
// The caller must independently authorize the intended
// financial action and reconcile any previous uncertain
// blockchain effects before creating a retry.
func (r *PaymentOperationRepository) InsertPreparedTx(
	ctx context.Context,
	tx bun.Tx,
	operation domain.PaymentOperation,
) (domain.PaymentOperation, error) {
	if tx.Tx == nil {
		return domain.PaymentOperation{}, ErrPaymentTxRequired
	}

	if operation.Status != domain.OperationPrepared {
		return domain.PaymentOperation{},
			fmt.Errorf(
				"%w: initial attempt must be PREPARED",
				ErrOperationConflict,
			)
	}

	if err := operation.Validate(); err != nil {
		return domain.PaymentOperation{}, err
	}

	// All cooperating financial writers acquire the
	// parent Payment lock before touching child records.
	if _, err := r.payments.LockByIDTx(
		ctx, tx, operation.PaymentID,
	); err != nil {
		return domain.PaymentOperation{}, err
	}

	// An attempt cannot be created before the immutable
	// escrow configuration has been established.
	var hasEscrow bool
	err := tx.QueryRowContext(ctx, `
		SELECT EXISTS (
			SELECT 1
			FROM public.payment_escrow_terms
			WHERE payment_id = ?::uuid
		)`,
		operation.PaymentID,
	).Scan(&hasEscrow)

	if err != nil {
		return domain.PaymentOperation{},
			fmt.Errorf("check escrow terms: %w", err)
	}

	if !hasEscrow {
		return domain.PaymentOperation{}, ErrEscrowTermsNotFound
	}

	// An unresolved or already-confirmed attempt blocks
	// creation of another attempt of the same type.
	//
	// This includes PREPARED, SUBMITTED, L2_INCLUDED,
	// L2_SAFE and successful L1_FINALIZED attempts.
	// A finalized reverted receipt no longer blocks a retry.
	//
	// FAILED and REORGED attempts remain as history,
	// but retry authorization still requires external
	// blockchain reconciliation by the application layer.
	var existingActive bool

	err = tx.QueryRowContext(ctx, `
		SELECT EXISTS (
			SELECT 1
			FROM public.payment_operations
			WHERE payment_id = ?::uuid
			AND operation_type = ?
			AND status NOT IN ('FAILED', 'REORGED')
			AND NOT (status = 'L1_FINALIZED' AND receipt_success IS FALSE)
		)`,
		operation.PaymentID,
		string(operation.Type),
	).Scan(&existingActive)

	if err != nil {
		return domain.PaymentOperation{},
			fmt.Errorf("check existing operation attempts: %w", err)
	}

	if existingActive {
		return domain.PaymentOperation{},
			fmt.Errorf(
				"%w: unresolved or confirmed %s attempt already exists",
				ErrOperationConflict,
				operation.Type,
			)
	}

	// The database supplies creation/update timestamps.
	// IDs and attempt numbers are supplied by the caller
	// for deterministic workflow identity.
	_, err = tx.ExecContext(ctx, `
		INSERT INTO public.payment_operations (
			id,
			payment_id,
			logical_operation_id,
			operation_type,
			attempt_number,
			status
		)
		VALUES (
			?::uuid,
			?::uuid,
			?::uuid,
			?,
			?,
			'PREPARED'
		)`,
		operation.ID,
		operation.PaymentID,
		operation.LogicalOperationID,
		string(operation.Type),
		operation.AttemptNumber,
	)

	if err != nil {
		var pgErr *pgconn.PgError

		if errors.As(err, &pgErr) &&
			pgErr.Code == "23505" {
			return domain.PaymentOperation{},
				fmt.Errorf(
					"%w: %v",
					ErrOperationConflict,
					err,
				)
		}

		return domain.PaymentOperation{},
			fmt.Errorf("insert payment operation: %w", err)
	}

	return r.GetByIDTx(ctx, tx, operation.ID)
}

// AdvanceTx persists one permitted transition of an
// existing blockchain attempt.
//
// It does not retrieve Ethereum receipts, verify
// canonicality or submit blockchain transactions.
//
// The application layer must supply verified evidence
// and coordinate financial holds and business effects.
// Receipt invalidation is reserved for the financial recovery
// coordinator, which must also persist the recovery audit.
func (r *PaymentOperationRepository) AdvanceTx(
	ctx context.Context,
	tx bun.Tx,
	before domain.PaymentOperation,
	after domain.PaymentOperation,
) (domain.PaymentOperation, error) {
	if tx.Tx == nil {
		return domain.PaymentOperation{}, ErrPaymentTxRequired
	}

	if after.Status == domain.OperationReorged {
		return domain.PaymentOperation{}, fmt.Errorf(
			"%w: invalidation requires financial recovery coordinator",
			domain.ErrInvalidOperationTransition,
		)
	}

	return r.advanceTx(ctx, tx, before, after)
}

// AdvanceReconciliationTx is reserved for the financial recovery coordinator.
// The caller must persist the matching recovery audit and financial
// effects in the same transaction. PostgreSQL rejects unaudited
// invalidation at commit. Ordinary transitions must use AdvanceTx.
func (r *PaymentOperationRepository) AdvanceReconciliationTx(
	ctx context.Context,
	tx bun.Tx,
	before domain.PaymentOperation,
	after domain.PaymentOperation,
) (domain.PaymentOperation, error) {
	return r.advanceTx(ctx, tx, before, after)
}

// advanceTx is reserved for internal transactional coordination.
// PostgreSQL requires a recovery audit before invalidation can commit.
// Any error requires rollback to the enclosing transaction or savepoint.
func (r *PaymentOperationRepository) advanceTx(
	ctx context.Context,
	tx bun.Tx,
	before domain.PaymentOperation,
	after domain.PaymentOperation,
) (domain.PaymentOperation, error) {
	if tx.Tx == nil {
		return domain.PaymentOperation{}, ErrPaymentTxRequired
	}

	// Lock order: parent Payment, then operation attempt.
	// Every financial writer must follow this ordering.
	if _, err := r.payments.LockByIDTx(
		ctx, tx, before.PaymentID,
	); err != nil {
		return domain.PaymentOperation{}, err
	}

	current, err := r.getByIDTx(
		ctx, tx, before.ID, true,
	)
	if err != nil {
		return domain.PaymentOperation{}, err
	}

	// Reject stale snapshots instead of silently
	// recalculating the caller's proposed transition.
	if !reflect.DeepEqual(current, before) {
		return domain.PaymentOperation{}, ErrOperationConflict
	}

	if err := domain.ValidateOperationTransition(
		current, after,
	); err != nil {
		return domain.PaymentOperation{}, err
	}

	// Never reactivate an old transaction while a replacement attempt
	// is unresolved or successfully confirmed. The monitor must
	// reconcile competing attempts and financial holds first.
	if current.Status == domain.OperationReorged {
		var competing bool
		err := tx.QueryRowContext(ctx, `
			SELECT EXISTS (
				SELECT 1
				FROM public.payment_operations
				WHERE payment_id = ?::uuid
				AND operation_type = ?
				AND id <> ?::uuid
				AND status NOT IN ('FAILED', 'REORGED')
				AND NOT (status = 'L1_FINALIZED' AND receipt_success IS FALSE)
			)`,
			current.PaymentID,
			string(current.Type),
			current.ID,
		).Scan(&competing)

		if err != nil {
			return domain.PaymentOperation{}, err
		}
		if competing {
			return domain.PaymentOperation{}, fmt.Errorf(
				"%w: a replacement attempt is unresolved",
				ErrOperationConflict,
			)
		}
	}

	// PostgreSQL maintains the receipt observation and its reference
	// atomically with the operation update.
	result, err := tx.ExecContext(ctx, `
		UPDATE public.payment_operations
		SET
			status = ?,
			transaction_hash = ?,
			receipt_block_number = ?,
			receipt_block_hash = ?,
			receipt_success = ?,
			is_canonical = ?,
			submitted_at = ?,
			l2_included_at = ?,
			l2_safe_at = ?,
			l1_finalized_at = ?,
			reorg_detected_at = ?,
			failure_reason = ?,
			updated_at = CURRENT_TIMESTAMP
		WHERE id = ?::uuid
		AND status = ?
		AND updated_at = ?`,
		string(after.Status),
		after.TransactionHash,
		after.ReceiptBlockNumber,
		after.ReceiptBlockHash,
		after.ReceiptSuccess,
		after.IsCanonical,
		after.SubmittedAt,
		after.L2IncludedAt,
		after.L2SafeAt,
		after.L1FinalizedAt,
		after.ReorgDetectedAt,
		after.FailureReason,
		before.ID,
		string(before.Status),
		before.UpdatedAt,
	)

	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) &&
			pgErr.Code == "23505" {
			return domain.PaymentOperation{},
				fmt.Errorf(
					"%w: %v",
					ErrOperationConflict,
					err,
				)
		}

		return domain.PaymentOperation{},
			fmt.Errorf("advance payment operation: %w", err)
	}

	affected, err := result.RowsAffected()
	if err != nil {
		return domain.PaymentOperation{},
			fmt.Errorf("read operation update result: %w", err)
	}

	if affected != 1 {
		return domain.PaymentOperation{}, ErrOperationConflict
	}

	// Return the authoritative database snapshot,
	// including the persisted observation timestamps.
	updated, err := r.GetByIDTx(ctx, tx, before.ID)
	if err != nil {
		return domain.PaymentOperation{}, err
	}

	if updated.Status != after.Status {
		return domain.PaymentOperation{},
			fmt.Errorf(
				"%w: unexpected persisted status",
				ErrOperationConflict,
			)
	}

	return updated, nil
}
