package persistence

import (
	"errors"
	"fmt"
	"math/big"
	"strings"
)

var ErrInvalidNumeric = errors.New("invalid NUMERIC(78,0) value")

const maxNumericDigits = 78

// formatNumeric78 validates an integer before sending it
// to PostgreSQL NUMERIC(78,0).
//
// No floating-point conversion is performed.
func formatNumeric78(value *big.Int) (string, error) {
	if value == nil {
		return "", fmt.Errorf("%w: nil integer", ErrInvalidNumeric)
	}

	result := value.String()
	digits := strings.TrimPrefix(result, "-")

	if len(digits) > maxNumericDigits {
		return "", fmt.Errorf(
			"%w: value exceeds 78 decimal digits",
			ErrInvalidNumeric,
		)
	}

	return result, nil
}

// parseNumeric78 reads an exact decimal integer.
//
// Repository SELECT statements explicitly cast NUMERIC
// columns to TEXT before scanning them.
func parseNumeric78(value string) (*big.Int, error) {
	if value == "" {
		return nil, fmt.Errorf("%w: empty value", ErrInvalidNumeric)
	}

	// PostgreSQL NUMERIC(78,0)::text should be an
	// integer representation without a decimal point.
	if strings.TrimSpace(value) != value ||
		strings.HasPrefix(value, "+") {
		return nil, fmt.Errorf(
			"%w: noncanonical decimal representation",
			ErrInvalidNumeric,
		)
	}

	negative := strings.HasPrefix(value, "-")
	digits := value

	if negative {
		digits = value[1:]
	}

	if digits == "" || len(digits) > maxNumericDigits {
		return nil, fmt.Errorf(
			"%w: invalid numeric length",
			ErrInvalidNumeric,
		)
	}

	for _, digit := range digits {
		if digit < '0' || digit > '9' {
			return nil, fmt.Errorf(
				"%w: non-integer decimal character",
				ErrInvalidNumeric,
			)
		}
	}

	if len(digits) > 1 && digits[0] == '0' {
		return nil, fmt.Errorf(
			"%w: leading zeros",
			ErrInvalidNumeric,
		)
	}

	if negative && digits == "0" {
		return nil, fmt.Errorf(
			"%w: negative zero",
			ErrInvalidNumeric,
		)
	}

	number, ok := new(big.Int).SetString(value, 10)
	if !ok {
		return nil, fmt.Errorf(
			"%w: cannot parse decimal integer",
			ErrInvalidNumeric,
		)
	}

	return number, nil
}
