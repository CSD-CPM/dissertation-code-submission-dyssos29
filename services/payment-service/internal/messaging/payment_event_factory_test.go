package messaging

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/dyssos29/food-delivery-platform/services/payment-service/internal/domain"
)

func TestPaymentEventFactory(t *testing.T) {
	payment := domain.Payment{
		ID:           "11111111-1111-4111-8111-111111111111",
		OrderID:      "22222222-2222-4222-8222-222222222222",
		CustomerID:   "customer-test",
		RestaurantID: "33333333-3333-4333-8333-333333333333",
		Currency:     "EUR", TotalMinorUnits: 2000, Revision: 7,
	}
	total, err := domain.ExpectedEURCBaseUnits(payment.TotalMinorUnits)
	if err != nil {
		t.Fatal(err)
	}
	allocations, err := domain.CalculateEscrowAllocations(total)
	if err != nil {
		t.Fatal(err)
	}
	terms := domain.EscrowTerms{
		PaymentID: payment.ID, ChainID: domain.BaseSepoliaChainID,
		EscrowID:              bytes.Repeat([]byte{0x01}, 32),
		TokenAddress:          bytes.Repeat([]byte{0x11}, 20),
		EscrowContractAddress: bytes.Repeat([]byte{0x22}, 20),
		CustomerWallet:        bytes.Repeat([]byte{0x33}, 20),
		RestaurantWallet:      bytes.Repeat([]byte{0x44}, 20),
		CourierWallet:         bytes.Repeat([]byte{0x55}, 20),
		TreasuryWallet:        bytes.Repeat([]byte{0x66}, 20),
		GasReserveWallet:      bytes.Repeat([]byte{0x77}, 20),
		EURCBaseUnits:         total, RestaurantBaseUnits: allocations.Restaurant,
		CourierBaseUnits: allocations.Courier, TreasuryBaseUnits: allocations.Treasury,
		GasReserveBaseUnits: allocations.GasReserve,
	}
	now := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	block := int64(122)
	success := true
	receiptID := "44444444-4444-4444-8444-444444444444"
	operation := domain.PaymentOperation{
		ID: "55555555-5555-4555-8555-555555555555", PaymentID: payment.ID,
		LogicalOperationID: "66666666-6666-4666-8666-666666666666", AttemptNumber: 1,
		TransactionHash:  bytes.Repeat([]byte{0xaa}, 32),
		CurrentReceiptID: &receiptID, ReceiptBlockNumber: &block,
		ReceiptBlockHash: bytes.Repeat([]byte{0xbb}, 32), ReceiptSuccess: &success,
		SubmittedAt: &now, L2IncludedAt: &now, IsCanonical: true,
	}
	hold := domain.PaymentHold{
		ID: "77777777-7777-4777-8777-777777777777", PaymentID: payment.ID,
		Status: domain.HoldActive, ReasonCode: domain.HoldFundingReorg,
		ReasonDetail: "Synthetic receipt invalidation", Evidence: json.RawMessage(`{"receipt":"test"}`),
	}
	const eventID = "88888888-8888-4888-8888-888888888888"
	cases := []struct {
		event        string
		kind         domain.OperationType
		status       domain.PaymentStatus
		confirmation domain.OperationStatus
	}{
		{"payment.escrow-funded", domain.OperationFunding, domain.PaymentFunded, domain.OperationL2Included},
		{"payment.escrow-safe", domain.OperationFunding, domain.PaymentFunded, domain.OperationL2Safe},
		{"payment.funding-suspended", domain.OperationFunding, domain.PaymentFunded, domain.OperationReorged},
		{"payment.refund-suspended", domain.OperationRefund, domain.PaymentRefundPending, domain.OperationReorged},
		{"payment.settlement-suspended", domain.OperationSettlement, domain.PaymentSettlementPending, domain.OperationReorged},
		{"payment.refunded", domain.OperationRefund, domain.PaymentRefunded, domain.OperationL1Finalized},
		{"payment.settled", domain.OperationSettlement, domain.PaymentSettled, domain.OperationL1Finalized},
	}
	for _, tc := range cases {
		t.Run(tc.event, func(t *testing.T) {
			p, op := payment, operation
			p.Status = tc.status
			op.Type, op.Status = tc.kind, tc.confirmation
			var incident *domain.PaymentHold
			switch tc.confirmation {
			case domain.OperationL2Safe:
				op.L2SafeAt = &now
			case domain.OperationL1Finalized:
				op.L2SafeAt, op.L1FinalizedAt = &now, &now
			case domain.OperationReorged:
				op.IsCanonical = false
				op.ReorgDetectedAt = &now
				incident = &hold
			}
			body, err := (PaymentEventFactory{}).Build(tc.event, eventID, p, terms, op, incident, now)
			if err != nil {
				t.Fatal(err)
			}
			var envelope paymentEventEnvelope
			if err := json.Unmarshal(body, &envelope); err != nil {
				t.Fatal(err)
			}
			if envelope.AggregateID != p.ID || envelope.CorrelationID != p.OrderID ||
				envelope.EventID != eventID || envelope.EventType != tc.event || envelope.Producer != "payment-service" ||
				envelope.Payload["paymentId"] != p.ID || envelope.Payload["orderId"] != p.OrderID ||
				envelope.Payload["paymentRevision"] != float64(p.Revision) {
				t.Fatalf("incorrect authoritative event: %s", body)
			}
			if tc.event == "payment.escrow-funded" || tc.event == "payment.refunded" || tc.event == "payment.settled" {
				if envelope.Payload["eurcBaseUnits"] != "20000000" {
					t.Fatalf("wrong amount: %s", body)
				}
			}
			if tc.confirmation == domain.OperationReorged {
				wantPayload := map[string]any{
					"paymentId":          p.ID,
					"orderId":            p.OrderID,
					"escrowId":           "0x" + hex.EncodeToString(terms.EscrowID),
					"paymentRevision":    float64(p.Revision),
					"reasonCode":         "REORG_CONFIRMED",
					"operationId":        op.ID,
					"holdId":             hold.ID,
					"transactionHash":    "0x" + hex.EncodeToString(op.TransactionHash),
					"receiptBlockNumber": float64(*op.ReceiptBlockNumber),
					"receiptBlockHash":   "0x" + hex.EncodeToString(op.ReceiptBlockHash),
				}
				if !reflect.DeepEqual(envelope.Payload, wantPayload) {
					t.Fatalf("incorrect suspension evidence: %s", body)
				}
				// An existing hold may cover multiple incidents, but it must
				// be active and belong to this Payment.
				if _, err := (PaymentEventFactory{}).Build(tc.event, eventID, p, terms, op, nil, now); err == nil {
					t.Fatal("suspension accepted without an active hold")
				}
				wrongHold := hold
				wrongHold.PaymentID = p.OrderID
				if _, err := (PaymentEventFactory{}).Build(tc.event, eventID, p, terms, op, &wrongHold, now); err == nil {
					t.Fatal("suspension accepted with another Payment's hold")
				}
				wrongEvent := "payment.funding-suspended"
				if tc.event == wrongEvent {
					wrongEvent = "payment.refund-suspended"
				}
				if _, err := (PaymentEventFactory{}).Build(wrongEvent, eventID, p, terms, op, incident, now); err == nil {
					t.Fatal("suspension event type disagrees with recovery policy")
				}
			} else {
				failed := false
				op.ReceiptSuccess = &failed
				if _, err := (PaymentEventFactory{}).Build(tc.event, eventID, p, terms, op, nil, now); err == nil {
					t.Fatal("reverted receipt authorized a success event")
				}
			}
		})
	}
}
