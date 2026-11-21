package venue

import (
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"math/big"
	"os"
	"slices"
	"time"
)

// QuoteBook holds total premiums for exact simulated put terms.
type QuoteBook map[string]*big.Int

func quoteKey(spec PutSpec) string {
	return fmt.Sprintf("%s/%s/%d/%s", spec.Underlying, spec.Strike, spec.Expiry.Unix(), spec.Quantity)
}

// LoadQuotes reads exact option and quantity matches in integer chain units.
func LoadQuotes(paths []string) (QuoteBook, error) {
	book := make(QuoteBook)
	for _, path := range paths {
		if err := book.load(path); err != nil {
			return nil, fmt.Errorf("load simulated quote CSV: %w", err)
		}
	}
	return book, nil
}

func (book QuoteBook) load(path string) error {
	// #nosec G304 -- The operator supplies the local CSV paths through keeper configuration.
	file, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("open quote file: %w", err)
	}
	defer func() { _ = file.Close() }()
	reader := csv.NewReader(file)
	header, err := reader.Read()
	if err != nil || !slices.Equal(header, []string{"underlying", "strike", "expiry", "quantity", "premium"}) {
		return errors.New("quote CSV requires underlying,strike,expiry,quantity,premium header")
	}
	for row := 2; ; row++ {
		values, err := reader.Read()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("read quote row %d: %w", row, err)
		}
		strike, strikeOK := new(big.Int).SetString(values[1], 10)
		expiry, timeErr := time.Parse(time.RFC3339, values[2])
		quantity, quantityOK := new(big.Int).SetString(values[3], 10)
		premium, premiumOK := new(big.Int).SetString(values[4], 10)
		if !strikeOK || timeErr != nil || !quantityOK || !premiumOK || premium.Sign() < 0 ||
			premium.BitLen() > 256 || strike.BitLen() > 256 || quantity.BitLen() > 256 {
			return fmt.Errorf("invalid quote CSV row %d", row)
		}
		spec := PutSpec{Underlying: values[0], Strike: strike, Expiry: expiry, Quantity: quantity}
		if err := checkPut(spec); err != nil {
			return fmt.Errorf("invalid option in quote CSV row %d: %w", row, err)
		}
		key := quoteKey(spec)
		if prior := book[key]; prior != nil && prior.Cmp(premium) != 0 {
			return fmt.Errorf("conflicting quote CSV row %d", row)
		}
		book[key] = premium
	}
}

func checkPut(spec PutSpec) error {
	hour, minute, second := spec.Expiry.UTC().Clock()
	if hour != 20 || minute != 0 || second != 0 || spec.Expiry.Nanosecond() != 0 {
		return ErrExpiryNotListed
	}
	if spec.Underlying == "" || spec.Strike == nil || spec.Strike.Sign() <= 0 ||
		spec.Quantity == nil || spec.Quantity.Sign() <= 0 {
		return errors.New("invalid simulated put terms")
	}
	return nil
}
