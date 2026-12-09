package command

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ethereum/go-ethereum/common"
)

var endpointPattern = regexp.MustCompile(`(?i)(?:https?|wss?)(?:://|%3a%2f%2f)[^\s"'<>]+`)

func redactRPC(endpoint string) func([]string, slog.Attr) slog.Attr {
	return func(_ []string, attr slog.Attr) slog.Attr {
		var value string
		switch attr.Value.Kind() {
		case slog.KindString:
			value = attr.Value.String()
		case slog.KindAny:
			switch v := attr.Value.Any().(type) {
			case error:
				value = v.Error()
			case fmt.Stringer:
				value = v.String()
			default:
				return attr
			}
		default:
			return attr
		}
		if endpoint != "" {
			for _, form := range []string{endpoint, url.QueryEscape(endpoint), url.PathEscape(endpoint)} {
				value = strings.ReplaceAll(value, form, "[RPC URL]")
			}
		}
		return slog.String(attr.Key, endpointPattern.ReplaceAllString(value, "[RPC URL]"))
	}
}

type finalitySample struct {
	lag       uint64
	window    uint64
	sampledAt int64
}

type healthSnapshot struct {
	passes          uint64
	failed          uint64
	workFailedTotal uint64
	workFailedLast  uint64
	lastPassOK      bool
	lastSuccess     int64
	lastPass        int64
	lastDuration    time.Duration
}

func (s healthSnapshot) ready(now time.Time, maxSilence time.Duration) bool {
	return s.lastPassOK && s.lastSuccess != 0 && now.Sub(time.Unix(0, s.lastSuccess)) <= maxSilence
}

type keeperHealth struct {
	mu    sync.RWMutex
	state healthSnapshot

	startedAt  int64
	maxSilence time.Duration
	role       string
	chainID    uint64
	market     string
	now        func() time.Time

	finality atomic.Pointer[finalitySample]
}

func (h *keeperHealth) clock() time.Time {
	if h.now != nil {
		return h.now()
	}
	return time.Now()
}

func (h *keeperHealth) livenessWindow() time.Duration {
	return max(h.maxSilence, 10*time.Minute)
}

func (h *keeperHealth) snapshot() healthSnapshot {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.state
}

func (h *keeperHealth) record(ok bool, failedWork uint64, duration time.Duration) {
	if h == nil {
		return
	}
	ok = ok && failedWork == 0
	now := h.clock().UnixNano()
	h.mu.Lock()
	h.state.lastPassOK = ok
	h.state.passes++
	h.state.workFailedTotal += failedWork
	h.state.workFailedLast = failedWork
	h.state.lastDuration = duration
	h.state.lastPass = now
	if ok {
		h.state.lastSuccess = now
	} else {
		h.state.failed++
	}
	h.mu.Unlock()
}

func (h *keeperHealth) recordFinality(lag, window uint64) {
	if h == nil {
		return
	}
	h.finality.Store(&finalitySample{
		lag:       lag,
		window:    window,
		sampledAt: h.clock().Unix(),
	})
}

func (h *keeperHealth) ready() bool {
	return h.snapshot().ready(h.clock(), h.maxSilence)
}

func (h *keeperHealth) alive() bool {
	ref := max(h.startedAt, h.snapshot().lastPass)
	return ref != 0 && h.clock().Sub(time.Unix(0, ref)) <= h.livenessWindow()
}

func (h *keeperHealth) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		if !h.ready() {
			http.Error(w, "keeper has no recent successful pass", http.StatusServiceUnavailable)
			return
		}
		_, _ = fmt.Fprintln(w, "ready")
	})
	mux.HandleFunc("GET /livez", func(w http.ResponseWriter, _ *http.Request) {
		if !h.alive() {
			http.Error(w, "keeper has no recent completed pass", http.StatusServiceUnavailable)
			return
		}
		_, _ = fmt.Fprintln(w, "alive")
	})
	mux.HandleFunc("GET /metrics", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; version=0.0.4")
		snap := h.snapshot()
		ready := 0
		if snap.ready(h.clock(), h.maxSilence) {
			ready = 1
		}
		var b strings.Builder
		fmt.Fprintf(&b, "# TYPE floor_keeper_passes_total counter\nfloor_keeper_passes_total %d\n"+
			"# TYPE floor_keeper_failed_passes_total counter\nfloor_keeper_failed_passes_total %d\n"+
			"# TYPE floor_keeper_work_failures_total counter\nfloor_keeper_work_failures_total %d\n"+
			"# TYPE floor_keeper_work_failures_last_pass gauge\nfloor_keeper_work_failures_last_pass %d\n"+
			"# TYPE floor_keeper_ready gauge\nfloor_keeper_ready %d\n",
			snap.passes, snap.failed, snap.workFailedTotal, snap.workFailedLast, ready)
		if snap.lastPass != 0 {
			fmt.Fprintf(&b, "# TYPE floor_keeper_last_pass_duration_seconds gauge\nfloor_keeper_last_pass_duration_seconds %.6f\n",
				snap.lastDuration.Seconds())
		}
		if sample := h.finality.Load(); sample != nil {
			fmt.Fprintf(&b, "# TYPE floor_keeper_finality_lag_seconds gauge\nfloor_keeper_finality_lag_seconds %d\n"+
				"# TYPE floor_keeper_funding_window_seconds gauge\nfloor_keeper_funding_window_seconds %d\n"+
				"# TYPE floor_keeper_finality_sample_timestamp_seconds gauge\nfloor_keeper_finality_sample_timestamp_seconds %d\n",
				sample.lag, sample.window, sample.sampledAt)
		}
		if h.role != "" {
			fmt.Fprintf(&b, "# TYPE floor_keeper_info gauge\nfloor_keeper_info{role=%q,chain_id=\"%d\",market=%q} 1\n",
				h.role, h.chainID, h.market)
		}
		_, _ = fmt.Fprint(w, b.String())
	})
	return mux
}

func startObservability(ctx context.Context, cfg config, role string, market common.Address,
	logger *slog.Logger,
) (*keeperHealth, func(), error) {
	if cfg.Observability == "" {
		return nil, func() {}, nil
	}
	health := &keeperHealth{
		startedAt:  time.Now().UnixNano(),
		maxSilence: max(3*cfg.PollInterval+cfg.RPCTimeout, 2*time.Minute),
		role:       role,
		chainID:    cfg.ChainID,
		market:     market.Hex(),
	}
	var listen net.ListenConfig
	listener, err := listen.Listen(ctx, "tcp", cfg.Observability)
	if err != nil {
		return nil, nil, fmt.Errorf("listen for keeper health and metrics: %w", err)
	}
	server := &http.Server{Handler: health.handler(), ReadHeaderTimeout: 3 * time.Second, WriteTimeout: 5 * time.Second}
	go func() {
		if err := server.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logger.Error("keeper health and metrics listener stopped", "error", err)
		}
	}()
	return health, func() {
		shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		_ = server.Shutdown(shutdownCtx)
	}, nil
}
