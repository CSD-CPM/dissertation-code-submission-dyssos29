package persistence

import (
	"bytes"
	"context"
	"errors"
	"testing"

	"github.com/dyssos29/food-delivery-platform/services/payment-service/internal/domain"
	"github.com/uptrace/bun"
)

func checkpointTestSnapshot() domain.ChainCheckpoint {
	hash := bytes.Repeat([]byte{0xaa}, domain.EthereumHashSize)

	return domain.ChainCheckpoint{
		ChainID:                       domain.BaseSepoliaChainID,
		MonitorName:                   "payment-events",
		DeploymentBoundaryBlockNumber: 99,
		DeploymentBoundaryBlockHash:   bytes.Clone(hash),
		LastProcessedBlockNumber:      99,
		LastProcessedBlockHash:        bytes.Clone(hash),
	}
}

func TestCheckpointRepositoryRequiresTransaction(t *testing.T) {
	repo := NewChainCheckpointRepository()
	ctx := context.Background()
	var tx bun.Tx
	before := checkpointTestSnapshot()

	tests := []struct {
		name string
		run  func() error
	}{
		{
			name: "get",
			run: func() error {
				_, err := repo.GetTx(
					ctx, tx, before.ChainID, before.MonitorName,
				)
				return err
			},
		},
		{
			name: "initialize",
			run: func() error {
				_, err := repo.InitializeTx(
					ctx, tx, before.ChainID, before.MonitorName,
					99, before.DeploymentBoundaryBlockHash,
				)
				return err
			},
		},
		{
			name: "advance",
			run: func() error {
				_, err := repo.AdvanceTx(
					ctx, tx, before, 100,
					bytes.Repeat([]byte{0xbb}, 32), nil,
				)
				return err
			},
		},
		{
			name: "promote anchor",
			run: func() error {
				_, err := repo.PromoteFinalizedAnchorTx(
					ctx, tx, before,
					FinalizedAnchor{BlockNumber: 99,
						BlockHash: before.DeploymentBoundaryBlockHash},
				)
				return err
			},
		},
		{
			name: "rewind",
			run: func() error {
				_, err := repo.RewindTx(
					ctx, tx, before, 99,
					bytes.Repeat([]byte{0xbb}, 32),
					"Synthetic reorg",
				)
				return err
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := tt.run(); !errors.Is(
				err, ErrPaymentTxRequired,
			) {
				t.Fatalf("expected transaction error, got %v", err)
			}
		})
	}
}

func TestCheckpointRepositoryInitialValidation(t *testing.T) {
	checkpoint := checkpointTestSnapshot()

	if err := checkpoint.Validate(); err != nil {
		t.Fatalf("valid checkpoint rejected: %v", err)
	}

	checkpoint.DeploymentBoundaryBlockHash = []byte{0x01}

	if !errors.Is(
		checkpoint.Validate(),
		domain.ErrInvalidChainCheckpoint,
	) {
		t.Fatal("invalid boundary hash was accepted")
	}
}
