package persistence

import (
	"bytes"
	"errors"
	"testing"

	"github.com/dyssos29/food-delivery-platform/services/payment-service/internal/domain"
)

func TestReceiptReconciliationKnownBoundaries(t *testing.T) {
	anchor := int64(115)
	input := ChainReorgBatchInput{
		Checkpoint: domain.ChainCheckpoint{
			DeploymentBoundaryBlockNumber: 99,
			LastFinalizedBlockNumber:      &anchor,
			LastFinalizedBlockHash:        bytes.Repeat([]byte{0x15}, 32),
		},
		RecoveryBlockNumber: 125,
		RecoveryBlockHash:   bytes.Repeat([]byte{0x25}, 32),
		ReconcileOnly:       true,
	}
	receipt := domain.ReceiptObservation{BlockNumber: anchor, BlockHash: bytes.Repeat([]byte{0xff}, 32)}
	if err := validateReceiptClassification(input, receipt, false); !errors.Is(err, ErrChainReorgFinalized) {
		t.Fatalf("contradictory finalized-anchor hash accepted: %v", err)
	}
	receipt.BlockHash = input.Checkpoint.LastFinalizedBlockHash
	if err := validateReceiptClassification(input, receipt, true); !errors.Is(err, ErrChainReorgFinalized) {
		t.Fatalf("finalized-anchor invalidation accepted: %v", err)
	}
	receipt.BlockNumber = input.RecoveryBlockNumber
	receipt.BlockHash = input.RecoveryBlockHash
	if err := validateReceiptClassification(input, receipt, true); !errors.Is(err, ErrChainReorgManifest) {
		t.Fatalf("verified canonical recovery block invalidated: %v", err)
	}
}
