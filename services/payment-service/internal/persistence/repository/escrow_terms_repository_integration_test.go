//go:build integration

package repository_test

import (
	"bytes"
	"context"
	"errors"
	"testing"
	"time"

	"github.com/dyssos29/food-delivery-platform/services/payment-service/internal/domain"
	"github.com/dyssos29/food-delivery-platform/services/payment-service/internal/persistence/internal/testsupport"
	"github.com/dyssos29/food-delivery-platform/services/payment-service/internal/persistence/repository"
)

// This test reuses the guarded database fixture helpers
// established in Stage 4.2.
func TestEscrowTermsRepositoryIntegration(t *testing.T) {
	db := testsupport.OpenPaymentRepositoryTestDB(t)
	payments := repository.NewPaymentRepository()
	escrows := repository.NewEscrowTermsRepository()

	ctx, cancel := context.WithTimeout(
		context.Background(),
		30*time.Second,
	)
	defer cancel()

	paymentID, orderID := testsupport.NewRepositoryTestIDs(t, db)

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()

	if err := testsupport.InsertRepositoryTestPayment(
		ctx, tx, paymentID, orderID,
	); err != nil {
		t.Fatal(err)
	}

	payment, err := payments.LockByIDTx(ctx, tx, paymentID)
	if err != nil {
		t.Fatal(err)
	}

	total, err := domain.ExpectedEURCBaseUnits(
		payment.TotalMinorUnits,
	)
	if err != nil {
		t.Fatal(err)
	}

	allocation, err := domain.CalculateEscrowAllocations(total)
	if err != nil {
		t.Fatal(err)
	}

	terms := domain.EscrowTerms{
		PaymentID: paymentID,
		EscrowID: bytes.Repeat(
			[]byte{0xab}, domain.EthereumHashSize,
		),
		ChainID: domain.BaseSepoliaChainID,

		TokenAddress:          bytes.Repeat([]byte{0x11}, 20),
		EscrowContractAddress: bytes.Repeat([]byte{0x22}, 20),
		CustomerWallet:        bytes.Repeat([]byte{0x33}, 20),
		RestaurantWallet:      bytes.Repeat([]byte{0x44}, 20),
		CourierWallet:         bytes.Repeat([]byte{0x55}, 20),
		TreasuryWallet:        bytes.Repeat([]byte{0x66}, 20),
		GasReserveWallet:      bytes.Repeat([]byte{0x77}, 20),

		EURCBaseUnits:       total,
		RestaurantBaseUnits: allocation.Restaurant,
		CourierBaseUnits:    allocation.Courier,
		TreasuryBaseUnits:   allocation.Treasury,
		GasReserveBaseUnits: allocation.GasReserve,
	}

	if err := terms.Validate(payment); err != nil {
		t.Fatal(err)
	}

	stored, err := escrows.InsertTx(ctx, tx, terms)
	if err != nil {
		t.Fatalf("insert frozen escrow terms: %v", err)
	}

	if !repository.EscrowTermsEquivalent(terms, stored) {
		t.Fatal("stored escrow configuration differs from input")
	}

	if stored.TermsFrozenAt.IsZero() {
		t.Fatal("database did not generate terms_frozen_at")
	}

	retrieved, err := escrows.GetByPaymentIDTx(
		ctx, tx, paymentID,
	)
	if err != nil {
		t.Fatal(err)
	}

	if !repository.EscrowTermsEquivalent(stored, retrieved) {
		t.Fatal("escrow terms changed during database round trip")
	}

	if err := retrieved.Validate(payment); err != nil {
		t.Fatalf("retrieved terms are invalid: %v", err)
	}

	// PostgreSQL rejects duplicate immutable terms.
	if _, err := tx.ExecContext(
		ctx, "SAVEPOINT escrow_duplicate_test",
	); err != nil {
		t.Fatal(err)
	}

	_, err = escrows.InsertTx(ctx, tx, terms)
	if !errors.Is(err, repository.ErrEscrowTermsExist) {
		t.Fatalf("expected duplicate constraint error: %v", err)
	}

	if _, err := tx.ExecContext(
		ctx, "ROLLBACK TO SAVEPOINT escrow_duplicate_test",
	); err != nil {
		t.Fatal(err)
	}

	// Even a direct UPDATE must fail because PostgreSQL
	// protects the frozen escrow configuration.
	if _, err := tx.ExecContext(
		ctx, "SAVEPOINT escrow_immutability_test",
	); err != nil {
		t.Fatal(err)
	}

	_, err = tx.ExecContext(ctx, `
		UPDATE public.payment_escrow_terms
		SET customer_wallet = ?
		WHERE payment_id = ?::uuid`,
		bytes.Repeat([]byte{0xee}, 20),
		paymentID,
	)
	if err == nil {
		t.Fatal("database allowed immutable escrow mutation")
	}

	if _, err := tx.ExecContext(
		ctx, "ROLLBACK TO SAVEPOINT escrow_immutability_test",
	); err != nil {
		t.Fatal(err)
	}

	// Check the original wallet is preserved.
	retrieved, err = escrows.GetByPaymentIDTx(
		ctx, tx, paymentID,
	)
	if err != nil {
		t.Fatal(err)
	}

	if !bytes.Equal(
		retrieved.CustomerWallet,
		terms.CustomerWallet,
	) {
		t.Fatal("original funding/refund wallet changed")
	}

	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}

	var remaining int
	if err := db.QueryRowContext(ctx, `
		SELECT COUNT(*)
		FROM public.payment_escrow_terms
		WHERE payment_id = ?::uuid`,
		paymentID,
	).Scan(&remaining); err != nil {
		t.Fatal(err)
	}

	if remaining != 0 {
		t.Fatal("escrow test record survived rollback")
	}
}
