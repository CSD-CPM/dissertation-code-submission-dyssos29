package persistence

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/dyssos29/food-delivery-platform/services/payment-service/internal/domain"
	"github.com/uptrace/bun"
)

var ErrReceiptNotFound = errors.New("payment receipt observation not found")

// GetReceiptByIDTx reads immutable observation identity independently of the
// operation's latest projection. Historical replay can therefore use this ID.
func (r *PaymentOperationRepository) GetReceiptByIDTx(
	ctx context.Context,
	tx bun.Tx,
	id string,
) (domain.ReceiptObservation, error) {
	if tx.Tx == nil {
		return domain.ReceiptObservation{}, ErrPaymentTxRequired
	}

	var observation domain.ReceiptObservation

	err := tx.QueryRowContext(ctx, `
		SELECT
			id::text,
			operation_id::text,
			payment_id::text,
			block_number,
			block_hash,
			success,
			included_at,
			safe_at,
			finalized_at,
			invalidated_at,
			recorded_at
		FROM public.payment_operation_receipts
		WHERE id = ?::uuid`,
		id,
	).Scan(
		&observation.ID,
		&observation.OperationID,
		&observation.PaymentID,
		&observation.BlockNumber,
		&observation.BlockHash,
		&observation.Success,
		&observation.IncludedAt,
		&observation.SafeAt,
		&observation.FinalizedAt,
		&observation.InvalidatedAt,
		&observation.RecordedAt,
	)

	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return domain.ReceiptObservation{}, ErrReceiptNotFound
		} else {
			return domain.ReceiptObservation{},
				fmt.Errorf("read receipt observation: %w", err)
		}
	}

	if err := observation.Validate(); err != nil {
		return domain.ReceiptObservation{}, err
	}

	return observation, nil
}
