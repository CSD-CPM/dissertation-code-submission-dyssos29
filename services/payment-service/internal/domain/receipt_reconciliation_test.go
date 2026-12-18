package domain

import (
	"bytes"
	"testing"
	"time"
)

func TestReceiptReconciliationDomain(t *testing.T) {
	included := includedOperation()
	failed := false
	included.ReceiptSuccess = &failed

	if err := included.Validate(); err != nil {
		t.Fatalf("canonical reverted receipt: %v", err)
	}

	p := validPayment()
	included.PaymentID = p.ID

	if AuthorizeFinancialAction(
		ActionMarkFunded,
		FinancialContext{
			Payment:          p,
			FundingOperation: &included,
		},
	) == nil {
		t.Fatal("reverted receipt authorized funding")
	}
	safe := included
	safe.Status = OperationL2Safe
	prior := included.L2IncludedAt.Add(-time.Second)
	safe.L2SafeAt = &prior
	if ValidateOperationTransition(included, safe) == nil {
		t.Fatal("safe observation predates inclusion")
	}
	later := included.L2IncludedAt.Add(time.Second)
	safe.L2SafeAt = &later
	if err := ValidateOperationTransition(included, safe); err != nil {
		t.Fatal(err)
	}
	reorg := safe
	reorg.Status = OperationReorged
	reorg.IsCanonical = false
	invalidated := later.Add(time.Second)
	reorg.ReorgDetectedAt = &invalidated
	if err := ValidateOperationTransition(safe, reorg); err != nil {
		t.Fatal(err)
	}
	reincluded := reorg
	reincluded.Status = OperationL2Included
	reincluded.IsCanonical = true
	reincluded.ReorgDetectedAt = nil
	reincluded.L2SafeAt = nil
	next := invalidated.Add(time.Second)
	reincluded.L2IncludedAt = &next
	success := true
	reincluded.ReceiptSuccess = &success
	reincluded.ReceiptBlockHash = bytes.Repeat([]byte{0xab}, 32)
	block := *included.ReceiptBlockNumber + 1
	reincluded.ReceiptBlockNumber = &block

	if err := ValidateOperationTransition(reorg, reincluded); err != nil {
		t.Fatal(err)
	}
	reincluded.ReceiptBlockHash = bytes.Clone(reorg.ReceiptBlockHash)
	if ValidateOperationTransition(reorg, reincluded) == nil {
		t.Fatal("same-block recanonicalization is outside scope")
	}
}
