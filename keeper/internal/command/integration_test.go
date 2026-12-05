//go:build integration

package command

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"

	"fmt"
	"log/slog"
	"math/big"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum"
	"github.com/ethereum/go-ethereum/accounts/abi"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/ethclient"

	"github.com/crede-finance/elysium-contracts/keeper/internal/bindings"
	"github.com/crede-finance/elysium-contracts/keeper/internal/chain"
	"github.com/crede-finance/elysium-contracts/keeper/internal/store"
	"github.com/crede-finance/elysium-contracts/keeper/internal/venue"
	"github.com/crede-finance/elysium-contracts/keeper/internal/worker"
)

func TestAnvilLifecycle(t *testing.T) {
	bin := t.TempDir()
	build := exec.CommandContext(t.Context(), "go", "build", "-o", bin+string(os.PathSeparator), "./cmd/...")
	build.Dir = "../.."
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build keepers: %v\n%s", err, out)
	}
	for _, scenario := range []struct {
		name  string
		crash bool
		reorg bool
	}{
		{"clean-and-reorg", false, true},
		{"restart-after-execution", true, false},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			testLifecycle(t, bin, scenario.crash, scenario.reorg)
		})
	}
	t.Run("upgrade-saved-funding", func(t *testing.T) {
		for _, replacement := range []string{"pending", "cancelled"} {
			t.Run(replacement, func(t *testing.T) {
				testFundedPurchaseUpgrade(t, bin, replacement == "cancelled")
			})
		}
	})
}

func testFundedPurchaseUpgrade(t *testing.T, bin string, cancelRequest bool) {
	t.Helper()
	f := startAnvil(t)
	cfg, market, _ := f.deploy(t)
	postFixtureMark(t, f, 100)
	f.waitMark(t, priceUnits(100))
	requestID := big.NewInt(1)
	receipt := f.send(t, f.borrower, f.market, market.PackRequestLoan(
		priceUnits(1), priceUnits(90), f.expiry, big.NewInt(50_000_000), big.NewInt(100_000)))
	f.mine(t, 5)
	if err := f.client.ResumeTransactions(f.ctx, false); err != nil {
		t.Fatal(err)
	}
	block := receipt.BlockNumber.Uint64()
	events, err := f.client.Requests(f.ctx, block, block)
	if err != nil || len(events) != 1 {
		t.Fatalf("read request origin: %+v, %v", events, err)
	}
	request, err := f.client.Request(f.ctx, nil, requestID)
	if err != nil {
		t.Fatal(err)
	}
	id, err := venue.NewPurchaseID(f.client.ChainID, f.market, requestID)
	if err != nil {
		t.Fatal(err)
	}
	head, err := f.client.Head(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	capture := worker.Purchase{ID: id, Origin: events[0], Venue: venue.SimulatedVenueTag, Account: "simulated", Status: "funded",
		Spec: venue.PutSpec{Underlying: "NVDA", Strike: request.Strike, Expiry: chain.UnixTime(f.expiry), Quantity: request.Collateral},
		Fill: &venue.Fill{Venue: venue.SimulatedVenueTag, ExecutionID: "original-execution", Ref: id.SimulatedSettlementRef(),
			SettlementRelay: f.relay, FilledAt: chain.BlockTime(head), OptionType: venue.OptionTypePut, Underlying: "NVDA",
			Strike: request.Strike, Expiry: chain.UnixTime(f.expiry), Quantity: request.Collateral, Premium: request.MaxPremium}}
	identity, err := capture.Fill.PurchaseIdentity(id)
	if err != nil {
		t.Fatal(err)
	}
	cutoff := request.RequestedAt + request.Terms.RequestTimeout
	var snapshot string
	f.call(t, &snapshot, "evm_snapshot")
	if err := f.client.Fund(f.ctx, head, bindings.IHedgeAttestorFill{
		Market: f.market, RequestId: requestID, Venue: identity.Venue, Underlying: f.client.Ticker,
		Strike: request.Strike, Expiry: request.Expiry, Quantity: request.Collateral, Premium: request.MaxPremium,
		VenueRef: identity.Ref, ExecutionId: identity.ExecutionID, ValidUntil: cutoff,
	}); err != nil {
		t.Fatal(err)
	}
	f.mine(t, 5)
	finalized, err := f.client.Finalized(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.client.Funded(f.ctx, events[0], finalized, cutoff); err != nil {
		t.Fatal(err)
	}
	scope, key := f.client.Scope, common.BigToHash(requestID).Hex()
	if err := f.db.Update(f.ctx, func(tx store.Tx) error {
		if err := tx.Put("hedge-purchases/"+scope, id.Key(), capture); err != nil {
			return err
		}
		if err := tx.Put("finalized-requests/"+scope, key, events[0]); err != nil {
			return err
		}
		return tx.Put("request-enrollments/"+scope, key, true)
	}); err != nil {
		t.Fatal(err)
	}
	var reverted bool
	f.call(t, &reverted, "evm_revert", snapshot)
	if !reverted {
		t.Fatal("could not restore snapshot before funding")
	}
	wantStatus := ""
	if cancelRequest {
		f.warp(t, cutoff+1)
		f.send(t, f.buyer, f.market, market.PackCancelRequest(requestID))
		f.mine(t, 5)
		wantStatus = "treasury"
	}
	env := slices.DeleteFunc(f.environment(t, cfg), func(s string) bool {
		return strings.HasPrefix(s, "FLOOR_SIGNER_KEY_FILE=") || strings.HasPrefix(s, "FLOOR_TX_KEY_FILE=")
	})
	before, err := f.client.Head(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		upgrade := exec.CommandContext(f.ctx, filepath.Join(bin, "hedgekeeper"), "--upgrade-state")
		upgrade.Env = env
		if out, err := upgrade.CombinedOutput(); err != nil || !strings.Contains(string(out), "keeper state upgraded") {
			t.Fatalf("upgrade existing bbolt database: %v\n%s", err, out)
		}
		after, err := f.client.Head(f.ctx)
		if err != nil || after.Hash() != before.Hash() {
			t.Fatalf("upgrade did not preserve chain head: %v", err)
		}
		p := f.purchase(t, 1)
		if p == nil || p.Status != wantStatus || p.Fill == nil || p.Fill.ExecutionID != capture.Fill.ExecutionID {
			t.Fatalf("upgrade lost execution or left wrong status: %+v", p)
		}
		for kind, want := range map[string]bool{"hedge": true, "settle": !cancelRequest} {
			_, found, err := store.Read[chain.RequestEvent](f.ctx, f.db, "request-work/"+kind+"/"+scope, key)
			if err != nil || found != want {
				t.Fatalf("%s work found = %t, want %t, err = %v", kind, found, want, err)
			}
		}
	}
}

func TestAnvilBorrowerClaimsCollateralFromExpiredRequest(t *testing.T) {
	f := startAnvil(t)
	_, market, _ := f.deploy(t)
	postFixtureMark(t, f, 100)
	f.waitMark(t, priceUnits(100))

	collateral, id := priceUnits(1), big.NewInt(1)
	f.send(t, f.borrower, f.market, market.PackRequestLoan(
		collateral, priceUnits(90), f.expiry, big.NewInt(50_000_000), big.NewInt(100_000)))
	request, err := f.client.Request(f.ctx, nil, id)
	if err != nil {
		t.Fatal(err)
	}
	f.warp(t, request.RequestedAt+request.Terms.RequestTimeout+1)
	f.send(t, f.buyer, f.market, market.PackCancelRequest(id))

	credit := func() *big.Int {
		t.Helper()
		data, err := f.rpc.CallContract(f.ctx, ethereum.CallMsg{
			To: &f.market, Data: market.PackClaimableCollateral(f.borrower),
		}, nil)
		if err != nil {
			t.Fatal(err)
		}
		value, err := market.UnpackClaimableCollateral(data)
		if err != nil {
			t.Fatal(err)
		}
		return value
	}
	if got := credit(); got.Cmp(collateral) != 0 {
		t.Fatalf("collateral credit = %s, want %s", got, collateral)
	}
	f.send(t, f.borrower, f.market, market.PackClaimCollateral())
	if got := credit(); got.Sign() != 0 {
		t.Fatalf("claim left a collateral credit of %s", got)
	}
}

func TestAnvilSlowFinalityRestartRecoversPersistedPurchase(t *testing.T) {
	f := startAnvilOnChain(t, 99801)
	cfg, market, _ := f.deploy(t)
	cfg.AllowTestnet = true
	t.Setenv("FLOOR_TX_KEY_FILE", f.keyPath)
	t.Setenv("FLOOR_SIGNER_KEY_FILE", f.keyPath)
	postFixtureMark(t, f, 100)
	f.waitMark(t, priceUnits(100))

	collateral := priceUnits(1)
	receipt := f.send(t, f.borrower, f.market, market.PackRequestLoan(
		collateral, priceUnits(90), f.expiry, big.NewInt(50_000_000), big.NewInt(100_000)))
	id := big.NewInt(1)
	request, err := f.client.Request(f.ctx, nil, id)
	if err != nil {
		t.Fatal(err)
	}
	purchaseID, err := venue.NewPurchaseID(f.client.ChainID, f.market, id)
	if err != nil {
		t.Fatal(err)
	}
	now := chain.UnixTime(request.RequestedAt)
	sim := venue.SimulatedVenue{Store: f.db, Scope: f.client.Scope, Relay: f.relay, Now: func() time.Time { return now }}
	spec := venue.PutSpec{Underlying: f.client.Underlying, Strike: request.Strike,
		Expiry: chain.UnixTime(request.Expiry), Quantity: collateral}
	deadline := chain.UnixTime(request.RequestedAt + request.Terms.RequestTimeout)
	quote := venue.Quote{Premium: request.MaxPremium, ValidUntil: deadline, SettlementRelay: f.relay}
	fill, err := sim.Buy(f.ctx, purchaseID, spec, quote, deadline)
	if err != nil {
		t.Fatal(err)
	}
	p := worker.Purchase{
		ID:     purchaseID,
		Origin: chain.RequestEvent{ID: id, BlockNumber: receipt.BlockNumber.Uint64(), BlockHash: receipt.BlockHash, LogIndex: receipt.Logs[0].Index},
		Spec:   spec, Venue: venue.SimulatedVenueTag, Account: "simulated",
		Attempts: []worker.Attempt{{Opened: now, Deadline: deadline, Quote: quote}}, Fill: &fill,
	}
	for _, event := range receipt.Logs {
		if _, err := market.UnpackLoanRequestedEvent(event); err == nil {
			p.Origin.LogIndex = event.Index
		}
	}
	if err := f.db.Update(f.ctx, func(tx store.Tx) error {
		return tx.Put("hedge-purchases/"+f.client.Scope, purchaseID.Key(), p)
	}); err != nil {
		t.Fatal(err)
	}
	f.send(t, f.borrower, f.market, market.PackRequestLoan(
		collateral, priceUnits(90), f.expiry, big.NewInt(50_000_000), big.NewInt(100_000)))
	f.mine(t, 5)
	f.warp(t, request.RequestedAt+request.Terms.RequestTimeout+5)
	lag, window, err := f.client.FinalityWindow(f.ctx)
	if err != nil || lag < window {
		t.Fatalf("fixture failed to create slow finality: lag=%d window=%d err=%v", lag, window, err)
	}

	runCtx, cancel := context.WithCancel(f.ctx)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- run(runCtx, cfg, "hedgekeeper", slog.New(slog.DiscardHandler)) }()
	waitFor(t, "expired request cancelled during slow finality", func() bool {
		select {
		case err := <-done:
			t.Fatalf("hedgekeeper exited during slow finality: %v", err)
		default:
		}
		current, err := f.client.Request(f.ctx, nil, id)
		return err == nil && current.Status == chain.RequestCancelled
	})
	f.warp(t, request.Expiry+60)
	f.mine(t, 5)
	waitFor(t, "persisted treasury purchase recovered after expiry", func() bool {
		recovered := f.purchase(t, 1)
		return recovered != nil && recovered.Status == "treasury-settled" && recovered.Fill.ExecutionID == fill.ExecutionID
	})
	if other := f.purchase(t, 2); other != nil {
		t.Fatalf("keeper opened a new buy during the slow-finality restart: %+v", other)
	}
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("stop hedgekeeper: %v", err)
	}
}

func TestAnvilDeploymentAnchorSurvivesScanCorrectionAndSeparatesReset(t *testing.T) {
	f := startAnvil(t)
	var snapshot string
	f.call(t, &snapshot, "evm_snapshot")
	cfg, market, _ := f.deploy(t)
	firstKey, err := crypto.LoadECDSA(f.keyPath)
	if err != nil {
		t.Fatal(err)
	}
	oldSlot := fixtureTxSlot(t, f)
	first, address := f.client, f.market
	postFixtureMark(t, f, 100)
	f.waitMark(t, priceUnits(100))
	collateral := priceUnits(1)
	receipt := f.send(t, f.borrower, f.market, market.PackRequestLoan(
		collateral, priceUnits(90), f.expiry, big.NewInt(50_000_000), big.NewInt(100_000)))
	f.mine(t, 5)
	id := big.NewInt(1)
	purchaseID, err := venue.NewPurchaseID(first.ChainID, first.Market, id)
	if err != nil {
		t.Fatal(err)
	}
	origin := chain.RequestEvent{ID: id, BlockNumber: receipt.BlockNumber.Uint64(), BlockHash: receipt.BlockHash}
	legacy := first.Scope[:strings.LastIndexByte(first.Scope, '/')]
	if err := f.db.Update(f.ctx, func(tx store.Tx) error {
		return tx.Put("hedge-purchases/"+legacy, purchaseID.Key(), worker.Purchase{ID: purchaseID, Origin: origin, Status: "funded"})
	}); err != nil {
		t.Fatal(err)
	}
	cfg.DeploymentBlock++
	corrected, err := connect(f.ctx, cfg, f.db, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer corrected.RPC.Close()
	if err := corrected.MigrateState(f.ctx); err != nil {
		t.Fatal(err)
	}
	if corrected.Scope != first.Scope || f.purchase(t, 1) == nil {
		t.Fatal("scan correction changed the deployment scope or lost a canonical purchase")
	}
	if err := f.db.Update(f.ctx, func(tx store.Tx) error {
		return tx.Put("request-cursors", corrected.Scope, uint64(10_000))
	}); err != nil {
		t.Fatal(err)
	}

	var reverted bool
	f.call(t, &reverted, "evm_revert", snapshot)
	if !reverted {
		t.Fatal("could not reset Anvil to the same genesis")
	}
	head, err := f.client.Head(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	f.warp(t, head.Time+3)
	f.deploy(t)
	if f.market != address || f.client.Scope == first.Scope {
		t.Fatalf("reset did not isolate the reused market address: %s scope=%s", f.market, f.client.Scope)
	}
	if err := f.client.MigrateState(f.ctx); err != nil {
		t.Fatal(err)
	}
	if _, found, err := store.Read[uint64](f.ctx, f.db, "request-cursors", f.client.Scope); err != nil || found {
		t.Fatalf("reset inherited a prior scan cursor: found=%t err=%v", found, err)
	}
	if f.purchase(t, 1) != nil {
		t.Fatal("reset inherited a prior purchase")
	}
	reusedSender, err := chain.New(f.ctx, f.rpc, f.client.ChainID, f.market, f.client.Deployment, time.Second, f.db, firstKey, firstKey)
	if err != nil {
		t.Fatal(err)
	}
	if err := reusedSender.ResumeTransactions(f.ctx, false); err != nil {
		t.Fatalf("recover old journal on reset: %v", err)
	}
	if _, found, err := store.Read[struct{ Raw []byte }](f.ctx, f.db, "pending-transactions", oldSlot); err != nil || found {
		t.Fatalf("reset left pending bytes for the previous deployment: found=%t err=%v", found, err)
	}
	if err := corrected.VerifyDeployment(f.ctx); err == nil {
		t.Fatal("a running client accepted the replaced deployment block")
	}
}

func TestAnvilFundingCacheFollowsReplacementFundingBlock(t *testing.T) {
	f := startAnvil(t)
	_, market, _ := f.deploy(t)
	postFixtureMark(t, f, 100)
	f.waitMark(t, priceUnits(100))
	requestID := big.NewInt(1)
	receipt := f.send(t, f.borrower, f.market, market.PackRequestLoan(
		priceUnits(1), priceUnits(90), f.expiry, big.NewInt(50_000_000), big.NewInt(100_000)))
	event := chain.RequestEvent{ID: requestID, BlockNumber: receipt.BlockNumber.Uint64(), BlockHash: receipt.BlockHash}
	f.mine(t, 5)
	if err := f.client.ResumeTransactions(f.ctx, false); err != nil {
		t.Fatal(err)
	}
	req, err := f.client.Request(f.ctx, nil, requestID)
	if err != nil {
		t.Fatal(err)
	}
	cutoff := req.RequestedAt + req.Terms.RequestTimeout

	var snapshot string
	f.call(t, &snapshot, "evm_snapshot")
	fund := func(client *chain.Client, execution byte) {
		t.Helper()
		head, err := client.Head(f.ctx)
		if err != nil {
			t.Fatal(err)
		}
		msg := bindings.IHedgeAttestorFill{
			Market: f.market, RequestId: requestID, Venue: [32]byte{'S', 'I', 'M'}, Underlying: client.Ticker,
			Strike: req.Strike, Expiry: req.Expiry, Quantity: req.Collateral, Premium: req.MaxPremium,
			VenueRef: [32]byte{1}, ExecutionId: [32]byte{execution}, ValidUntil: cutoff,
		}
		if err := client.Fund(f.ctx, head, msg); err != nil {
			t.Fatal(err)
		}
		f.mine(t, 5)
	}
	readFunding := func() *bindings.FloorMarketLoanFunded {
		t.Helper()
		finalized, err := f.client.Finalized(f.ctx)
		if err != nil {
			t.Fatal(err)
		}
		funded, err := f.client.Funded(f.ctx, event, finalized, cutoff)
		if err != nil {
			t.Fatal(err)
		}
		return funded
	}
	fund(f.client, 1)
	first := readFunding()
	var reverted bool
	f.call(t, &reverted, "evm_revert", snapshot)
	if !reverted {
		t.Fatal("could not restore snapshot before funding")
	}
	key, err := crypto.LoadECDSA(f.keyPath)
	if err != nil {
		t.Fatal(err)
	}
	// The second sender journal starts from the restored chain. Keep the
	// original database open to exercise its cached funding event.
	fresh := store.New(filepath.Join(t.TempDir(), "funding-branch.bolt"))
	alternate, err := chain.New(f.ctx, f.rpc, f.client.ChainID, f.market, f.client.Deployment, time.Second, fresh, key, key)
	if err != nil {
		t.Fatal(err)
	}
	fund(alternate, 2)
	for range 2 {
		replacement := readFunding()
		if replacement.ExecutionId != [32]byte{2} || replacement.Raw.BlockHash == first.Raw.BlockHash {
			t.Fatalf("reused reverted execution %+v", replacement.ExecutionId)
		}
	}
}

func TestAnvilStaticHeartbeatUsesInclusionTimeAndRefusesFastHost(t *testing.T) {
	f := startAnvil(t)
	f.deploy(t)
	head, err := f.client.Head(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	now := chain.UnixTime(head.Time + 90)
	relay := worker.Relay{
		Chain: f.client, Source: worker.StaticMarkSource{Price: priceUnits(90), Now: func() time.Time { return now }},
		Simulated: venue.SimulatedVenue{Store: f.db, Scope: f.client.Scope}, Targets: []common.Address{f.relay},
		Ticker: f.client.Ticker, Interval: 15 * time.Second, CallTimeout: time.Second, Logger: slog.New(slog.DiscardHandler),
	}
	before, err := f.rpc.NonceAt(f.ctx, f.treasury, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := relay.Run(f.ctx); err == nil {
		t.Fatal("fast host was allowed to send a static heartbeat")
	}
	f.mine(t, 1)
	after, err := f.rpc.NonceAt(f.ctx, f.treasury, nil)
	if err != nil || after != before {
		t.Fatalf("refused heartbeat consumed a nonce: before=%d after=%d err=%v", before, after, err)
	}
	if _, err := f.client.ReadMark(f.ctx, f.relay, f.client.Ticker, nil); !errors.Is(err, chain.ErrNoMark) {
		t.Fatalf("fast host wrote a relay mark: %v", err)
	}

	head, err = f.client.Head(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	now = chain.UnixTime(head.Time + 20)
	var result any
	f.call(t, &result, "evm_setAutomine", false)
	if err := relay.Run(f.ctx); err != nil {
		t.Fatalf("schedule static heartbeat on idle head: %v", err)
	}
	f.warp(t, head.Time+20)
	included, err := f.client.Head(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	mark, err := f.client.ReadMark(f.ctx, f.relay, f.client.Ticker, included)
	if err != nil || mark.CoreTimestamp != included.Time || mark.CoreBlock != 0 || mark.Price.Cmp(priceUnits(90)) != 0 {
		t.Fatalf("included observation = %+v, block time=%d, err=%v", mark, included.Time, err)
	}
}

func testLifecycle(t *testing.T, bin string, crash, reorg bool) {
	t.Helper()
	fixture := startAnvil(t)
	cfg, market, usdc := fixture.deploy(t)
	if reorg {
		cfg.RPC = "ws://" + strings.TrimPrefix(cfg.RPC, "http://")
	}
	env := fixture.environment(t, cfg)
	preflight := exec.CommandContext(t.Context(), filepath.Join(bin, "hedgekeeper"), "--check-finality")
	preflight.Env = slices.DeleteFunc(slices.Clone(env), func(s string) bool {
		return strings.HasPrefix(s, "FLOOR_SIGNER_KEY_FILE=") || strings.HasPrefix(s, "FLOOR_TX_KEY_FILE=")
	})
	if out, err := preflight.CombinedOutput(); err != nil || !strings.Contains(string(out), "finality_lag_seconds") {
		t.Fatalf("read-only finality preflight: %v\n%s", err, out)
	}
	relayProcess := startProcess(t, filepath.Join(bin, "relayer"), env)
	fixture.waitMark(t, priceUnits(100))
	stopProcess(relayProcess)

	var hedge *exec.Cmd
	var originalFill venue.Fill
	if !crash {
		hedge = startProcess(t, filepath.Join(bin, "hedgekeeper"), env)
	}

	if reorg {
		var snapshot string
		fixture.call(t, &snapshot, "evm_snapshot")
		removed := fixture.send(t, fixture.borrower, fixture.market, market.PackRequestLoan(
			priceUnits(2), priceUnits(90), fixture.expiry, big.NewInt(50_000_000), big.NewInt(100_000)))
		finalized, err := fixture.client.Finalized(fixture.ctx)
		if err != nil || finalized.Number.Cmp(removed.BlockNumber) >= 0 {
			t.Fatalf("fixture request was not unfinalized: head=%v err=%v", finalized, err)
		}
		// Give the actual hedgekeeper several passes to observe the unsafe request.
		time.Sleep(250 * time.Millisecond)
		first := fixture.purchase(t, 1)
		if first != nil {
			t.Fatalf("unfinalized request authorized a purchase: %+v", first)
		}
		var reverted bool
		fixture.call(t, &reverted, "evm_revert", snapshot)
		if !reverted {
			t.Fatal("revert snapshot failed")
		}
	}

	replacement := fixture.send(t, fixture.borrower, fixture.market, market.PackRequestLoan(
		priceUnits(1), priceUnits(90), fixture.expiry, big.NewInt(50_000_000), big.NewInt(100_000)))
	fixture.send(t, fixture.borrower, fixture.market, market.PackRequestLoan(
		priceUnits(1), priceUnits(90), fixture.expiry, big.NewInt(50_000_000), big.NewInt(100_000)))
	fixture.mine(t, 5)
	if crash {
		sentinel := filepath.Join(fixture.dir, "executed")
		executable, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		helper := startProcess(t, executable, append(env, "FLOOR_TEST_CRASH_SENTINEL="+sentinel), "-test.run=^TestCrashAfterBuy$")
		waitFor(t, "durable simulated execution", func() bool {
			_, err := os.Stat(sentinel)
			return err == nil
		})
		if err := helper.Process.Kill(); err != nil {
			t.Fatal(err)
		}
		_ = helper.Wait()
		before := fixture.purchase(t, 1)
		if before == nil || before.Fill != nil || len(before.Attempts) != 1 || before.Attempts[0].Quote.Ref != "" {
			t.Fatalf("crash was outside the venue execution gap: %+v", before)
		}
		sim := venue.SimulatedVenue{Store: fixture.db, Scope: fixture.client.Scope}
		originalFill, err = sim.LookupPurchase(fixture.ctx, before.ID)
		if err != nil {
			t.Fatalf("recover execution from venue after crash: %v", err)
		}
		hedge = startProcess(t, filepath.Join(bin, "hedgekeeper"), env)
	}

	for _, id := range []int64{1, 2} {
		waitFor(t, fmt.Sprintf("loan %d funded", id), func() bool {
			loan, err := fixture.client.Loan(fixture.ctx, nil, big.NewInt(id))
			return err == nil && loan.Status == chain.LoanActive
		})
	}
	fixture.mine(t, 5)
	waitFor(t, "finalized funding accounting", func() bool {
		first, second := fixture.purchase(t, 1), fixture.purchase(t, 2)
		return first != nil && second != nil && first.Status == "funded" && second.Status == "funded"
	})
	first, second := fixture.purchase(t, 1), fixture.purchase(t, 2)
	if first.Origin.BlockHash != replacement.BlockHash || first.Fill.Quantity.Cmp(priceUnits(1)) != 0 ||
		first.Fill.ExecutionID != first.ID.SimulatedSettlementRef() ||
		second.Fill.ExecutionID != second.ID.SimulatedSettlementRef() ||
		first.Fill.ExecutionID == second.Fill.ExecutionID || len(first.Attempts) != 1 {
		t.Fatalf("unexpected paired executions: %+v / %+v", first, second)
	}
	if crash && (first.Fill.ExecutionID != originalFill.ExecutionID || !first.Fill.FilledAt.Equal(originalFill.FilledAt) ||
		first.Fill.Premium.Cmp(originalFill.Premium) != 0) {
		t.Fatal("restarted keeper did not reconcile the original execution")
	}
	stopProcess(hedge)

	fixture.send(t, fixture.borrower, fixture.market, market.PackRepay(big.NewInt(1)))
	fixture.warp(t, fixture.expiry-20)
	relayProcess = startProcess(t, filepath.Join(bin, "relayer"), append(env, "FLOOR_STATIC_PRICE="+priceUnits(65).String()))
	fixture.waitMark(t, priceUnits(65))
	stopProcess(relayProcess)
	fixture.warp(t, fixture.expiry+3_601)
	fixture.mine(t, 5)
	settler := startProcess(t, filepath.Join(bin, "settlekeeper"), env)

	for _, id := range []int64{1, 2} {
		waitFor(t, fmt.Sprintf("loan %d SIM payoff", id), func() bool {
			loan, err := fixture.client.Loan(fixture.ctx, nil, big.NewInt(id))
			return err == nil && loan.HedgeSettled
		})
		loan, err := fixture.client.Loan(fixture.ctx, nil, big.NewInt(id))
		if err != nil || loan.SettlementPrice.Cmp(priceUnits(65)) != 0 || loan.Payoff.Cmp(big.NewInt(25_000_000)) != 0 {
			t.Fatalf("loan %d settlement: %+v, %v", id, loan, err)
		}
	}
	waitFor(t, "unpaid loan in auction", func() bool {
		loan, err := fixture.client.Loan(fixture.ctx, nil, big.NewInt(2))
		return err == nil && loan.Status == chain.LoanDefaulted
	})
	fixture.send(t, fixture.buyer, fixture.market, market.PackBuy(big.NewInt(2)))
	waitFor(t, "sold loan resolved", func() bool {
		loan, err := fixture.client.Loan(fixture.ctx, nil, big.NewInt(2))
		return err == nil && loan.Status == 4 && loan.VaultReceived.Cmp(loan.Repayment) == 0
	})
	stopProcess(settler)

	balanceBefore := fixture.balance(t, usdc, fixture.borrower)
	fixture.invoke(t, fixture.borrower, fixture.market, "FloorMarket", "claim")
	balanceAfter := fixture.balance(t, usdc, fixture.borrower)
	if new(big.Int).Sub(balanceAfter, balanceBefore).Cmp(big.NewInt(25_000_000)) < 0 {
		t.Fatal("repaid loan payoff was not claimable")
	}
}

type crashAfterBuy struct {
	venue.HedgeVenue
	sentinel string
}

func (v crashAfterBuy) Buy(ctx context.Context, id venue.PurchaseID, spec venue.PutSpec, q venue.Quote,
	deadline time.Time,
) (venue.Fill, error) {
	fill, err := v.HedgeVenue.Buy(ctx, id, spec, q, deadline)
	if err != nil {
		return fill, fmt.Errorf("execute simulated buy: %w", err)
	}
	if err := os.WriteFile(v.sentinel, nil, 0600); err != nil {
		return fill, fmt.Errorf("signal test execution: %w", err)
	}
	// The parent sends SIGKILL while the execution exists only in the venue store.
	<-ctx.Done()
	return fill, ctx.Err()
}

func TestCrashAfterBuy(t *testing.T) {
	sentinel := os.Getenv("FLOOR_TEST_CRASH_SENTINEL")
	if sentinel == "" {
		return
	}
	cfg, err := loadConfig(os.Getenv("FLOOR_KEEPER_CONFIG"))
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	key, err := readKey("FLOOR_TX_KEY_FILE")
	if err != nil {
		t.Fatal(err)
	}
	rpcClient, err := ethclient.DialContext(ctx, cfg.RPC)
	if err != nil {
		t.Fatal(err)
	}
	defer rpcClient.Close()
	db := store.New(cfg.StatePath)
	client, err := chain.New(ctx, rpcClient, new(big.Int).SetUint64(cfg.ChainID), common.HexToAddress(cfg.Market),
		cfg.DeploymentBlock, cfg.RPCTimeout, db, key, key)
	if err != nil {
		t.Fatal(err)
	}
	quotes, err := venue.LoadQuotes(cfg.QuoteCSVs)
	if err != nil {
		t.Fatal(err)
	}
	sim := venue.SimulatedVenue{
		Store: db, Scope: client.Scope, Relay: common.HexToAddress(cfg.Relay), Marks: client,
		PriceScale: client.PriceScale, Volatility: cfg.Volatility, QuoteTTL: cfg.QuoteTTL,
		Quotes: quotes, Now: time.Now,
	}
	logger := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	h := worker.Hedge{
		Requests: worker.Requests{Store: db, Scope: client.Scope, Deployment: client.Deployment},
		Chain:    client, Venue: crashAfterBuy{sim, sentinel}, VenueTag: venue.SimulatedVenueTag, Account: "simulated",
		Market: client.Market, ChainID: client.ChainID, Ticker: client.Ticker, Underlying: client.Underlying,
		PriceScale: client.PriceScale, CallTimeout: cfg.RPCTimeout, SignatureTTL: cfg.SignatureTTL,
		Now: time.Now, Logger: logger,
	}
	if err := loop(ctx, cfg.PollInterval, "hedgekeeper", client, logger, h.Run, nil); err != nil {
		t.Fatal(err)
	}
}

type anvilFixture struct {
	chainID         uint64
	ctx             context.Context
	dir, endpoint   string
	rpc             *ethclient.Client
	client          *chain.Client
	db              store.Store
	owner, borrower common.Address
	buyer, treasury common.Address
	market, relay   common.Address
	expiry          uint64
	keyPath         string
}

func startAnvil(t *testing.T) *anvilFixture {
	t.Helper()
	return startAnvilOnChain(t, 31337)
}

func startAnvilOnChain(t *testing.T, chainID uint64) *anvilFixture {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	t.Cleanup(cancel)
	listener, err := (&net.ListenConfig{}).Listen(ctx, "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().String()
	_, port, err := net.SplitHostPort(address)
	if err != nil {
		t.Fatal(err)
	}
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	startProcess(t, "anvil", append(os.Environ(), "RUST_LOG=error"), "--host", "127.0.0.1", "--port", port, "--hardfork", "cancun",
		"--chain-id", fmt.Sprint(chainID), "--slots-in-an-epoch", "1", "--quiet")
	endpoint := "http://" + address
	client, err := ethclient.DialContext(ctx, endpoint)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	waitFor(t, "anvil ready", func() bool {
		_, err := client.ChainID(ctx)
		return err == nil
	})
	fixture := &anvilFixture{ctx: ctx, dir: t.TempDir(), endpoint: endpoint, rpc: client, chainID: chainID}
	var accounts []common.Address
	fixture.call(t, &accounts, "eth_accounts")
	fixture.owner, fixture.borrower, fixture.buyer = accounts[0], accounts[1], accounts[2]
	return fixture
}

func (f *anvilFixture) deploy(t *testing.T) (config, *bindings.FloorMarket, common.Address) {
	t.Helper()
	key, err := crypto.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	f.treasury = crypto.PubkeyToAddress(key.PublicKey)
	f.keyPath = filepath.Join(f.dir, "anvil.key")
	if err := crypto.SaveECDSA(f.keyPath, key); err != nil {
		t.Fatal(err)
	}
	var result any
	f.call(t, &result, "anvil_setBalance", f.treasury, hexutil.EncodeBig(priceUnits(10)))
	usdc := f.create(t, "MockUSDC", f.owner)
	collateral := f.create(t, "MockTokenizedStock", f.owner, "Mock NVDA", "mNVDA")
	vault := f.create(t, "FloorVault", f.owner, usdc, big.NewInt(100_000_000_000))
	attestor := f.create(t, "HedgeAttestor", f.owner, []common.Address{f.treasury}, big.NewInt(1))
	f.relay = f.create(t, "RelayedView", f.owner)
	var ticker [32]byte
	copy(ticker[:], "NVDA")
	f.market = f.create(t, "FloorMarket", f.owner, f.owner, f.treasury, collateral, ticker, vault, attestor, f.relay,
		bindings.IFloorMarketParams{
			MinTerm: 3 * 24 * 3600, MaxTerm: 10 * 24 * 3600, RequestTimeout: 120,
			GracePeriod: 3600, SettlementDeadline: 7200, AuctionDuration: 3600, MaxMarkAge: 60,
			MinStrikeBps: 7000, MaxStrikeBps: 9500, BufferBps: 500, BorrowRateBps: 1000,
			AuctionStartBps: 10500, AuctionFloorBps: 5000, BorrowCap: big.NewInt(50_000_000_000),
			PerLoanCap: big.NewInt(10_000_000_000),
		})
	block, err := f.rpc.BlockNumber(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	f.invoke(t, f.owner, vault, "FloorVault", "setMarket", f.market)
	relay := bindings.NewRelayedView()
	f.send(t, f.owner, f.relay, relay.PackSetRelayer(f.treasury, true))
	for _, holder := range []common.Address{f.owner, f.treasury, f.borrower, f.buyer} {
		f.invoke(t, f.owner, usdc, "MockUSDC", "mint", holder, big.NewInt(10_000_000_000))
	}
	token := bindings.NewIERC20()
	f.send(t, f.owner, usdc, token.PackApprove(vault, big.NewInt(1_000_000_000)))
	f.invoke(t, f.owner, vault, "FloorVault", "deposit", big.NewInt(1_000_000_000), f.owner)
	for _, holder := range []common.Address{f.borrower, f.buyer} {
		f.send(t, holder, usdc, token.PackApprove(f.market, big.NewInt(1_000_000_000)))
	}
	f.invoke(t, f.owner, collateral, "MockTokenizedStock", "mint", f.borrower, priceUnits(10))
	f.send(t, f.borrower, collateral, token.PackApprove(f.market, priceUnits(10)))
	date := time.Now().UTC().Add(4 * 24 * time.Hour)
	expiry := time.Date(date.Year(), date.Month(), date.Day(), 20, 0, 0, 0, time.UTC)
	f.expiry = uint64(expiry.Unix())
	dbPath := filepath.Join(f.dir, "floor.bolt")
	f.db = store.New(dbPath)
	f.client, err = chain.New(f.ctx, f.rpc, new(big.Int).SetUint64(f.chainID), f.market, block, 2*time.Second, f.db, key, key)
	if err != nil {
		t.Fatal(err)
	}
	// Both loans have identical terms. CSV quotes deliberately have no venue reference.
	csv := filepath.Join(f.dir, "quotes.csv")
	row := fmt.Sprintf("underlying,strike,expiry,quantity,premium\nNVDA,%s,%s,%s,100000\n",
		priceUnits(90), expiry.Format(time.RFC3339), priceUnits(1))
	if err := os.WriteFile(csv, []byte(row), 0600); err != nil {
		t.Fatal(err)
	}
	return config{
		RPC: f.endpoint, ChainID: f.chainID, Market: f.market.Hex(), DeploymentBlock: block, StatePath: dbPath,
		Relay: f.relay.Hex(), StaticPrice: priceUnits(100).String(), QuoteCSVs: []string{csv},
		RPCTimeout: 10 * time.Second, PollInterval: 50 * time.Millisecond, SignatureTTL: 30 * time.Second,
		QuoteTTL: 15 * time.Second, MarkInterval: 15 * time.Second, MarkSource: "static", Volatility: 0.6,
	}, bindings.NewFloorMarket(), usdc
}

func (f *anvilFixture) environment(t *testing.T, c config) []string {
	t.Helper()
	path := filepath.Join(f.dir, "keeper.yaml")
	content := fmt.Sprintf(`rpc_url: %q
chain_id: %d
market: %q
deployment_block: %d
state_path: %q
simulated_settlement_relay: %q
static_price: %q
quote_csvs: [%q]
poll_interval: 50ms
rpc_timeout: 10s
mark_interval: 15s
`, c.RPC, c.ChainID, c.Market, c.DeploymentBlock, c.StatePath, c.Relay, c.StaticPrice, c.QuoteCSVs[0])
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	var env []string
	for _, entry := range os.Environ() {
		if !strings.HasPrefix(entry, "FLOOR_") {
			env = append(env, entry)
		}
	}
	return append(env, "FLOOR_KEEPER_CONFIG="+path, "FLOOR_SIGNER_KEY_FILE="+f.keyPath, "FLOOR_TX_KEY_FILE="+f.keyPath)
}

func (f *anvilFixture) purchase(t *testing.T, id int64) *worker.Purchase {
	t.Helper()
	key, err := venue.NewPurchaseID(f.client.ChainID, f.market, big.NewInt(id))
	if err != nil {
		t.Fatal(err)
	}
	purchase, found, err := store.Read[worker.Purchase](f.ctx, f.db, "hedge-purchases/"+f.client.Scope,
		key.SimulatedSettlementRef())
	if err != nil {
		t.Fatal(err)
	}
	if !found {
		return nil
	}
	return &purchase
}

func (f *anvilFixture) waitMark(t *testing.T, want *big.Int) {
	t.Helper()
	waitFor(t, "relayed mark "+want.String(), func() bool {
		mark, err := f.client.ReadMark(f.ctx, f.relay, f.client.Ticker, nil)
		return err == nil && mark.Price.Cmp(want) == 0
	})
}

func (f *anvilFixture) balance(t *testing.T, token, holder common.Address) *big.Int {
	t.Helper()
	var out hexutil.Bytes
	f.call(t, &out, "eth_call", map[string]any{"to": token, "data": hexutil.Bytes(bindings.NewIERC20().PackBalanceOf(holder))}, "latest")
	got, err := bindings.NewIERC20().UnpackBalanceOf(out)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func (f *anvilFixture) create(t *testing.T, contract string, args ...any) common.Address {
	t.Helper()
	parsed, bytecode := artifact(t, contract)
	encoded, err := parsed.Pack("", args...)
	if err != nil {
		t.Fatalf("pack %s constructor: %v", contract, err)
	}
	return f.send(t, f.owner, common.Address{}, append(bytecode, encoded...)).ContractAddress
}

func (f *anvilFixture) invoke(t *testing.T, from, target common.Address, contract, method string, args ...any) {
	t.Helper()
	parsed, _ := artifact(t, contract)
	input, err := parsed.Pack(method, args...)
	if err != nil {
		t.Fatalf("pack %s.%s: %v", contract, method, err)
	}
	f.send(t, from, target, input)
}

func artifact(t *testing.T, contract string) (abi.ABI, []byte) {
	t.Helper()
	path := filepath.Join("../../../contracts/out", contract+".sol", contract+".json")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s (run make -C keeper integration): %v", contract, err)
	}
	var foundry struct {
		ABI      json.RawMessage `json:"abi"`
		Bytecode struct {
			Object string `json:"object"`
		} `json:"bytecode"`
	}
	if err := json.Unmarshal(data, &foundry); err != nil {
		t.Fatal(err)
	}
	parsed, err := abi.JSON(strings.NewReader(string(foundry.ABI)))
	if err != nil {
		t.Fatal(err)
	}
	bytecode, err := hex.DecodeString(strings.TrimPrefix(foundry.Bytecode.Object, "0x"))
	if err != nil {
		t.Fatal(err)
	}
	return parsed, bytecode
}

func (f *anvilFixture) send(t *testing.T, from, target common.Address, data []byte) *types.Receipt {
	t.Helper()
	call := map[string]any{"from": from, "data": hexutil.Bytes(data)}
	if target != (common.Address{}) {
		call["to"] = target
	}
	var hash common.Hash
	f.call(t, &hash, "eth_sendTransaction", call)
	var receipt *types.Receipt
	waitFor(t, "receipt "+hash.String(), func() bool {
		var err error
		receipt, err = f.rpc.TransactionReceipt(f.ctx, hash)
		if err != nil && !errors.Is(err, ethereum.NotFound) {
			t.Fatal(err)
		}
		return receipt != nil
	})
	if receipt.Status != types.ReceiptStatusSuccessful {
		t.Fatalf("transaction %s reverted", hash)
	}
	return receipt
}

func (f *anvilFixture) mine(t *testing.T, blocks uint64) {
	t.Helper()
	var out any
	f.call(t, &out, "anvil_mine", hexutil.EncodeUint64(blocks), "0x1")
}

func (f *anvilFixture) warp(t *testing.T, at uint64) {
	t.Helper()
	var out any
	f.call(t, &out, "evm_setNextBlockTimestamp", at)
	f.mine(t, 1)
}

func (f *anvilFixture) call(t *testing.T, into any, method string, args ...any) {
	t.Helper()
	ctx, cancel := context.WithTimeout(f.ctx, 3*time.Second)
	defer cancel()
	if err := f.rpc.Client().CallContext(ctx, into, method, args...); err != nil {
		t.Fatalf("%s: %v", method, err)
	}
}

func startProcess(t *testing.T, executable string, env []string, args ...string) *exec.Cmd {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), executable, args...)
	cmd.Env = env
	logPath := filepath.Join(t.TempDir(), "process.log")
	logFile, err := os.Create(logPath)
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stdout, cmd.Stderr = logFile, logFile
	err = cmd.Start()
	_ = logFile.Close()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		stopProcess(cmd)
		if t.Failed() {
			out, _ := os.ReadFile(logPath)
			t.Logf("%s output:\n%s", filepath.Base(executable), out)
		}
	})
	return cmd
}

func stopProcess(cmd *exec.Cmd) {
	if cmd != nil && cmd.ProcessState == nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}
}

func waitFor(t *testing.T, description string, condition func() bool) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); {
		if condition() {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", description)
}

func priceUnits(n int64) *big.Int {
	return new(big.Int).Mul(big.NewInt(n), big.NewInt(1_000_000_000_000_000_000))
}

func postFixtureMark(t *testing.T, f *anvilFixture, price int64) {
	t.Helper()
	head, err := f.client.Head(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.client.PostMark(f.ctx, f.relay, bindings.IMarketViewMark{
		Price: priceUnits(price), CoreTimestamp: head.Time,
	}); err != nil {
		t.Fatal(err)
	}
}

func fixtureTxSlot(t *testing.T, f *anvilFixture) string {
	t.Helper()
	genesis, err := f.rpc.HeaderByNumber(f.ctx, new(big.Int))
	if err != nil {
		t.Fatal(err)
	}
	return f.client.ChainID.String() + "/" + genesis.Hash().Hex() + "/" + f.treasury.Hex()
}
