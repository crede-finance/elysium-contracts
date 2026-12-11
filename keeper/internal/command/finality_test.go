package command

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/rpc"
)

type fakeFinalityClock struct {
	now    time.Time
	onWait func(d time.Duration) bool
}

func newFakeFinalityClock() *fakeFinalityClock {
	// Anchor in the future so context.WithDeadline never fires from wall-clock elapsed time during unit tests.
	return &fakeFinalityClock{now: time.Now().UTC().Add(24 * time.Hour).Truncate(time.Second)}
}

func (c *fakeFinalityClock) Now() time.Time { return c.now }

func (c *fakeFinalityClock) WithTimeout(parent context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	return context.WithDeadline(parent, c.now.Add(d))
}

func (c *fakeFinalityClock) Wait(ctx context.Context, d time.Duration) bool {
	if ctx.Err() != nil {
		return false
	}
	if c.onWait != nil {
		return c.onWait(d)
	}
	c.now = c.now.Add(d)
	return ctx.Err() == nil
}

type recordedCall struct {
	method      string
	ctx         context.Context
	deadline    time.Time
	hasDeadline bool
	nowAtCall   time.Time
}

type headerTick struct {
	finalized    *types.Header
	finalizedErr error
	latest       *types.Header
	latestErr    error
}

type fakeHeaderReader struct {
	chainID     *big.Int
	chainIDErr  error
	ticks       []headerTick
	tickIndex   int
	clock       *fakeFinalityClock
	stepPerCall time.Duration
	calls       []recordedCall
	headerCalls int
}

func (r *fakeHeaderReader) record(ctx context.Context, method string) {
	deadline, ok := ctx.Deadline()
	var nowAtCall time.Time
	if r.clock != nil {
		nowAtCall = r.clock.Now()
	}
	r.calls = append(r.calls, recordedCall{
		method:      method,
		ctx:         ctx,
		deadline:    deadline,
		hasDeadline: ok,
		nowAtCall:   nowAtCall,
	})
	if r.clock != nil && r.stepPerCall != 0 {
		r.clock.now = r.clock.now.Add(r.stepPerCall)
	}
}

func (r *fakeHeaderReader) ChainID(ctx context.Context) (*big.Int, error) {
	r.record(ctx, "chain_id")
	if r.chainIDErr != nil {
		return nil, r.chainIDErr
	}
	return new(big.Int).Set(r.chainID), nil
}

func (r *fakeHeaderReader) HeaderByNumber(ctx context.Context, number *big.Int) (*types.Header, error) {
	r.headerCalls++
	isFinalized := number != nil && number.Cmp(big.NewInt(int64(rpc.FinalizedBlockNumber))) == 0
	if isFinalized {
		r.record(ctx, "finalized")
	} else {
		r.record(ctx, "latest")
	}
	if len(r.ticks) == 0 {
		return nil, errors.New("no fake header ticks configured")
	}
	idx := r.tickIndex
	if idx >= len(r.ticks) {
		idx = len(r.ticks) - 1
	}
	tick := r.ticks[idx]
	if isFinalized {
		if tick.finalizedErr != nil {
			r.tickIndex++
			return nil, tick.finalizedErr
		}
		return tick.finalized, nil
	}
	r.tickIndex++
	if tick.latestErr != nil {
		return nil, tick.latestErr
	}
	return tick.latest, nil
}

func makeHeader(number, timestamp uint64, extra ...byte) *types.Header {
	return &types.Header{
		Number:     new(big.Int).SetUint64(number),
		Time:       timestamp,
		ParentHash: common.Hash{1},
		Extra:      extra,
	}
}

func assertFloatPtr(t *testing.T, name string, got *float64, want float64) {
	t.Helper()
	if got == nil {
		t.Fatalf("%s = nil, want %v", name, want)
	}
	if math.Abs(*got-want) > 1e-9 {
		t.Fatalf("%s = %v, want %v", name, *got, want)
	}
}

func TestFinalitySamplerAbortsOnChainIDMismatch(t *testing.T) {
	t.Parallel()
	clock := newFakeFinalityClock()
	reader := &fakeHeaderReader{chainID: big.NewInt(1), clock: clock}
	csvPath := filepath.Join(t.TempDir(), "nested", "finality.csv")
	opts := finalityOptions{
		ChainID:         99801,
		RPCTimeout:      10 * time.Second,
		Duration:        15 * time.Second,
		Interval:        5 * time.Second,
		PollInterval:    time.Second,
		QuoteTTL:        15 * time.Second,
		SignatureTTL:    30 * time.Second,
		ExecutionBudget: 67 * time.Second,
		MinTerm:         72 * time.Hour,
		CSVPath:         csvPath,
	}
	_, ran, err := sampleFinality(t.Context(), reader, opts, clock, slog.New(slog.DiscardHandler))
	if err == nil || !strings.Contains(err.Error(), "chain ID") {
		t.Fatalf("sampleFinality mismatch err = %v, want chain ID error", err)
	}
	if ran {
		t.Fatal("sampling should not start after chain ID mismatch")
	}
	if reader.headerCalls != 0 {
		t.Fatalf("headerCalls = %d, want 0", reader.headerCalls)
	}
	if _, statErr := os.Stat(csvPath); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("CSV file should not be created on chain ID mismatch: stat err = %v", statErr)
	}
}

func TestFinalitySamplerCountsHeadBehindFinalizedAsAnomaly(t *testing.T) {
	t.Parallel()
	clock := newFakeFinalityClock()
	base := nonnegativeUint64(clock.Now().Unix())
	reader := &fakeHeaderReader{
		chainID: big.NewInt(99801),
		clock:   clock,
		ticks: []headerTick{
			// Healthy tick 0: track block 10 at time base.
			{finalized: makeHeader(8, base-4), latest: makeHeader(10, base)},
			// Anomaly 1: latest block number behind finalized block number (and would falsely resolve #10 if applied).
			{finalized: makeHeader(12, base+5), latest: makeHeader(11, base+5)},
			// Anomaly 2: latest block timestamp behind finalized block timestamp.
			{finalized: makeHeader(12, base+15), latest: makeHeader(13, base+10)},
			// Healthy tick 3 (at base+15): block 10 finally resolves cleanly with TTF = 15s.
			{finalized: makeHeader(10, base), latest: makeHeader(14, base+15)},
		},
	}
	opts := finalityOptions{
		ChainID:         99801,
		RPCTimeout:      10 * time.Second,
		Duration:        20 * time.Second,
		Interval:        5 * time.Second,
		PollInterval:    time.Second,
		QuoteTTL:        15 * time.Second,
		SignatureTTL:    30 * time.Second,
		ExecutionBudget: 67 * time.Second,
		MinTerm:         72 * time.Hour,
	}
	summary, ran, err := sampleFinality(t.Context(), reader, opts, clock, slog.New(slog.DiscardHandler))
	if err != nil || !ran {
		t.Fatalf("sampleFinality = ran=%t err=%v", ran, err)
	}
	if summary.Anomalies != 2 || summary.RPCErrors != 0 {
		t.Fatalf("anomalies=%d rpc_errors=%d, want 2 and 0", summary.Anomalies, summary.RPCErrors)
	}
	if summary.SamplesAttempted != 4 || summary.SamplesSucceeded != 2 {
		t.Fatalf("attempted=%d succeeded=%d, want 4 and 2", summary.SamplesAttempted, summary.SamplesSucceeded)
	}
	if summary.TimestampLagSeconds.Count != 2 || summary.TimestampLagSeconds.Failures != 2 {
		t.Fatalf("lag stats = %+v, want count=2 failures=2", summary.TimestampLagSeconds)
	}
	// Tick 0 lag=4s, tick 3 lag=15s -> p50=4, max=15.
	assertFloatPtr(t, "lag p50", summary.TimestampLagSeconds.P50, 4)
	assertFloatPtr(t, "lag max", summary.TimestampLagSeconds.Max, 15)
	if summary.TimeToFinalitySeconds.Count != 1 {
		t.Fatalf("ttf count = %d, want 1", summary.TimeToFinalitySeconds.Count)
	}
	assertFloatPtr(t, "ttf p50", summary.TimeToFinalitySeconds.P50, 15)
}

func TestFinalitySamplerCountsRPCErrorsWithoutAborting(t *testing.T) {
	t.Parallel()
	clock := newFakeFinalityClock()
	base := nonnegativeUint64(clock.Now().Unix())
	// #nosec G101 -- Synthetic secret URL used to assert redaction in CSV rows.
	secretEndpoint := "https://user:topsecret@rpc.example.test/v2/alchemy-key-999?token=tok123"
	csvPath := filepath.Join(t.TempDir(), "samples.csv")
	reader := &fakeHeaderReader{
		chainID: big.NewInt(99801),
		clock:   clock,
		ticks: []headerTick{
			{finalized: makeHeader(8, base-5), latest: makeHeader(10, base)},
			{finalizedErr: fmt.Errorf("Post %q: i/o timeout", secretEndpoint)},
			{finalized: makeHeader(9, base), latestErr: fmt.Errorf("Post %q: 502 bad gateway", secretEndpoint)},
			{finalized: makeHeader(10, base), latest: makeHeader(15, base+15)},
		},
	}
	opts := finalityOptions{
		ChainID:         99801,
		RPCEndpoint:     secretEndpoint,
		RPCTimeout:      10 * time.Second,
		Duration:        20 * time.Second,
		Interval:        5 * time.Second,
		PollInterval:    time.Second,
		QuoteTTL:        15 * time.Second,
		SignatureTTL:    30 * time.Second,
		ExecutionBudget: 67 * time.Second,
		MinTerm:         72 * time.Hour,
		CSVPath:         csvPath,
	}
	summary, ran, err := sampleFinality(t.Context(), reader, opts, clock, slog.New(slog.DiscardHandler))
	if err != nil || !ran {
		t.Fatalf("sampleFinality = ran=%t err=%v", ran, err)
	}
	if summary.RPCErrors != 2 || summary.Anomalies != 0 {
		t.Fatalf("rpc_errors=%d anomalies=%d, want 2 and 0", summary.RPCErrors, summary.Anomalies)
	}
	if summary.SamplesAttempted != 4 || summary.SamplesSucceeded != 2 {
		t.Fatalf("attempted=%d succeeded=%d, want 4 and 2", summary.SamplesAttempted, summary.SamplesSucceeded)
	}
	for name, metric := range map[string]finalityMetricSummary{
		"lag":       summary.TimestampLagSeconds,
		"ttf":       summary.TimeToFinalitySeconds,
		"staleness": summary.HeadStalenessSeconds,
	} {
		if metric.Failures != 2 {
			t.Fatalf("%s failures = %d, want 2", name, metric.Failures)
		}
	}
	// #nosec G304 -- Test reads its own temporary CSV file.
	rawCSV, err := os.ReadFile(csvPath)
	if err != nil {
		t.Fatal(err)
	}
	csvText := string(rawCSV)
	for _, secret := range []string{"topsecret", "rpc.example.test", "alchemy-key-999", "tok123"} {
		if strings.Contains(csvText, secret) {
			t.Fatalf("CSV leaked secret %q:\n%s", secret, csvText)
		}
	}
	rows, err := csv.NewReader(strings.NewReader(csvText)).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 5 {
		t.Fatalf("CSV row count = %d, want 5 (1 header + 4 samples)", len(rows))
	}
}

func TestFinalitySamplerGivesEveryCallItsOwnTimeout(t *testing.T) {
	t.Parallel()
	clock := newFakeFinalityClock()
	base := nonnegativeUint64(clock.Now().Unix())
	rpcTimeout := 7 * time.Second
	reader := &fakeHeaderReader{
		chainID:     big.NewInt(99801),
		clock:       clock,
		stepPerCall: time.Second,
		ticks: []headerTick{
			{finalized: makeHeader(8, base), latest: makeHeader(10, base+2)},
			{finalized: makeHeader(10, base+2), latest: makeHeader(12, base+8)},
		},
	}
	opts := finalityOptions{
		ChainID:         99801,
		RPCTimeout:      rpcTimeout,
		Duration:        10 * time.Second,
		Interval:        5 * time.Second,
		PollInterval:    time.Second,
		QuoteTTL:        15 * time.Second,
		SignatureTTL:    30 * time.Second,
		ExecutionBudget: 67 * time.Second,
		MinTerm:         72 * time.Hour,
	}
	if _, _, err := sampleFinality(t.Context(), reader, opts, clock, slog.New(slog.DiscardHandler)); err != nil {
		t.Fatalf("sampleFinality: %v", err)
	}
	// Expect 1 chain_id + 2 ticks * (finalized + latest) = 5 calls.
	if len(reader.calls) != 5 {
		t.Fatalf("recorded calls = %d, want 5", len(reader.calls))
	}
	seenCtx := make(map[context.Context]bool, len(reader.calls))
	for i, call := range reader.calls {
		if !call.hasDeadline {
			t.Fatalf("call %d (%s) had no context deadline", i, call.method)
		}
		wantDeadline := call.nowAtCall.Add(rpcTimeout)
		if !call.deadline.Equal(wantDeadline) {
			t.Fatalf("call %d (%s) deadline = %v, want %v", i, call.method, call.deadline, wantDeadline)
		}
		if seenCtx[call.ctx] {
			t.Fatalf("call %d (%s) reused a previous call context", i, call.method)
		}
		seenCtx[call.ctx] = true
		if i > 0 && !call.deadline.After(reader.calls[i-1].deadline) {
			t.Fatalf("call %d (%s) deadline %v did not advance past call %d deadline %v",
				i, call.method, call.deadline, i-1, reader.calls[i-1].deadline)
		}
	}
}

func TestFinalitySamplerTracksBlocksForTimeToFinality(t *testing.T) {
	t.Parallel()
	clock := newFakeFinalityClock()
	base := nonnegativeUint64(clock.Now().Unix())
	reader := &fakeHeaderReader{
		chainID: big.NewInt(99801),
		clock:   clock,
		ticks: []headerTick{
			// t+0s: track #10 (T=base, hash A).
			{finalized: makeHeader(8, base-5), latest: makeHeader(10, base, 0x01)},
			// t+5s: repeated idle head #10 with same hash -> not duplicated.
			{finalized: makeHeader(8, base-5), latest: makeHeader(10, base, 0x01)},
			// t+10s: pre-finality reorg replaces #10 with hash B and T=base+8.
			{finalized: makeHeader(8, base-5), latest: makeHeader(10, base+8, 0x02)},
			// t+15s: track #12 (T=base+17 -> sequencer 2s ahead of host clock, testing signed negative staleness).
			{finalized: makeHeader(9, base-2), latest: makeHeader(12, base+17, 0x03)},
			// t+20s: finalized jumps to #12, finalizing both #10 (TTF = 20-8 = 12s) and #12 (TTF = 20-17 = 3s);
			// also tracks #15 which remains unfinalized at run end.
			{finalized: makeHeader(12, base+17), latest: makeHeader(15, base+20, 0x04)},
			// t+25s: finalized reaches #15 with block time ahead of wall clock -> signed negative TTF test via #16.
			{finalized: makeHeader(12, base+17), latest: makeHeader(16, base+28, 0x05)},
			// t+30s: finalized jumps to #16 (TTF for #15 = 30-20 = 10s, TTF for #16 = 30-28 = 2s); track #20 (stays unfinalized).
			{finalized: makeHeader(16, base+28), latest: makeHeader(20, base+30, 0x06)},
		},
	}
	opts := finalityOptions{
		ChainID:         99801,
		RPCTimeout:      10 * time.Second,
		Duration:        35 * time.Second,
		Interval:        5 * time.Second,
		PollInterval:    time.Second,
		QuoteTTL:        15 * time.Second,
		SignatureTTL:    30 * time.Second,
		ExecutionBudget: 67 * time.Second,
		MinTerm:         72 * time.Hour,
	}
	summary, _, err := sampleFinality(t.Context(), reader, opts, clock, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatalf("sampleFinality: %v", err)
	}
	// Resolved TTFs: #10 -> 12s, #12 -> 3s, #15 -> 10s, #16 -> 2s -> sorted [2, 3, 10, 12].
	if summary.TimeToFinalitySeconds.Count != 4 {
		t.Fatalf("ttf count = %d, want 4", summary.TimeToFinalitySeconds.Count)
	}
	assertFloatPtr(t, "ttf p50", summary.TimeToFinalitySeconds.P50, 3)
	assertFloatPtr(t, "ttf p95", summary.TimeToFinalitySeconds.P95, 12)
	assertFloatPtr(t, "ttf p99", summary.TimeToFinalitySeconds.P99, 12)
	assertFloatPtr(t, "ttf max", summary.TimeToFinalitySeconds.Max, 12)
	if summary.UnfinalizedTrackedBlocks != 1 {
		t.Fatalf("unfinalized tracked blocks = %d, want 1 (#20)", summary.UnfinalizedTrackedBlocks)
	}
	// Head staleness had two ticks where latest.Time > sampleNow: t+15s (-2s) and t+25s (-3s).
	if summary.HeadStalenessSeconds.NegativeCount != 2 {
		t.Fatalf("head staleness negative_count = %d, want 2", summary.HeadStalenessSeconds.NegativeCount)
	}

	// Verify signed negative TTF is preserved and counted in negative_count rather than clamped.
	clock2 := newFakeFinalityClock()
	base2 := nonnegativeUint64(clock2.Now().Unix())
	reader2 := &fakeHeaderReader{
		chainID: big.NewInt(99801),
		clock:   clock2,
		ticks: []headerTick{
			{finalized: makeHeader(1, base2), latest: makeHeader(2, base2+8)},
			{finalized: makeHeader(2, base2+8), latest: makeHeader(3, base2+10)},
		},
	}
	opts2 := opts
	opts2.Duration = 10 * time.Second
	summary2, _, err := sampleFinality(t.Context(), reader2, opts2, clock2, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatalf("signed negative TTF run: %v", err)
	}
	if summary2.TimeToFinalitySeconds.Count != 1 || summary2.TimeToFinalitySeconds.NegativeCount != 1 {
		t.Fatalf("signed negative TTF stats = %+v, want count=1 negative_count=1", summary2.TimeToFinalitySeconds)
	}
	assertFloatPtr(t, "negative ttf max", summary2.TimeToFinalitySeconds.Max, -3)
}

func TestFinalitySamplerRecordsTTFForAlreadyFinalHead(t *testing.T) {
	t.Parallel()
	clock := newFakeFinalityClock()
	base := nonnegativeUint64(clock.Now().Unix())
	reader := &fakeHeaderReader{
		chainID: big.NewInt(99801),
		clock:   clock,
		ticks: []headerTick{
			// t+0s: pre-existing already-final block #10 must not yield a bogus TTF.
			{finalized: makeHeader(10, base-20), latest: makeHeader(10, base-20)},
			// t+5s: repeated already-final block #10 must not yield a TTF.
			{finalized: makeHeader(10, base-20), latest: makeHeader(10, base-20)},
			// t+10s: higher already-final head #11 records TTF = 10 - 8 = 2s.
			{finalized: makeHeader(11, base+8), latest: makeHeader(11, base+8)},
			// t+15s: higher already-final head #12 ahead of host clock records signed TTF = 15 - 16 = -1s.
			{finalized: makeHeader(12, base+16), latest: makeHeader(12, base+16)},
		},
	}
	opts := finalityOptions{
		ChainID:         99801,
		RPCTimeout:      10 * time.Second,
		Duration:        20 * time.Second,
		Interval:        5 * time.Second,
		PollInterval:    time.Second,
		QuoteTTL:        15 * time.Second,
		SignatureTTL:    30 * time.Second,
		ExecutionBudget: 67 * time.Second,
		MinTerm:         72 * time.Hour,
	}
	summary, ran, err := sampleFinality(t.Context(), reader, opts, clock, slog.New(slog.DiscardHandler))
	if err != nil || !ran {
		t.Fatalf("sampleFinality = ran=%t err=%v", ran, err)
	}
	if summary.TimeToFinalitySeconds.Count != 2 || summary.TimeToFinalitySeconds.NegativeCount != 1 {
		t.Fatalf("already-final TTF stats = %+v, want count=2 negative_count=1", summary.TimeToFinalitySeconds)
	}
	assertFloatPtr(t, "already-final ttf p50", summary.TimeToFinalitySeconds.P50, -1)
	assertFloatPtr(t, "already-final ttf max", summary.TimeToFinalitySeconds.Max, 2)
	if summary.UnfinalizedTrackedBlocks != 0 {
		t.Fatalf("unfinalized tracked blocks = %d, want 0", summary.UnfinalizedTrackedBlocks)
	}
}

func TestFinalityPercentiles(t *testing.T) {
	t.Parallel()
	hundred := make([]float64, 100)
	for i := range 100 {
		hundred[i] = float64(100 - i) // unsorted descending
	}
	for _, tc := range []struct {
		name     string
		values   []float64
		failures uint64
		wantNeg  uint64
		wantNil  bool
		p50      float64
		p95      float64
		p99      float64
		max      float64
	}{
		{"empty", nil, 3, 0, true, 0, 0, 0, 0},
		{"single", []float64{42}, 0, 0, false, 42, 42, 42, 42},
		{"four unsorted with negatives", []float64{10, -2.5, -1, 5}, 1, 2, false, -1, 10, 10, 10},
		{"twenty with duplicates", []float64{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 10, 12, 13, 14, 15, 16, 17, 18, 19, 20}, 0, 0, false, 10, 19, 20, 20},
		{"hundred unsorted", hundred, 2, 0, false, 50, 95, 99, 100},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := summarizeMetric(tc.values, tc.failures)
			if got.Count != uint64(len(tc.values)) || got.Failures != tc.failures || got.NegativeCount != tc.wantNeg {
				t.Fatalf("counts = %+v, want count=%d failures=%d negative=%d",
					got, len(tc.values), tc.failures, tc.wantNeg)
			}
			if tc.wantNil {
				if got.P50 != nil || got.P95 != nil || got.P99 != nil || got.Max != nil {
					t.Fatalf("empty metric had non-nil percentiles: %+v", got)
				}
				return
			}
			assertFloatPtr(t, "p50", got.P50, tc.p50)
			assertFloatPtr(t, "p95", got.P95, tc.p95)
			assertFloatPtr(t, "p99", got.P99, tc.p99)
			assertFloatPtr(t, "max", got.Max, tc.max)
		})
	}
}

func TestRecommendedWindow(t *testing.T) {
	t.Parallel()
	// Formula check: max TTF 617s + budget 67s = 684s -> rounded up to minute = 720s.
	if got := recommendTimeoutSeconds(617, 67*time.Second); got != 720 {
		t.Fatalf("recommendTimeoutSeconds(617, 67s) = %d, want 720", got)
	}
	// Minute rounding pushing raw 3541s -> 3600s (valid), raw 3601s -> 3660s (rejected).
	if got := recommendTimeoutSeconds(3474, 67*time.Second); got != 3600 {
		t.Fatalf("recommendTimeoutSeconds(3474, 67s) = %d, want 3600", got)
	}
	if got := recommendTimeoutSeconds(3534, 67*time.Second); got != 3660 {
		t.Fatalf("recommendTimeoutSeconds(3534, 67s) = %d, want 3660", got)
	}

	// Contract bounds check (FloorMarket.sol:424): [30s, 1h] and strictly below minTerm.
	for _, tc := range []struct {
		name    string
		window  time.Duration
		minTerm time.Duration
		wantErr bool
	}{
		{"29s rejected", 29 * time.Second, time.Hour, true},
		{"30s with 1h minTerm accepted", 30 * time.Second, time.Hour, false},
		{"3600s with 72h minTerm accepted", 3600 * time.Second, 72 * time.Hour, false},
		{"3601s rejected", 3601 * time.Second, 72 * time.Hour, true},
		{"3660s pushed past 1h by rounding rejected", 3660 * time.Second, 72 * time.Hour, true},
		{"3600s equal to minTerm rejected", 3600 * time.Second, 3600 * time.Second, true},
		{"1800s equal to minTerm rejected", 1800 * time.Second, 1800 * time.Second, true},
		{"1799s below 1800s minTerm accepted", 1799 * time.Second, 1800 * time.Second, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := validateRecommendedWindow(tc.window, tc.minTerm)
			if (err != nil) != tc.wantErr {
				t.Fatalf("validateRecommendedWindow(%s, %s) = %v, wantErr=%t", tc.window, tc.minTerm, err, tc.wantErr)
			}
		})
	}

	// Zero TTF samples must fail window validation and report nil recommendation.
	clock := newFakeFinalityClock()
	base := nonnegativeUint64(clock.Now().Unix())
	reader := &fakeHeaderReader{
		chainID: big.NewInt(99801),
		clock:   clock,
		ticks: []headerTick{
			{finalized: makeHeader(8, base-5), latest: makeHeader(10, base)},
		},
	}
	opts := finalityOptions{
		ChainID:         99801,
		RPCTimeout:      10 * time.Second,
		Duration:        5 * time.Second,
		Interval:        5 * time.Second,
		PollInterval:    time.Second,
		QuoteTTL:        15 * time.Second,
		SignatureTTL:    30 * time.Second,
		ExecutionBudget: 67 * time.Second,
		MinTerm:         72 * time.Hour,
	}
	summary, ran, err := sampleFinality(t.Context(), reader, opts, clock, slog.New(slog.DiscardHandler))
	if !ran || err == nil {
		t.Fatalf("zero TTF sampleFinality = ran=%t err=%v, want error", ran, err)
	}
	if summary.WindowValid || summary.RecommendedRequestTimeoutSeconds != nil || summary.RecommendedP99TimeoutSeconds != nil {
		t.Fatalf("expected invalid nil recommendation on zero TTF samples: %+v", summary)
	}

	// p99 variant is reported alongside the max-based recommendation.
	ttfVals := make([]float64, 100)
	for i := range 99 {
		ttfVals[i] = 10
	}
	ttfVals[99] = 617
	ttfSummary := summarizeMetric(ttfVals, 0)
	maxRec, p99Rec, winErr := evaluateRecommendations(ttfSummary, 67*time.Second, 72*time.Hour)
	if winErr != nil || maxRec == nil || p99Rec == nil {
		t.Fatalf("evaluateRecommendations = max=%v p99=%v err=%v", maxRec, p99Rec, winErr)
	}
	if *maxRec != 720 || *p99Rec != 120 {
		t.Fatalf("maxRec=%d p99Rec=%d, want 720 and 120", *maxRec, *p99Rec)
	}
}

func TestFinalityRedactionIncludingDialErrors(t *testing.T) {
	t.Parallel()
	// #nosec G101 -- Synthetic URL with credentials, path secret, and query token.
	endpoint := "wss://rpcuser:supersecretpass@provider.example.test/v2/alchemy-secret-key?token=query-secret"
	for _, sample := range []string{
		"Post " + endpoint + ": dial failed",
		"escaped: " + strings.ReplaceAll(endpoint, "://", "%3A%2F%2F"),
		"dial tcp: lookup provider.example.test: no such host",
		"GET /v2/alchemy-secret-key?token=query-secret HTTP/1.1 401",
		"auth failed for rpcuser:supersecretpass",
	} {
		redacted := redactRPCString(endpoint, sample)
		for _, secret := range []string{"supersecretpass", "provider.example.test", "alchemy-secret-key", "query-secret"} {
			if strings.Contains(redacted, secret) {
				t.Fatalf("redactRPCString leaked %q in %q (input %q)", secret, redacted, sample)
			}
		}
	}

	// Context error matching must survive redaction.
	wrappedCancel := redactRPCError(endpoint, fmt.Errorf("dial %s: %w", endpoint, context.Canceled))
	if !errors.Is(wrappedCancel, context.Canceled) {
		t.Fatalf("redacted cancel error lost context.Canceled: %v", wrappedCancel)
	}
	wrappedTimeout := redactRPCError(endpoint, fmt.Errorf("dial %s: %w", endpoint, context.DeadlineExceeded))
	if !errors.Is(wrappedTimeout, context.DeadlineExceeded) {
		t.Fatalf("redacted timeout error lost context.DeadlineExceeded: %v", wrappedTimeout)
	}
	for _, err := range []error{wrappedCancel, wrappedTimeout} {
		for _, secret := range []string{"supersecretpass", "provider.example.test", "alchemy-secret-key", "query-secret"} {
			if strings.Contains(err.Error(), secret) {
				t.Fatalf("redactRPCError leaked %q in %q", secret, err.Error())
			}
		}
	}

	// Reserve and immediately close a loopback TCP port for deterministic connection-refused dial tests.
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	closedAddr := ln.Addr().String()
	if err := ln.Close(); err != nil {
		t.Fatal(err)
	}

	// 1. Real WebSocket dial failure to closed loopback port.
	wsClosed := "ws://user:pass@" + closedAddr + "/v2/secret?token=tok"
	if _, err := dialRPC(t.Context(), wsClosed, 2*time.Second); err == nil {
		t.Fatal("dialRPC succeeded against closed WebSocket port")
	} else {
		var logBuf bytes.Buffer
		logger := slog.New(slog.NewJSONHandler(&logBuf, &slog.HandlerOptions{ReplaceAttr: redactRPC(wsClosed)}))
		logger.Error("dial failed", "error", err)
		for _, text := range []string{err.Error(), logBuf.String()} {
			for _, secret := range []string{"pass", "/v2/secret", "token=tok", "tok"} {
				if strings.Contains(text, secret) {
					t.Fatalf("closed ws dial leaked %q in %q", secret, text)
				}
			}
		}
	}

	// 2. Real invalid wss:// host dial failure.
	// #nosec G101 -- Synthetic URL with credentials used to verify dial error redaction.
	wssInvalid := "wss://user:pass@nonexistent-rpc-host.invalid/v2/secret-key?api_key=mysecret"
	if _, err := dialRPC(t.Context(), wssInvalid, 2*time.Second); err == nil {
		t.Fatal("dialRPC succeeded against invalid wss host")
	} else {
		for _, secret := range []string{"pass", "nonexistent-rpc-host.invalid", "secret-key", "mysecret"} {
			if strings.Contains(err.Error(), secret) {
				t.Fatalf("invalid wss dial leaked %q in %q", secret, err.Error())
			}
		}
	}

	// 3. Real HTTP RPC call failure to closed loopback port (ethclient dials HTTP lazily on first call).
	httpClosed := "http://user:pass@" + closedAddr + "/v2/http-secret?token=httptok"
	client, err := dialRPC(t.Context(), httpClosed, 2*time.Second)
	if err != nil {
		t.Fatalf("dialRPC HTTP setup: %v", err)
	}
	defer client.Close()
	csvPath := filepath.Join(t.TempDir(), "http-closed.csv")
	_, _, callErr := sampleFinality(t.Context(), client, finalityOptions{
		ChainID:         31337,
		RPCEndpoint:     httpClosed,
		RPCTimeout:      time.Second,
		Duration:        time.Second,
		Interval:        time.Second,
		PollInterval:    time.Second,
		QuoteTTL:        15 * time.Second,
		SignatureTTL:    30 * time.Second,
		ExecutionBudget: 67 * time.Second,
		MinTerm:         72 * time.Hour,
		CSVPath:         csvPath,
	}, realFinalityClock{}, slog.New(slog.DiscardHandler))
	if callErr == nil {
		t.Fatal("expected HTTP call error against closed loopback port")
	}
	for _, secret := range []string{"pass", "http-secret", "httptok"} {
		if strings.Contains(callErr.Error(), secret) {
			t.Fatalf("HTTP call error leaked %q in %q", secret, callErr.Error())
		}
	}

	// 4. JSON summary output never contains the RPC endpoint.
	rawJSON, err := json.Marshal(finalitySummary{ChainID: 99801, Completed: true})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rawJSON), "rpc_url") || strings.Contains(string(rawJSON), "endpoint") {
		t.Fatalf("JSON summary unexpectedly contains RPC URL field: %s", rawJSON)
	}
}

func TestMeasureFinalityConfigRequiresNoMarketAndNormalValidationUnchanged(t *testing.T) {
	// 1. Empty config path with env vars succeeds for --measure-finality without market, state_path, or relay.
	t.Setenv("FLOOR_CHAIN_ID", "99801")
	t.Setenv("ELYSIUM_TESTNET_RPC_URL", "https://rpc.example.test/v2/key")
	t.Setenv("FLOOR_RPC_URL", "")
	cfg, err := loadFinalityConfig("")
	if err != nil {
		t.Fatalf("loadFinalityConfig(empty) = %v, want nil", err)
	}
	if cfg.ChainID != 99801 || cfg.RPC != "https://rpc.example.test/v2/key" {
		t.Fatalf("loadFinalityConfig(empty) = %+v", cfg)
	}

	// 2. Minimal YAML with no market, state_path, or simulated_settlement_relay succeeds for --measure-finality.
	minimalPath := filepath.Join(t.TempDir(), "minimal.yaml")
	minimalYAML := "chain_id: 99801\nrpc_url: https://yaml.example.test/v2/key\nrpc_timeout: 8s\n"
	if err := os.WriteFile(minimalPath, []byte(minimalYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Unsetenv("FLOOR_RPC_URL"); err != nil {
		t.Fatal(err)
	}
	cfg, err = loadFinalityConfig(minimalPath)
	if err != nil {
		t.Fatalf("loadFinalityConfig(minimal YAML) = %v, want nil", err)
	}
	if cfg.RPC != "https://yaml.example.test/v2/key" || cfg.RPCTimeout != 8*time.Second {
		t.Fatalf("loadFinalityConfig(minimal YAML) = %+v", cfg)
	}

	// 3. loadFinalityConfig still enforces endpoint scheme, loopback-only 31337, supported chain IDs, and positive durations.
	for _, tc := range []struct {
		name string
		edit func(*config)
	}{
		{"bad scheme", func(c *config) { c.RPC = "ftp://rpc.example.test" }},
		{"non-loopback anvil", func(c *config) { c.ChainID = 31337; c.RPC = "http://192.0.2.1:8545" }},
		{"unsupported chain ID", func(c *config) { c.ChainID = 1; c.RPC = "https://rpc.example.test" }},
		{"non-positive rpc_timeout", func(c *config) { c.RPCTimeout = 0 }},
		{"non-positive poll_interval", func(c *config) { c.PollInterval = 0 }},
		{"sub-second signature_ttl", func(c *config) { c.SignatureTTL = 500 * time.Millisecond }},
		{"sub-second quote_ttl", func(c *config) { c.QuoteTTL = 500 * time.Millisecond }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := defaultConfig()
			c.ChainID = 99801
			c.RPC = "https://rpc.example.test"
			tc.edit(&c)
			if err := c.validateFinality(); err == nil {
				t.Fatalf("validateFinality() accepted invalid case %q", tc.name)
			}
		})
	}

	// 4. Normal loadConfig / validate() still rejects missing market, state_path, or simulated_settlement_relay.
	if _, err := loadConfig(minimalPath); err == nil {
		t.Fatal("normal loadConfig accepted minimal YAML without market, state_path, and relay")
	}
	for _, tc := range []struct {
		name string
		edit func(*config)
	}{
		{"missing market", func(c *config) { c.Market = "" }},
		{"missing state_path", func(c *config) { c.StatePath = "" }},
		{"missing relay", func(c *config) { c.Relay = "" }},
	} {
		t.Run("normal "+tc.name, func(t *testing.T) {
			c := defaultConfig()
			c.ChainID = 99801
			c.RPC = "https://rpc.example.test"
			c.Market = "0x1111111111111111111111111111111111111111"
			c.Relay = "0x2222222222222222222222222222222222222222"
			c.StatePath = "/tmp/floor.bolt"
			tc.edit(&c)
			if err := c.validate(); err == nil {
				t.Fatalf("normal validate() accepted %s", tc.name)
			}
		})
	}
}

func TestFinalitySamplerDropsTrackedBlocksAcrossGaps(t *testing.T) {
	t.Parallel()
	clock := newFakeFinalityClock()
	base := nonnegativeUint64(clock.Now().Unix())
	waitStep := 0
	clock.onWait = func(d time.Duration) bool {
		waitStep++
		if waitStep == 2 {
			// Simulate laptop sleep / outage > 3*interval (interval=5s -> jump 30s).
			clock.now = clock.now.Add(30 * time.Second)
			return true
		}
		clock.now = clock.now.Add(d)
		return true
	}
	reader := &fakeHeaderReader{
		chainID: big.NewInt(99801),
		clock:   clock,
		ticks: []headerTick{
			// t+0s: track #10.
			{finalized: makeHeader(8, base-4), latest: makeHeader(10, base)},
			// t+5s: track #12.
			{finalized: makeHeader(9, base), latest: makeHeader(12, base+5)},
			// t+35s (30s gap > 15s = 3*5s): #10 and #12 must be dropped before resolving finalized #15; track #20.
			{finalized: makeHeader(15, base+20), latest: makeHeader(20, base+35)},
			// t+40s: #20 finalizes cleanly with TTF = 5s.
			{finalized: makeHeader(20, base+35), latest: makeHeader(22, base+40)},
		},
	}
	opts := finalityOptions{
		ChainID:         99801,
		RPCTimeout:      10 * time.Second,
		Duration:        45 * time.Second,
		Interval:        5 * time.Second,
		PollInterval:    time.Second,
		QuoteTTL:        15 * time.Second,
		SignatureTTL:    30 * time.Second,
		ExecutionBudget: 67 * time.Second,
		MinTerm:         72 * time.Hour,
	}
	summary, ran, err := sampleFinality(t.Context(), reader, opts, clock, slog.New(slog.DiscardHandler))
	if err != nil || !ran {
		t.Fatalf("sampleFinality = ran=%t err=%v", ran, err)
	}
	if summary.Gaps != 1 || summary.DroppedTrackedBlocks != 2 {
		t.Fatalf("gaps=%d dropped=%d, want 1 and 2", summary.Gaps, summary.DroppedTrackedBlocks)
	}
	// Only post-gap block #20 produced a TTF sample (5s), never an inflated 35s TTF from #10.
	if summary.TimeToFinalitySeconds.Count != 1 {
		t.Fatalf("ttf count = %d, want 1", summary.TimeToFinalitySeconds.Count)
	}
	assertFloatPtr(t, "ttf max", summary.TimeToFinalitySeconds.Max, 5)
}

func TestMeasureFinalityPrintsPartialSummaryOnCancel(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	clock := newFakeFinalityClock()
	base := nonnegativeUint64(clock.Now().Unix())
	waits := 0
	clock.onWait = func(d time.Duration) bool {
		waits++
		if waits == 2 {
			cancel()
			return false
		}
		clock.now = clock.now.Add(d)
		return true
	}
	reader := &fakeHeaderReader{
		chainID: big.NewInt(99801),
		clock:   clock,
		ticks: []headerTick{
			{finalized: makeHeader(8, base-4), latest: makeHeader(10, base)},
			{finalized: makeHeader(10, base), latest: makeHeader(12, base+5)},
		},
	}
	opts := finalityOptions{
		ChainID:         99801,
		RPCTimeout:      10 * time.Second,
		Duration:        time.Hour,
		Interval:        5 * time.Second,
		PollInterval:    time.Second,
		QuoteTTL:        15 * time.Second,
		SignatureTTL:    30 * time.Second,
		ExecutionBudget: 67 * time.Second,
		MinTerm:         72 * time.Hour,
	}
	summary, ran, err := sampleFinality(ctx, reader, opts, clock, slog.New(slog.DiscardHandler))
	if !ran {
		t.Fatal("expected partial run to report ran=true")
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled run err = %v, want context.Canceled", err)
	}
	if summary.Completed {
		t.Fatal("partial summary reported completed=true")
	}
	if summary.SamplesAttempted != 2 || summary.SamplesSucceeded != 2 {
		t.Fatalf("partial counts = attempted:%d succeeded:%d, want 2 and 2",
			summary.SamplesAttempted, summary.SamplesSucceeded)
	}
	var out bytes.Buffer
	if writeErr := writeFinalitySummary(&out, summary); writeErr != nil {
		t.Fatalf("writeFinalitySummary: %v", writeErr)
	}
	var decoded finalitySummary
	if decErr := json.Unmarshal(out.Bytes(), &decoded); decErr != nil {
		t.Fatalf("decode printed partial JSON: %v\n%s", decErr, out.String())
	}
	if decoded.Completed || decoded.SamplesSucceeded != 2 {
		t.Fatalf("decoded partial summary = %+v", decoded)
	}
}

func TestParseMeasureFinalityArgs(t *testing.T) {
	t.Parallel()
	got, err := parseMeasureFinalityArgs([]string{"--duration", "1h", "--interval", "5s", "--csv", "out.csv", "--min-term", "48h"})
	if err != nil {
		t.Fatalf("valid flags failed: %v", err)
	}
	if got.duration != time.Hour || got.interval != 5*time.Second || got.csvPath != "out.csv" || got.minTerm != 48*time.Hour {
		t.Fatalf("parsed flags = %+v", got)
	}
	for _, tc := range []struct {
		name string
		args []string
	}{
		{"missing duration", nil},
		{"non-positive duration", []string{"--duration", "0s"}},
		{"interval exceeds duration", []string{"--duration", "4s", "--interval", "5s"}},
		{"non-positive interval", []string{"--duration", "1m", "--interval", "0s"}},
		{"non-positive min-term", []string{"--duration", "1m", "--min-term", "0s"}},
		{"unexpected positional arg", []string{"--duration", "1m", "extra"}},
		{"unknown flag", []string{"--duration", "1m", "--bogus"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if _, err := parseMeasureFinalityArgs(tc.args); err == nil {
				t.Fatalf("parseMeasureFinalityArgs(%v) succeeded, want error", tc.args)
			}
		})
	}
}
