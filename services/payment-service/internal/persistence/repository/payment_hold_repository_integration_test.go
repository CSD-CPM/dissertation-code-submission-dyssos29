//go:build integration

package repository_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/dyssos29/food-delivery-platform/services/payment-service/internal/domain"
	"github.com/dyssos29/food-delivery-platform/services/payment-service/internal/persistence/internal/testsupport"
	"github.com/dyssos29/food-delivery-platform/services/payment-service/internal/persistence/repository"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/uptrace/bun"
)

type holdTestFixture struct {
	t         *testing.T
	ctx       context.Context
	db        *bun.DB
	tx        bun.Tx
	repo      *repository.PaymentHoldRepository
	paymentID string
}

func newHoldTestFixture(
	t *testing.T,
	ctx context.Context,
	db *bun.DB,
) *holdTestFixture {
	t.Helper()

	paymentID, orderID := testsupport.NewRepositoryTestIDs(t, db)

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		_ = tx.Rollback()
	})

	if err := testsupport.InsertRepositoryTestPayment(
		ctx, tx, paymentID, orderID,
	); err != nil {
		t.Fatal(err)
	}

	return &holdTestFixture{
		t:         t,
		ctx:       ctx,
		db:        db,
		tx:        tx,
		repo:      repository.NewPaymentHoldRepository(),
		paymentID: paymentID,
	}
}

func (f *holdTestFixture) newActiveHold() domain.PaymentHold {
	f.t.Helper()

	holdID, _ := testsupport.NewRepositoryTestIDs(f.t, f.db)

	return domain.PaymentHold{
		ID:           holdID,
		PaymentID:    f.paymentID,
		Status:       domain.HoldActive,
		ReasonCode:   domain.HoldFundingReorg,
		ReasonDetail: "Funding receipt removed from canonical chain",
		Evidence: json.RawMessage(
			`{"block":120,"transaction":"synthetic"}`,
		),
	}
}

func (f *holdTestFixture) createHold(
	hold domain.PaymentHold,
) domain.PaymentHold {
	f.t.Helper()

	stored, err := f.repo.CreateActiveTx(
		f.ctx, f.tx, hold,
	)
	if err != nil {
		f.t.Fatalf("create financial hold: %v", err)
	}

	if stored.Status != domain.HoldActive ||
		stored.CreatedAt.IsZero() {
		f.t.Fatalf("invalid persisted hold: %+v", stored)
	}

	return stored
}

func (f *holdTestFixture) assertActiveHold(
	expected domain.PaymentHold,
) {
	f.t.Helper()

	active, err := f.repo.GetActiveByPaymentIDTx(
		f.ctx, f.tx, f.paymentID,
	)
	if err != nil {
		f.t.Fatal(err)
	}

	if active == nil || active.ID != expected.ID {
		f.t.Fatal("incorrect active hold")
	}
}

func (f *holdTestFixture) assertDuplicateActiveRejected() {
	f.t.Helper()

	second := f.newActiveHold()

	_, err := f.repo.CreateActiveTx(
		f.ctx, f.tx, second,
	)
	if !errors.Is(err, repository.ErrActiveHoldExists) {
		f.t.Fatalf(
			"expected active-hold conflict, got %v",
			err,
		)
	}
}

// Verify PostgreSQL's partial unique index directly,
// independently of the repository-level duplicate check.
func (f *holdTestFixture) assertDatabaseUniqueIndex() {
	f.t.Helper()

	const savepoint = "hold_unique_test"

	if _, err := f.tx.ExecContext(
		f.ctx, "SAVEPOINT "+savepoint,
	); err != nil {
		f.t.Fatal(err)
	}

	second := f.newActiveHold()

	_, err := f.tx.ExecContext(f.ctx, `
		INSERT INTO public.payment_holds (
			id, payment_id, status, reason_code,
			reason_detail, evidence
		)
		VALUES (
			?::uuid, ?::uuid, 'ACTIVE',
			?, ?, ?::jsonb
		)`,
		second.ID,
		second.PaymentID,
		string(second.ReasonCode),
		second.ReasonDetail,
		string(second.Evidence),
	)

	var pgErr *pgconn.PgError

	if !errors.As(err, &pgErr) ||
		pgErr.Code != "23505" ||
		pgErr.ConstraintName != "ux_payment_holds_one_active" {
		f.t.Fatalf(
			"expected active-hold unique index violation, got %v",
			err,
		)
	}

	f.rollbackSavepoint(savepoint)
}

func (f *holdTestFixture) rollbackSavepoint(name string) {
	f.t.Helper()

	if _, err := f.tx.ExecContext(
		f.ctx,
		"ROLLBACK TO SAVEPOINT "+name,
	); err != nil {
		f.t.Fatal(err)
	}

	if _, err := f.tx.ExecContext(
		f.ctx,
		"RELEASE SAVEPOINT "+name,
	); err != nil {
		f.t.Fatal(err)
	}
}

func (f *holdTestFixture) assertMutationRejected(
	name, query string,
	args ...any,
) {
	f.t.Helper()

	savepoint := "hold_mutation_test"

	if _, err := f.tx.ExecContext(
		f.ctx, "SAVEPOINT "+savepoint,
	); err != nil {
		f.t.Fatal(err)
	}

	_, err := f.tx.ExecContext(f.ctx, query, args...)

	var pgErr *pgconn.PgError

	if !errors.As(err, &pgErr) || pgErr.Code != "23514" {
		f.t.Fatalf(
			"%s: expected database immutability error, got %v",
			name, err,
		)
	}

	f.rollbackSavepoint(savepoint)
}

func (f *holdTestFixture) resolveHold(
	before domain.PaymentHold,
) domain.PaymentHold {
	f.t.Helper()

	resolved, err := f.repo.ResolveTx(
		f.ctx,
		f.tx,
		before,
		"Original receipt independently reconciled",
		json.RawMessage(`{"verified":true}`),
	)
	if err != nil {
		f.t.Fatalf("resolve financial hold: %v", err)
	}

	if resolved.Status != domain.HoldResolved ||
		resolved.ResolvedAt == nil {
		f.t.Fatal("resolution was not persisted")
	}

	if resolved.ReasonCode != before.ReasonCode ||
		resolved.ReasonDetail != before.ReasonDetail ||
		!jsonEqualForTest(resolved.Evidence, before.Evidence) {
		f.t.Fatal("original financial incident was modified")
	}

	return resolved
}

func jsonEqualForTest(a, b []byte) bool {
	var left, right any
	if json.Unmarshal(a, &left) != nil ||
		json.Unmarshal(b, &right) != nil {
		return false
	}

	leftBytes, errLeft := json.Marshal(left)
	rightBytes, errRight := json.Marshal(right)

	return errLeft == nil &&
		errRight == nil &&
		string(leftBytes) == string(rightBytes)
}

func (f *holdTestFixture) assertHoldHistory(
	resolved domain.PaymentHold,
) {
	f.t.Helper()

	// No hold remains active after the resolution.
	active, err := f.repo.GetActiveByPaymentIDTx(
		f.ctx, f.tx, f.paymentID,
	)
	if err != nil {
		f.t.Fatal(err)
	}
	if active != nil {
		f.t.Fatal("resolved incident still appears active")
	}

	// The historical record must remain accessible.
	history, err := f.repo.ListByPaymentIDTx(
		f.ctx, f.tx, f.paymentID,
	)
	if err != nil {
		f.t.Fatal(err)
	}

	if len(history) != 1 ||
		history[0].ID != resolved.ID ||
		history[0].Status != domain.HoldResolved {
		f.t.Fatalf("unexpected incident history: %+v", history)
	}
}

func (f *holdTestFixture) assertNewHoldAfterResolution() {
	f.t.Helper()

	next := f.newActiveHold()
	next.ReasonCode = domain.HoldManualReview
	next.ReasonDetail = "New independent financial incident"
	next.Evidence = json.RawMessage(`{"review":true}`)

	stored := f.createHold(next)
	f.assertActiveHold(stored)

	history, err := f.repo.ListByPaymentIDTx(
		f.ctx, f.tx, f.paymentID,
	)
	if err != nil {
		f.t.Fatal(err)
	}

	if len(history) != 2 {
		f.t.Fatalf(
			"expected two historical records, got %d",
			len(history),
		)
	}
}

func (f *holdTestFixture) assertRollback() {
	f.t.Helper()

	if err := f.tx.Rollback(); err != nil {
		f.t.Fatal(err)
	}

	for _, table := range []string{
		"public.payment_holds",
		"public.payments",
	} {
		var remaining int

		query := fmt.Sprintf(
			"SELECT COUNT(*) FROM %s WHERE %s = ?::uuid",
			table,
			func() string {
				if table == "public.payments" {
					return "id"
				}
				return "payment_id"
			}(),
		)

		if err := f.db.QueryRowContext(
			f.ctx, query, f.paymentID,
		).Scan(&remaining); err != nil {
			f.t.Fatal(err)
		}

		if remaining != 0 {
			f.t.Fatalf(
				"%s records survived rollback: %d",
				table, remaining,
			)
		}
	}
}

// Test the complete hold lifecycle within a transaction
// that is rolled back at the end.
func TestPaymentHoldRepositoryIntegration(t *testing.T) {
	db := testsupport.OpenPaymentRepositoryTestDB(t)

	ctx, cancel := context.WithTimeout(
		context.Background(),
		30*time.Second,
	)
	defer cancel()

	fixture := newHoldTestFixture(t, ctx, db)
	hold := fixture.createHold(fixture.newActiveHold())
	fixture.assertActiveHold(hold)
	fixture.assertDuplicateActiveRejected()
	fixture.assertDatabaseUniqueIndex()
	// Original evidence cannot be modified while active.
	fixture.assertMutationRejected(
		"active hold evidence",
		`UPDATE public.payment_holds
		SET evidence = '{"modified":true}'::jsonb
		WHERE id = ?::uuid`,
		hold.ID,
	)
	resolved := fixture.resolveHold(hold)
	fixture.assertHoldHistory(resolved)

	// A previously resolved snapshot cannot be resolved
	// again using an earlier ACTIVE snapshot.
	_, err := fixture.repo.ResolveTx(
		ctx, fixture.tx, hold, "Repeated resolution", nil,
	)
	if !errors.Is(err, repository.ErrPaymentHoldConflict) {
		t.Fatalf("expected stale resolution conflict: %v", err)
	}

	// Neither mutation nor deletion of resolved history
	// is allowed by the PostgreSQL lifecycle trigger.
	fixture.assertMutationRejected(
		"resolved hold update",
		`UPDATE public.payment_holds
		SET reason_detail = 'Rewritten'
		WHERE id = ?::uuid`,
		hold.ID,
	)

	fixture.assertMutationRejected(
		"resolved hold deletion",
		`DELETE FROM public.payment_holds
		WHERE id = ?::uuid`,
		hold.ID,
	)

	// Resolved incidents do not block recording a new
	// independent incident.
	fixture.assertNewHoldAfterResolution()

	fixture.assertRollback()
}

// Test that another worker cannot create a hold while
// a financial writer owns the parent Payment lock.
//
// The Payment fixture is committed temporarily so both
// transactions can see it. Neither hold is committed.
func TestPaymentHoldRepositoryConcurrentCreation(t *testing.T) {
	db := testsupport.OpenPaymentRepositoryTestDB(t)
	repo := repository.NewPaymentHoldRepository()

	ctx, cancel := context.WithTimeout(
		context.Background(),
		20*time.Second,
	)
	defer cancel()

	paymentID, orderID := testsupport.NewRepositoryTestIDs(t, db)
	holdIDA, holdIDB := testsupport.NewRepositoryTestIDs(t, db)

	_, err := db.ExecContext(ctx, `
		INSERT INTO public.payments (
			id, order_id, customer_id, restaurant_id,
			currency, total_minor_units, status
		)
		VALUES (
			?::uuid, ?::uuid, 'hold-concurrency-test',
			'33333333-3333-4333-8333-333333333333'::uuid,
			'EUR', 2000, 'FUNDING_PENDING'
		)`,
		paymentID, orderID,
	)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		cleanupCtx, stop := context.WithTimeout(
			context.Background(), 10*time.Second,
		)
		defer stop()

		_, cleanupErr := db.ExecContext(
			cleanupCtx,
			"DELETE FROM public.payments WHERE id = ?::uuid",
			paymentID,
		)
		if cleanupErr != nil {
			t.Errorf("cleanup Payment fixture: %v", cleanupErr)
		}
	})

	newHold := func(id string) domain.PaymentHold {
		return domain.PaymentHold{
			ID:           id,
			PaymentID:    paymentID,
			Status:       domain.HoldActive,
			ReasonCode:   domain.HoldManualReview,
			ReasonDetail: "Synthetic concurrent incident",
			Evidence:     json.RawMessage(`{"test":true}`),
		}
	}

	txA, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer txA.Rollback()

	// Worker A locks the Payment and creates a hold,
	// but deliberately does not commit it.
	_, err = repo.CreateActiveTx(
		ctx, txA, newHold(holdIDA),
	)
	if err != nil {
		t.Fatal(err)
	}

	type workerResult struct {
		err error
	}

	results := make(chan workerResult, 1)
	attempting := make(chan struct{})

	go func() {
		txB, err := db.BeginTx(ctx, nil)
		if err != nil {
			results <- workerResult{err: err}
			close(attempting)
			return
		}
		defer txB.Rollback()

		close(attempting)

		// Worker B waits for the parent Payment lock.
		_, err = repo.CreateActiveTx(
			ctx, txB, newHold(holdIDB),
		)

		if err != nil {
			results <- workerResult{err: err}
			return
		}

		// Roll back before reporting completion.
		// This makes the subsequent database assertion
		// deterministic.
		if err := txB.Rollback(); err != nil {
			results <- workerResult{err: err}
			return
		}

		results <- workerResult{}
	}()

	<-attempting

	select {
	case result := <-results:
		t.Fatalf(
			"second worker completed before unlock: %v",
			result.err,
		)
	case <-time.After(150 * time.Millisecond):
		// Expected: Worker B is still blocked.
	}

	// Rollback releases the Payment lock and removes A's
	// uncommitted incident. Worker B may now proceed.
	if err := txA.Rollback(); err != nil {
		t.Fatal(err)
	}

	select {
	case result := <-results:
		if result.err != nil {
			t.Fatalf("second worker failed: %v", result.err)
		}
	case <-ctx.Done():
		t.Fatalf("second worker remained blocked: %v", ctx.Err())
	}

	// Worker B's deferred rollback removes its hold.
	// Verify that neither hold persists.
	var remaining int
	if err := db.QueryRowContext(ctx, `
		SELECT COUNT(*)
		FROM public.payment_holds
		WHERE payment_id = ?::uuid`,
		paymentID,
	).Scan(&remaining); err != nil {
		t.Fatal(err)
	}

	if remaining != 0 {
		t.Fatal("concurrency test left a financial hold")
	}
}
