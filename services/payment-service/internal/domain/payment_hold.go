package domain

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

type HoldStatus string

const (
	HoldActive   HoldStatus = "ACTIVE"
	HoldResolved HoldStatus = "RESOLVED"
)

func (s HoldStatus) Valid() bool {
	return s == HoldActive || s == HoldResolved
}

type HoldReason string

const (
	HoldFundingReorg         HoldReason = "FUNDING_REORG"
	HoldReceiptConflict      HoldReason = "RECEIPT_CONFLICT"
	HoldRPCUnavailable       HoldReason = "RPC_UNAVAILABLE"
	HoldAmbiguousTransaction HoldReason = "AMBIGUOUS_TRANSACTION"
	HoldManualReview         HoldReason = "MANUAL_REVIEW"
	HoldOther                HoldReason = "OTHER"
)

func (r HoldReason) Valid() bool {
	switch r {
	case HoldFundingReorg,
		HoldReceiptConflict,
		HoldRPCUnavailable,
		HoldAmbiguousTransaction,
		HoldManualReview,
		HoldOther:
		return true
	default:
		return false
	}
}

var ErrInvalidPaymentHold = errors.New("invalid payment hold")

// PaymentHold records a financial safety incident.
// Hold state is independent of Payment business status.
type PaymentHold struct {
	ID        string
	PaymentID string

	Status       HoldStatus
	ReasonCode   HoldReason
	ReasonDetail string
	Evidence     json.RawMessage

	CreatedAt time.Time

	ResolvedAt         *time.Time
	ResolutionNote     *string
	ResolutionEvidence json.RawMessage

	UpdatedAt time.Time
}

// isJSONObject checks for a JSON object, not an array,
// scalar or JSON null. It accepts whitespace and an
// empty object, matching PostgreSQL JSONB object checks.
func isJSONObject(data []byte) bool {
	trimmed := bytes.TrimSpace(data)

	if len(trimmed) == 0 || trimmed[0] != '{' {
		return false
	}

	var value map[string]json.RawMessage
	return json.Unmarshal(trimmed, &value) == nil && value != nil
}

func (h PaymentHold) Validate() error {
	if strings.TrimSpace(h.ID) == "" ||
		strings.TrimSpace(h.PaymentID) == "" {
		return fmt.Errorf(
			"%w: missing identity",
			ErrInvalidPaymentHold,
		)
	}

	if !h.Status.Valid() || !h.ReasonCode.Valid() {
		return fmt.Errorf(
			"%w: invalid status or reason",
			ErrInvalidPaymentHold,
		)
	}

	if strings.TrimSpace(h.ReasonDetail) == "" {
		return fmt.Errorf(
			"%w: missing reason detail",
			ErrInvalidPaymentHold,
		)
	}

	// SQL supplies '{}' by default on INSERT.
	// Domain objects should contain the effective
	// non-null JSON object after defaults are applied.
	if !isJSONObject(h.Evidence) {
		return fmt.Errorf(
			"%w: evidence must be a JSON object",
			ErrInvalidPaymentHold,
		)
	}

	if h.ResolutionEvidence != nil &&
		!isJSONObject(h.ResolutionEvidence) {
		return fmt.Errorf(
			"%w: resolution evidence must be a JSON object",
			ErrInvalidPaymentHold,
		)
	}

	switch h.Status {
	case HoldActive:
		if h.ResolvedAt != nil ||
			h.ResolutionNote != nil ||
			h.ResolutionEvidence != nil {
			return fmt.Errorf(
				"%w: active hold cannot have resolution metadata",
				ErrInvalidPaymentHold,
			)
		}
	case HoldResolved:
		if h.ResolvedAt == nil ||
			h.ResolutionNote == nil ||
			strings.TrimSpace(*h.ResolutionNote) == "" {
			return fmt.Errorf(
				"%w: resolved hold requires time and explanation",
				ErrInvalidPaymentHold,
			)
		}

		if !h.CreatedAt.IsZero() &&
			h.ResolvedAt.Before(h.CreatedAt) {
			return fmt.Errorf(
				"%w: resolution predates creation",
				ErrInvalidPaymentHold,
			)
		}
	}

	return nil
}
