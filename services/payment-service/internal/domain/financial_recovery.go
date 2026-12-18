package domain

import "fmt"

// RecoveryPolicy describes financial effects of invalidating a verified
// nonfinal receipt. Payment business status is never reversed here.
type RecoveryPolicy struct {
	EventType  string
	HoldReason HoldReason
}

func FinancialRecoveryPolicy(payment Payment, operation PaymentOperation) (RecoveryPolicy, error) {
	if err := payment.Validate(); err != nil {
		return RecoveryPolicy{}, err
	}
	if err := operation.Validate(); err != nil {
		return RecoveryPolicy{}, err
	}
	if operation.PaymentID != payment.ID || !operation.IsCanonical ||
		(operation.Status != OperationL2Included && operation.Status != OperationL2Safe) {
		return RecoveryPolicy{}, ErrFinancialActionBlocked
	}

	switch operation.Type {
	case OperationFunding:
		switch payment.Status {
		case PaymentFundingPending:
			// No eligibility has been granted yet.
			return RecoveryPolicy{}, nil
		case PaymentFunded, PaymentRefundPending, PaymentSettlementPending:
			return RecoveryPolicy{EventType: "payment.funding-suspended", HoldReason: HoldFundingReorg}, nil
		}
	case OperationRefund:
		if payment.Status == PaymentRefundPending {
			return RecoveryPolicy{EventType: "payment.refund-suspended", HoldReason: HoldReceiptConflict}, nil
		}
	case OperationSettlement:
		if payment.Status == PaymentSettlementPending {
			return RecoveryPolicy{EventType: "payment.settlement-suspended", HoldReason: HoldReceiptConflict}, nil
		}
	}

	return RecoveryPolicy{}, fmt.Errorf("%w: cannot invalidate %s for %s Payment", ErrFinancialActionBlocked, operation.Type, payment.Status)
}

// CanRestoreFunding permits restoration without reversing business status.
// A pending refund/settlement still requires funding confidence.
func CanRestoreFunding(payment Payment, operation *PaymentOperation) bool {
	switch payment.Status {
	case PaymentFunded, PaymentRefundPending, PaymentSettlementPending:
		return hasCanonicalConfirmation(payment.ID, operation, OperationFunding, OperationL2Included)
	default:
		return false
	}
}
