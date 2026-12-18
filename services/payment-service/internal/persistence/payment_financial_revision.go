package persistence

import (
	"context"
	"database/sql"
	"errors"
	"math"

	"github.com/dyssos29/food-delivery-platform/services/payment-service/internal/domain"
	"github.com/uptrace/bun"
)

// bumpFinancialRevisionTx advances published information without reversing
// Payment business status. The caller must already hold the parent lock.
func (r *PaymentRepository) bumpFinancialRevisionTx(
	ctx context.Context, tx bun.Tx, before domain.Payment,
) (domain.Payment, error) {
	if tx.Tx == nil {
		return domain.Payment{}, ErrPaymentTxRequired
	}
	if before.Revision == math.MaxInt64 {
		return domain.Payment{}, ErrPaymentConflict
	}
	after := before
	err := tx.QueryRowContext(ctx, `
		UPDATE public.payments
		SET payment_revision = payment_revision + 1,
			updated_at = CURRENT_TIMESTAMP
		WHERE id = ?::uuid AND status = ? AND payment_revision = ?
		RETURNING payment_revision, updated_at`,
		before.ID, string(before.Status), before.Revision,
	).Scan(&after.Revision, &after.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.Payment{}, ErrPaymentConflict
	}

	return after, err
}
