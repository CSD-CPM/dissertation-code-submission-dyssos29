package domain

import (
	"errors"
	"fmt"
)

var ErrFinancialActionBlocked = errors.New(
	"financial action not authorized",
)

type FinancialAction string

const (
	ActionMarkFunded         FinancialAction = "MARK_FUNDED"
	ActionAcceptOrder        FinancialAction = "ACCEPT_ORDER"
	ActionDispatchCourier    FinancialAction = "DISPATCH_COURIER"
	ActionStartRefund        FinancialAction = "START_REFUND"
	ActionCompleteRefund     FinancialAction = "COMPLETE_REFUND"
	ActionStartSettlement    FinancialAction = "START_SETTLEMENT"
	ActionCompleteSettlement FinancialAction = "COMPLETE_SETTLEMENT"
)

// FinancialContext is a snapshot of the trusted business
// and blockchain evidence needed for authorization.
//
// OrderRejected and DeliveryCompleted must eventually
// come from verified, persisted Saga events; never
// directly from untrusted client-provided booleans.
type FinancialContext struct {
	Payment Payment

	FundingOperation    *PaymentOperation
	RefundOperation     *PaymentOperation
	SettlementOperation *PaymentOperation

	HasActiveHold     bool
	OrderRejected     bool
	DeliveryCompleted bool
}

// AuthorizeFinancialAction is a pure policy evaluation.
// It does not mutate Payments or perform external actions.
//
// Application services must evaluate it against current,
// transactionally consistent state before committing changes.
func AuthorizeFinancialAction(
	action FinancialAction,
	ctx FinancialContext,
) error {
	blocked := func(message string) error {
		return fmt.Errorf(
			"%w: %s: %s",
			ErrFinancialActionBlocked, action, message,
		)
	}

	if err := ctx.Payment.Validate(); err != nil {
		return blocked("invalid Payment snapshot")
	}

	if ctx.HasActiveHold {
		return blocked("active financial hold")
	}

	// Required operations must belong to this Payment,
	// have the expected operation type and contain a
	// structurally valid, canonical receipt.
	fundingIncluded := hasCanonicalConfirmation(
		ctx.Payment.ID,
		ctx.FundingOperation,
		OperationFunding,
		OperationL2Included,
	)

	fundingSafe := hasCanonicalConfirmation(
		ctx.Payment.ID,
		ctx.FundingOperation,
		OperationFunding,
		OperationL2Safe,
	)

	refundFinalized := hasCanonicalConfirmation(
		ctx.Payment.ID,
		ctx.RefundOperation,
		OperationRefund,
		OperationL1Finalized,
	)

	settlementFinalized := hasCanonicalConfirmation(
		ctx.Payment.ID,
		ctx.SettlementOperation,
		OperationSettlement,
		OperationL1Finalized,
	)

	switch action {
	case ActionMarkFunded:
		if ctx.Payment.Status != PaymentFundingPending ||
			!fundingIncluded {
			return blocked("canonical L2 funding inclusion required")
		}
	case ActionAcceptOrder:
		if ctx.Payment.Status != PaymentFunded ||
			!fundingIncluded {
			return blocked("funded Payment and L2 inclusion required")
		}
	case ActionDispatchCourier:
		if ctx.Payment.Status != PaymentFunded ||
			!fundingSafe {
			return blocked("L2-safe funding required")
		}
	case ActionStartRefund:
		if ctx.Payment.Status != PaymentFunded ||
			!ctx.OrderRejected ||
			!fundingIncluded {
			return blocked("rejected, canonically funded order required")
		}
	case ActionCompleteRefund:
		if ctx.Payment.Status != PaymentRefundPending ||
			!refundFinalized {
			return blocked("L1-finalized refund required")
		}
	case ActionStartSettlement:
		if ctx.Payment.Status != PaymentFunded ||
			!ctx.DeliveryCompleted ||
			!fundingSafe ||
			ctx.OrderRejected {
			return blocked("delivered order with L2-safe funding required")
		}
	case ActionCompleteSettlement:
		if ctx.Payment.Status != PaymentSettlementPending ||
			!settlementFinalized {
			return blocked("L1-finalized settlement required")
		}
	default:
		return blocked("unsupported financial action")
	}

	return nil
}

// Confirmation rank is used only for the canonical
// progression from inclusion through finality.
func confirmationRank(s OperationStatus) int {
	switch s {
	case OperationL2Included:
		return 1
	case OperationL2Safe:
		return 2
	case OperationL1Finalized:
		return 3
	default:
		return 0
	}
}

func hasCanonicalConfirmation(
	paymentID string,
	operation *PaymentOperation,
	expectedType OperationType,
	minimum OperationStatus,
) bool {
	if operation == nil ||
		operation.PaymentID != paymentID ||
		operation.Type != expectedType ||
		!operation.IsCanonical ||
		operation.ReceiptSuccess == nil ||
		!*operation.ReceiptSuccess ||
		operation.Validate() != nil {
		return false
	}

	return confirmationRank(operation.Status) >=
		confirmationRank(minimum)
}
