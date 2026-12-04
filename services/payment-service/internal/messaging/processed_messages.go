package messaging

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
)

// MarkProcessedTx is called inside the SAME PostgreSQL transaction as the
// Payment business changes. Never commit a marker without handling the event.
// A duplicate event returns false so its business effects can be skipped.
func MarkProcessedTx(ctx context.Context, tx pgx.Tx, consumerName, eventID string) (bool, error) {
	if tx == nil {
		return false, errors.New("existing PostgreSQL transaction is required")
	}
	if strings.TrimSpace(consumerName) == "" || strings.TrimSpace(eventID) == "" {
		return false, errors.New("consumer name and event ID are required")
	}
	result, err := tx.Exec(ctx, `
INSERT INTO public.processed_messages (consumer_name, event_id)
VALUES ($1, $2::uuid)
ON CONFLICT (consumer_name, event_id) DO NOTHING`, consumerName, eventID)
	if err != nil {
		return false, fmt.Errorf("record processed event: %w", err)
	}
	return result.RowsAffected() == 1, nil
}
