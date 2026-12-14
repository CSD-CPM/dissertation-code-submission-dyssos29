package domain

import (
	"errors"
	"fmt"
	"strings"
	"time"
)

// OperationType identifies the financial action performed
// by an individual blockchain transaction attempt.
type OperationType string

const (
	OperationFunding    OperationType = "FUNDING"
	OperationRefund     OperationType = "REFUND"
	OperationSettlement OperationType = "SETTLEMENT"
)

func (t OperationType) Valid() bool {
	switch t {
	case OperationFunding, OperationRefund, OperationSettlement:
		return true
	default:
		return false
	}
}

// OperationStatus tracks blockchain attempt processing
// and confirmation. It is not a Payment business status.
type OperationStatus string

const (
	OperationPrepared    OperationStatus = "PREPARED"
	OperationSubmitted   OperationStatus = "SUBMITTED"
	OperationL2Included  OperationStatus = "L2_INCLUDED"
	OperationL2Safe      OperationStatus = "L2_SAFE"
	OperationL1Finalized OperationStatus = "L1_FINALIZED"
	OperationReorged     OperationStatus = "REORGED"
	// FAILED is a definitive pre-submission failure, not a reverted receipt.
	OperationFailed OperationStatus = "FAILED"
)

func (s OperationStatus) Valid() bool {
	switch s {
	case OperationPrepared,
		OperationSubmitted,
		OperationL2Included,
		OperationL2Safe,
		OperationL1Finalized,
		OperationReorged,
		OperationFailed:
		return true
	default:
		return false
	}
}

var ErrInvalidOperation = errors.New("invalid payment operation")

// PaymentOperation represents one on-chain transaction
// attempt. A logical operation can contain multiple
// attempts after failures or reorganizations.
// The same transaction may also be re-included in a new block.
// ReceiptSuccess is independent of confirmation and canonicality.
type PaymentOperation struct {
	ID                 string
	PaymentID          string
	LogicalOperationID string
	Type               OperationType
	AttemptNumber      int32
	Status             OperationStatus

	// Ethereum hashes are 32 bytes when present.
	TransactionHash []byte

	// CurrentReceiptID identifies the latest observation, including
	// a REORGED observation. PostgreSQL maintains this reference.
	CurrentReceiptID   *string
	ReceiptBlockNumber *int64
	ReceiptBlockHash   []byte
	ReceiptSuccess     *bool
	IsCanonical        bool

	SubmittedAt     *time.Time
	L2IncludedAt    *time.Time
	L2SafeAt        *time.Time
	L1FinalizedAt   *time.Time
	ReorgDetectedAt *time.Time

	FailureReason *string

	CreatedAt time.Time
	UpdatedAt time.Time
}

func (o PaymentOperation) Validate() error {
	if strings.TrimSpace(o.ID) == "" ||
		strings.TrimSpace(o.PaymentID) == "" ||
		strings.TrimSpace(o.LogicalOperationID) == "" {
		return fmt.Errorf("%w: missing required identity", ErrInvalidOperation)
	}

	if !o.Type.Valid() {
		return fmt.Errorf("%w: invalid operation type %q",
			ErrInvalidOperation, o.Type)
	}

	if !o.Status.Valid() {
		return fmt.Errorf("%w: invalid operation status %q",
			ErrInvalidOperation, o.Status)
	}

	if o.AttemptNumber < 1 {
		return fmt.Errorf("%w: attempt number must be positive",
			ErrInvalidOperation)
	}

	if len(o.TransactionHash) != 0 && len(o.TransactionHash) != 32 {
		return fmt.Errorf("%w: transaction hash must be 32 bytes",
			ErrInvalidOperation)
	}

	if len(o.ReceiptBlockHash) != 0 && len(o.ReceiptBlockHash) != 32 {
		return fmt.Errorf("%w: receipt block hash must be 32 bytes",
			ErrInvalidOperation)
	}

	if (o.ReceiptBlockNumber == nil) != (len(o.ReceiptBlockHash) == 0) {
		return fmt.Errorf("%w: receipt block number and hash must be paired",
			ErrInvalidOperation)
	}

	if o.ReceiptBlockNumber != nil && *o.ReceiptBlockNumber < 0 {
		return fmt.Errorf("%w: negative receipt block number",
			ErrInvalidOperation)
	}

	if o.CurrentReceiptID != nil &&
		strings.TrimSpace(*o.CurrentReceiptID) == "" {
		return fmt.Errorf("%w: empty receipt ID", ErrInvalidOperation)
	}

	if o.ReceiptSuccess != nil && o.ReceiptBlockNumber == nil {
		return fmt.Errorf("%w: receipt outcome requires block evidence",
			ErrInvalidOperation)
	}

	if o.FailureReason != nil &&
		strings.TrimSpace(*o.FailureReason) == "" {
		return fmt.Errorf("%w: empty failure reason", ErrInvalidOperation)
	}

	// Failure reasons describe definitive pre-submission failures.
	if (o.FailureReason != nil) != (o.Status == OperationFailed) {
		return fmt.Errorf("%w: failure reason conflicts with status",
			ErrInvalidOperation)
	}

	switch o.Status {
	case OperationPrepared:
		if len(o.TransactionHash) != 0 ||
			o.ReceiptBlockNumber != nil ||
			o.ReceiptSuccess != nil ||
			o.SubmittedAt != nil ||
			o.IsCanonical {
			return fmt.Errorf("%w: invalid prepared attempt",
				ErrInvalidOperation)
		}
	case OperationSubmitted:
		if len(o.TransactionHash) != 32 ||
			o.SubmittedAt == nil ||
			o.IsCanonical {
			return fmt.Errorf("%w: invalid submitted attempt",
				ErrInvalidOperation)
		}
	case OperationL2Included, OperationL2Safe, OperationL1Finalized:
		if len(o.TransactionHash) != 32 ||
			o.ReceiptBlockNumber == nil ||
			o.ReceiptSuccess == nil ||
			o.SubmittedAt == nil ||
			!o.IsCanonical ||
			o.L2IncludedAt == nil {
			return fmt.Errorf("%w: invalid canonical receipt evidence",
				ErrInvalidOperation)
		}

		if o.Status == OperationL2Included && o.L2SafeAt != nil {
			return fmt.Errorf("%w: included state already has safe confirmation",
				ErrInvalidOperation)
		}

		if (o.Status == OperationL2Safe ||
			o.Status == OperationL1Finalized) &&
			o.L2SafeAt == nil {
			return fmt.Errorf("%w: missing safe confirmation",
				ErrInvalidOperation)
		}

		if o.Status == OperationL1Finalized &&
			o.L1FinalizedAt == nil {
			return fmt.Errorf("%w: missing finality timestamp",
				ErrInvalidOperation)
		}
	case OperationReorged:
		if len(o.TransactionHash) != 32 ||
			o.ReceiptBlockNumber == nil ||
			o.ReceiptSuccess == nil ||
			o.SubmittedAt == nil ||
			o.L2IncludedAt == nil ||
			o.IsCanonical ||
			o.ReorgDetectedAt == nil {
			return fmt.Errorf("%w: invalid reorganization evidence",
				ErrInvalidOperation)
		}
	case OperationFailed:
		if len(o.TransactionHash) != 0 ||
			o.SubmittedAt != nil ||
			o.IsCanonical {
			return fmt.Errorf("%w: invalid pre-submission failure",
				ErrInvalidOperation)
		}
	}

	// States before inclusion cannot carry receipt observations.
	switch o.Status {
	case OperationPrepared, OperationSubmitted, OperationFailed:
		if o.ReceiptBlockNumber != nil ||
			len(o.ReceiptBlockHash) != 0 ||
			o.ReceiptSuccess != nil ||
			o.CurrentReceiptID != nil ||
			o.L2IncludedAt != nil ||
			o.L2SafeAt != nil {
			return fmt.Errorf("%w: unexpected receipt evidence",
				ErrInvalidOperation)
		}
	}

	// These match the current PostgreSQL timestamp constraints.
	if (o.L1FinalizedAt != nil) != (o.Status == OperationL1Finalized) {
		return fmt.Errorf("%w: finality timestamp conflicts with status",
			ErrInvalidOperation)
	}

	if (o.ReorgDetectedAt != nil) != (o.Status == OperationReorged) {
		return fmt.Errorf("%w: reorg timestamp conflicts with status",
			ErrInvalidOperation)
	}

	// Observation timestamps must follow confirmation chronology.
	var previous *time.Time
	for _, stamp := range []*time.Time{
		o.SubmittedAt,
		o.L2IncludedAt,
		o.L2SafeAt,
		o.L1FinalizedAt,
		o.ReorgDetectedAt,
	} {
		if stamp == nil {
			continue
		}
		if stamp.IsZero() ||
			(previous != nil && stamp.Before(*previous)) {
			return fmt.Errorf("%w: observation timestamps out of order",
				ErrInvalidOperation)
		}
		previous = stamp
	}

	return nil
}
