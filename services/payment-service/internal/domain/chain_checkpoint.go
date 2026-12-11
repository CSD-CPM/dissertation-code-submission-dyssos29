package domain

import (
	"bytes"
	"errors"
	"fmt"
	"strings"
	"time"
)

var ErrInvalidChainCheckpoint = errors.New("invalid chain checkpoint")

// ChainCheckpoint is the durable state of one logical
// blockchain event scanner, not one goroutine or Payment.
type ChainCheckpoint struct {
	ChainID     int64
	MonitorName string

	LastProcessedBlockNumber int64
	LastProcessedBlockHash   []byte

	Revision   int64
	ReorgCount int64

	LastReorgAt                  *time.Time
	LastReorgReason              *string
	LastReorgPreviousBlockNumber *int64
	LastReorgPreviousBlockHash   []byte

	UpdatedAt time.Time

	DeploymentBoundaryBlockNumber int64
	DeploymentBoundaryBlockHash   []byte

	LastFinalizedBlockNumber *int64
	LastFinalizedBlockHash   []byte
}

// RecoveryBoundary returns the saved finalized anchor,
// when present; otherwise the deployment boundary.
//
// It only chooses stored evidence. The caller must
// independently verify canonicality and finality over RPC.
func (c ChainCheckpoint) RecoveryBoundary() (int64, []byte, error) {
	if err := c.Validate(); err != nil {
		return 0, nil, err
	}

	if c.LastFinalizedBlockNumber != nil {
		return *c.LastFinalizedBlockNumber,
			bytes.Clone(c.LastFinalizedBlockHash), nil
	}

	return c.DeploymentBoundaryBlockNumber,
		bytes.Clone(c.DeploymentBoundaryBlockHash), nil
}

// Validate checks structural database invariants.
// The Go monitor separately verifies live blockchain data.
func (c ChainCheckpoint) Validate() error {
	invalid := func(message string) error {
		return fmt.Errorf(
			"%w: %s",
			ErrInvalidChainCheckpoint,
			message,
		)
	}

	if c.ChainID != BaseSepoliaChainID {
		return invalid("unsupported chain ID")
	}

	if strings.TrimSpace(c.MonitorName) == "" {
		return invalid("missing monitor name")
	}

	if c.Revision < 0 || c.ReorgCount < 0 {
		return invalid("negative revision or reorg count")
	}

	if c.DeploymentBoundaryBlockNumber < 0 ||
		len(c.DeploymentBoundaryBlockHash) != EthereumHashSize {
		return invalid("invalid deployment boundary")
	}

	if c.LastProcessedBlockNumber <
		c.DeploymentBoundaryBlockNumber ||
		len(c.LastProcessedBlockHash) != EthereumHashSize {
		return invalid("invalid scanning checkpoint")
	}

	if c.LastProcessedBlockNumber ==
		c.DeploymentBoundaryBlockNumber &&
		!bytes.Equal(
			c.LastProcessedBlockHash,
			c.DeploymentBoundaryBlockHash,
		) {
		return invalid("scanner and boundary hashes disagree")
	}

	// The finalized anchor is either completely absent,
	// or is a valid height/hash pair in the scanned range.
	if c.LastFinalizedBlockNumber == nil {
		if c.LastFinalizedBlockHash != nil {
			return invalid("orphaned finalized anchor hash")
		}
	} else {
		height := *c.LastFinalizedBlockNumber

		if height < c.DeploymentBoundaryBlockNumber ||
			height > c.LastProcessedBlockNumber ||
			len(c.LastFinalizedBlockHash) != EthereumHashSize {
			return invalid("invalid finalized anchor")
		}

		if height == c.DeploymentBoundaryBlockNumber &&
			!bytes.Equal(
				c.LastFinalizedBlockHash,
				c.DeploymentBoundaryBlockHash,
			) {
			return invalid("anchor and boundary hashes disagree")
		}

		if height == c.LastProcessedBlockNumber &&
			!bytes.Equal(
				c.LastFinalizedBlockHash,
				c.LastProcessedBlockHash,
			) {
			return invalid("anchor and scanner hashes disagree")
		}
	}

	// Before the first reorganization, all recorded
	// reorganization metadata must be absent.
	if c.ReorgCount == 0 {
		if c.LastReorgAt != nil ||
			c.LastReorgReason != nil ||
			c.LastReorgPreviousBlockNumber != nil ||
			c.LastReorgPreviousBlockHash != nil {
			return invalid("unexpected reorganization metadata")
		}
	} else {
		if c.LastReorgAt == nil ||
			c.LastReorgReason == nil ||
			strings.TrimSpace(*c.LastReorgReason) == "" ||
			c.LastReorgPreviousBlockNumber == nil ||
			*c.LastReorgPreviousBlockNumber < 0 ||
			len(c.LastReorgPreviousBlockHash) != EthereumHashSize {
			return invalid("incomplete reorganization metadata")
		}
	}

	return nil
}
