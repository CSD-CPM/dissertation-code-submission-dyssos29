//go:build integration

package workflow

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/dyssos29/food-delivery-platform/services/payment-service/internal/domain"
	"github.com/dyssos29/food-delivery-platform/services/payment-service/internal/persistence/internal/testsupport"
	"github.com/dyssos29/food-delivery-platform/services/payment-service/internal/persistence/repository"
	"github.com/riverqueue/river"
	"github.com/uptrace/bun"
)

var errInjectedOutbox = errors.New("injected outbox failure")

// completionSpec defines one terminal financial action.
type completionSpec struct {
	name          string
	operationType domain.OperationType
	pendingStatus domain.PaymentStatus
	finalStatus   domain.PaymentStatus
	action        domain.FinancialAction
	eventType     string
}

func completionCases() []completionSpec {
	return []completionSpec{
		{
			name:          "refund",
			operationType: domain.OperationRefund,
			pendingStatus: domain.PaymentRefundPending,
			finalStatus:   domain.PaymentRefunded,
			action:        domain.ActionCompleteRefund,
			eventType:     "payment.refunded",
		},
		{
			name:          "settlement",
			operationType: domain.OperationSettlement,
			pendingStatus: domain.PaymentSettlementPending,
			finalStatus:   domain.PaymentSettled,
			action:        domain.ActionCompleteSettlement,
			eventType:     "payment.settled",
		},
	}
}

// prepareCompletionPayment puts the synthetic Payment
// into the required pending state.
//
// This is fixture setup, NOT a production authorization
// workflow. It deliberately tests completion separately
// from order rejection or delivery completion.
func (f *financialWorkflowFixture) prepareCompletionPayment(
	spec completionSpec,
) {
	f.t.Helper()

	repo := repository.NewPaymentRepository()

	current, err := repo.LockByIDTx(
		f.ctx, f.tx, f.payment.ID,
	)
	if err != nil {
		f.t.Fatal(err)
	}

	current, err = repo.UpdateStatusTx(
		f.ctx, f.tx, current,
		domain.PaymentFunded,
	)
	if err != nil {
		f.t.Fatalf("prepare funded Payment: %v", err)
	}

	current, err = repo.UpdateStatusTx(
		f.ctx, f.tx, current,
		spec.pendingStatus,
	)
	if err != nil {
		f.t.Fatalf("prepare pending Payment: %v", err)
	}

	if current.Status != spec.pendingStatus ||
		current.Revision != 2 {
		f.t.Fatalf("incorrect fixture Payment: %+v", current)
	}
}

// prepareCompletionEvidence records an operation up to
// either L2_SAFE or L1_FINALIZED.
//
// All receipts and block hashes are synthetic.
// No blockchain network is contacted.
func (f *financialWorkflowFixture) prepareCompletionEvidence(
	spec completionSpec,
	finalized bool,
) {
	f.t.Helper()

	opFixture := &testsupport.OperationFixture{
		T:       f.t,
		Ctx:     f.ctx,
		DB:      f.db,
		Tx:      f.tx,
		Repo:    repository.NewPaymentOperationRepository(),
		Payment: f.payment,
	}

	prepared := opFixture.InsertPrepared(
		opFixture.NewPrepared(spec.operationType, "", 1),
	)

	now := time.Now().UTC().Truncate(time.Microsecond)

	submitted := prepared
	submitted.Status = domain.OperationSubmitted
	submitted.TransactionHash = bytes.Repeat(
		[]byte{0xb1}, domain.EthereumHashSize,
	)
	submitted.SubmittedAt = &now
	submitted = opFixture.Advance(prepared, submitted)

	blockNumber := int64(200)
	success := true
	includedAt := now.Add(time.Second)

	included := submitted
	included.Status = domain.OperationL2Included
	included.ReceiptBlockNumber = &blockNumber
	included.ReceiptBlockHash = bytes.Repeat(
		[]byte{0xb2}, domain.EthereumHashSize,
	)
	included.ReceiptSuccess = &success
	included.IsCanonical = true
	included.L2IncludedAt = &includedAt
	included = opFixture.Advance(submitted, included)

	safeAt := includedAt.Add(time.Second)

	safe := included
	safe.Status = domain.OperationL2Safe
	safe.L2SafeAt = &safeAt
	safe = opFixture.Advance(included, safe)

	if !finalized {
		return
	}

	finalizedAt := safeAt.Add(time.Second)

	complete := safe
	complete.Status = domain.OperationL1Finalized
	complete.L1FinalizedAt = &finalizedAt
	opFixture.Advance(safe, complete)
}

// completionEvent constructs a synthetic event envelope
// with the identifiers expected by the coordinator.
//
// These fixtures test persistence behavior and identity.
// Production event contracts require separate validation.
func (f *financialWorkflowFixture) completionEvent(
	eventType string,
) (string, []byte) {
	f.t.Helper()

	eventID, _ := testsupport.NewRepositoryTestIDs(f.t, f.db)

	body := []byte(fmt.Sprintf(`{
		"eventId":%q,
		"eventType":%q,
		"eventVersion":1,
		"producer":"payment-service",
		"aggregateId":%q,
		"payload":{
			"paymentId":%q,
			"orderId":%q
		}
	}`,
		eventID,
		eventType,
		f.payment.ID,
		f.payment.ID,
		f.payment.OrderID,
	))

	return eventID, body
}

func (f *financialWorkflowFixture) assertCompletionUnchanged(
	spec completionSpec,
	eventID string,
) {
	f.t.Helper()

	payment := f.paymentState()

	if payment.Status != spec.pendingStatus ||
		payment.Revision != 2 {
		f.t.Fatalf("blocked action changed Payment: %+v", payment)
	}

	if jobs := f.outboxCount(eventID); jobs != 0 {
		f.t.Fatalf("blocked action inserted %d River jobs", jobs)
	}
}

func (f *financialWorkflowFixture) assertCompleted(
	spec completionSpec,
	eventID string,
) {
	f.t.Helper()

	payment := f.paymentState()

	if payment.Status != spec.finalStatus ||
		payment.Revision != 3 {
		f.t.Fatalf("incorrect completed Payment: %+v", payment)
	}

	if jobs := f.outboxCount(eventID); jobs != 1 {
		f.t.Fatalf("expected one River job, got %d", jobs)
	}
}

// TestFinancialWorkflowTerminalCompletion checks the
// confirmation threshold and atomic publication intent
// for both refund and settlement completion.
func TestFinancialWorkflowTerminalCompletion(t *testing.T) {
	db := testsupport.OpenPaymentRepositoryTestDB(t)

	for _, spec := range completionCases() {
		t.Run(spec.name+"/L2_safe_is_insufficient", func(t *testing.T) {
			ctx, cancel := context.WithTimeout(
				context.Background(), 20*time.Second,
			)
			defer cancel()

			f := newFinancialWorkflowFixture(t, ctx, db, false)
			f.prepareCompletionPayment(spec)
			f.prepareCompletionEvidence(spec, false)

			eventID, event := f.completionEvent(spec.eventType)

			_, err := f.workflow.ApplyTx(
				ctx, f.tx, f.payment.ID, spec.action, event,
			)
			if !errors.Is(err, domain.ErrFinancialActionBlocked) {
				t.Fatalf("expected L2_SAFE rejection, got %v", err)
			}

			f.assertCompletionUnchanged(spec, eventID)
		})

		t.Run(spec.name+"/L1_finalized_completes", func(t *testing.T) {
			ctx, cancel := context.WithTimeout(
				context.Background(), 20*time.Second,
			)
			defer cancel()

			f := newFinancialWorkflowFixture(t, ctx, db, false)
			f.prepareCompletionPayment(spec)
			f.prepareCompletionEvidence(spec, true)

			eventID, event := f.completionEvent(spec.eventType)

			updated, err := f.workflow.ApplyTx(
				ctx, f.tx, f.payment.ID, spec.action, event,
			)
			if err != nil {
				t.Fatal(err)
			}

			if updated.Status != spec.finalStatus ||
				updated.Revision != 3 {
				t.Fatalf("incorrect transition: %+v", updated)
			}

			f.assertCompleted(spec, eventID)

			// A repeated completion must not create
			// a second publication intent.
			_, err = f.workflow.ApplyTx(
				ctx, f.tx, f.payment.ID, spec.action, event,
			)
			if !errors.Is(err, domain.ErrFinancialActionBlocked) {
				t.Fatalf("expected replay rejection, got %v", err)
			}

			f.assertCompleted(spec, eventID)
		})

		t.Run(spec.name+"/active_hold_blocks_completion", func(t *testing.T) {
			ctx, cancel := context.WithTimeout(
				context.Background(), 20*time.Second,
			)
			defer cancel()

			f := newFinancialWorkflowFixture(t, ctx, db, false)
			f.prepareCompletionPayment(spec)
			f.prepareCompletionEvidence(spec, true)
			f.activeHold()

			eventID, event := f.completionEvent(spec.eventType)

			_, err := f.workflow.ApplyTx(
				ctx, f.tx, f.payment.ID, spec.action, event,
			)
			if !errors.Is(err, domain.ErrFinancialActionBlocked) {
				t.Fatalf("expected hold rejection, got %v", err)
			}

			f.assertCompletionUnchanged(spec, eventID)
		})

		t.Run(spec.name+"/wrong_event_identity", func(t *testing.T) {
			ctx, cancel := context.WithTimeout(
				context.Background(), 20*time.Second,
			)
			defer cancel()

			f := newFinancialWorkflowFixture(t, ctx, db, false)
			f.prepareCompletionPayment(spec)
			f.prepareCompletionEvidence(spec, true)

			eventID, _ := f.completionEvent(spec.eventType)
			_, wrong := f.completionEvent(spec.eventType)

			// Replace the event's Payment identity with
			// a different UUID, preserving valid JSON.
			otherID, _ := testsupport.NewRepositoryTestIDs(t, db)

			wrong = bytes.Replace(
				wrong,
				[]byte(f.payment.ID),
				[]byte(otherID),
				1,
			)

			_, err := f.workflow.ApplyTx(
				ctx, f.tx, f.payment.ID, spec.action, wrong,
			)
			if !errors.Is(err, ErrFinancialWorkflowEvent) {
				t.Fatalf("expected event rejection, got %v", err)
			}

			f.assertCompletionUnchanged(spec, eventID)
		})
	}
}

// TestFinancialWorkflowOutboxFailure verifies that
// a simulated River insertion error cannot leave a
// partially committed Payment change when rolled back.
func TestFinancialWorkflowOutboxFailure(t *testing.T) {
	db := testsupport.OpenPaymentRepositoryTestDB(t)

	ctx, cancel := context.WithTimeout(
		context.Background(), 20*time.Second,
	)
	defer cancel()

	f := newFinancialWorkflowFixture(t, ctx, db, true)
	eventID, event := f.event()

	// Inject the failure at the exact outbox boundary,
	// after Payment authorization and status update.
	f.workflow.enqueue = func(
		context.Context,
		*river.Client[*sql.Tx],
		bun.Tx,
		[]byte,
	) error {
		return errInjectedOutbox
	}

	// ApplyTx is caller-owned; the caller must roll back
	// when it reports an error. A savepoint demonstrates
	// the required behavior without losing our fixture.
	if _, err := f.tx.ExecContext(
		ctx, "SAVEPOINT workflow_outbox_failure",
	); err != nil {
		t.Fatal(err)
	}

	_, err := f.workflow.ApplyTx(
		ctx, f.tx, f.payment.ID,
		domain.ActionMarkFunded, event,
	)
	if !errors.Is(err, errInjectedOutbox) {
		t.Fatalf("expected injected outbox error, got %v", err)
	}

	if _, err := f.tx.ExecContext(
		ctx, "ROLLBACK TO SAVEPOINT workflow_outbox_failure",
	); err != nil {
		t.Fatal(err)
	}

	if _, err := f.tx.ExecContext(
		ctx, "RELEASE SAVEPOINT workflow_outbox_failure",
	); err != nil {
		t.Fatal(err)
	}

	payment := f.paymentState()

	if payment.Status != domain.PaymentFundingPending ||
		payment.Revision != 0 ||
		f.outboxCount(eventID) != 0 {
		t.Fatal("outbox failure left partial financial state")
	}
}
