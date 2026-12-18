package domain

import (
	"bytes"
	"errors"
	"testing"
	"time"
)

func TestPaymentLifecycle(t *testing.T) {
	allowed := [][2]PaymentStatus{
		{PaymentFundingPending, PaymentFunded},
		{PaymentFunded, PaymentRefundPending},
		{PaymentFunded, PaymentSettlementPending},
		{PaymentRefundPending, PaymentRefunded},
		{PaymentSettlementPending, PaymentSettled},
	}

	for _, pair := range allowed {
		before := validPayment()
		before.Status = pair[0]

		after := before
		after.Status = pair[1]
		after.Revision++

		if err := ValidatePaymentTransition(before, after); err != nil {
			t.Errorf("%s -> %s: %v", pair[0], pair[1], err)
		}
	}

	for _, status := range []PaymentStatus{
		PaymentRefunded, PaymentSettled,
	} {
		if status.CanTransitionTo(PaymentFunded) {
			t.Fatalf("terminal status %s allowed transition", status)
		}
	}

	t.Run("direct refund completion rejected", func(t *testing.T) {
		before := validPayment()
		before.Status = PaymentFunded
		after := before
		after.Status = PaymentRefunded
		after.Revision++

		if err := ValidatePaymentTransition(before, after); !errors.Is(
			err, ErrInvalidPaymentTransition,
		) {
			t.Fatalf("expected rejection, got %v", err)
		}
	})

	t.Run("revision not incremented", func(t *testing.T) {
		before := validPayment()
		after := before
		after.Status = PaymentFunded

		if err := ValidatePaymentTransition(before, after); !errors.Is(
			err, ErrInvalidPaymentTransition,
		) {
			t.Fatalf("expected revision rejection, got %v", err)
		}
	})

	t.Run("immutable amount changed", func(t *testing.T) {
		before := validPayment()
		after := before
		after.Status = PaymentFunded
		after.Revision++
		after.TotalMinorUnits++

		if err := ValidatePaymentTransition(before, after); !errors.Is(
			err, ErrInvalidPaymentTransition,
		) {
			t.Fatalf("expected immutable-field rejection, got %v", err)
		}
	})
}

func TestOperationLifecycle(t *testing.T) {
	now := time.Now().UTC()

	prepared := validOperation()

	submitted := prepared
	submitted.Status = OperationSubmitted
	submitted.TransactionHash = bytes.Repeat([]byte{0x11}, 32)
	submitted.SubmittedAt = &now

	included := includedOperation()
	included.TransactionHash = bytes.Clone(submitted.TransactionHash)
	included.SubmittedAt = &now
	included.L2IncludedAt = &now

	safe := included
	safe.Status = OperationL2Safe
	safe.L2SafeAt = &now

	finalized := safe
	finalized.Status = OperationL1Finalized
	finalized.L1FinalizedAt = &now

	steps := []struct {
		name   string
		before PaymentOperation
		after  PaymentOperation
	}{
		{"prepared to submitted", prepared, submitted},
		{"submitted to included", submitted, included},
		{"included to safe", included, safe},
		{"safe to finalized", safe, finalized},
	}

	for _, step := range steps {
		t.Run(step.name, func(t *testing.T) {
			if err := ValidateOperationTransition(
				step.before, step.after,
			); err != nil {
				t.Fatal(err)
			}
		})
	}

	t.Run("included to reorged", func(t *testing.T) {
		reorged := included
		reorged.Status = OperationReorged
		reorged.IsCanonical = false
		reorged.ReorgDetectedAt = &now

		if err := ValidateOperationTransition(
			included, reorged,
		); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("finalized is terminal", func(t *testing.T) {
		after := finalized
		after.Status = OperationReorged
		after.IsCanonical = false
		after.L1FinalizedAt = nil
		after.ReorgDetectedAt = &now

		if err := ValidateOperationTransition(
			finalized, after,
		); !errors.Is(err, ErrInvalidOperationTransition) {
			t.Fatalf("expected rejection, got %v", err)
		}
	})

	t.Run("receipt evidence cannot change", func(t *testing.T) {
		after := safe
		after.ReceiptBlockHash = bytes.Repeat([]byte{0x77}, 32)

		if err := ValidateOperationTransition(
			included, after,
		); !errors.Is(err, ErrInvalidOperationTransition) {
			t.Fatalf("expected rejection, got %v", err)
		}
	})

	t.Run("attempt identity cannot change", func(t *testing.T) {
		after := submitted
		after.AttemptNumber = 2

		if err := ValidateOperationTransition(
			prepared, after,
		); !errors.Is(err, ErrInvalidOperationTransition) {
			t.Fatalf("expected rejection, got %v", err)
		}
	})

	t.Run("safe cannot regress to included", func(t *testing.T) {
		after := safe
		after.Status = OperationL2Included

		if err := ValidateOperationTransition(
			safe, after,
		); !errors.Is(err, ErrInvalidOperationTransition) {
			t.Fatalf("expected rejection, got %v", err)
		}
	})
}

func TestCheckpointLifecycle(t *testing.T) {
	now := time.Now().UTC()

	initial := validChainCheckpoint()

	advanced := initial
	advanced.LastProcessedBlockNumber = 120
	advanced.LastProcessedBlockHash =
		bytes.Repeat([]byte{0xbb}, 32)
	advanced.Revision = 1

	if err := ValidateCheckpointTransition(initial, advanced); err != nil {
		t.Fatalf("scanner progress: %v", err)
	}

	anchorHeight := int64(110)
	anchored := advanced
	anchored.LastFinalizedBlockNumber = &anchorHeight
	anchored.LastFinalizedBlockHash =
		bytes.Repeat([]byte{0xcc}, 32)
	anchored.Revision = 2

	if err := ValidateCheckpointTransition(
		advanced, anchored,
	); err != nil {
		t.Fatalf("finalized anchor progression: %v", err)
	}

	t.Run("reorg rewind to anchor", func(t *testing.T) {
		reason := "Verified finalized anchor recovery"
		previousHeight := int64(120)

		rewound := anchored
		rewound.LastProcessedBlockNumber = 110
		rewound.LastProcessedBlockHash =
			bytes.Repeat([]byte{0xcc}, 32)
		rewound.Revision = 3
		rewound.ReorgCount = 1
		rewound.LastReorgAt = &now
		rewound.LastReorgReason = &reason
		rewound.LastReorgPreviousBlockNumber = &previousHeight
		rewound.LastReorgPreviousBlockHash =
			bytes.Repeat([]byte{0xbb}, 32)

		if err := ValidateCheckpointTransition(
			anchored, rewound,
		); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("rewind without audit rejected", func(t *testing.T) {
		rewound := anchored
		rewound.LastProcessedBlockNumber = 110
		rewound.LastProcessedBlockHash =
			bytes.Repeat([]byte{0xcc}, 32)
		rewound.Revision = 3

		if err := ValidateCheckpointTransition(
			anchored, rewound,
		); !errors.Is(err, ErrInvalidCheckpointTransition) {
			t.Fatalf("expected rejection, got %v", err)
		}
	})

	t.Run("deployment boundary immutable", func(t *testing.T) {
		changed := advanced
		changed.DeploymentBoundaryBlockNumber = 98
		changed.Revision = 2

		if err := ValidateCheckpointTransition(
			advanced, changed,
		); !errors.Is(err, ErrInvalidCheckpointTransition) {
			t.Fatalf("expected rejection, got %v", err)
		}
	})

	t.Run("anchor cannot move backward", func(t *testing.T) {
		changed := anchored
		previousAnchor := int64(105)
		changed.LastFinalizedBlockNumber = &previousAnchor
		changed.LastFinalizedBlockHash =
			bytes.Repeat([]byte{0xdd}, 32)
		changed.Revision = 3

		if err := ValidateCheckpointTransition(
			anchored, changed,
		); !errors.Is(err, ErrInvalidCheckpointTransition) {
			t.Fatalf("expected rejection, got %v", err)
		}
	})

	t.Run("no-op revision rejected", func(t *testing.T) {
		unchanged := anchored
		unchanged.Revision++

		if err := ValidateCheckpointTransition(
			anchored, unchanged,
		); !errors.Is(err, ErrInvalidCheckpointTransition) {
			t.Fatalf("expected rejection, got %v", err)
		}
	})
}
