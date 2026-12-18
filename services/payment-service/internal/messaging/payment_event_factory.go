package messaging

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"regexp"
	"time"

	"github.com/dyssos29/food-delivery-platform/services/payment-service/internal/domain"
)

var ErrPaymentEventEvidence = errors.New("invalid authoritative Payment event evidence")

var paymentEventUUID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// PaymentEventFactory constructs the complete v1 event from persisted data.
// The caller supplies only the event identity, type and trusted snapshots.
// Event revisions, amounts and receipt evidence are derived exclusively
// from trusted persisted data, not caller-provided JSON.
type PaymentEventFactory struct{}

type paymentEventEnvelope struct {
	EventID       string         `json:"eventId"`
	EventType     string         `json:"eventType"`
	EventVersion  int            `json:"eventVersion"`
	OccurredAt    string         `json:"occurredAt"`
	CorrelationID string         `json:"correlationId"`
	AggregateID   string         `json:"aggregateId"`
	Producer      string         `json:"producer"`
	Payload       map[string]any `json:"payload"`
}

func (PaymentEventFactory) Build(
	eventType, eventID string,
	payment domain.Payment,
	terms domain.EscrowTerms,
	operation domain.PaymentOperation,
	hold *domain.PaymentHold,
	at time.Time,
) ([]byte, error) {
	if !paymentEventUUID.MatchString(eventID) ||
		!paymentEventUUID.MatchString(payment.ID) ||
		!paymentEventUUID.MatchString(payment.OrderID) ||
		!paymentEventUUID.MatchString(operation.ID) ||
		operation.PaymentID != payment.ID ||
		payment.Revision < 1 || at.IsZero() {
		return nil, ErrPaymentEventEvidence
	}
	if err := payment.Validate(); err != nil {
		return nil, err
	}
	if err := terms.ValidateFrozen(payment); err != nil {
		return nil, err
	}
	if err := operation.Validate(); err != nil {
		return nil, err
	}
	if operation.CurrentReceiptID == nil {
		return nil, ErrPaymentEventEvidence
	}

	payload := map[string]any{
		"paymentId":       payment.ID,
		"orderId":         payment.OrderID,
		"escrowId":        "0x" + hex.EncodeToString(terms.EscrowID),
		"paymentRevision": payment.Revision,
	}
	txHash := "0x" + hex.EncodeToString(operation.TransactionHash)
	switch eventType {
	case "payment.escrow-funded", "payment.escrow-safe":
		if hold != nil || !domain.CanRestoreFunding(payment, &operation) {
			return nil, ErrPaymentEventEvidence
		}
		payload["fundingTxHash"] = txHash
		if eventType == "payment.escrow-funded" {
			payload["confirmationLevel"] = "L2_INCLUDED"
			payload["eurcBaseUnits"] = terms.EURCBaseUnits.String()
		} else {
			if operation.Status != domain.OperationL2Safe && operation.Status != domain.OperationL1Finalized {
				return nil, ErrPaymentEventEvidence
			}
			payload["confirmationLevel"] = "L2_SAFE"
		}
	case "payment.refunded", "payment.settled":
		if hold != nil || operation.Status != domain.OperationL1Finalized || !operation.IsCanonical || operation.ReceiptSuccess == nil || !*operation.ReceiptSuccess {
			return nil, ErrPaymentEventEvidence
		}
		if eventType == "payment.refunded" {
			if payment.Status != domain.PaymentRefunded || operation.Type != domain.OperationRefund {
				return nil, ErrPaymentEventEvidence
			}
			payload["refundTxHash"] = txHash
		} else {
			if payment.Status != domain.PaymentSettled || operation.Type != domain.OperationSettlement {
				return nil, ErrPaymentEventEvidence
			}
			payload["settlementTxHash"] = txHash
		}
		payload["confirmationLevel"] = "L1_FINALIZED"
		payload["eurcBaseUnits"] = terms.EURCBaseUnits.String()
	case "payment.funding-suspended", "payment.refund-suspended", "payment.settlement-suspended":
		if hold == nil || hold.Status != domain.HoldActive || hold.PaymentID != payment.ID || !paymentEventUUID.MatchString(hold.ID) || operation.Status != domain.OperationReorged {
			return nil, ErrPaymentEventEvidence
		}
		if err := hold.Validate(); err != nil {
			return nil, err
		}
		// Reconstruct the prior canonical status solely for evaluating the
		// same pure policy used by the recovery coordinator.
		previous := operation
		previous.Status = domain.OperationL2Included
		if previous.L2SafeAt != nil {
			previous.Status = domain.OperationL2Safe
		}
		previous.IsCanonical = true
		previous.ReorgDetectedAt = nil
		policy, err := domain.FinancialRecoveryPolicy(payment, previous)
		if err != nil || policy.EventType != eventType {
			return nil, ErrPaymentEventEvidence
		}
		payload["reasonCode"] = "REORG_CONFIRMED"
		// Confirmed reorganizations carry the same receipt evidence for
		// funding, refund and settlement suspensions.
		payload["operationId"] = operation.ID
		payload["holdId"] = hold.ID
		payload["transactionHash"] = txHash
		payload["receiptBlockNumber"] = *operation.ReceiptBlockNumber
		payload["receiptBlockHash"] = "0x" + hex.EncodeToString(operation.ReceiptBlockHash)
	default:
		return nil, ErrPaymentEventEvidence
	}
	return json.Marshal(paymentEventEnvelope{
		EventID: eventID, EventType: eventType, EventVersion: 1,
		OccurredAt: at.UTC().Format(time.RFC3339Nano), CorrelationID: payment.OrderID,
		AggregateID: payment.ID, Producer: "payment-service", Payload: payload,
	})
}
