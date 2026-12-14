package domain

import (
	"errors"
	"testing"
	"time"
)

func validOperation() PaymentOperation {
	return PaymentOperation{
		ID:                 "11111111-1111-4111-8111-111111111111",
		PaymentID:          "22222222-2222-4222-8222-222222222222",
		LogicalOperationID: "33333333-3333-4333-8333-333333333333",
		Type:               OperationFunding,
		AttemptNumber:      1,
		Status:             OperationPrepared,
	}
}

func includedOperation() PaymentOperation {
	o := validOperation()
	block := int64(100)
	success := true
	now := time.Unix(1, 0).UTC()

	o.Status = OperationL2Included
	o.TransactionHash = make([]byte, 32)
	o.ReceiptBlockNumber = &block
	o.ReceiptBlockHash = make([]byte, 32)
	o.ReceiptSuccess = &success
	o.IsCanonical = true
	o.SubmittedAt = &now
	o.L2IncludedAt = &now

	return o
}

func TestOperationTypesAndStatuses(t *testing.T) {
	for _, kind := range []OperationType{
		OperationFunding,
		OperationRefund,
		OperationSettlement,
	} {
		if !kind.Valid() {
			t.Errorf("unexpected invalid type %q", kind)
		}
	}

	for _, status := range []OperationStatus{
		OperationPrepared,
		OperationSubmitted,
		OperationL2Included,
		OperationL2Safe,
		OperationL1Finalized,
		OperationReorged,
		OperationFailed,
	} {
		if !status.Valid() {
			t.Errorf("unexpected invalid status %q", status)
		}
	}

	if OperationStatus("SUSPENDED").Valid() {
		t.Fatal("SUSPENDED must not be an operation status")
	}
}

func TestPaymentOperationValidate(t *testing.T) {
	now := time.Now().UTC()

	t.Run("prepared", func(t *testing.T) {
		if err := validOperation().Validate(); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("included", func(t *testing.T) {
		if err := includedOperation().Validate(); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("safe", func(t *testing.T) {
		o := includedOperation()
		o.Status = OperationL2Safe
		o.L2SafeAt = &now

		if err := o.Validate(); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("finalized", func(t *testing.T) {
		o := includedOperation()
		o.Status = OperationL1Finalized
		o.L2SafeAt = &now
		o.L1FinalizedAt = &now

		if err := o.Validate(); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("reorged with retained receipt", func(t *testing.T) {
		o := includedOperation()
		o.Status = OperationReorged
		o.IsCanonical = false
		o.L2SafeAt = &now
		o.ReorgDetectedAt = &now

		if err := o.Validate(); err != nil {
			t.Fatal(err)
		}
	})

	tests := []struct {
		name   string
		modify func(*PaymentOperation)
	}{
		{
			name: "zero attempt number",
			modify: func(o *PaymentOperation) {
				o.AttemptNumber = 0
			},
		},
		{
			name: "incorrect transaction hash length",
			modify: func(o *PaymentOperation) {
				o.Status = OperationSubmitted
				o.TransactionHash = make([]byte, 16)
			},
		},
		{
			name: "included without receipt",
			modify: func(o *PaymentOperation) {
				o.Status = OperationL2Included
			},
		},
		{
			name: "safe without timestamp",
			modify: func(o *PaymentOperation) {
				*o = includedOperation()
				o.Status = OperationL2Safe
			},
		},
		{
			name: "finalized without safe confirmation",
			modify: func(o *PaymentOperation) {
				*o = includedOperation()
				o.Status = OperationL1Finalized
				o.L1FinalizedAt = &now
			},
		},
		{
			name: "reorged still marked canonical",
			modify: func(o *PaymentOperation) {
				*o = includedOperation()
				o.Status = OperationReorged
				o.ReorgDetectedAt = &now
			},
		},
		{
			name: "prepared with transaction hash",
			modify: func(o *PaymentOperation) {
				o.TransactionHash = make([]byte, 32)
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			o := validOperation()
			tt.modify(&o)

			if err := o.Validate(); !errors.Is(err, ErrInvalidOperation) {
				t.Fatalf("got %v, want ErrInvalidOperation", err)
			}
		})
	}
}
