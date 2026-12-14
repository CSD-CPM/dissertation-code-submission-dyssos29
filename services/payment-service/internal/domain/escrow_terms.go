package domain

import (
	"errors"
	"fmt"
	"math/big"
	"strings"
	"time"
)

const (
	BaseSepoliaChainID  int64 = 84532
	EURCUnitsPerCent    int64 = 10000
	EthereumAddressSize       = 20
	EthereumHashSize          = 32
)

var ErrInvalidEscrowTerms = errors.New("invalid escrow terms")

// EscrowTerms represents the frozen, per-Payment configuration.
//
// PostgreSQL prevents UPDATE and DELETE after insertion.
// Callers must also avoid mutating these values in application code.
type EscrowTerms struct {
	PaymentID string

	EscrowID []byte
	ChainID  int64

	TokenAddress          []byte
	EscrowContractAddress []byte
	CustomerWallet        []byte
	RestaurantWallet      []byte
	CourierWallet         []byte
	TreasuryWallet        []byte
	GasReserveWallet      []byte

	EURCBaseUnits       *big.Int
	RestaurantBaseUnits *big.Int
	CourierBaseUnits    *big.Int
	TreasuryBaseUnits   *big.Int
	GasReserveBaseUnits *big.Int

	TermsFrozenAt time.Time
}

// ExpectedEURCBaseUnits converts EUR cents into exact
// EURC base units (EURC has six decimal places).
func ExpectedEURCBaseUnits(totalMinorUnits int64) (*big.Int, error) {
	if totalMinorUnits <= 0 {
		return nil, fmt.Errorf(
			"%w: Payment amount must be positive",
			ErrInvalidEscrowTerms,
		)
	}

	return new(big.Int).Mul(
		big.NewInt(totalMinorUnits),
		big.NewInt(EURCUnitsPerCent),
	), nil
}

// EscrowAllocations calculates the frozen payout policy
// using integer arithmetic and PostgreSQL-equivalent floors.
type EscrowAllocations struct {
	Restaurant *big.Int
	Courier    *big.Int
	Treasury   *big.Int
	GasReserve *big.Int
}

func CalculateEscrowAllocations(total *big.Int) (EscrowAllocations, error) {
	if total == nil || total.Sign() <= 0 {
		return EscrowAllocations{}, fmt.Errorf(
			"%w: escrow amount must be positive",
			ErrInvalidEscrowTerms,
		)
	}

	restaurant := new(big.Int).Div(
		new(big.Int).Mul(total, big.NewInt(75)),
		big.NewInt(100),
	)

	courier := new(big.Int).Div(
		new(big.Int).Mul(total, big.NewInt(10)),
		big.NewInt(100),
	)

	remainder := new(big.Int).Sub(total, restaurant)
	remainder.Sub(remainder, courier)

	treasury := new(big.Int).Div(
		new(big.Int).Mul(remainder, big.NewInt(70)),
		big.NewInt(100),
	)

	gasReserve := new(big.Int).Sub(remainder, treasury)

	return EscrowAllocations{
		Restaurant: restaurant,
		Courier:    courier,
		Treasury:   treasury,
		GasReserve: gasReserve,
	}, nil
}

// Validate checks the database-level structural and
// allocation invariants, plus the associated Payment
// amount and funding-pending prerequisites.
func (e EscrowTerms) Validate(payment Payment) error {
	if payment.Status != PaymentFundingPending {
		return fmt.Errorf(
			"%w: escrow creation requires a funding-pending Payment",
			ErrInvalidEscrowTerms,
		)
	}

	return e.ValidateFrozen(payment)
}

// ValidateFrozen checks an existing immutable escrow
// configuration against its associated Payment.
//
// Unlike creation-time validation, the Payment may
// already be FUNDED, REFUND_PENDING, REFUNDED,
// SETTLEMENT_PENDING or SETTLED.
func (e EscrowTerms) ValidateFrozen(payment Payment) error {
	if strings.TrimSpace(e.PaymentID) == "" ||
		e.PaymentID != payment.ID {
		return fmt.Errorf(
			"%w: Payment identity mismatch",
			ErrInvalidEscrowTerms,
		)
	}

	if e.ChainID != BaseSepoliaChainID {
		return fmt.Errorf(
			"%w: expected Base Sepolia chain ID",
			ErrInvalidEscrowTerms,
		)
	}

	if len(e.EscrowID) != EthereumHashSize {
		return fmt.Errorf(
			"%w: escrow ID must be 32 bytes",
			ErrInvalidEscrowTerms,
		)
	}

	addresses := map[string][]byte{
		"token":           e.TokenAddress,
		"escrow contract": e.EscrowContractAddress,
		"customer":        e.CustomerWallet,
		"restaurant":      e.RestaurantWallet,
		"courier":         e.CourierWallet,
		"treasury":        e.TreasuryWallet,
		"gas reserve":     e.GasReserveWallet,
	}

	for name, address := range addresses {
		if len(address) != EthereumAddressSize {
			return fmt.Errorf(
				"%w: %s address must be 20 bytes",
				ErrInvalidEscrowTerms,
				name,
			)
		}
	}

	if payment.Currency != "EUR" ||
		payment.TotalMinorUnits <= 0 {
		return fmt.Errorf(
			"%w: escrow requires a positive EUR Payment",
			ErrInvalidEscrowTerms,
		)
	}

	expectedTotal, err := ExpectedEURCBaseUnits(payment.TotalMinorUnits)
	if err != nil {
		return err
	}

	if e.EURCBaseUnits == nil ||
		e.EURCBaseUnits.Cmp(expectedTotal) != 0 {
		return fmt.Errorf(
			"%w: EURC amount differs from Payment amount",
			ErrInvalidEscrowTerms,
		)
	}

	expected, err := CalculateEscrowAllocations(e.EURCBaseUnits)
	if err != nil {
		return err
	}

	actual := []*big.Int{
		e.RestaurantBaseUnits,
		e.CourierBaseUnits,
		e.TreasuryBaseUnits,
		e.GasReserveBaseUnits,
	}

	required := []*big.Int{
		expected.Restaurant,
		expected.Courier,
		expected.Treasury,
		expected.GasReserve,
	}

	for i := range actual {
		if actual[i] == nil ||
			actual[i].Sign() < 0 ||
			actual[i].Cmp(required[i]) != 0 {
			return fmt.Errorf(
				"%w: allocation does not match payout policy",
				ErrInvalidEscrowTerms,
			)
		}
	}

	return nil
}
