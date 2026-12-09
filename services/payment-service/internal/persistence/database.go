package persistence

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/uptrace/bun"
	"github.com/uptrace/bun/dialect/pgdialect"
)

var ErrDatabaseConfiguration = errors.New(
	"invalid Payment database configuration",
)

// OpenBun opens a dedicated database/sql connection pool
// backed by the existing pgx v5 driver.
//
// The caller owns the returned database and must Close it.
//
// The Payment Service continues using its original
// pgxpool.Pool for existing consumers and River workers.
//
// All application tables are schema-qualified as public.
// River jobs are stored in the separate river schema.
func OpenBun(
	ctx context.Context,
	databaseURL string,
) (*bun.DB, error) {
	if strings.TrimSpace(databaseURL) == "" {
		return nil, fmt.Errorf(
			"%w: database URL is required",
			ErrDatabaseConfiguration,
		)
	}

	config, err := pgx.ParseConfig(databaseURL)
	if err != nil {
		return nil, fmt.Errorf(
			"%w: parse database URL: %v",
			ErrDatabaseConfiguration,
			err,
		)
	}

	// Explicit schema resolution for River's database/sql
	// driver. Application SQL should still use public.*
	// and must not depend on the search path.
	if config.RuntimeParams == nil {
		config.RuntimeParams = make(map[string]string)
	}

	config.RuntimeParams["search_path"] = "river,public"

	// Bun does not require pgx's implicit statement cache.
	config.DefaultQueryExecMode = pgx.QueryExecModeSimpleProtocol

	sqlDB := stdlib.OpenDB(*config)

	// Conservative initial pool configuration.
	// Tune against Cloud SQL limits and service replicas.
	sqlDB.SetMaxOpenConns(10)
	sqlDB.SetMaxIdleConns(5)
	sqlDB.SetConnMaxLifetime(30 * time.Minute)
	sqlDB.SetConnMaxIdleTime(5 * time.Minute)

	db := bun.NewDB(sqlDB, pgdialect.New())

	if err := db.PingContext(ctx); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf(
			"connect Bun to Payment database: %w",
			err,
		)
	}

	return db, nil
}
