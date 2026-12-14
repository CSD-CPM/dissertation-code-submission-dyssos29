package persistence

import (
	"time"

	"github.com/dyssos29/food-delivery-platform/services/payment-service/internal/domain"
	"github.com/uptrace/bun"
)

// operationRecord maps public.payment_operations.
//
// The database schema is managed exclusively by Goose.
type operationRecord struct {
	bun.BaseModel `bun:"table:payment_operations,alias:op"`

	ID                 string `bun:"id,pk,type:uuid"`
	PaymentID          string `bun:"payment_id,type:uuid"`
	LogicalOperationID string `bun:"logical_operation_id,type:uuid"`

	OperationType string `bun:"operation_type"`
	AttemptNumber int32  `bun:"attempt_number"`
	Status        string `bun:"status"`

	TransactionHash    []byte  `bun:"transaction_hash"`
	CurrentReceiptID   *string `bun:"current_receipt_id,type:uuid"`
	ReceiptBlockNumber *int64  `bun:"receipt_block_number"`
	ReceiptBlockHash   []byte  `bun:"receipt_block_hash"`
	ReceiptSuccess     *bool   `bun:"receipt_success"`
	IsCanonical        bool    `bun:"is_canonical"`

	SubmittedAt     *time.Time `bun:"submitted_at"`
	L2IncludedAt    *time.Time `bun:"l2_included_at"`
	L2SafeAt        *time.Time `bun:"l2_safe_at"`
	L1FinalizedAt   *time.Time `bun:"l1_finalized_at"`
	ReorgDetectedAt *time.Time `bun:"reorg_detected_at"`

	FailureReason *string `bun:"failure_reason"`

	CreatedAt time.Time `bun:"created_at"`
	UpdatedAt time.Time `bun:"updated_at"`
}

func (r operationRecord) toDomain() (
	domain.PaymentOperation,
	error,
) {
	operation := domain.PaymentOperation{
		ID:                 r.ID,
		PaymentID:          r.PaymentID,
		LogicalOperationID: r.LogicalOperationID,

		Type:          domain.OperationType(r.OperationType),
		AttemptNumber: r.AttemptNumber,
		Status:        domain.OperationStatus(r.Status),

		TransactionHash:    append([]byte(nil), r.TransactionHash...),
		CurrentReceiptID:   r.CurrentReceiptID,
		ReceiptBlockNumber: r.ReceiptBlockNumber,
		ReceiptBlockHash: append(
			[]byte(nil), r.ReceiptBlockHash...,
		),
		ReceiptSuccess: r.ReceiptSuccess,
		IsCanonical:    r.IsCanonical,

		SubmittedAt:     r.SubmittedAt,
		L2IncludedAt:    r.L2IncludedAt,
		L2SafeAt:        r.L2SafeAt,
		L1FinalizedAt:   r.L1FinalizedAt,
		ReorgDetectedAt: r.ReorgDetectedAt,

		FailureReason: r.FailureReason,
		CreatedAt:     r.CreatedAt,
		UpdatedAt:     r.UpdatedAt,
	}

	if err := operation.Validate(); err != nil {
		return domain.PaymentOperation{}, err
	}

	// Persisted receipt evidence must have a matching observation reference.
	if (operation.CurrentReceiptID == nil) != (operation.ReceiptBlockNumber == nil) {
		return domain.PaymentOperation{}, domain.ErrInvalidOperation
	}

	return operation, nil
}
