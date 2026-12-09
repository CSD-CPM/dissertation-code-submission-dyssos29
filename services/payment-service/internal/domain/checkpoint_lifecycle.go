package domain

import (
	"bytes"
	"errors"
	"fmt"
	"reflect"
)

var ErrInvalidCheckpointTransition = errors.New(
	"invalid chain checkpoint transition",
)

// ValidateCheckpointTransition compares complete,
// persisted checkpoint snapshots.
//
// On a rewind, the SQL trigger is responsible for
// recording LastReorgAt and the previous cursor.
// Therefore the "after" snapshot is the state after
// database trigger execution.
func ValidateCheckpointTransition(
	before, after ChainCheckpoint,
) error {
	invalid := func(message string) error {
		return fmt.Errorf(
			"%w: %s",
			ErrInvalidCheckpointTransition, message,
		)
	}

	if err := before.Validate(); err != nil {
		return invalid("invalid previous checkpoint: " + err.Error())
	}
	if err := after.Validate(); err != nil {
		return invalid("invalid next checkpoint: " + err.Error())
	}

	if before.ChainID != after.ChainID ||
		before.MonitorName != after.MonitorName ||
		before.DeploymentBoundaryBlockNumber !=
			after.DeploymentBoundaryBlockNumber ||
		!bytes.Equal(
			before.DeploymentBoundaryBlockHash,
			after.DeploymentBoundaryBlockHash,
		) {
		return invalid("checkpoint identity or monitor name or deployment boundary changed")
	}

	if after.Revision != before.Revision+1 {
		return invalid("revision must increase by exactly one")
	}

	positionChanged :=
		before.LastProcessedBlockNumber !=
			after.LastProcessedBlockNumber ||
			!bytes.Equal(
				before.LastProcessedBlockHash,
				after.LastProcessedBlockHash,
			)

	anchorChanged :=
		!reflect.DeepEqual(
			before.LastFinalizedBlockNumber,
			after.LastFinalizedBlockNumber,
		) ||
			!bytes.Equal(
				before.LastFinalizedBlockHash,
				after.LastFinalizedBlockHash,
			)

	if !positionChanged && !anchorChanged {
		return invalid("position or finalized anchor must change")
	}

	if before.LastFinalizedBlockNumber != nil {
		if after.LastFinalizedBlockNumber == nil ||
			*after.LastFinalizedBlockNumber <
				*before.LastFinalizedBlockNumber {
			return invalid("finalized anchor moved backward or disappeared")
		}

		if *after.LastFinalizedBlockNumber ==
			*before.LastFinalizedBlockNumber &&
			!bytes.Equal(
				before.LastFinalizedBlockHash,
				after.LastFinalizedBlockHash,
			) {
			return invalid("finalized anchor hash changed at same height")
		}
	}

	isRewind := after.LastProcessedBlockNumber <
		before.LastProcessedBlockNumber ||
		(after.LastProcessedBlockNumber ==
			before.LastProcessedBlockNumber &&
			!bytes.Equal(
				before.LastProcessedBlockHash,
				after.LastProcessedBlockHash,
			))

	if isRewind {
		if anchorChanged {
			return invalid("rewind cannot modify finalized anchor")
		}

		if after.ReorgCount != before.ReorgCount+1 {
			return invalid("rewind must increase reorg count")
		}

		if after.LastReorgPreviousBlockNumber == nil ||
			*after.LastReorgPreviousBlockNumber !=
				before.LastProcessedBlockNumber ||
			!bytes.Equal(
				after.LastReorgPreviousBlockHash,
				before.LastProcessedBlockHash,
			) {
			return invalid("rewind must preserve previous checkpoint")
		}

		if after.LastReorgAt == nil {
			return invalid("rewind requires reorg timestamp")
		}
	} else {
		// Scanning and anchor-only advancement cannot
		// rewrite previously recorded reorg history.
		if before.ReorgCount != after.ReorgCount ||
			!reflect.DeepEqual(
				before.LastReorgAt, after.LastReorgAt,
			) ||
			!reflect.DeepEqual(
				before.LastReorgReason,
				after.LastReorgReason,
			) ||
			!reflect.DeepEqual(
				before.LastReorgPreviousBlockNumber,
				after.LastReorgPreviousBlockNumber,
			) ||
			!bytes.Equal(
				before.LastReorgPreviousBlockHash,
				after.LastReorgPreviousBlockHash,
			) {
			return invalid("normal progression modified reorg history")
		}
	}

	if !before.UpdatedAt.IsZero() &&
		after.UpdatedAt.Before(before.UpdatedAt) {
		return invalid("updated timestamp moved backward")
	}

	return nil
}
