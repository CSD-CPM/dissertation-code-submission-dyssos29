package messaging

import (
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"
)

// NewRiverClient uses the Payment Service database and its dedicated river schema.
// The caller owns the database pool and the River client's lifecycle.
func NewRiverClient(pool *pgxpool.Pool, rabbitURL string) (*river.Client[pgx.Tx], error) {
	workers := river.NewWorkers()
	river.AddWorker(workers, &PublishDomainEventWorker{
		Publisher: NewRabbitPublisher(rabbitURL),
	})
	return river.NewClient(riverpgxv5.New(pool), &river.Config{
		Schema: "river",
		Queues: map[string]river.QueueConfig{
			EventPublicationQueue: {MaxWorkers: 2},
		},
		Workers: workers,
	})
}
