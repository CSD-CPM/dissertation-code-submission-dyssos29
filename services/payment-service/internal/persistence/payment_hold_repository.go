package persistence

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"time"

	"github.com/dyssos29/food-delivery-platform/services/payment-service/internal/domain"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/uptrace/bun"
)

var (
	ErrPaymentHoldNotFound = errors.New("payment hold not found")
	ErrActiveHoldExists    = errors.New("active payment hold already exists")
	ErrPaymentHoldConflict = errors.New("payment hold conflict")
)

// PaymentHoldRepository persists financial safety incidents.
//
// Transactions are caller-owned. This repository does not
// commit, roll back, verify blockchain evidence or authorize
// the release of financial holds.
type PaymentHoldRepository struct {
	payments *PaymentRepository
}

func NewPaymentHoldRepository() *PaymentHoldRepository {
	return &PaymentHoldRepository{
		payments: NewPaymentRepository(),
	}
}

const holdColumnsSQL = `
	id::text,
	payment_id::text,
	status,
	reason_code,
	reason_detail,
	evidence::text,
	created_at,
	resolved_at,
	resolution_note,
	resolution_evidence::text,
	updated_at
`

type holdRow interface {
	Scan(dest ...any) error
}

// scanPaymentHold converts database values to a validated
// domain model. JSONB is read as TEXT and reconstructed
// without losing its object structure.
func scanPaymentHold(row holdRow) (domain.PaymentHold, error) {
	var hold domain.PaymentHold
	var status, reason, evidence string
	var note, resolutionEvidence sql.NullString

	err := row.Scan(
		&hold.ID,
		&hold.PaymentID,
		&status,
		&reason,
		&hold.ReasonDetail,
		&evidence,
		&hold.CreatedAt,
		&hold.ResolvedAt,
		&note,
		&resolutionEvidence,
		&hold.UpdatedAt,
	)

	if err != nil {
		return domain.PaymentHold{}, err
	}

	hold.Status = domain.HoldStatus(status)
	hold.ReasonCode = domain.HoldReason(reason)
	hold.Evidence = json.RawMessage(evidence)

	if note.Valid {
		value := note.String
		hold.ResolutionNote = &value
	}

	if resolutionEvidence.Valid {
		hold.ResolutionEvidence = json.RawMessage(
			resolutionEvidence.String,
		)
	}

	if err := hold.Validate(); err != nil {
		return domain.PaymentHold{},
			fmt.Errorf("invalid persisted hold: %w", err)
	}

	return hold, nil
}

// CreateActiveTx inserts a new ACTIVE financial hold.
//
// The caller supplies an incident UUID and original
// evidence. PostgreSQL generates created_at/updated_at.
//
// All financial writers must lock the parent Payment
// before modifying related records.
func (r *PaymentHoldRepository) CreateActiveTx(
	ctx context.Context,
	tx bun.Tx,
	hold domain.PaymentHold,
) (domain.PaymentHold, error) {
	if tx.Tx == nil {
		return domain.PaymentHold{}, ErrPaymentTxRequired
	}

	if err := hold.Validate(); err != nil {
		return domain.PaymentHold{}, err
	}

	if hold.Status != domain.HoldActive ||
		!hold.CreatedAt.IsZero() ||
		!hold.UpdatedAt.IsZero() {
		return domain.PaymentHold{},
			fmt.Errorf(
				"%w: expected a new ACTIVE incident",
				ErrPaymentHoldConflict,
			)
	}

	// Serialize financial writes for this Payment.
	if _, err := r.payments.LockByIDTx(
		ctx, tx, hold.PaymentID,
	); err != nil {
		return domain.PaymentHold{}, err
	}

	// A second ACTIVE hold must not be silently created.
	// PostgreSQL's partial unique index remains the
	// independent final protection.
	existing, err := r.GetActiveByPaymentIDTx(
		ctx, tx, hold.PaymentID,
	)
	if err != nil {
		return domain.PaymentHold{}, err
	}

	if existing != nil {
		return domain.PaymentHold{}, ErrActiveHoldExists
	}

	_, err = tx.ExecContext(ctx, `
		INSERT INTO public.payment_holds (
			id,
			payment_id,
			status,
			reason_code,
			reason_detail,
			evidence
		)
		VALUES (
			?::uuid,
			?::uuid,
			'ACTIVE',
			?,
			?,
			?::jsonb
		)`,
		hold.ID,
		hold.PaymentID,
		string(hold.ReasonCode),
		hold.ReasonDetail,
		string(hold.Evidence),
	)

	if err != nil {
		var pgErr *pgconn.PgError

		if errors.As(err, &pgErr) &&
			pgErr.Code == "23505" {
			if pgErr.ConstraintName ==
				"ux_payment_holds_one_active" {
				return domain.PaymentHold{}, fmt.Errorf(
					"%w: %w", ErrActiveHoldExists, err,
				)
			}
			return domain.PaymentHold{}, fmt.Errorf(
				"%w: %w", ErrPaymentHoldConflict, err,
			)
		}

		return domain.PaymentHold{},
			fmt.Errorf("insert financial hold: %w", err)
	}

	return r.GetByIDTx(ctx, tx, hold.ID)
}

// GetByIDTx returns one financial incident without
// acquiring an explicit row lock.
func (r *PaymentHoldRepository) GetByIDTx(
	ctx context.Context,
	tx bun.Tx,
	holdID string,
) (domain.PaymentHold, error) {
	return r.getByIDTx(ctx, tx, holdID, false)
}

func (r *PaymentHoldRepository) getByIDTx(
	ctx context.Context,
	tx bun.Tx,
	holdID string,
	lock bool,
) (domain.PaymentHold, error) {
	if tx.Tx == nil {
		return domain.PaymentHold{}, ErrPaymentTxRequired
	}
	if strings.TrimSpace(holdID) == "" {
		return domain.PaymentHold{},
			fmt.Errorf("%w: missing hold ID", ErrPaymentHoldConflict)
	}

	query := `SELECT ` + holdColumnsSQL + `
		FROM public.payment_holds
		WHERE id = ?::uuid`

	if lock {
		query += " FOR UPDATE"
	}

	hold, err := scanPaymentHold(
		tx.QueryRowContext(ctx, query, holdID),
	)

	if errors.Is(err, sql.ErrNoRows) {
		return domain.PaymentHold{}, ErrPaymentHoldNotFound
	}
	if err != nil {
		return domain.PaymentHold{},
			fmt.Errorf("read financial hold: %w", err)
	}

	return hold, nil
}

// GetActiveByPaymentIDTx returns nil when no active
// hold exists. The caller must distinguish "no hold"
// from a database error.
//
// In a financial authorization workflow, acquire the
// parent Payment lock BEFORE calling this method.
func (r *PaymentHoldRepository) GetActiveByPaymentIDTx(
	ctx context.Context,
	tx bun.Tx,
	paymentID string,
) (*domain.PaymentHold, error) {
	if tx.Tx == nil {
		return nil, ErrPaymentTxRequired
	}
	if strings.TrimSpace(paymentID) == "" {
		return nil, ErrInvalidPaymentLookup
	}

	query := `SELECT ` + holdColumnsSQL + `
		FROM public.payment_holds
		WHERE payment_id = ?::uuid
			AND status = 'ACTIVE'`

	hold, err := scanPaymentHold(
		tx.QueryRowContext(ctx, query, paymentID),
	)

	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read active hold: %w", err)
	}

	return &hold, nil
}

// ListByPaymentIDTx returns both ACTIVE and RESOLVED
// incidents, newest first. Historical records remain
// available for financial auditing.
func (r *PaymentHoldRepository) ListByPaymentIDTx(
	ctx context.Context,
	tx bun.Tx,
	paymentID string,
) ([]domain.PaymentHold, error) {
	if tx.Tx == nil {
		return nil, ErrPaymentTxRequired
	}
	if strings.TrimSpace(paymentID) == "" {
		return nil, ErrInvalidPaymentLookup
	}

	query := `SELECT ` + holdColumnsSQL + `
		FROM public.payment_holds
		WHERE payment_id = ?::uuid
		ORDER BY created_at DESC, id DESC`

	rows, err := tx.QueryContext(ctx, query, paymentID)
	if err != nil {
		return nil, fmt.Errorf("list financial holds: %w", err)
	}
	defer rows.Close()

	holds := make([]domain.PaymentHold, 0)

	for rows.Next() {
		hold, err := scanPaymentHold(rows)
		if err != nil {
			return nil, fmt.Errorf("scan hold history: %w", err)
		}
		holds = append(holds, hold)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate hold history: %w", err)
	}

	return holds, nil
}

// ResolveTx performs ACTIVE -> RESOLVED.
//
// "before" is the caller's expected persisted snapshot.
// It is checked against the locked, current database row.
//
// The caller must supply independently verified reasons
// and evidence supporting the resolution. The repository
// only checks structural and transactional correctness.
func (r *PaymentHoldRepository) ResolveTx(
	ctx context.Context,
	tx bun.Tx,
	before domain.PaymentHold,
	note string,
	resolutionEvidence json.RawMessage,
) (domain.PaymentHold, error) {
	if tx.Tx == nil {
		return domain.PaymentHold{}, ErrPaymentTxRequired
	}

	if err := before.Validate(); err != nil {
		return domain.PaymentHold{}, err
	}

	// Lock order: parent Payment, then specific hold.
	if _, err := r.payments.LockByIDTx(
		ctx, tx, before.PaymentID,
	); err != nil {
		return domain.PaymentHold{}, err
	}

	current, err := r.getByIDTx(
		ctx, tx, before.ID, true,
	)
	if err != nil {
		return domain.PaymentHold{}, err
	}

	if !reflect.DeepEqual(current, before) {
		return domain.PaymentHold{}, ErrPaymentHoldConflict
	}

	// The current incident is ACTIVE at this point.
	// Use a timestamp no earlier than its creation.
	resolvedAt := time.Now().UTC()
	if resolvedAt.Before(current.CreatedAt) {
		resolvedAt = current.CreatedAt
	}

	after := current
	after.Status = domain.HoldResolved
	after.ResolvedAt = &resolvedAt
	after.ResolutionNote = &note
	after.ResolutionEvidence = resolutionEvidence

	if err := domain.ValidateHoldTransition(
		current, after,
	); err != nil {
		return domain.PaymentHold{}, err
	}

	// Nil means absent optional resolution evidence.
	// An empty object is different from SQL NULL.
	var evidenceParameter any
	if resolutionEvidence != nil {
		evidenceParameter = string(resolutionEvidence)
	}

	result, err := tx.ExecContext(ctx, `
		UPDATE public.payment_holds
		SET
			status = 'RESOLVED',
			resolved_at = ?,
			resolution_note = ?,
			resolution_evidence = ?::jsonb
		WHERE id = ?::uuid
			AND payment_id = ?::uuid
			AND status = 'ACTIVE'`,
		resolvedAt,
		note,
		evidenceParameter,
		before.ID,
		before.PaymentID,
	)

	if err != nil {
		return domain.PaymentHold{},
			fmt.Errorf("resolve financial hold: %w", err)
	}

	affected, err := result.RowsAffected()
	if err != nil {
		return domain.PaymentHold{},
			fmt.Errorf("read hold update result: %w", err)
	}
	if affected != 1 {
		return domain.PaymentHold{}, ErrPaymentHoldConflict
	}

	updated, err := r.GetByIDTx(ctx, tx, before.ID)
	if err != nil {
		return domain.PaymentHold{}, err
	}

	if updated.Status != domain.HoldResolved ||
		updated.ResolvedAt == nil {
		return domain.PaymentHold{},
			fmt.Errorf(
				"%w: unexpected persisted resolution",
				ErrPaymentHoldConflict,
			)
	}

	return updated, nil
}
