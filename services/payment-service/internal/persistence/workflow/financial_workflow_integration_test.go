//go:build integration

package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/dyssos29/food-delivery-platform/services/payment-service/internal/domain"
	"github.com/dyssos29/food-delivery-platform/services/payment-service/internal/persistence/database"
	"github.com/dyssos29/food-delivery-platform/services/payment-service/internal/persistence/internal/testsupport"
	"github.com/dyssos29/food-delivery-platform/services/payment-service/internal/persistence/repository"
	"github.com/uptrace/bun"
)

type financialWorkflowFixture struct {
	t        *testing.T
	ctx      context.Context
	db       *bun.DB
	tx       bun.Tx
	payment  domain.Payment
	workflow *FinancialWorkflow
}

func newFinancialWorkflowFixture(
	t *testing.T,
	ctx context.Context,
	db *bun.DB,
	withFunding bool,
) *financialWorkflowFixture {
	t.Helper()

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		_ = tx.Rollback()
	})

	funding := testsupport.NewOperationFixture(t, ctx, db, tx)
	funding.PrepareEscrow()

	if withFunding {
		prepared := funding.NewPrepared(
			domain.OperationFunding, "", 1,
		)
		prepared = funding.InsertPrepared(prepared)
		funding.FinalizeFunding(prepared)
	}

	client, err := database.NewRiverInsertClient(db)
	if err != nil {
		t.Fatal(err)
	}

	workflow, err := NewFinancialWorkflow(db, client)
	if err != nil {
		t.Fatal(err)
	}

	return &financialWorkflowFixture{
		t:        t,
		ctx:      ctx,
		db:       db,
		tx:       tx,
		payment:  funding.Payment,
		workflow: workflow,
	}
}

func (f *financialWorkflowFixture) event() (
	string, []byte,
) {
	f.t.Helper()

	eventID, _ := testsupport.NewRepositoryTestIDs(f.t, f.db)

	body := []byte(fmt.Sprintf(`{
		"eventId":%q,
		"eventType":"payment.escrow-funded",
		"eventVersion":1,
		"producer":"payment-service",
		"aggregateId":%q,
		"payload":{
			"paymentId":%q,
			"orderId":%q
		}
	}`,
		eventID,
		f.payment.ID,
		f.payment.ID,
		f.payment.OrderID,
	))

	return eventID, body
}

func (f *financialWorkflowFixture) paymentState() domain.Payment {
	f.t.Helper()

	payment, err := repository.NewPaymentRepository().GetByIDTx(
		f.ctx, f.tx, f.payment.ID,
	)
	if err != nil {
		f.t.Fatal(err)
	}

	return payment
}

func (f *financialWorkflowFixture) outboxCount(
	eventID string,
) int {
	f.t.Helper()

	var count int

	err := f.tx.QueryRowContext(f.ctx, `
		SELECT count(*)
		FROM river.river_job
		WHERE kind = 'publish_domain_event'
			AND args->>'eventId' = ?`,
		eventID,
	).Scan(&count)

	if err != nil {
		f.t.Fatal(err)
	}

	return count
}

func (f *financialWorkflowFixture) activeHold() {
	f.t.Helper()

	holdID, _ := testsupport.NewRepositoryTestIDs(f.t, f.db)

	_, err := repository.NewPaymentHoldRepository().CreateActiveTx(
		f.ctx,
		f.tx,
		domain.PaymentHold{
			ID:           holdID,
			PaymentID:    f.payment.ID,
			Status:       domain.HoldActive,
			ReasonCode:   domain.HoldManualReview,
			ReasonDetail: "Synthetic financial investigation",
			Evidence: json.RawMessage(
				`{"reason":"test-conflicting-evidence"}`,
			),
		},
	)
	if err != nil {
		f.t.Fatal(err)
	}
}

func TestFinancialWorkflowIntegration(t *testing.T) {
	db := testsupport.OpenPaymentRepositoryTestDB(t)

	t.Run("canonical funding updates Payment and outbox", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(
			context.Background(), 20*time.Second,
		)
		defer cancel()

		f := newFinancialWorkflowFixture(t, ctx, db, true)
		eventID, body := f.event()

		updated, err := f.workflow.ApplyTx(
			ctx,
			f.tx,
			f.payment.ID,
			domain.ActionMarkFunded,
			body,
		)
		if err != nil {
			t.Fatal(err)
		}

		if updated.Status != domain.PaymentFunded ||
			updated.Revision != 1 {
			t.Fatalf("incorrect financial transition: %+v", updated)
		}

		if f.paymentState().Status != domain.PaymentFunded {
			t.Fatal("Payment update was not persisted")
		}

		if f.outboxCount(eventID) != 1 {
			t.Fatal("expected exactly one River publication job")
		}

		// Replaying the same transition must not append
		// another job or increment the revision again.
		_, err = f.workflow.ApplyTx(
			ctx, f.tx, f.payment.ID,
			domain.ActionMarkFunded, body,
		)

		if !errors.Is(err, domain.ErrFinancialActionBlocked) {
			t.Fatalf("expected replay rejection, got %v", err)
		}

		if f.outboxCount(eventID) != 1 ||
			f.paymentState().Revision != 1 {
			t.Fatal("replay changed committed transaction state")
		}
	})

	t.Run("missing canonical evidence is blocked", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(
			context.Background(), 20*time.Second,
		)
		defer cancel()

		f := newFinancialWorkflowFixture(t, ctx, db, false)
		eventID, body := f.event()

		_, err := f.workflow.ApplyTx(
			ctx, f.tx, f.payment.ID,
			domain.ActionMarkFunded, body,
		)

		if !errors.Is(err, domain.ErrFinancialActionBlocked) {
			t.Fatalf("expected funding-evidence rejection: %v", err)
		}

		if f.paymentState().Status != domain.PaymentFundingPending ||
			f.outboxCount(eventID) != 0 {
			t.Fatal("blocked transaction modified financial state")
		}
	})

	t.Run("active financial hold blocks funding", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(
			context.Background(), 20*time.Second,
		)
		defer cancel()

		f := newFinancialWorkflowFixture(t, ctx, db, true)
		f.activeHold()

		eventID, body := f.event()

		_, err := f.workflow.ApplyTx(
			ctx, f.tx, f.payment.ID,
			domain.ActionMarkFunded, body,
		)

		if !errors.Is(err, domain.ErrFinancialActionBlocked) {
			t.Fatalf("expected active-hold rejection: %v", err)
		}

		if f.paymentState().Status != domain.PaymentFundingPending ||
			f.outboxCount(eventID) != 0 {
			t.Fatal("hold-blocked workflow modified financial state")
		}
	})

	t.Run("transaction rollback removes Payment update and job", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(
			context.Background(), 20*time.Second,
		)
		defer cancel()

		f := newFinancialWorkflowFixture(t, ctx, db, true)
		eventID, body := f.event()

		_, err := f.tx.ExecContext(
			ctx, "SAVEPOINT financial_workflow_test",
		)
		if err != nil {
			t.Fatal(err)
		}

		_, err = f.workflow.ApplyTx(
			ctx, f.tx, f.payment.ID,
			domain.ActionMarkFunded, body,
		)
		if err != nil {
			t.Fatal(err)
		}

		if f.outboxCount(eventID) != 1 {
			t.Fatal("outbox job was not inserted")
		}

		_, err = f.tx.ExecContext(
			ctx, "ROLLBACK TO SAVEPOINT financial_workflow_test",
		)
		if err != nil {
			t.Fatal(err)
		}

		if f.paymentState().Status != domain.PaymentFundingPending ||
			f.paymentState().Revision != 0 ||
			f.outboxCount(eventID) != 0 {
			t.Fatal("rollback left partial financial state")
		}
	})
}
