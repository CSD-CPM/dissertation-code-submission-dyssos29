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
// SagaState and HasUnresolvedSagaConflict must be loaded from PostgreSQL
// under the parent Payment lock before authorizing a new financial operation.
type FinancialContext struct {
	Payment Payment

	FundingOperation    *PaymentOperation
	RefundOperation     *PaymentOperation
	SettlementOperation *PaymentOperation

	HasActiveHold             bool
	SagaState                 PaymentSagaState
	HasUnresolvedSagaConflict bool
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

	// A Saga conflict pauses new downstream actions; it does not prevent
	// recording independently verified finality of an already-started operation.
	switch action {
	case ActionAcceptOrder:
		if ctx.HasUnresolvedSagaConflict {
			return blocked("unresolved Saga conflict")
		}
	case ActionDispatchCourier, ActionStartRefund, ActionStartSettlement:
		if ctx.HasUnresolvedSagaConflict ||
			ctx.SagaState.PaymentID != ctx.Payment.ID ||
			ctx.SagaState.Validate() != nil {
			return blocked("missing, invalid or conflicting Saga evidence")
		}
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

	requiredOperation, hasRequirement := ctx.SagaState.RequiredOperation()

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
			ctx.SagaState.RestaurantDecision != RestaurantAccepted ||
			!fundingSafe {
			return blocked("accepted order and L2-safe funding required")
		}
	case ActionStartRefund:
		if ctx.Payment.Status != PaymentFunded ||
			!hasRequirement || requiredOperation != OperationRefund ||
			ctx.RefundOperation != nil || ctx.SettlementOperation != nil ||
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
			!hasRequirement || requiredOperation != OperationSettlement ||
			ctx.RefundOperation != nil || ctx.SettlementOperation != nil ||
			!fundingSafe {
			return blocked("accepted and delivered order with L2-safe funding required")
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
