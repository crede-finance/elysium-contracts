// Package pricing implements the simulator's zero-rate Black-Scholes model.
package pricing

import (
	"errors"
	"math"
	"time"
)

// Put returns the ask before spread, in the same price units as spot and strike.
func Put(spot, strike float64, term time.Duration, vol float64) (float64, error) {
	if !(spot > 0 && strike > 0 && vol > 0 && term > 0) ||
		math.IsInf(spot, 0) || math.IsInf(strike, 0) || math.IsInf(vol, 0) {
		return 0, errors.New("put price requires finite positive spot, strike, term and volatility")
	}
	sigma := vol * math.Sqrt(term.Hours()/(365*24))
	d1 := math.Log(spot/strike)/sigma + sigma/2
	d2 := d1 - sigma
	return max(0, strike*normalCDF(-d2)-spot*normalCDF(-d1)), nil
}

func normalCDF(x float64) float64 {
	return math.Erfc(-x/math.Sqrt2) / 2
}
