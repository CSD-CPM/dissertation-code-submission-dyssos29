package domain

import (
	"fmt"
	"strings"
	"time"
)

// ReceiptObservation records one inclusion episode. A failed execution may
// still be canonical and reach finality. Block identity and outcome are fixed.
type ReceiptObservation struct {
	ID            string
	OperationID   string
	PaymentID     string
	BlockNumber   int64
	BlockHash     []byte
	Success       bool
	IncludedAt    time.Time
	SafeAt        *time.Time
	FinalizedAt   *time.Time
	InvalidatedAt *time.Time
	RecordedAt    time.Time
}

func (o ReceiptObservation) Validate() error {
	if strings.TrimSpace(o.ID) == "" ||
		strings.TrimSpace(o.OperationID) == "" ||
		strings.TrimSpace(o.PaymentID) == "" ||
		o.BlockNumber < 0 ||
		len(o.BlockHash) != EthereumHashSize ||
		o.IncludedAt.IsZero() ||
		o.RecordedAt.IsZero() {
		return fmt.Errorf("%w: incomplete receipt observation", ErrInvalidOperation)
	}

	if o.FinalizedAt != nil &&
		(o.SafeAt == nil || o.InvalidatedAt != nil) {
		return fmt.Errorf("%w: inconsistent finality", ErrInvalidOperation)
	}

	// Confirmation and invalidation timestamps are ordered observations.
	previous := o.IncludedAt
	for _, t := range []*time.Time{o.SafeAt, o.FinalizedAt, o.InvalidatedAt} {
		if t != nil {
			if t.Before(previous) {
				return fmt.Errorf("%w: receipt chronology", ErrInvalidOperation)
			}
			previous = *t
		}
	}
	return nil
}
