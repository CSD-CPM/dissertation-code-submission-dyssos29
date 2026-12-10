package persistence

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/dyssos29/food-delivery-platform/services/payment-service/internal/domain"
	"github.com/uptrace/bun"
)

var (
	ErrPaymentNotFound      = errors.New("payment not found")
	ErrPaymentConflict      = errors.New("payment revision or status conflict")
	ErrPaymentTxRequired    = errors.New("Payment transaction is required")
	ErrInvalidPaymentLookup = errors.New("invalid Payment lookup")
)

// PaymentRepository implements transaction-scoped
// Payment persistence using Bun and PostgreSQL.
//
// It never begins, commits or rolls back a transaction.
// The caller owns that lifecycle.
type PaymentRepository struct{}

func NewPaymentRepository() *PaymentRepository {
	return &PaymentRepository{}
}

// GetByIDTx reads a Payment without acquiring an
// explicit row-level write lock.
func (r *PaymentRepository) GetByIDTx(
	ctx context.Context,
	tx bun.Tx,
	paymentID string,
) (domain.Payment, error) {
	return r.getPaymentTx(ctx, tx, paymentID, false)
}

// LockByIDTx acquires FOR UPDATE on a Payment row.
//
// The caller must keep the same transaction open
// throughout authorization, state change and outbox
// insertion.
func (r *PaymentRepository) LockByIDTx(
	ctx context.Context,
	tx bun.Tx,
	paymentID string,
) (domain.Payment, error) {
	return r.getPaymentTx(ctx, tx, paymentID, true)
}

func (r *PaymentRepository) getPaymentTx(
	ctx context.Context,
	tx bun.Tx,
	paymentID string,
	lock bool,
) (domain.Payment, error) {
	if tx.Tx == nil {
		return domain.Payment{}, ErrPaymentTxRequired
	}

	if strings.TrimSpace(paymentID) == "" {
		return domain.Payment{}, ErrInvalidPaymentLookup
	}

	record := new(paymentRecord)

	query := tx.NewSelect().
		Model(record).
		ModelTableExpr("public.payments AS p").
		Where("p.id = ?::uuid", paymentID)

	if lock {
		query = query.For("UPDATE")
	}

	if err := query.Scan(ctx); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return domain.Payment{}, ErrPaymentNotFound
		}

		return domain.Payment{},
			fmt.Errorf("query Payment: %w", err)
	}

	payment, err := record.toDomain()
	if err != nil {
		return domain.Payment{},
			fmt.Errorf("invalid persisted Payment: %w", err)
	}

	return payment, nil
}

// GetByOrderIDTx retrieves a Payment by its unique
// order_id without acquiring a write lock.
func (r *PaymentRepository) GetByOrderIDTx(
	ctx context.Context,
	tx bun.Tx,
	orderID string,
) (domain.Payment, error) {
	if tx.Tx == nil {
		return domain.Payment{}, ErrPaymentTxRequired
	}

	if strings.TrimSpace(orderID) == "" {
		return domain.Payment{}, ErrInvalidPaymentLookup
	}

	record := new(paymentRecord)

	err := tx.NewSelect().
		Model(record).
		ModelTableExpr("public.payments AS p").
		Where("p.order_id = ?::uuid", orderID).
		Scan(ctx)

	if errors.Is(err, sql.ErrNoRows) {
		return domain.Payment{}, ErrPaymentNotFound
	}

	if err != nil {
		return domain.Payment{},
			fmt.Errorf("query Payment by Order: %w", err)
	}

	payment, err := record.toDomain()
	if err != nil {
		return domain.Payment{},
			fmt.Errorf("invalid persisted Payment: %w", err)
	}

	return payment, nil
}

// UpdateStatusTx persists an already-authorized
// Payment state change.
//
// CRITICAL:
// This method performs structural lifecycle validation,
// but it DOES NOT authorize financial actions.
//
// The application service must first obtain trusted
// blockchain and Saga evidence, check active holds,
// and authorize the action inside this transaction.
//
// Call LockByIDTx before performing the financial
// read-modify-write sequence.
//
// The status and revision predicates provide an
// additional optimistic concurrency safeguard.
func (r *PaymentRepository) UpdateStatusTx(
	ctx context.Context,
	tx bun.Tx,
	before domain.Payment,
	next domain.PaymentStatus,
) (domain.Payment, error) {
	if tx.Tx == nil {
		return domain.Payment{}, ErrPaymentTxRequired
	}

	after := before
	after.Status = next

	if before.Revision == int64(^uint64(0)>>1) {
		return domain.Payment{},
			fmt.Errorf("%w: revision overflow", ErrPaymentConflict)
	}
	after.Revision++

	if err := domain.ValidatePaymentTransition(
		before, after,
	); err != nil {
		return domain.Payment{}, err
	}

	result, err := tx.NewUpdate().
		Model((*paymentRecord)(nil)).
		ModelTableExpr("public.payments AS p").
		Set("status = ?", string(next)).
		Set("payment_revision = payment_revision + 1").
		Set("updated_at = CURRENT_TIMESTAMP").
		Where("p.id = ?::uuid", before.ID).
		Where("p.payment_revision = ?", before.Revision).
		Where("p.status = ?", string(before.Status)).
		Returning("NULL").
		Exec(ctx)

	if err != nil {
		return domain.Payment{},
			fmt.Errorf("update Payment status: %w", err)
	}

	affected, err := result.RowsAffected()
	if err != nil {
		return domain.Payment{},
			fmt.Errorf("read Payment update result: %w", err)
	}

	if affected != 1 {
		return domain.Payment{}, ErrPaymentConflict
	}

	// Return authoritative values, including the
	// database-generated updated_at timestamp.
	updated, err := r.LockByIDTx(ctx, tx, before.ID)
	if err != nil {
		return domain.Payment{}, err
	}

	if updated.Status != next ||
		updated.Revision != after.Revision {
		return domain.Payment{},
			fmt.Errorf(
				"%w: unexpected persisted Payment state",
				ErrPaymentConflict,
			)
	}

	return updated, nil
}
