package persistence

import (
	"errors"
	"math/big"
	"strings"
	"testing"
)

func TestNumeric78RoundTrip(t *testing.T) {
	values := []string{
		"0",
		"1",
		"20000000",
		"9223372036854775808",
		strings.Repeat("9", 78),
	}

	for _, input := range values {
		t.Run(input[:min(len(input), 20)], func(t *testing.T) {
			number, err := parseNumeric78(input)
			if err != nil {
				t.Fatal(err)
			}

			formatted, err := formatNumeric78(number)
			if err != nil {
				t.Fatal(err)
			}

			if formatted != input {
				t.Fatalf("got %q, want %q", formatted, input)
			}
		})
	}
}

func TestNumeric78RejectsInvalidValues(t *testing.T) {
	for _, value := range []string{
		"",
		"1.5",
		"1e10",
		"+1",
		" 123",
		"0123",
		"--1",
		"-0",
		strings.Repeat("9", 79),
	} {
		if _, err := parseNumeric78(value); !errors.Is(
			err, ErrInvalidNumeric,
		) {
			t.Fatalf("expected rejection for %q: %v", value, err)
		}
	}

	if _, err := formatNumeric78(nil); !errors.Is(
		err, ErrInvalidNumeric,
	) {
		t.Fatalf("expected nil rejection: %v", err)
	}

	tooLarge := new(big.Int)
	tooLarge.SetString(strings.Repeat("9", 79), 10)

	if _, err := formatNumeric78(tooLarge); !errors.Is(
		err, ErrInvalidNumeric,
	) {
		t.Fatalf("expected overflow rejection: %v", err)
	}
}
