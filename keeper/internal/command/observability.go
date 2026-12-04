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
	"sync/atomic"
	"time"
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

type keeperHealth struct {
	passes, failed                  atomic.Uint64
	workFailedTotal, workFailedLast atomic.Uint64
	lastPassOK                      atomic.Bool
	lastSuccess                     atomic.Int64
	maxSilence                      time.Duration
}

func (h *keeperHealth) record(ok bool, failedWork uint64) {
	if h == nil {
		return
	}
	ok = ok && failedWork == 0
	h.lastPassOK.Store(ok)
	h.passes.Add(1)
	h.workFailedTotal.Add(failedWork)
	h.workFailedLast.Store(failedWork)
	if ok {
		h.lastSuccess.Store(time.Now().UnixNano())
	} else {
		h.failed.Add(1)
	}
}

func (h *keeperHealth) ready() bool {
	last := h.lastSuccess.Load()
	return h.lastPassOK.Load() && last != 0 && time.Since(time.Unix(0, last)) <= h.maxSilence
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
	mux.HandleFunc("GET /metrics", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; version=0.0.4")
		ready := 0
		if h.ready() {
			ready = 1
		}
		_, _ = fmt.Fprintf(w, "# TYPE floor_keeper_passes_total counter\nfloor_keeper_passes_total %d\n"+
			"# TYPE floor_keeper_failed_passes_total counter\nfloor_keeper_failed_passes_total %d\n"+
			"# TYPE floor_keeper_work_failures_total counter\nfloor_keeper_work_failures_total %d\n"+
			"# TYPE floor_keeper_work_failures_last_pass gauge\nfloor_keeper_work_failures_last_pass %d\n"+
			"# TYPE floor_keeper_ready gauge\nfloor_keeper_ready %d\n", h.passes.Load(), h.failed.Load(),
			h.workFailedTotal.Load(), h.workFailedLast.Load(), ready)
	})
	return mux
}

func startObservability(ctx context.Context, cfg config, logger *slog.Logger) (*keeperHealth, func(), error) {
	if cfg.Observability == "" {
		return nil, func() {}, nil
	}
	health := &keeperHealth{maxSilence: max(3*cfg.PollInterval+cfg.RPCTimeout, 2*time.Minute)}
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
	return health, func() { _ = server.Close() }, nil
}
