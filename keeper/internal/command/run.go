// Package command wires configuration, keys and RPC connections for the keeper binaries.
package command

import (
	"context"
	"crypto/ecdsa"
	"errors"
	"fmt"
	"log/slog"
	"math/big"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/ethclient"
	"github.com/ethereum/go-ethereum/event"

	"github.com/crede-finance/floor/keeper/internal/buildinfo"
	"github.com/crede-finance/floor/keeper/internal/chain"
	"github.com/crede-finance/floor/keeper/internal/store"
	"github.com/crede-finance/floor/keeper/internal/venue"
	"github.com/crede-finance/floor/keeper/internal/worker"
)

// Main runs a keeper role until shutdown and returns its process exit code.
func Main(role string) int {
	if len(os.Args) == 2 && os.Args[1] == "--version" {
		_, _ = fmt.Fprintln(os.Stdout, buildinfo.Banner(role))
		return 0
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if len(os.Args) >= 2 && role == "hedgekeeper" && os.Args[1] == "--measure-finality" {
		return runMeasureFinality(ctx, role, os.Args[2:])
	}
	upgradeOnly := len(os.Args) == 2 && role == "hedgekeeper" && os.Args[1] == "--upgrade-state"
	cfg, err := loadConfig(os.Getenv("FLOOR_KEEPER_CONFIG"))
	logger := slog.New(slog.NewJSONHandler(os.Stderr, &slog.HandlerOptions{
		ReplaceAttr: redactRPC(cfg.RPC),
	})).With("service", role, "version", buildinfo.Version)
	if err == nil {
		switch {
		case len(os.Args) == 1:
			err = run(ctx, cfg, role, logger)
		case len(os.Args) == 2 && role == "hedgekeeper" && os.Args[1] == "--check-finality":
			err = checkFinality(ctx, cfg, logger)
		case upgradeOnly:
			err = upgradeState(ctx, cfg, logger)
		default:
			err = errors.New("unrecognized keeper command argument")
		}
	}
	if err != nil && (upgradeOnly || !errors.Is(err, context.Canceled)) {
		logger.Error("keeper stopped", "error", err)
		return 1
	}
	return 0
}

func runMeasureFinality(ctx context.Context, role string, args []string) int {
	fallbackEndpoint := os.Getenv("FLOOR_RPC_URL")
	if fallbackEndpoint == "" {
		fallbackEndpoint = os.Getenv("ELYSIUM_TESTNET_RPC_URL")
	}
	if fallbackEndpoint == "" {
		fallbackEndpoint = os.Getenv("ANVIL_RPC_URL")
	}
	makeLogger := func(endpoint string) *slog.Logger {
		if endpoint == "" {
			endpoint = fallbackEndpoint
		}
		return slog.New(slog.NewJSONHandler(os.Stderr, &slog.HandlerOptions{
			ReplaceAttr: redactRPC(endpoint),
		})).With("service", role, "version", buildinfo.Version)
	}

	flags, err := parseMeasureFinalityArgs(args)
	if err != nil {
		makeLogger("").Error("keeper stopped", "error", err)
		return 1
	}
	cfg, err := loadFinalityConfig(os.Getenv("FLOOR_KEEPER_CONFIG"))
	logger := makeLogger(cfg.RPC)
	if err != nil {
		logger.Error("keeper stopped", "error", err)
		return 1
	}
	rpcClient, err := dialRPC(ctx, cfg.RPC, cfg.RPCTimeout)
	if err != nil {
		logger.Error("keeper stopped", "error", err)
		return 1
	}
	defer rpcClient.Close()

	opts := finalityOptions{
		ChainID:         cfg.ChainID,
		RPCEndpoint:     cfg.RPC,
		RPCTimeout:      cfg.RPCTimeout,
		Duration:        flags.duration,
		Interval:        flags.interval,
		PollInterval:    cfg.PollInterval,
		QuoteTTL:        cfg.QuoteTTL,
		SignatureTTL:    cfg.SignatureTTL,
		ExecutionBudget: worker.HedgeExecutionBudget(cfg.PollInterval, cfg.RPCTimeout, cfg.QuoteTTL, cfg.SignatureTTL),
		MinTerm:         flags.minTerm,
		CSVPath:         flags.csvPath,
	}
	summary, ran, sampleErr := sampleFinality(ctx, rpcClient, opts, realFinalityClock{}, logger)
	if ran {
		if writeErr := writeFinalitySummary(os.Stdout, summary); writeErr != nil {
			logger.Error("write finality summary failed", "error", writeErr)
			return 1
		}
	}
	if sampleErr != nil {
		logger.Error("finality measurement stopped", "error", sampleErr)
		return 1
	}
	if !summary.Completed || !summary.WindowValid {
		return 1
	}
	return 0
}

func run(ctx context.Context, cfg config, role string, logger *slog.Logger) error {
	if cfg.ChainID == 99801 && !cfg.AllowTestnet {
		return errors.New("allow_testnet must be enabled for Elysium testnet broadcasts")
	}
	txKey, err := readKey("FLOOR_TX_KEY_FILE")
	if err != nil {
		return err
	}
	var signer *ecdsa.PrivateKey
	if role != "relayer" {
		signer, err = readKey("FLOOR_SIGNER_KEY_FILE")
		if err != nil {
			return err
		}
	}
	db := store.New(cfg.StatePath)
	client, err := connect(ctx, cfg, db, signer, txKey)
	if err != nil {
		return err
	}
	defer client.RPC.Close()
	requests := worker.Requests{Store: db, Scope: client.Scope, Deployment: client.Deployment}
	now := func() time.Time { return time.Now().UTC() }
	sim := venue.SimulatedVenue{
		Store: db, Scope: client.Scope, Relay: common.HexToAddress(cfg.Relay), Marks: client,
		PriceScale: client.PriceScale, Volatility: cfg.Volatility, SpreadBPS: cfg.SpreadBPS,
		QuoteTTL: cfg.QuoteTTL, Now: now, Logger: logger,
	}
	action, err := roleAction(cfg, role, client, requests, sim, logger)
	if err != nil {
		return err
	}
	if role == "hedgekeeper" && cfg.ChainID == 99801 {
		if err := reportFinality(ctx, client, logger); err != nil {
			logger.Warn("testnet finality preflight failed; continuing purchase recovery", "error", err)
		}
	}
	if err := client.MigrateState(ctx); err != nil {
		return fmt.Errorf("migrate keeper state: %w", err)
	}
	health, stopObservability, err := startObservability(ctx, cfg, role, client.Market, logger)
	if err != nil {
		return err
	}
	defer stopObservability()
	logger.Info("keeper started", "chain_id", cfg.ChainID, "market", client.Market, "simulation", "SIM venue and testnet relay",
		"attestation", "single-signer test mode")
	return loop(ctx, cfg.PollInterval, role, client, logger, action, health)
}

func upgradeState(ctx context.Context, cfg config, logger *slog.Logger) error {
	if _, err := os.Stat(cfg.StatePath); err != nil {
		return fmt.Errorf("open existing keeper state for upgrade: %w", err)
	}
	db := store.New(cfg.StatePath)
	client, err := connect(ctx, cfg, db, nil, nil)
	if err != nil {
		return err
	}
	defer client.RPC.Close()
	if err := client.MigrateState(ctx); err != nil {
		return fmt.Errorf("migrate keeper state: %w", err)
	}
	requests := worker.Requests{Store: db, Scope: client.Scope, Deployment: client.Deployment}
	if err := requests.UpgradeState(ctx, client, client.ChainID, client.Market); err != nil {
		return fmt.Errorf("upgrade keeper state: %w", err)
	}
	logger.Info("keeper state upgraded", "chain_id", cfg.ChainID, "market", client.Market)
	return nil
}

func dialRPC(ctx context.Context, endpoint string, timeout time.Duration) (*ethclient.Client, error) {
	dialCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	rpcClient, err := ethclient.DialContext(dialCtx, endpoint)
	if err != nil {
		return nil, redactRPCError(endpoint, fmt.Errorf("connect to keeper RPC: %w", err))
	}
	return rpcClient, nil
}

func connect(ctx context.Context, cfg config, db store.Store, signer, sender *ecdsa.PrivateKey) (*chain.Client, error) {
	rpcClient, err := dialRPC(ctx, cfg.RPC, cfg.RPCTimeout)
	if err != nil {
		return nil, err
	}
	client, err := chain.New(ctx, rpcClient, new(big.Int).SetUint64(cfg.ChainID), common.HexToAddress(cfg.Market),
		cfg.DeploymentBlock, cfg.RPCTimeout, db, signer, sender)
	if err != nil {
		rpcClient.Close()
		return nil, redactRPCError(cfg.RPC, fmt.Errorf("initialize Floor deployment: %w", err))
	}
	client.RecoveryTipFloorWei = cfg.RecoveryTipFloorWei
	return client, nil
}

func checkFinality(ctx context.Context, cfg config, logger *slog.Logger) error {
	client, err := connect(ctx, cfg, store.New(cfg.StatePath), nil, nil)
	if err != nil {
		return err
	}
	defer client.RPC.Close()
	return reportFinality(ctx, client, logger)
}

type finalityReader interface {
	FinalityWindow(context.Context) (uint64, uint64, error)
}

func reportFinality(ctx context.Context, client finalityReader, logger *slog.Logger) error {
	lag, window, err := client.FinalityWindow(ctx)
	if err != nil {
		return fmt.Errorf("measure deployment finality: %w", err)
	}
	logger.Info("observed market finality window", "finality_lag_seconds", lag, "request_timeout_seconds", window)
	if lag >= window {
		return errors.New("observed finality lag reaches or exceeds the market funding window")
	}
	return nil
}

func roleAction(cfg config, role string, c *chain.Client, requests worker.Requests, sim venue.SimulatedVenue,
	logger *slog.Logger,
) (func(context.Context) error, error) {
	switch role {
	case "hedgekeeper":
		quotes, err := venue.LoadQuotes(cfg.QuoteCSVs)
		if err != nil {
			return nil, fmt.Errorf("initialize quote book: %w", err)
		}
		sim.Quotes = quotes
		return (worker.Hedge{
			Requests: requests, Chain: c, Venue: sim, VenueTag: venue.SimulatedVenueTag, Account: "simulated",
			Market: c.Market, ChainID: c.ChainID, Ticker: c.Ticker, Underlying: c.Underlying, PriceScale: c.PriceScale,
			CallTimeout: cfg.RPCTimeout, SignatureTTL: cfg.SignatureTTL, Now: sim.Now, Logger: logger,
		}).Run, nil
	case "settlekeeper":
		return (worker.Settle{
			Requests: requests, Chain: c, Venue: sim, VenueTag: venue.SimulatedVenueTag,
			Market: c.Market, ChainID: c.ChainID, PriceScale: c.PriceScale,
			CallTimeout: cfg.RPCTimeout, SignatureTTL: cfg.SignatureTTL, Now: sim.Now, Logger: logger,
		}).Run, nil
	case "relayer":
		var source worker.MarkSource
		switch cfg.MarkSource {
		case "static":
			price, err := cfg.staticPrice()
			if err != nil {
				return nil, err
			}
			source = worker.StaticMarkSource{Price: price, Now: sim.Now}
		case "hyperliquid":
			source = worker.HyperliquidMarkSource{}
		default:
			return nil, errors.New("unsupported mark_source")
		}
		return (worker.Relay{
			Chain: c, Source: source, Simulated: sim, Targets: cfg.relayTargets(), Underlying: c.Underlying, Ticker: c.Ticker,
			Interval: cfg.MarkInterval, MoveBPS: cfg.MoveBPS, CallTimeout: cfg.RPCTimeout, Logger: logger,
		}).Run, nil
	default:
		return nil, errors.New("unsupported keeper role")
	}
}

func loop(ctx context.Context, interval time.Duration, role string, c *chain.Client, logger *slog.Logger,
	action func(context.Context) error, health *keeperHealth,
) error {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	var wake <-chan types.Log
	if role == "hedgekeeper" && c.RPC.Client().SupportsSubscriptions() {
		logs := make(chan types.Log, 32)
		sub := event.ResubscribeErr(30*time.Second, func(call context.Context, lastErr error) (event.Subscription, error) {
			if lastErr != nil {
				logger.Warn("request subscription interrupted; polling while reconnecting", "error", lastErr)
			}
			next, err := c.SubscribeRequests(call, logs)
			if err != nil {
				if call.Err() == nil {
					logger.Warn("request subscription unavailable; polling while reconnecting", "error", err)
				}
				return nil, fmt.Errorf("connect request wakeups: %w", err)
			}
			return next, nil
		})
		defer sub.Unsubscribe()
		wake = logs
	}
	report := func(err error) bool {
		if err == nil || chain.OnlyTxPending(err) {
			return true
		}
		if !errors.Is(err, context.Canceled) {
			logger.Warn("keeper pass will retry", "error", err)
		}
		return false
	}
	var lastFinalitySample time.Time
	sampleFinality := func() {
		if role != "hedgekeeper" || health == nil || ctx.Err() != nil {
			return
		}
		if !lastFinalitySample.IsZero() && time.Since(lastFinalitySample) < 30*time.Second {
			return
		}
		// Stamp before the call so a failing RPC is also throttled to once every 30s.
		lastFinalitySample = time.Now()
		lag, window, err := c.FinalityWindow(ctx)
		if err != nil {
			if ctx.Err() == nil {
				logger.Warn("sample finality window failed", "error", err)
			}
			return
		}
		health.recordFinality(lag, window)
	}
	for ctx.Err() == nil {
		passStart := time.Now()
		deploymentErr := c.VerifyDeployment(ctx)
		var resumeErr error
		if deploymentErr == nil {
			resumeErr = c.ResumeTransactions(ctx, role == "hedgekeeper")
		}
		if deploymentErr != nil || errors.Is(resumeErr, chain.ErrRequestHistory) {
			health.record(report(errors.Join(deploymentErr, resumeErr)), 0, time.Since(passStart))
			select {
			case <-ctx.Done():
			case <-ticker.C:
			}
			continue
		}
		resumed := report(resumeErr)
		if ctx.Err() != nil {
			break
		}
		workErr := action(ctx)
		worked := report(workErr)
		var failures *worker.WorkFailures
		var failedWork uint64
		if errors.As(workErr, &failures) {
			failedWork = failures.Count
		}
		health.record(resumed && worked, failedWork, time.Since(passStart))
		sampleFinality()
		select {
		case <-ctx.Done():
		case <-ticker.C:
		case <-wake:
		}
	}
	return fmt.Errorf("stop keeper loop: %w", ctx.Err())
}
