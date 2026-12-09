package command

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"

	"github.com/crede-finance/floor/keeper/internal/chain"
	"github.com/crede-finance/floor/keeper/internal/venue"
	"github.com/crede-finance/floor/keeper/internal/worker"
)

func TestOnlyHedgekeeperRequiresQuoteCSV(t *testing.T) {
	t.Parallel()
	cfg := config{QuoteCSVs: []string{filepath.Join(t.TempDir(), "missing.csv")},
		MarkSource: "static", StaticPrice: "1000000000000000000"}
	for _, role := range []string{"hedgekeeper", "settlekeeper", "relayer"} {
		action, err := roleAction(cfg, role, &chain.Client{}, worker.Requests{}, venue.SimulatedVenue{},
			slog.New(slog.DiscardHandler))
		if role == "hedgekeeper" {
			if err == nil {
				t.Fatal("hedgekeeper accepted a missing quote CSV")
			}
		} else if err != nil || action == nil {
			t.Fatalf("%s depends on the quote CSV: %v", role, err)
		}
	}
}

func TestRPCSecretsAreRedactedFromLogAttributes(t *testing.T) {
	t.Parallel()
	// #nosec G101 -- Synthetic URL used to verify RPC credential redaction.
	endpoint := "wss://user:password@rpc.example.test/private-path?token=private-token"
	var output bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&output, &slog.HandlerOptions{ReplaceAttr: redactRPC(endpoint)}))
	logger.Warn("dial failed",
		"destination", endpoint,
		"error", errors.New("connection failed for "+url.QueryEscape(endpoint)),
		slog.Group("transport", "address", "wss://user:password@rpc.example.test/other?token=another-token"))
	for _, secret := range []string{"password", "private-path", "private-token", "another-token"} {
		if strings.Contains(output.String(), secret) {
			t.Fatalf("log contains unredacted RPC data: %q", secret)
		}
	}
	if strings.Count(output.String(), "[RPC URL]") != 3 {
		t.Fatal("expected all three URL forms to be redacted")
	}
}

func TestKeyFileMustHaveOwnerOnlyPermissions(t *testing.T) {
	path := filepath.Join(t.TempDir(), "anvil.key")
	// Disposable test scalar, never a deployment key.
	key := strings.Repeat("0", 63) + "1\n"
	if err := os.WriteFile(path, []byte(key), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FLOOR_TEST_KEY_FILE", path)
	// #nosec G302 -- Exercise rejection of deliberately loose permissions on a test key.
	if err := os.Chmod(path, 0o640); err != nil {
		t.Fatal(err)
	}
	if _, err := readKey("FLOOR_TEST_KEY_FILE"); err == nil {
		t.Fatal("group-readable key was accepted")
	}
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := readKey("FLOOR_TEST_KEY_FILE"); err != nil {
		t.Fatal(err)
	}
}

func TestHealthzAndMetricsReportRequestFailures(t *testing.T) {
	t.Parallel()
	now := time.Unix(1_700_000_000, 0).UTC()
	market := common.HexToAddress("0x1111111111111111111111111111111111111111")
	health := &keeperHealth{
		startedAt:  now.UnixNano(),
		maxSilence: 2 * time.Minute,
		role:       "hedgekeeper",
		chainID:    31337,
		market:     market.Hex(),
		now:        func() time.Time { return now },
	}
	handler := health.handler()
	request := func(path string) *httptest.ResponseRecorder {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, nil))
		return response
	}

	// Before the first pass: /livez counts from process start, /healthz is unready, and pass/finality gauges are omitted.
	if got := request("/livez").Code; got != http.StatusOK {
		t.Fatalf("startup liveness = %d, want 200", got)
	}
	if got := request("/healthz").Code; got != http.StatusServiceUnavailable {
		t.Fatalf("startup readiness = %d, want 503", got)
	}
	initialMetrics := request("/metrics").Body.String()
	wantInfo := `floor_keeper_info{role="hedgekeeper",chain_id="31337",market="` + market.Hex() + `"} 1`
	if !strings.Contains(initialMetrics, wantInfo) {
		t.Fatalf("initial metrics missing %q:\n%s", wantInfo, initialMetrics)
	}
	for _, absent := range []string{
		"floor_keeper_last_pass_duration_seconds",
		"floor_keeper_finality_lag_seconds",
		"floor_keeper_funding_window_seconds",
		"floor_keeper_finality_sample_timestamp_seconds",
	} {
		if strings.Contains(initialMetrics, absent) {
			t.Fatalf("initial metrics unexpectedly included %q:\n%s", absent, initialMetrics)
		}
	}

	health.record(true, 0, 125*time.Millisecond)
	if got := request("/healthz").Code; got != http.StatusOK {
		t.Fatalf("successful pass yielded readiness %d", got)
	}
	now = now.Add(time.Second)
	health.record(false, 2, 250*time.Millisecond)
	if got := request("/livez").Code; got != http.StatusOK {
		t.Fatalf("failed pass yielded liveness %d, want 200", got)
	}
	if got := request("/healthz").Code; got != http.StatusServiceUnavailable {
		t.Fatalf("two failing settlements yielded readiness %d", got)
	}
	metrics := request("/metrics").Body.String()
	for _, want := range []string{
		"floor_keeper_work_failures_total 2",
		"floor_keeper_work_failures_last_pass 2",
		"floor_keeper_failed_passes_total 1",
		"floor_keeper_last_pass_duration_seconds 0.250000",
	} {
		if !strings.Contains(metrics, want) {
			t.Fatalf("metrics missing %q:\n%s", want, metrics)
		}
	}

	health.recordFinality(12, 120)
	metrics = request("/metrics").Body.String()
	for _, want := range []string{
		"floor_keeper_finality_lag_seconds 12",
		"floor_keeper_funding_window_seconds 120",
		"floor_keeper_finality_sample_timestamp_seconds 1700000001",
	} {
		if !strings.Contains(metrics, want) {
			t.Fatalf("metrics missing finality gauge %q:\n%s", want, metrics)
		}
	}

	health.record(true, 0, 50*time.Millisecond)
	if got := request("/healthz").Code; got != http.StatusOK {
		t.Fatalf("recovered pass yielded readiness %d", got)
	}

	// Advancing past maxSilence drops readiness while keeping liveness up until livenessSilence.
	now = now.Add(3 * time.Minute)
	if got := request("/healthz").Code; got != http.StatusServiceUnavailable {
		t.Fatalf("stale readiness = %d, want 503", got)
	}
	if got := request("/livez").Code; got != http.StatusOK {
		t.Fatalf("liveness within 10m window = %d, want 200", got)
	}

	// Advancing past livenessSilence with no completed pass drops /livez.
	now = now.Add(8 * time.Minute)
	if got := request("/livez").Code; got != http.StatusServiceUnavailable {
		t.Fatalf("stale liveness = %d, want 503", got)
	}
}

func TestConfigValidate(t *testing.T) {
	t.Parallel()
	const (
		validMarket = "0x1111111111111111111111111111111111111111"
		validRelay  = "0x2222222222222222222222222222222222222222"
		zeroAddr    = "0x0000000000000000000000000000000000000000"
	)
	base := func() config {
		return config{
			RPC:          "http://127.0.0.1:8545",
			ChainID:      31337,
			Market:       validMarket,
			StatePath:    "/tmp/floor.bolt",
			PollInterval: time.Second,
			RPCTimeout:   5 * time.Second,
			SignatureTTL: 30 * time.Second,
			Relay:        validRelay,
			MarkInterval: 15 * time.Second,
			Volatility:   0.6,
			QuoteTTL:     15 * time.Second,
		}
	}
	for _, tc := range []struct {
		name    string
		edit    func(*config)
		wantErr bool
	}{
		{"valid anvil 127.0.0.1", func(*config) {}, false},
		{"valid anvil localhost ws", func(c *config) { c.RPC = "ws://localhost:8545" }, false},
		{"valid elysium testnet remote https", func(c *config) {
			c.ChainID = 99801
			c.RPC = "https://rpc.example.test"
		}, false},
		{"non-loopback anvil host", func(c *config) { c.RPC = "http://192.0.2.1:8545" }, true},
		{"non-loopback anvil hostname", func(c *config) { c.RPC = "http://anvil.example.test:8545" }, true},
		{"unsupported chain ID", func(c *config) { c.ChainID = 1 }, true},
		{"bad RPC scheme", func(c *config) { c.RPC = "ftp://127.0.0.1:8545" }, true},
		{"empty RPC hostname", func(c *config) { c.RPC = "http:///rpc" }, true},
		{"missing state_path", func(c *config) { c.StatePath = "" }, true},
		{"missing market", func(c *config) { c.Market = "" }, true},
		{"zero market", func(c *config) { c.Market = zeroAddr }, true},
		{"missing relay", func(c *config) { c.Relay = "" }, true},
		{"zero relay", func(c *config) { c.Relay = zeroAddr }, true},
		{"zero relay target", func(c *config) { c.RelayTargets = []string{zeroAddr} }, true},
		{"invalid relay target", func(c *config) { c.RelayTargets = []string{"not-an-address"} }, true},
		{"non-positive rpc_timeout", func(c *config) { c.RPCTimeout = 0 }, true},
		{"non-positive poll_interval", func(c *config) { c.PollInterval = 0 }, true},
		{"sub-second signature_ttl", func(c *config) { c.SignatureTTL = 500 * time.Millisecond }, true},
		{"sub-second quote_ttl", func(c *config) { c.QuoteTTL = 500 * time.Millisecond }, true},
		{"sub-second mark_interval", func(c *config) { c.MarkInterval = 500 * time.Millisecond }, true},
		{"zero volatility", func(c *config) { c.Volatility = 0 }, true},
		{"negative volatility", func(c *config) { c.Volatility = -0.1 }, true},
		{"NaN volatility", func(c *config) { c.Volatility = math.NaN() }, true},
		{"+Inf volatility", func(c *config) { c.Volatility = math.Inf(1) }, true},
		{"-Inf volatility", func(c *config) { c.Volatility = math.Inf(-1) }, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cfg := base()
			tc.edit(&cfg)
			err := cfg.validate()
			if (err != nil) != tc.wantErr {
				t.Fatalf("validate() error = %v, wantErr = %t", err, tc.wantErr)
			}
		})
	}
}

func TestReadKeyRejectsUnsafeAndMalformedPaths(t *testing.T) {
	// Disposable test scalar, never a deployment key.
	validKey := strings.Repeat("0", 63) + "1\n"
	writeKey := func(t *testing.T, path, content string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("relative path", func(t *testing.T) {
		t.Setenv("FLOOR_TEST_KEY_FILE", "relative.key")
		_, err := readKey("FLOOR_TEST_KEY_FILE")
		if err == nil || !strings.Contains(err.Error(), "must point to an absolute key file") {
			t.Fatalf("readKey relative path = %v", err)
		}
	})

	t.Run("file inside a working tree", func(t *testing.T) {
		repo := filepath.Join(t.TempDir(), "repo")
		if err := os.MkdirAll(filepath.Join(repo, ".git"), 0o700); err != nil {
			t.Fatal(err)
		}
		keyPath := filepath.Join(repo, "sub", "anvil.key")
		writeKey(t, keyPath, validKey)
		t.Setenv("FLOOR_TEST_KEY_FILE", keyPath)
		_, err := readKey("FLOOR_TEST_KEY_FILE")
		if err == nil || !strings.Contains(err.Error(), "must be outside the repository") {
			t.Fatalf("readKey inside working tree = %v", err)
		}
	})

	t.Run("symlink resolving into a working tree", func(t *testing.T) {
		repo := filepath.Join(t.TempDir(), "repo")
		if err := os.MkdirAll(filepath.Join(repo, ".git"), 0o700); err != nil {
			t.Fatal(err)
		}
		target := filepath.Join(repo, "anvil.key")
		writeKey(t, target, validKey)
		link := filepath.Join(t.TempDir(), "link.key")
		if err := os.Symlink(target, link); err != nil {
			t.Fatal(err)
		}
		t.Setenv("FLOOR_TEST_KEY_FILE", link)
		_, err := readKey("FLOOR_TEST_KEY_FILE")
		if err == nil || !strings.Contains(err.Error(), "must be outside the repository") {
			t.Fatalf("readKey symlink into working tree = %v", err)
		}
	})

	t.Run("directory", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "keydir")
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		t.Setenv("FLOOR_TEST_KEY_FILE", dir)
		_, err := readKey("FLOOR_TEST_KEY_FILE")
		if err == nil || !strings.Contains(err.Error(), "must point to a regular key file") {
			t.Fatalf("readKey directory = %v", err)
		}
	})

	t.Run("file over 66 bytes", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "long.key")
		writeKey(t, path, strings.Repeat("0", 66)+"1")
		t.Setenv("FLOOR_TEST_KEY_FILE", path)
		_, err := readKey("FLOOR_TEST_KEY_FILE")
		if err == nil || !strings.Contains(err.Error(), "could not be loaded") {
			t.Fatalf("readKey oversized file = %v", err)
		}
	})

	t.Run("bad hex", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "badhex.key")
		writeKey(t, path, strings.Repeat("z", 64)+"\n")
		t.Setenv("FLOOR_TEST_KEY_FILE", path)
		_, err := readKey("FLOOR_TEST_KEY_FILE")
		if err == nil || !strings.Contains(err.Error(), "could not be loaded") {
			t.Fatalf("readKey bad hex = %v", err)
		}
	})
}

func TestResolvePath(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		dir  string
		path string
		want string
	}{
		{"relative", "/etc/floor", "state/floor.bolt", "/etc/floor/state/floor.bolt"},
		{"absolute", "/etc/floor", "/var/lib/floor.bolt", "/var/lib/floor.bolt"},
		{"empty", "/etc/floor", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := resolvePath(tc.dir, tc.path); got != tc.want {
				t.Fatalf("resolvePath(%q, %q) = %q, want %q", tc.dir, tc.path, got, tc.want)
			}
		})
	}
}

func TestRunRejectsTestnetWithoutAllowTestnet(t *testing.T) {
	t.Parallel()
	err := run(t.Context(), config{ChainID: 99801, AllowTestnet: false}, "hedgekeeper", slog.New(slog.DiscardHandler))
	if err == nil || !strings.Contains(err.Error(), "allow_testnet") {
		t.Fatalf("run() without allow_testnet = %v", err)
	}
}

type stubFinalityReader struct {
	lag, window uint64
	err         error
}

func (s stubFinalityReader) FinalityWindow(context.Context) (uint64, uint64, error) {
	return s.lag, s.window, s.err
}

func TestReportFinality(t *testing.T) {
	t.Parallel()
	readerErr := errors.New("rpc unavailable")
	for _, tc := range []struct {
		name    string
		reader  stubFinalityReader
		wantErr error
		anyErr  bool
	}{
		{"lag below window passes", stubFinalityReader{lag: 30, window: 120}, nil, false},
		{"lag equal to window fails", stubFinalityReader{lag: 120, window: 120}, nil, true},
		{"lag above window fails", stubFinalityReader{lag: 121, window: 120}, nil, true},
		{"reader error propagates", stubFinalityReader{err: readerErr}, readerErr, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := reportFinality(t.Context(), tc.reader, slog.New(slog.DiscardHandler))
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("reportFinality() = %v, want %v", err, tc.wantErr)
				}
				return
			}
			if (err != nil) != tc.anyErr {
				t.Fatalf("reportFinality() = %v, wantErr = %t", err, tc.anyErr)
			}
		})
	}
}
