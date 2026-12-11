package domain

import (
	"bytes"
	"errors"
	"testing"
	"time"
)

func validChainCheckpoint() ChainCheckpoint {
	return ChainCheckpoint{
		ChainID:                       BaseSepoliaChainID,
		MonitorName:                   "payment-events",
		DeploymentBoundaryBlockNumber: 99,
		DeploymentBoundaryBlockHash:   bytes.Repeat([]byte{0xaa}, 32),
		LastProcessedBlockNumber:      99,
		LastProcessedBlockHash:        bytes.Repeat([]byte{0xaa}, 32),
		Revision:                      0,
		ReorgCount:                    0,
	}
}

func TestChainCheckpointRecoveryBoundary(t *testing.T) {
	checkpoint := validChainCheckpoint()

	// No finalized anchor: use deployment boundary.
	height, hash, err := checkpoint.RecoveryBoundary()
	if err != nil {
		t.Fatal(err)
	}

	if height != 99 ||
		!bytes.Equal(hash, checkpoint.DeploymentBoundaryBlockHash) {
		t.Fatal("expected deployment-boundary fallback")
	}

	// Returned hashes must not alias persisted state.
	hash[0] = 0xff
	if checkpoint.DeploymentBoundaryBlockHash[0] != 0xaa {
		t.Fatal("recovery boundary hash was mutated")
	}

	// A verified finalized anchor takes precedence.
	anchorHeight := int64(115)
	checkpoint.LastProcessedBlockNumber = 120
	checkpoint.LastProcessedBlockHash = bytes.Repeat([]byte{0xbb}, 32)
	checkpoint.LastFinalizedBlockNumber = &anchorHeight
	checkpoint.LastFinalizedBlockHash = bytes.Repeat([]byte{0xcc}, 32)

	height, hash, err = checkpoint.RecoveryBoundary()
	if err != nil {
		t.Fatal(err)
	}

	if height != 115 ||
		!bytes.Equal(hash, checkpoint.LastFinalizedBlockHash) {
		t.Fatal("expected finalized recovery anchor")
	}
}

func TestChainCheckpointValidate(t *testing.T) {
	now := time.Now().UTC()

	t.Run("valid initial checkpoint", func(t *testing.T) {
		if err := validChainCheckpoint().Validate(); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("valid checkpoint with finalized anchor", func(t *testing.T) {
		c := validChainCheckpoint()
		height := int64(110)
		c.LastProcessedBlockNumber = 120
		c.LastProcessedBlockHash = bytes.Repeat([]byte{0xbb}, 32)
		c.LastFinalizedBlockNumber = &height
		c.LastFinalizedBlockHash = bytes.Repeat([]byte{0xcc}, 32)

		if err := c.Validate(); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("valid reorganization evidence", func(t *testing.T) {
		c := validChainCheckpoint()
		height := int64(120)
		reason := "Verified recovery rewind"

		c.Revision = 2
		c.ReorgCount = 1
		c.LastReorgAt = &now
		c.LastReorgReason = &reason
		c.LastReorgPreviousBlockNumber = &height
		c.LastReorgPreviousBlockHash =
			bytes.Repeat([]byte{0xbb}, 32)

		if err := c.Validate(); err != nil {
			t.Fatal(err)
		}
	})

	tests := []struct {
		name   string
		modify func(*ChainCheckpoint)
	}{
		{
			name: "incorrect chain",
			modify: func(c *ChainCheckpoint) {
				c.ChainID = 1
			},
		},
		{
			name: "cursor below deployment boundary",
			modify: func(c *ChainCheckpoint) {
				c.LastProcessedBlockNumber = 98
			},
		},
		{
			name: "boundary hash mismatch",
			modify: func(c *ChainCheckpoint) {
				c.LastProcessedBlockHash =
					bytes.Repeat([]byte{0xbb}, 32)
			},
		},
		{
			name: "orphaned finalized hash",
			modify: func(c *ChainCheckpoint) {
				c.LastFinalizedBlockHash =
					bytes.Repeat([]byte{0xcc}, 32)
			},
		},
		{
			name: "finalized anchor beyond cursor",
			modify: func(c *ChainCheckpoint) {
				height := int64(120)
				c.LastFinalizedBlockNumber = &height
				c.LastFinalizedBlockHash =
					bytes.Repeat([]byte{0xcc}, 32)
			},
		},
		{
			name: "anchor and boundary hashes disagree",
			modify: func(c *ChainCheckpoint) {
				height := int64(99)
				c.LastFinalizedBlockNumber = &height
				c.LastFinalizedBlockHash =
					bytes.Repeat([]byte{0xcc}, 32)
			},
		},
		{
			name: "anchor and cursor hashes disagree",
			modify: func(c *ChainCheckpoint) {
				height := int64(120)
				c.LastProcessedBlockNumber = 120
				c.LastProcessedBlockHash =
					bytes.Repeat([]byte{0xbb}, 32)
				c.LastFinalizedBlockNumber = &height
				c.LastFinalizedBlockHash =
					bytes.Repeat([]byte{0xcc}, 32)
			},
		},
		{
			name: "negative revision",
			modify: func(c *ChainCheckpoint) {
				c.Revision = -1
			},
		},
		{
			name: "reorg count without metadata",
			modify: func(c *ChainCheckpoint) {
				c.ReorgCount = 1
			},
		},
		{
			name: "reorg metadata without count",
			modify: func(c *ChainCheckpoint) {
				c.LastReorgAt = &now
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := validChainCheckpoint()
			tt.modify(&c)

			if err := c.Validate(); !errors.Is(
				err, ErrInvalidChainCheckpoint,
			) {
				t.Fatalf(
					"got %v, want ErrInvalidChainCheckpoint",
					err,
				)
			}
		})
	}
}
