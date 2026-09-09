package venue

import (
	"errors"
	"fmt"
	"math/big"
	"reflect"
	"slices"
	"testing"
	"time"
)

// The security rules forbid a sell path.
func TestHedgeVenueHasNoSellMethod(t *testing.T) {
	t.Parallel()
	iface := reflect.TypeFor[HedgeVenue]()
	got := make([]string, 0, iface.NumMethod())
	for method := range iface.Methods() {
		got = append(got, method.Name)
	}
	want := []string{"Buy", "LookupPurchase", "Quote", "Settlement"}
	if !slices.Equal(got, want) {
		t.Fatalf("HedgeVenue methods = %v, want exactly %v", got, want)
	}
}

func TestPurchaseIDIsStableAndScopedToRequest(t *testing.T) {
	t.Parallel()
	derive := func(chain, request int64, market [20]byte) PurchaseID {
		t.Helper()
		id, err := NewPurchaseID(big.NewInt(chain), market, big.NewInt(request))
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	market := [20]byte{1}
	id := derive(99801, 1, market)
	const want = "fa0be7d9b88216c9bbcae150daa5cea45f61698f6e5a3ff43abb0cf8d1f2d344"
	if fmt.Sprintf("%x", id) != want || id != derive(99801, 1, market) {
		t.Fatalf("purchase ID = %x, want stable ID %s", id, want)
	}
	for _, other := range []PurchaseID{
		derive(99801, 2, market),
		derive(31337, 1, market),
		derive(99801, 1, [20]byte{2}),
	} {
		if id == other {
			t.Fatal("distinct requests must have distinct purchase IDs")
		}
	}
}

func TestPurchaseIDRejectsInvalidRequest(t *testing.T) {
	t.Parallel()
	for _, request := range []*big.Int{nil, big.NewInt(0), big.NewInt(-1), new(big.Int).Lsh(big.NewInt(1), 256)} {
		if _, err := NewPurchaseID(big.NewInt(1), [20]byte{1}, request); err == nil {
			t.Errorf("invalid request ID %v accepted", request)
		}
	}
}

func TestSimulatedSettlementRefUsesPurchaseID(t *testing.T) {
	t.Parallel()
	market := [20]byte{1}
	first, err := NewPurchaseID(big.NewInt(99801), market, big.NewInt(1))
	if err != nil {
		t.Fatal(err)
	}
	second, err := NewPurchaseID(big.NewInt(99801), market, big.NewInt(2))
	if err != nil {
		t.Fatal(err)
	}
	firstRef := first.SimulatedSettlementRef()
	if firstRef != fmt.Sprintf("%x", first) {
		t.Fatalf("settlement reference = %q, want the purchase ID in hex", firstRef)
	}
	if firstRef == second.SimulatedSettlementRef() {
		t.Fatal("different purchases must have different simulated settlement references")
	}
}

func TestQuoteCheckPremium(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		ask        *big.Int
		maxPremium int64
		wantErr    bool
	}{
		{"at max", big.NewInt(9), 9, false},
		{"above max", big.NewInt(9), 8, true},
		{"at principal", big.NewInt(10), 10, true},
		{"above principal", big.NewInt(11), 12, true},
		{"free fill", big.NewInt(0), 0, false},
		{"missing ask", nil, 9, true},
		{"negative ask", big.NewInt(-1), 9, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			q := Quote{Premium: tc.ask}
			err := q.CheckPremium(big.NewInt(10), big.NewInt(tc.maxPremium))
			if (err != nil) != tc.wantErr {
				t.Fatalf("CheckPremium() = %v, want error %t", err, tc.wantErr)
			}
		})
	}
}

func TestQuoteExecutionDeadline(t *testing.T) {
	t.Parallel()
	const start int64 = 1_700_000_000
	for _, tc := range []struct {
		name      string
		now       int64
		quote     int64
		cutoff    int64
		want      int64
		wantError bool
	}{
		{"funding cutoff wins", 115, 140, 120, 120, false},
		{"quote expiry wins", 115, 118, 120, 118, false},
		{"slow quote outlives window", 125, 140, 120, 0, true},
		{"order reaches cutoff", 120, 140, 120, 0, true},
		{"quote expired", 119, 118, 120, 0, true},
		{"quote reaches expiry", 118, 118, 120, 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			q := Quote{ValidUntil: time.Unix(start+tc.quote, 0)}
			deadline, err := q.ExecutionDeadline(time.Unix(start+tc.now, 0), time.Unix(start+tc.cutoff, 0))
			if tc.wantError {
				if err == nil || !deadline.IsZero() {
					t.Fatalf("ExecutionDeadline() = %v, %v, want zero deadline and error", deadline, err)
				}
				return
			}
			want := time.Unix(start+tc.want, 0)
			if err != nil || !deadline.Equal(want) {
				t.Fatalf("ExecutionDeadline() = %v, %v, want %v", deadline, err, want)
			}
		})
	}
}

func TestFillCheckCoverage(t *testing.T) {
	t.Parallel()
	spec := PutSpec{
		Underlying: "NVDA",
		Strike:     big.NewInt(90),
		Expiry:     time.Date(2026, time.November, 20, 20, 0, 0, 0, time.UTC),
		Quantity:   big.NewInt(10),
	}
	for _, tc := range []struct {
		name   string
		change func(*Fill)
		valid  bool
	}{
		{"matching", nil, true},
		{"overfill", func(f *Fill) { f.Quantity = big.NewInt(11) }, true},
		{"call with matching terms", func(f *Fill) { f.OptionType = OptionTypeCall }, false},
		{"missing option type", func(f *Fill) { f.OptionType = "" }, false},
		{"unknown option type", func(f *Fill) { f.OptionType = "unknown" }, false},
		{"unknown option type with settlement credit", func(f *Fill) {
			f.OptionType = "unknown"
			f.SettlementCredit = big.NewInt(0)
		}, false},
		{"other underlying", func(f *Fill) { f.Underlying = "TSLA" }, false},
		{"other strike", func(f *Fill) { f.Strike = big.NewInt(91) }, false},
		{"other expiry", func(f *Fill) { f.Expiry = f.Expiry.Add(time.Second) }, false},
		{"partial fill", func(f *Fill) { f.Quantity = big.NewInt(9) }, false},
		{"missing executed strike", func(f *Fill) { f.Strike = nil }, false},
		{"missing executed quantity", func(f *Fill) { f.Quantity = nil }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := Fill{
				OptionType: OptionTypePut,
				Underlying: "NVDA",
				Strike:     big.NewInt(90),
				Expiry:     spec.Expiry,
				Quantity:   big.NewInt(10),
			}
			if tc.change != nil {
				tc.change(&f)
			}
			if err := f.CheckCoverage(spec); (err == nil) != tc.valid {
				t.Fatalf("CheckCoverage() = %v, want valid %t", err, tc.valid)
			}
		})
	}
}

// The keeper branches on these: an unlisted expiry leads to rejectRequest, an unconfigured venue is an operator
// fault. If one ever wrapped or aliased the other, a misconfigured keeper would silently reject every request.
func TestVenueErrorsAreDistinct(t *testing.T) {
	t.Parallel()
	if errors.Is(ErrExpiryNotListed, ErrNotConfigured) || errors.Is(ErrNotConfigured, ErrExpiryNotListed) {
		t.Fatal("ErrExpiryNotListed and ErrNotConfigured must not match each other")
	}
	wrapped := fmt.Errorf("quote NVDA: %w", ErrExpiryNotListed)
	if !errors.Is(wrapped, ErrExpiryNotListed) {
		t.Fatal("a wrapped ErrExpiryNotListed must still be recognisable")
	}
	if errors.Is(wrapped, ErrNotConfigured) {
		t.Fatal("a wrapped ErrExpiryNotListed must not be read as ErrNotConfigured")
	}
}

func TestVenueTagsFitBytes32(t *testing.T) {
	t.Parallel()
	for _, tag := range []string{SimulatedVenueTag, HypercallVenueTag} {
		if len(tag) == 0 || len(tag) > 32 {
			t.Fatalf("venue tag %q must be 1 to 32 bytes to fit the attestation's bytes32", tag)
		}
	}
}
