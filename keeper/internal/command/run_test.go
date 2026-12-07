package command

import (
	"bytes"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/crede-finance/elysium-contracts/keeper/internal/chain"
	"github.com/crede-finance/elysium-contracts/keeper/internal/venue"
	"github.com/crede-finance/elysium-contracts/keeper/internal/worker"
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
	health := &keeperHealth{maxSilence: time.Minute}
	handler := health.handler()
	request := func(path string) *httptest.ResponseRecorder {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, path, nil))
		return response
	}
	health.record(true, 0)
	if got := request("/healthz").Code; got != http.StatusOK {
		t.Fatalf("successful pass yielded readiness %d", got)
	}
	health.record(false, 2)
	if got := request("/healthz").Code; got != http.StatusServiceUnavailable {
		t.Fatalf("two failing settlements yielded readiness %d", got)
	}
	metrics := request("/metrics").Body.String()
	for _, want := range []string{"floor_keeper_work_failures_total 2", "floor_keeper_work_failures_last_pass 2", "floor_keeper_failed_passes_total 1"} {
		if !strings.Contains(metrics, want) {
			t.Fatalf("metrics missing %q", want)
		}
	}
	health.record(true, 0)
	if got := request("/healthz").Code; got != http.StatusOK {
		t.Fatalf("recovered pass yielded readiness %d", got)
	}
}
