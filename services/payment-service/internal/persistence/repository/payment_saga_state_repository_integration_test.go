//go:build integration

package repository_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/dyssos29/food-delivery-platform/services/payment-service/internal/domain"
	"github.com/dyssos29/food-delivery-platform/services/payment-service/internal/persistence/internal/testsupport"
	"github.com/dyssos29/food-delivery-platform/services/payment-service/internal/persistence/repository"
	"github.com/uptrace/bun"
)

func newSagaEventID(t *testing.T, tx bun.Tx) string {
	t.Helper()

	var id string
	if err := tx.QueryRowContext(
		context.Background(),
		"SELECT gen_random_uuid()::text",
	).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func TestPaymentSagaRepositoryObservations(t *testing.T) {
	db := testsupport.OpenPaymentRepositoryTestDB(t)
	ctx := context.Background()
	paymentID, orderID := testsupport.NewRepositoryTestIDs(t, db)

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()

	if err = testsupport.InsertRepositoryTestPayment(ctx, tx, paymentID, orderID); err != nil {
		t.Fatal(err)
	}

	repo := repository.NewPaymentSagaRepository()
	state, hasConflict, err := repo.ReadAuthorizationEvidenceTx(ctx, tx, paymentID)
	if err != nil || hasConflict ||
		state.RestaurantDecision != domain.RestaurantUndecided ||
		state.HasDeliveryCompletion() {
		t.Fatalf("unexpected initial state %+v, conflict=%v, err=%v", state, hasConflict, err)
	}

	deliveryID := newSagaEventID(t, tx)
	delivery := domain.SagaObservation{
		EventID:    newSagaEventID(t, tx),
		EventType:  domain.SagaDeliveryCompleted,
		OccurredAt: time.Now().UTC(),
		OrderID:    orderID,
		DeliveryID: &deliveryID,
		Producer:   "delivery-test-simulator",
	}

	delivered, err := repo.ApplyObservationTx(ctx, tx, paymentID, delivery)
	if err != nil || !delivered.Changed || delivered.Conflict != nil ||
		!delivered.State.HasDeliveryCompletion() ||
		delivered.State.RestaurantDecision != domain.RestaurantUndecided {
		t.Fatalf("delivery before acceptance: %+v, err=%v", delivered, err)
	}

	acceptance := domain.SagaObservation{
		EventID:    newSagaEventID(t, tx),
		EventType:  domain.SagaOrderAccepted,
		OccurredAt: time.Now().UTC(),
		OrderID:    orderID,
		Producer:   "order-service",
	}

	accepted, err := repo.ApplyObservationTx(ctx, tx, paymentID, acceptance)
	if err != nil || !accepted.Changed || accepted.Conflict != nil ||
		accepted.State.RestaurantDecision != domain.RestaurantAccepted ||
		!accepted.State.HasDeliveryCompletion() {
		t.Fatalf("acceptance after delivery: %+v, err=%v", accepted, err)
	}

	duplicate := delivery
	duplicate.EventID = newSagaEventID(t, tx)

	replay, err := repo.ApplyObservationTx(ctx, tx, paymentID, duplicate)
	if err != nil || replay.Changed || replay.Conflict != nil ||
		*replay.State.DeliveryEventID != delivery.EventID {
		t.Fatalf("semantic duplicate changed original evidence: %+v, err=%v", replay, err)
	}

	rejection := acceptance
	rejection.EventID = newSagaEventID(t, tx)
	rejection.EventType = domain.SagaOrderRejected

	rejected, err := repo.ApplyObservationTx(ctx, tx, paymentID, rejection)
	if err != nil || rejected.Changed || rejected.Conflict == nil ||
		rejected.Conflict.ReasonCode != domain.SagaConflictingDecision ||
		rejected.State.RestaurantDecision != domain.RestaurantAccepted ||
		!json.Valid(rejected.Conflict.Evidence) {
		t.Fatalf("unexpected contradictory decision: %+v, err=%v", rejected, err)
	}

	conflictReplay, err := repo.ApplyObservationTx(ctx, tx, paymentID, rejection)
	if err != nil || conflictReplay.Conflict == nil ||
		conflictReplay.Conflict.ID != rejected.Conflict.ID {
		t.Fatalf("conflict replay did not return original audit: %+v, err=%v", conflictReplay, err)
	}

	otherDelivery := delivery
	otherID := newSagaEventID(t, tx)
	otherDelivery.DeliveryID = &otherID
	otherDelivery.EventID = newSagaEventID(t, tx)

	secondConflict, err := repo.ApplyObservationTx(ctx, tx, paymentID, otherDelivery)
	if err != nil || secondConflict.Conflict == nil ||
		secondConflict.Conflict.ReasonCode != domain.SagaConflictingDelivery ||
		secondConflict.Conflict.ID == rejected.Conflict.ID ||
		*secondConflict.State.DeliveryID != deliveryID {
		t.Fatalf("second conflicting event: %+v, err=%v", secondConflict, err)
	}

	var conflicts int
	err = tx.QueryRowContext(
		ctx,
		"SELECT count(*) FROM public.payment_saga_conflicts WHERE payment_id = ?::uuid",
		paymentID,
	).Scan(&conflicts)
	if err != nil || conflicts != 2 {
		t.Fatalf("expected exactly two conflicts, got %d: %v", conflicts, err)
	}

	state, hasConflict, err = repo.ReadAuthorizationEvidenceTx(ctx, tx, paymentID)
	if err != nil || !hasConflict || state.RestaurantDecision != domain.RestaurantAccepted {
		t.Fatalf("authorization evidence lost conflict: %+v, %v, %v", state, hasConflict, err)
	}

	payment, err := repository.NewPaymentRepository().GetByIDTx(ctx, tx, paymentID)
	if err != nil || payment.Status != domain.PaymentFundingPending || payment.Revision != 0 {
		t.Fatalf("Saga facts changed financial state: %+v, %v", payment, err)
	}

	wrongOrder := acceptance
	wrongOrder.OrderID = newSagaEventID(t, tx)
	_, err = repo.ApplyObservationTx(ctx, tx, paymentID, wrongOrder)
	if !errors.Is(err, domain.ErrInvalidSagaObservation) {
		t.Fatalf("accepted unrelated order ID: %v", err)
	}
}

func TestPaymentSagaConflictPreservesIndependentFacts(t *testing.T) {
	db := testsupport.OpenPaymentRepositoryTestDB(t)
	ctx := context.Background()

	for _, deliveryFirst := range []bool{false, true} {
		name := "rejection first"
		if deliveryFirst {
			name = "delivery first"
		}

		t.Run(name, func(t *testing.T) {
			paymentID, orderID := testsupport.NewRepositoryTestIDs(t, db)
			tx, err := db.BeginTx(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback()

			if err := testsupport.InsertRepositoryTestPayment(ctx, tx, paymentID, orderID); err != nil {
				t.Fatal(err)
			}

			deliveryID := newSagaEventID(t, tx)
			rejection := domain.SagaObservation{
				EventID:    newSagaEventID(t, tx),
				EventType:  domain.SagaOrderRejected,
				OrderID:    orderID,
				Producer:   "order-service",
				OccurredAt: time.Now().UTC(),
			}
			delivery := domain.SagaObservation{
				EventID:    newSagaEventID(t, tx),
				EventType:  domain.SagaDeliveryCompleted,
				OrderID:    orderID,
				Producer:   "delivery-test-simulator",
				DeliveryID: &deliveryID,
				OccurredAt: time.Now().UTC(),
			}

			first, second := rejection, delivery
			if deliveryFirst {
				first, second = delivery, rejection
			}

			repo := repository.NewPaymentSagaRepository()
			initial, err := repo.ApplyObservationTx(ctx, tx, paymentID, first)
			if err != nil || initial.Conflict != nil {
				t.Fatalf("unexpected first observation: %+v, %v", initial, err)
			}

			result, err := repo.ApplyObservationTx(ctx, tx, paymentID, second)
			if err != nil || result.Conflict == nil ||
				result.Conflict.ReasonCode != domain.SagaRejectedOrderDelivery ||
				result.State.RestaurantDecision != domain.RestaurantRejected ||
				!result.State.HasDeliveryCompletion() {
				t.Fatalf("contradictory independent facts were lost: %+v, %v", result, err)
			}
		})
	}
}

func TestPaymentSagaRollbackRemovesInitialState(t *testing.T) {
	db := testsupport.OpenPaymentRepositoryTestDB(t)
	ctx := context.Background()
	paymentID, orderID := testsupport.NewRepositoryTestIDs(t, db)

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()

	if err = testsupport.InsertRepositoryTestPayment(ctx, tx, paymentID, orderID); err != nil {
		t.Fatal(err)
	}

	repo := repository.NewPaymentSagaRepository()
	if _, err := repo.GetByPaymentIDTx(ctx, tx, paymentID); err != nil {
		t.Fatal(err)
	}

	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}

	var count int
	err = db.QueryRowContext(
		ctx,
		"SELECT count(*) FROM public.payment_saga_state WHERE payment_id = ?::uuid",
		paymentID,
	).Scan(&count)

	if err != nil || count != 0 {
		t.Fatalf("Saga state survived rolled-back Payment insertion: %d, %v", count, err)
	}
}

// Verify that the conflict and business facts participate in the caller's
// transaction, including visibility after a rollback and a later commit.
func TestPaymentSagaConflictCommitAndRollback(t *testing.T) {
	db := testsupport.OpenPaymentRepositoryTestDB(t)
	ctx := context.Background()
	paymentID, orderID := testsupport.NewRepositoryTestIDs(t, db)
	repo := repository.NewPaymentSagaRepository()

	t.Cleanup(func() {
		_, _ = db.ExecContext(ctx, "DELETE FROM public.payment_saga_conflicts WHERE payment_id = ?::uuid", paymentID)
		_, _ = db.ExecContext(ctx, "DELETE FROM public.payments WHERE id = ?::uuid", paymentID)
	})

	var rejection domain.SagaObservation
	err := db.RunInTx(ctx, nil, func(ctx context.Context, tx bun.Tx) error {
		if err := testsupport.InsertRepositoryTestPayment(ctx, tx, paymentID, orderID); err != nil {
			return err
		}

		acceptance := domain.SagaObservation{
			EventID:    newSagaEventID(t, tx),
			EventType:  domain.SagaOrderAccepted,
			OrderID:    orderID,
			OccurredAt: time.Now().UTC(),
			Producer:   "order-service",
		}
		rejection = acceptance
		rejection.EventID = newSagaEventID(t, tx)
		rejection.EventType = domain.SagaOrderRejected

		_, err := repo.ApplyObservationTx(ctx, tx, paymentID, acceptance)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}

	rollback := errors.New("injected rollback")
	err = db.RunInTx(ctx, nil, func(ctx context.Context, tx bun.Tx) error {
		result, err := repo.ApplyObservationTx(ctx, tx, paymentID, rejection)
		if err != nil {
			return err
		}
		if result.Conflict == nil {
			return errors.New("missing conflict before rollback")
		}
		return rollback
	})
	if !errors.Is(err, rollback) {
		t.Fatalf("expected rollback, got %v", err)
	}

	err = db.RunInTx(ctx, nil, func(ctx context.Context, tx bun.Tx) error {
		state, conflict, err := repo.ReadAuthorizationEvidenceTx(ctx, tx, paymentID)
		if err != nil {
			return err
		}
		if conflict || state.RestaurantDecision != domain.RestaurantAccepted {
			return errors.New("rolled-back conflict changed committed facts")
		}

		result, err := repo.ApplyObservationTx(ctx, tx, paymentID, rejection)
		if err == nil && result.Conflict == nil {
			return errors.New("missing conflict on retry")
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}

	err = db.RunInTx(ctx, nil, func(ctx context.Context, tx bun.Tx) error {
		state, conflict, err := repo.ReadAuthorizationEvidenceTx(ctx, tx, paymentID)
		if err != nil {
			return err
		}
		if !conflict || state.RestaurantDecision != domain.RestaurantAccepted {
			return errors.New("committed conflict or first decision was lost")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
