package domain

import (
	"errors"
	"math/big"
	"testing"
)

func validEscrowTerms(t *testing.T) (Payment, EscrowTerms) {
	t.Helper()

	payment := validPayment()

	total, err := ExpectedEURCBaseUnits(payment.TotalMinorUnits)
	if err != nil {
		t.Fatal(err)
	}

	allocations, err := CalculateEscrowAllocations(total)
	if err != nil {
		t.Fatal(err)
	}

	terms := EscrowTerms{
		PaymentID: payment.ID,
		EscrowID:  make([]byte, EthereumHashSize),
		ChainID:   BaseSepoliaChainID,

		TokenAddress:          make([]byte, EthereumAddressSize),
		EscrowContractAddress: make([]byte, EthereumAddressSize),
		CustomerWallet:        make([]byte, EthereumAddressSize),
		RestaurantWallet:      make([]byte, EthereumAddressSize),
		CourierWallet:         make([]byte, EthereumAddressSize),
		TreasuryWallet:        make([]byte, EthereumAddressSize),
		GasReserveWallet:      make([]byte, EthereumAddressSize),

		EURCBaseUnits:       total,
		RestaurantBaseUnits: allocations.Restaurant,
		CourierBaseUnits:    allocations.Courier,
		TreasuryBaseUnits:   allocations.Treasury,
		GasReserveBaseUnits: allocations.GasReserve,
	}

	return payment, terms
}

func TestEURCConversionAndAllocations(t *testing.T) {
	total, err := ExpectedEURCBaseUnits(2000)
	if err != nil {
		t.Fatal(err)
	}

	// EUR 20.00 = 20,000,000 EURC base units.
	if total.Cmp(big.NewInt(20_000_000)) != 0 {
		t.Fatalf("unexpected EURC amount: %s", total)
	}

	allocations, err := CalculateEscrowAllocations(total)
	if err != nil {
		t.Fatal(err)
	}

	expected := []*big.Int{
		big.NewInt(15_000_000),
		big.NewInt(2_000_000),
		big.NewInt(2_100_000),
		big.NewInt(900_000),
	}

	actual := []*big.Int{
		allocations.Restaurant,
		allocations.Courier,
		allocations.Treasury,
		allocations.GasReserve,
	}

	for i := range expected {
		if actual[i].Cmp(expected[i]) != 0 {
			t.Fatalf(
				"allocation %d: got %s, expected %s",
				i, actual[i], expected[i],
			)
		}
	}

	// Verify rounding for amounts not divisible by 100.
	small, err := CalculateEscrowAllocations(big.NewInt(101))
	if err != nil {
		t.Fatal(err)
	}

	sum := new(big.Int).Add(small.Restaurant, small.Courier)
	sum.Add(sum, small.Treasury)
	sum.Add(sum, small.GasReserve)

	if sum.Cmp(big.NewInt(101)) != 0 {
		t.Fatal("rounding must preserve the total amount")
	}

	// The calculation must not modify its input.
	if total.Cmp(big.NewInt(20_000_000)) != 0 {
		t.Fatal("allocation calculation modified its input")
	}
}

func TestEscrowTermsValidate(t *testing.T) {
	tests := []struct {
		name   string
		modify func(*Payment, *EscrowTerms)
		valid  bool
	}{
		{
			name:   "valid escrow terms",
			valid:  true,
			modify: func(*Payment, *EscrowTerms) {},
		},
		{
			name: "incorrect chain",
			modify: func(_ *Payment, e *EscrowTerms) {
				e.ChainID = 1
			},
		},
		{
			name: "incorrect wallet length",
			modify: func(_ *Payment, e *EscrowTerms) {
				e.CourierWallet = make([]byte, 19)
			},
		},
		{
			name: "incorrect escrow ID length",
			modify: func(_ *Payment, e *EscrowTerms) {
				e.EscrowID = make([]byte, 16)
			},
		},
		{
			name: "incorrect total amount",
			modify: func(_ *Payment, e *EscrowTerms) {
				e.EURCBaseUnits = big.NewInt(1)
			},
		},
		{
			name: "incorrect treasury allocation",
			modify: func(_ *Payment, e *EscrowTerms) {
				e.TreasuryBaseUnits.Add(
					e.TreasuryBaseUnits, big.NewInt(1),
				)
			},
		},
		{
			name: "terms prepared after funding",
			modify: func(p *Payment, _ *EscrowTerms) {
				p.Status = PaymentFunded
			},
		},
		{
			name: "mismatched Payment identity",
			modify: func(_ *Payment, e *EscrowTerms) {
				e.PaymentID = "another-payment"
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			payment, terms := validEscrowTerms(t)
			tt.modify(&payment, &terms)

			err := terms.Validate(payment)
			if tt.valid {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
			} else if !errors.Is(err, ErrInvalidEscrowTerms) {
				t.Fatalf(
					"got %v, want ErrInvalidEscrowTerms",
					err,
				)
			}
		})
	}
}

func TestEscrowTermsValidateFrozenAcrossPaymentLifecycle(t *testing.T) {
	statuses := []PaymentStatus{
		PaymentFundingPending,
		PaymentFunded,
		PaymentRefundPending,
		PaymentRefunded,
		PaymentSettlementPending,
		PaymentSettled,
	}

	for _, status := range statuses {
		t.Run(string(status), func(t *testing.T) {
			payment, terms := validEscrowTerms(t)
			payment.Status = status

			if err := terms.ValidateFrozen(payment); err != nil {
				t.Fatalf(
					"valid frozen terms rejected for %s: %v",
					status, err,
				)
			}
		})
	}
}

func TestEscrowTermsCreationStillRequiresPendingPayment(t *testing.T) {
	payment, terms := validEscrowTerms(t)
	payment.Status = PaymentFunded

	if !errors.Is(
		terms.Validate(payment),
		ErrInvalidEscrowTerms,
	) {
		t.Fatal("escrow creation after funding was accepted")
	}
}

func TestValidateFrozenRejectsIncorrectAmount(t *testing.T) {
	payment, terms := validEscrowTerms(t)
	payment.Status = PaymentFunded
	terms.EURCBaseUnits = big.NewInt(1)

	if !errors.Is(
		terms.ValidateFrozen(payment),
		ErrInvalidEscrowTerms,
	) {
		t.Fatal("incorrect frozen escrow amount was accepted")
	}
}
