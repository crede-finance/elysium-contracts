package pricing

import (
	"math"
	"testing"
	"time"
)

// The simulator's zero-rate prices must reproduce the specification's reference surface.
func TestReferencePutPrices(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		vol float64
		bps [3]float64
	}{
		{0.45, [3]float64{11.1, 0.8, 0.0}},
		{0.60, [3]float64{38.4, 7.3, 0.8}},
		{0.80, [3]float64{96.0, 32.2, 8.1}},
	} {
		for i, strike := range []float64{90, 85, 80} {
			got, err := Put(100, strike, 7*24*time.Hour, row.vol)
			if err != nil || math.Abs(got*100-row.bps[i]) > 0.1 {
				t.Errorf("vol %g strike %g: got %g bps (%v), want %g bps", row.vol, strike, got*100, err, row.bps[i])
			}
		}
	}
}
