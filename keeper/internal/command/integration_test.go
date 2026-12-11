//go:build integration

package command

import (
	"bufio"
	"bytes"
	"context"
	"encoding/csv"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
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

	"github.com/crede-finance/floor/keeper/internal/bindings"
	"github.com/crede-finance/floor/keeper/internal/chain"
	"github.com/crede-finance/floor/keeper/internal/store"
	"github.com/crede-finance/floor/keeper/internal/venue"
	"github.com/crede-finance/floor/keeper/internal/worker"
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

func TestAnvilRejectsJournalReplayAfterPostDeploymentRollback(t *testing.T) {
	f := startAnvil(t)
	_, market, _ := f.deploy(t)
	postFixtureMark(t, f, 100)
	f.waitMark(t, priceUnits(100))
	f.mine(t, 5)
	if err := f.client.ResumeTransactions(f.ctx, false); err != nil {
		t.Fatal(err)
	}

	var snapshot string
	f.call(t, &snapshot, "evm_snapshot")
	request := func(strike int64) *types.Receipt {
		return f.send(t, f.borrower, f.market, market.PackRequestLoan(
			priceUnits(1), priceUnits(strike), f.expiry, big.NewInt(50_000_000), big.NewInt(100_000)))
	}
	first := request(90)
	f.mine(t, 5)
	worker := worker.Hedge{
		Requests: worker.Requests{Store: f.db, Scope: f.client.Scope, Deployment: f.client.Deployment},
		Chain:    f.client, Market: f.market, ChainID: f.client.ChainID, Logger: slog.New(slog.DiscardHandler),
	}
	// Keep the event in the queue by making the finalized request ineligible for funding.
	f.invoke(t, f.owner, f.market, "FloorMarket", "pause")
	f.mine(t, 5)
	if err := worker.Run(f.ctx); err != nil {
		t.Fatal(err)
	}
	var result any
	f.call(t, &result, "evm_setAutomine", false)
	postFixtureMark(t, f, 99)
	signed := fixtureSignedTransaction(t, f)

	var reverted bool
	f.call(t, &reverted, "evm_revert", snapshot)
	if !reverted {
		t.Fatal("could not restore the post-deployment snapshot")
	}
	f.call(t, &result, "anvil_dropAllTransactions")
	f.call(t, &result, "evm_setAutomine", true)
	second := request(89)
	if first.BlockHash == second.BlockHash {
		t.Fatal("fixture did not replace the request block")
	}
	f.mine(t, 20)
	restarted := restartFixtureClient(t, f)
	if err := restarted.VerifyDeployment(f.ctx); err != nil {
		t.Fatalf("creation anchor changed during post-deployment rollback: %v", err)
	}
	if err := restarted.ResumeTransactions(f.ctx, false); !errors.Is(err, chain.ErrRequestHistory) {
		t.Fatalf("journal replay should reject a replaced finalized scan: %v", err)
	}
	if _, err := f.rpc.TransactionReceipt(f.ctx, signed.Hash()); !errors.Is(err, ethereum.NotFound) {
		t.Fatalf("journaled action reached a block after rollback: %v", err)
	}
	worker.Chain = restarted
	if err := worker.Run(f.ctx); !errors.Is(err, chain.ErrRequestHistory) {
		t.Fatalf("work pass should reject a replaced finalized scan: %v", err)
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

func TestAnvilSharedSenderVerifiesJournalOriginMarket(t *testing.T) {
	f := startAnvil(t)
	_, market, _ := f.deploy(t)
	key, err := crypto.LoadECDSA(f.keyPath)
	if err != nil {
		t.Fatal(err)
	}
	other := *f
	other.dir = t.TempDir()
	other.deploy(t)
	shared, err := chain.New(f.ctx, f.rpc, f.client.ChainID, other.market, other.client.Deployment,
		time.Second, f.db, key, key)
	if err != nil {
		t.Fatal(err)
	}
	postFixtureMark(t, f, 100)
	f.waitMark(t, priceUnits(100))
	f.mine(t, 5)
	if err := f.client.ResumeTransactions(f.ctx, false); err != nil {
		t.Fatal(err)
	}
	var snapshot string
	f.call(t, &snapshot, "evm_snapshot")
	f.send(t, f.borrower, f.market, market.PackRequestLoan(
		priceUnits(1), priceUnits(90), f.expiry, big.NewInt(50_000_000), big.NewInt(100_000)))
	f.invoke(t, f.owner, f.market, "FloorMarket", "pause")
	f.mine(t, 5)
	hedge := worker.Hedge{
		Requests: worker.Requests{Store: f.db, Scope: f.client.Scope, Deployment: f.client.Deployment},
		Chain:    f.client, Market: f.market, ChainID: f.client.ChainID, Logger: slog.New(slog.DiscardHandler),
	}
	if err := hedge.Run(f.ctx); err != nil {
		t.Fatal(err)
	}
	var result any
	f.call(t, &result, "evm_setAutomine", false)
	postFixtureMark(t, f, 99)
	signed := fixtureSignedTransaction(t, f)

	// The shared sender can recover another market's journal on the same history.
	f.call(t, &result, "anvil_dropAllTransactions")
	if err := shared.ResumeTransactions(f.ctx, false); err != nil {
		t.Fatalf("replay on canonical originating history: %v", err)
	}
	f.mine(t, 1)
	if receipt, err := f.rpc.TransactionReceipt(f.ctx, signed.Hash()); err != nil || receipt.Status != types.ReceiptStatusSuccessful {
		t.Fatalf("canonical journal action was not mined: %v", err)
	}

	var reverted bool
	f.call(t, &reverted, "evm_revert", snapshot)
	if !reverted {
		t.Fatal("could not restore snapshot shared by both deployments")
	}
	f.call(t, &result, "anvil_dropAllTransactions")
	f.call(t, &result, "evm_setAutomine", true)
	f.mine(t, 20)
	if err := f.client.VerifyDeployment(f.ctx); err != nil {
		t.Fatalf("origin market creation was rolled back: %v", err)
	}
	if err := shared.VerifyDeployment(f.ctx); err != nil {
		t.Fatalf("current market creation was rolled back: %v", err)
	}
	if err := shared.ResumeTransactions(f.ctx, false); !errors.Is(err, chain.ErrRequestHistory) {
		t.Fatalf("expected journal origin history error: %v", err)
	}
	if got := fixtureSignedTransaction(t, f); got.Hash() != signed.Hash() {
		t.Fatal("history mismatch changed the durable journal entry")
	}
	f.mine(t, 1)
	if _, err := f.rpc.TransactionReceipt(f.ctx, signed.Hash()); !errors.Is(err, ethereum.NotFound) {
		t.Fatalf("origin market journal was replayed after rollback: %v", err)
	}
}

func TestAnvilQuarantinesUnanchoredLegacyJournal(t *testing.T) {
	for _, format := range []string{"raw-only", "without-creation", "without-scope"} {
		t.Run(format, func(t *testing.T) {
			f := startAnvil(t)
			f.deploy(t)
			var result any
			f.call(t, &result, "evm_setAutomine", false)
			postFixtureMark(t, f, 100)
			signed := fixtureSignedTransaction(t, f)
			slot := fixtureTxSlot(t, f)
			if err := f.db.Update(f.ctx, func(tx store.Tx) error {
				var entry map[string]json.RawMessage
				if _, err := tx.Get("pending-transactions", slot, &entry); err != nil {
					return fmt.Errorf("read journal fixture: %w", err)
				}
				switch format {
				case "raw-only":
					return tx.Put("pending-transactions", slot, entry["Raw"])
				case "without-creation":
					delete(entry, "Deployment")
				case "without-scope":
					delete(entry, "Scope")
				}
				return tx.Put("pending-transactions", slot, entry)
			}); err != nil {
				t.Fatal(err)
			}
			f.call(t, &result, "anvil_dropAllTransactions")
			if err := restartFixtureClient(t, f).ResumeTransactions(f.ctx, false); err != nil {
				t.Fatal(err)
			}
			f.mine(t, 1)
			if _, err := f.rpc.TransactionReceipt(f.ctx, signed.Hash()); !errors.Is(err, ethereum.NotFound) {
				t.Fatalf("unanchored bytes reached a block: %v", err)
			}
			entries, err := store.Each[struct{ Raw []byte }](f.ctx, f.db, "orphaned-transactions/pending-transactions")
			want, encodeErr := signed.MarshalBinary()
			if err != nil || encodeErr != nil || len(entries) != 1 || !bytes.Equal(entries[0].Raw, want) {
				t.Fatalf("legacy signed bytes missing from quarantine: count=%d err=%v encodeErr=%v", len(entries), err, encodeErr)
			}
		})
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
	var hedgeLog, obsAddr string
	var originalFill venue.Fill
	if !crash {
		hedgeEnv := env
		if reorg {
			obsAddr = freeLoopbackAddr(t)
			hedgeEnv = append(slices.Clone(env), "FLOOR_OBSERVABILITY_ADDR="+obsAddr)
		}
		hedge, hedgeLog = startProcessWithLog(t, filepath.Join(bin, "hedgekeeper"), hedgeEnv)
	}

	if reorg {
		waitFor(t, "hedgekeeper initial successful pass", func() bool {
			n, ok := successfulPasses(t, obsAddr)
			return ok && n >= 1
		})
		var snapshot string
		fixture.call(t, &snapshot, "evm_snapshot")
		removed := fixture.send(t, fixture.borrower, fixture.market, market.PackRequestLoan(
			priceUnits(2), priceUnits(90), fixture.expiry, big.NewInt(50_000_000), big.NewInt(100_000)))
		finalized, err := fixture.client.Finalized(fixture.ctx)
		if err != nil || finalized.Number.Cmp(removed.BlockNumber) >= 0 {
			t.Fatalf("fixture request was not unfinalized: head=%v err=%v", finalized, err)
		}
		var before uint64
		waitFor(t, "hedgekeeper pass baseline", func() bool {
			var ok bool
			before, ok = successfulPasses(t, obsAddr)
			return ok
		})
		waitFor(t, "hedgekeeper passes while request is unfinalized", func() bool {
			n, ok := successfulPasses(t, obsAddr)
			return ok && n >= before+3
		})
		first := fixture.purchase(t, 1)
		if first != nil {
			t.Fatalf("unfinalized request authorized a purchase: %+v", first)
		}
		id1, err := venue.NewPurchaseID(fixture.client.ChainID, fixture.market, big.NewInt(1))
		if err != nil {
			t.Fatal(err)
		}
		logBytes, err := os.ReadFile(hedgeLog)
		if err != nil {
			t.Fatal(err)
		}
		logText := string(logBytes)
		if strings.Contains(logText, "hedge execution recorded") || strings.Contains(logText, id1.Key()) {
			t.Fatalf("unfinalized request produced hedgekeeper purchase log:\n%s", logText)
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
	cmd, _ := startProcessWithLog(t, executable, env, args...)
	return cmd
}

func startProcessWithLog(t *testing.T, executable string, env []string, args ...string) (*exec.Cmd, string) {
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
	return cmd, logPath
}

func freeLoopbackAddr(t *testing.T) string {
	t.Helper()
	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().String()
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	return address
}

func successfulPasses(t *testing.T, addr string) (uint64, bool) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://"+addr+"/metrics", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, false
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return 0, false
	}
	var total, failed uint64
	var haveTotal, haveFailed bool
	scanner := bufio.NewScanner(resp.Body)
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) != 2 {
			continue
		}
		switch fields[0] {
		case "floor_keeper_passes_total":
			if v, err := strconv.ParseUint(fields[1], 10, 64); err == nil {
				total, haveTotal = v, true
			}
		case "floor_keeper_failed_passes_total":
			if v, err := strconv.ParseUint(fields[1], 10, 64); err == nil {
				failed, haveFailed = v, true
			}
		}
	}
	if err := scanner.Err(); err != nil || !haveTotal || !haveFailed || total < failed {
		return 0, false
	}
	return total - failed, true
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

func TestAnvilReplacesUnderpricedJournalEntry(t *testing.T) {
	for _, stale := range []bool{false, true} {
		t.Run(fmt.Sprintf("stale=%t", stale), func(t *testing.T) {
			f := startAnvil(t)
			f.deploy(t)
			relay := bindings.NewRelayedView()
			f.send(t, f.owner, f.relay, relay.PackSetRelayer(f.owner, true))
			head, err := f.client.Head(f.ctx)
			if err != nil {
				t.Fatal(err)
			}
			nonce, err := f.rpc.NonceAt(f.ctx, f.treasury, nil)
			if err != nil {
				t.Fatal(err)
			}
			var result any
			f.call(t, &result, "evm_setAutomine", false)
			if err := f.client.PostMark(f.ctx, f.relay, bindings.IMarketViewMark{
				Price: priceUnits(100), CoreTimestamp: head.Time,
			}); err != nil {
				t.Fatal(err)
			}
			f.call(t, &result, "anvil_setNextBlockBaseFeePerGas", "0x174876e800")
			f.mine(t, 1)
			afterShock, err := f.rpc.NonceAt(f.ctx, f.treasury, nil)
			if err != nil || afterShock != nonce {
				t.Fatalf("fixture mined the old transaction: nonce=%d, err=%v", afterShock, err)
			}
			want := priceUnits(100)
			if stale {
				f.call(t, &result, "evm_setAutomine", true)
				want = priceUnits(90)
				f.send(t, f.owner, f.relay, relay.PackPostMark(f.client.Ticker, want, 0, head.Time+1))
			}
			// Resume from a fresh client and the same database.
			cfgKey, err := crypto.LoadECDSA(f.keyPath)
			if err != nil {
				t.Fatal(err)
			}
			restarted, err := chain.New(f.ctx, f.rpc, f.client.ChainID, f.market, f.client.Deployment,
				2*time.Second, f.db, cfgKey, cfgKey)
			if err != nil {
				t.Fatal(err)
			}
			if err := restarted.ResumeTransactions(f.ctx, false); err != nil {
				t.Fatalf("recover underpriced transaction: %v", err)
			}
			f.mine(t, 2)
			f.waitMark(t, want)
			if err := restarted.ResumeTransactions(f.ctx, false); err != nil {
				t.Fatal(err)
			}
			includedNonce, err := f.rpc.NonceAt(f.ctx, f.treasury, nil)
			if err != nil || includedNonce != nonce+1 {
				t.Fatalf("same nonce was not released: before=%d after=%d err=%v", nonce, includedNonce, err)
			}
			next, err := restarted.Head(f.ctx)
			if err != nil {
				t.Fatal(err)
			}
			if err := restarted.PostMark(f.ctx, f.relay, bindings.IMarketViewMark{
				Price: priceUnits(85), CoreTimestamp: next.Time,
			}); err != nil {
				t.Fatalf("journal blocked the next action: %v", err)
			}
			f.mine(t, 2)
			f.waitMark(t, priceUnits(85))
		})
	}
}

func TestAnvilRestoresRemovedPredecessor(t *testing.T) {
	f := startAnvil(t)
	f.deploy(t)
	var snapshot string
	f.call(t, &snapshot, "evm_snapshot")
	postFixtureMark(t, f, 100)
	f.waitMark(t, priceUnits(100))
	if err := f.client.ResumeTransactions(f.ctx, false); err != nil {
		t.Fatal(err)
	}
	var result any
	f.call(t, &result, "evm_setAutomine", false)
	postFixtureMark(t, f, 90)
	var reverted bool
	f.call(t, &reverted, "evm_revert", snapshot)
	if !reverted {
		t.Fatal("revert fixture snapshot")
	}
	f.call(t, &result, "anvil_dropAllTransactions")
	nonce, err := f.rpc.PendingNonceAt(f.ctx, f.treasury)
	if err != nil || nonce != 0 {
		t.Fatalf("fixture did not remove both transactions: nonce=%d err=%v", nonce, err)
	}
	restarted := restartFixtureClient(t, f)
	for range 3 {
		err := restarted.ResumeTransactions(f.ctx, false)
		if err != nil && !errors.Is(err, chain.ErrTxPending) {
			t.Fatal(err)
		}
		f.mine(t, 1)
	}
	f.waitMark(t, priceUnits(90))
	nonce, err = f.rpc.NonceAt(f.ctx, f.treasury, nil)
	if err != nil || nonce != 2 {
		t.Fatalf("journal failed to restore both nonces: nonce=%d err=%v", nonce, err)
	}
	f.mine(t, 5)
	// One pass archives the successor. Another prunes it once its nonce is finalized.
	for range 2 {
		if err := restarted.ResumeTransactions(f.ctx, false); err != nil {
			t.Fatal(err)
		}
	}
	archive := "unfinalized-transactions/" + fixtureTxSlot(t, f)
	if err := f.db.View(f.ctx, func(tx store.Tx) error {
		if last := tx.LastKey(archive); last != "" {
			return fmt.Errorf("finalized transaction remained in the journal at %s", last)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestAnvilRebroadcastsAffordableOriginal(t *testing.T) {
	for _, proposed := range []bool{false, true} {
		t.Run(fmt.Sprintf("rejected_proposal=%t", proposed), func(t *testing.T) {
			testAffordableOriginal(t, proposed)
		})
	}
}

func testAffordableOriginal(t *testing.T, proposed bool) {
	t.Helper()
	f := startAnvil(t)
	f.deploy(t)
	var result any
	f.call(t, &result, "evm_setAutomine", false)
	postFixtureMark(t, f, 100)
	slot := fixtureTxSlot(t, f)
	// Age the pending journal entry so recovery considers a replacement immediately.
	var signed types.Transaction
	var rejected *types.Transaction
	if err := f.db.Update(f.ctx, func(tx store.Tx) error {
		var entry map[string]json.RawMessage
		found, err := tx.Get("pending-transactions", slot, &entry)
		if err != nil || !found {
			return fmt.Errorf("read pending transaction: found=%t err=%w", found, err)
		}
		var raw []byte
		if err := json.Unmarshal(entry["Raw"], &raw); err != nil {
			return fmt.Errorf("read original transaction bytes: %w", err)
		}
		if err := signed.UnmarshalBinary(raw); err != nil {
			return fmt.Errorf("decode original transaction: %w", err)
		}
		aged, err := json.Marshal(time.Now().Add(-time.Minute))
		if err != nil {
			return fmt.Errorf("age original transaction: %w", err)
		}
		entry["SignedAt"] = aged
		if proposed {
			rejected = signFixtureReplacement(t, f, &signed)
			raw, err := rejected.MarshalBinary()
			if err != nil {
				return fmt.Errorf("encode rejected proposal: %w", err)
			}
			entry["Proposed"], err = json.Marshal(struct{ Raw []byte }{raw})
			if err != nil {
				return fmt.Errorf("persist rejected proposal: %w", err)
			}
		}
		return tx.Put("pending-transactions", slot, entry)
	}); err != nil {
		t.Fatal(err)
	}
	f.call(t, &result, "anvil_dropAllTransactions")
	f.call(t, &result, "anvil_setBalance", f.treasury, hexutil.EncodeBig(signed.Cost()))
	if proposed {
		if err := f.rpc.SendTransaction(f.ctx, rejected); err == nil ||
			!strings.Contains(strings.ToLower(err.Error()), "insufficient funds") {
			t.Fatalf("fixture did not reject the unaffordable proposal: %v", err)
		}
	}
	restarted := restartFixtureClient(t, f)
	if err := restarted.ResumeTransactions(f.ctx, false); err != nil {
		t.Fatalf("recover affordable original: %v", err)
	}
	f.mine(t, 1)
	if _, err := f.rpc.TransactionReceipt(f.ctx, signed.Hash()); err != nil {
		t.Fatalf("affordable original was stranded: %v", err)
	}
	f.waitMark(t, priceUnits(100))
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

func restartFixtureClient(t *testing.T, f *anvilFixture) *chain.Client {
	t.Helper()
	key, err := crypto.LoadECDSA(f.keyPath)
	if err != nil {
		t.Fatal(err)
	}
	client, err := chain.New(f.ctx, f.rpc, f.client.ChainID, f.market, f.client.Deployment, 2*time.Second, f.db, key, key)
	if err != nil {
		t.Fatal(err)
	}
	return client
}

func signFixtureReplacement(t *testing.T, f *anvilFixture, original *types.Transaction) *types.Transaction {
	t.Helper()
	return signFixtureBid(t, f, original, new(big.Int).Lsh(original.GasFeeCap(), 1), new(big.Int).Lsh(original.GasTipCap(), 1))
}

func signFixtureBid(t *testing.T, f *anvilFixture, original *types.Transaction, feeCap, tip *big.Int) *types.Transaction {
	t.Helper()
	key, err := crypto.LoadECDSA(f.keyPath)
	if err != nil {
		t.Fatal(err)
	}
	candidate := types.NewTx(&types.DynamicFeeTx{
		ChainID: original.ChainId(), Nonce: original.Nonce(), To: original.To(), Gas: original.Gas(),
		Value: original.Value(), Data: original.Data(), GasFeeCap: feeCap, GasTipCap: tip,
	})
	signed, err := types.SignTx(candidate, types.LatestSignerForChainID(original.ChainId()), key)
	if err != nil {
		t.Fatal(err)
	}
	return signed
}

func fixtureTxSlot(t *testing.T, f *anvilFixture) string {
	t.Helper()
	genesis, err := f.rpc.HeaderByNumber(f.ctx, new(big.Int))
	if err != nil {
		t.Fatal(err)
	}
	return f.client.ChainID.String() + "/" + genesis.Hash().Hex() + "/" + f.treasury.Hex()
}

func TestAnvilWaitsForUnjournaledPredecessorFinality(t *testing.T) {
	f := startAnvil(t)
	f.deploy(t)
	var out any
	f.call(t, &out, "anvil_impersonateAccount", f.treasury)
	head, err := f.client.Head(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	relay := bindings.NewRelayedView()
	receipt := f.send(t, f.treasury, f.relay, relay.PackPostMark(f.client.Ticker, priceUnits(100), 0, head.Time))
	finalized, err := f.client.Finalized(f.ctx)
	if err != nil || finalized.Number.Cmp(receipt.BlockNumber) >= 0 {
		t.Fatalf("fixture predecessor already finalized: %v", err)
	}
	next := bindings.IMarketViewMark{Price: priceUnits(90), CoreTimestamp: head.Time + 1}
	if err := f.client.PostMark(f.ctx, f.relay, next); !errors.Is(err, chain.ErrTxPending) {
		t.Fatalf("signed a successor of an unfinalized external nonce: %v", err)
	}
	f.mine(t, 5)
	if err := f.client.PostMark(f.ctx, f.relay, next); err != nil {
		t.Fatalf("finalized external predecessor still blocks signing: %v", err)
	}
	f.waitMark(t, priceUnits(90))
}

func TestAnvilReplacementFitsAffordableFeeCap(t *testing.T) {
	f := startAnvil(t)
	f.deploy(t)
	var out any
	f.call(t, &out, "evm_setAutomine", false)
	postFixtureMark(t, f, 100)
	original := fixtureSignedTransaction(t, f)
	f.call(t, &out, "anvil_dropAllTransactions")
	f.call(t, &out, "anvil_setNextBlockBaseFeePerGas", "0x174876e800")
	f.mine(t, 1)
	head, err := f.client.Head(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	tip, err := f.rpc.SuggestGasTipCap(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	feeCap := new(big.Int).Add(head.BaseFee, tip)
	balance := new(big.Int).Mul(feeCap, new(big.Int).SetUint64(original.Gas()))
	f.call(t, &out, "anvil_setBalance", f.treasury, hexutil.EncodeBig(balance))
	if err := f.client.ResumeTransactions(f.ctx, false); err != nil {
		t.Fatalf("affordable replacement failed: %v", err)
	}
	replacement := fixtureSignedTransaction(t, f)
	if replacement.Nonce() != original.Nonce() || string(replacement.Data()) != string(original.Data()) ||
		replacement.GasFeeCap().Cmp(feeCap) > 0 || replacement.Hash() == original.Hash() {
		t.Fatal("replacement did not preserve the action at an affordable fee")
	}
	f.mine(t, 2)
	f.waitMark(t, priceUnits(100))
}

func TestAnvilDoesNotBumpRepeatedlyOnUnchangedHead(t *testing.T) {
	f := startAnvil(t)
	f.deploy(t)
	var out any
	f.call(t, &out, "evm_setAutomine", false)
	postFixtureMark(t, f, 100)
	original := fixtureSignedTransaction(t, f)
	slot := fixtureTxSlot(t, f)
	for range 4 {
		if err := f.db.Update(f.ctx, func(tx store.Tx) error {
			var entry map[string]json.RawMessage
			found, err := tx.Get("pending-transactions", slot, &entry)
			if err != nil || !found {
				return fmt.Errorf("read journal entry: found=%t err=%w", found, err)
			}
			entry["SignedAt"] = json.RawMessage(`"2000-01-01T00:00:00Z"`)
			return tx.Put("pending-transactions", slot, entry)
		}); err != nil {
			t.Fatal(err)
		}
		if err := f.client.ResumeTransactions(f.ctx, false); err != nil && !errors.Is(err, chain.ErrTxPending) {
			t.Fatal(err)
		}
	}
	if got := fixtureSignedTransaction(t, f); got.Hash() != original.Hash() {
		t.Fatalf("raised fees on unchanged head: original tip=%s current tip=%s", original.GasTipCap(), got.GasTipCap())
	}
}

func fixtureSignedTransaction(t *testing.T, f *anvilFixture) *types.Transaction {
	t.Helper()
	entry, found, err := store.Read[struct{ Raw []byte }](f.ctx, f.db, "pending-transactions", fixtureTxSlot(t, f))
	if err != nil || !found {
		t.Fatalf("read signed journal entry: found=%t err=%v", found, err)
	}
	var signed types.Transaction
	if err := signed.UnmarshalBinary(entry.Raw); err != nil {
		t.Fatal(err)
	}
	return &signed
}

func TestAnvilRecoveryReplacesInsufficientGasBeforeReplay(t *testing.T) {
	f := startAnvil(t)
	f.deploy(t)
	var result any
	f.call(t, &result, "evm_setAutomine", false)
	postFixtureMark(t, f, 100)
	original := fixtureSignedTransaction(t, f)
	key, err := crypto.LoadECDSA(f.keyPath)
	if err != nil {
		t.Fatal(err)
	}
	const shortGas = 25_000
	short, err := types.SignTx(types.NewTx(&types.DynamicFeeTx{
		ChainID: original.ChainId(), Nonce: original.Nonce(), To: original.To(), Gas: shortGas,
		Value: original.Value(), Data: original.Data(), GasFeeCap: original.GasFeeCap(), GasTipCap: original.GasTipCap(),
	}), types.LatestSignerForChainID(original.ChainId()), key)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := short.MarshalBinary()
	if err != nil {
		t.Fatal(err)
	}
	rawJSON, err := json.Marshal(raw)
	if err != nil {
		t.Fatal(err)
	}
	slot := fixtureTxSlot(t, f)
	if err := f.db.Update(f.ctx, func(tx store.Tx) error {
		var entry map[string]json.RawMessage
		found, err := tx.Get("pending-transactions", slot, &entry)
		if err != nil || !found {
			return fmt.Errorf("read journal: found=%t err=%w", found, err)
		}
		entry["Raw"] = rawJSON
		return tx.Put("pending-transactions", slot, entry)
	}); err != nil {
		t.Fatal(err)
	}
	f.call(t, &result, "anvil_dropAllTransactions")
	f.mine(t, 1)
	if err := f.client.ResumeTransactions(f.ctx, false); err != nil {
		t.Fatalf("recover insufficient allowance: %v", err)
	}
	replacement := fixtureSignedTransaction(t, f)
	if replacement.Gas() <= shortGas || replacement.Nonce() != short.Nonce() {
		t.Fatalf("gas replacement = %d at nonce %d", replacement.Gas(), replacement.Nonce())
	}
	f.mine(t, 1)
	receipt, err := f.rpc.TransactionReceipt(f.ctx, replacement.Hash())
	if err != nil || receipt.Status != types.ReceiptStatusSuccessful {
		t.Fatalf("replacement receipt=%+v err=%v", receipt, err)
	}
	if _, err := f.rpc.TransactionReceipt(f.ctx, short.Hash()); !errors.Is(err, ethereum.NotFound) {
		t.Fatalf("insufficient-gas bytes reached a block: %v", err)
	}
}

func TestAnvilPricesCancellationAgainstRetainedPendingBid(t *testing.T) {
	f := startAnvil(t)
	f.deploy(t)
	relay := bindings.NewRelayedView()
	f.send(t, f.owner, f.relay, relay.PackSetRelayer(f.owner, true))

	var out any
	f.call(t, &out, "evm_setAutomine", false)
	postFixtureMark(t, f, 100)
	preferred := fixtureSignedTransaction(t, f)
	bump := func(fee *big.Int) *big.Int {
		return new(big.Int).Add(fee, new(big.Int).Quo(fee, big.NewInt(10)))
	}
	retained := signFixtureBid(t, f, preferred, bump(preferred.GasFeeCap()), bump(preferred.GasTipCap()))

	f.call(t, &out, "anvil_dropAllTransactions")
	f.call(t, &out, "evm_setAutomine", true)
	head, err := f.client.Head(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	f.send(t, f.owner, f.relay, relay.PackPostMark(f.client.Ticker, priceUnits(90), 0, head.Time))
	f.call(t, &out, "evm_setAutomine", false)

	setFixtureJournalCandidate(t, f, "Previous", retained, head.Number)
	// This proposal was signed before the external mark made its original action obsolete.
	setFixtureJournalCandidate(t, f, "Proposed", signFixtureReplacement(t, f, preferred), head.Number)
	if err := f.rpc.SendTransaction(f.ctx, retained); err != nil {
		t.Fatal(err)
	}
	_, pending, err := f.rpc.TransactionByHash(f.ctx, retained.Hash())
	if err != nil || !pending {
		t.Fatalf("retained bid must be pending: %t, %v", pending, err)
	}
	restarted := restartFixtureClient(t, f)
	if err := restarted.ResumeTransactions(f.ctx, false); err != nil {
		t.Fatalf("replace obsolete retained bid: %v", err)
	}
	cancel := fixtureSignedTransaction(t, f)
	if cancel.Nonce() != retained.Nonce() || cancel.To() == nil || *cancel.To() != f.treasury ||
		len(cancel.Data()) != 0 || cancel.GasTipCap().Cmp(bump(retained.GasTipCap())) < 0 ||
		cancel.GasFeeCap().Cmp(bump(retained.GasFeeCap())) < 0 {
		t.Fatalf("cancellation did not replace the actual pending bid: tip=%s cap=%s", cancel.GasTipCap(), cancel.GasFeeCap())
	}
	f.mine(t, 1)
	receipt, err := f.rpc.TransactionReceipt(f.ctx, cancel.Hash())
	if err != nil || receipt.Status != types.ReceiptStatusSuccessful {
		t.Fatalf("cancellation did not mine successfully: %v", err)
	}
	f.waitMark(t, priceUnits(90))
}

func TestAnvilResendsSavedProposalOnTheSameBlock(t *testing.T) {
	f := startAnvil(t)
	f.deploy(t)
	var out any
	f.call(t, &out, "evm_setAutomine", false)
	postFixtureMark(t, f, 100)
	head, err := f.client.Head(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	original := fixtureSignedTransaction(t, f)
	proposal := signFixtureReplacement(t, f, original)
	setFixtureJournalCandidate(t, f, "Proposed", proposal, head.Number)

	restarted := restartFixtureClient(t, f)
	if err := restarted.ResumeTransactions(f.ctx, false); err != nil {
		t.Fatalf("resend the journaled proposal without a newer block: %v", err)
	}
	if got := fixtureSignedTransaction(t, f); got.Hash() != proposal.Hash() {
		t.Fatalf("sent candidate %s, want stored proposal %s", got.Hash(), proposal.Hash())
	}
	f.mine(t, 1)
	receipt, err := f.rpc.TransactionReceipt(f.ctx, proposal.Hash())
	if err != nil || receipt.Status != types.ReceiptStatusSuccessful {
		t.Fatalf("stored proposal did not mine successfully: %v", err)
	}
	f.waitMark(t, priceUnits(100))
}

func setFixtureJournalCandidate(t *testing.T, f *anvilFixture, field string, signed *types.Transaction, block *big.Int) {
	t.Helper()
	setFixtureJournalCandidateAt(t, f, field, signed, block, time.Now().Add(-time.Hour))
}

func setFixtureJournalCandidateAt(t *testing.T, f *anvilFixture, field string, signed *types.Transaction, block *big.Int, signedAt time.Time) {
	t.Helper()
	slot := fixtureTxSlot(t, f)
	raw, err := signed.MarshalBinary()
	if err != nil {
		t.Fatal(err)
	}
	candidate := struct {
		Raw        []byte
		SignedAt   time.Time
		PriceBlock *big.Int
	}{raw, signedAt, block}
	var value any = candidate
	if field == "Previous" {
		value = []any{candidate}
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.db.Update(f.ctx, func(tx store.Tx) error {
		var entry map[string]json.RawMessage
		found, err := tx.Get("pending-transactions", slot, &entry)
		if err != nil || !found {
			return fmt.Errorf("read journal entry: found=%t err=%w", found, err)
		}
		entry[field] = encoded
		return tx.Put("pending-transactions", slot, entry)
	}); err != nil {
		t.Fatal(err)
	}
}

func TestAnvilDoesNotReplayCancellationAfterAuthorizationReturns(t *testing.T) {
	t.Run("unsubmitted proposal", func(t *testing.T) { testRestoredAuthorization(t, false) })
	t.Run("dropped preferred cancellation", func(t *testing.T) { testRestoredAuthorization(t, true) })
}

func testRestoredAuthorization(t *testing.T, acknowledged bool) {
	t.Helper()
	f := startAnvil(t)
	f.deploy(t)
	relay := bindings.NewRelayedView()
	var out any
	f.call(t, &out, "evm_setAutomine", false)
	postFixtureMark(t, f, 100)
	original := fixtureSignedTransaction(t, f)
	f.call(t, &out, "anvil_dropAllTransactions")
	f.call(t, &out, "evm_setAutomine", true)
	f.send(t, f.owner, f.relay, relay.PackSetRelayer(f.treasury, false))

	head, err := f.client.Head(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	key, err := crypto.LoadECDSA(f.keyPath)
	if err != nil {
		t.Fatal(err)
	}
	cancel := types.NewTx(&types.DynamicFeeTx{
		ChainID: original.ChainId(), Nonce: original.Nonce(), To: &f.treasury, Gas: 21_000,
		GasFeeCap: new(big.Int).Lsh(original.GasFeeCap(), 1), GasTipCap: new(big.Int).Lsh(original.GasTipCap(), 1),
	})
	saved, err := types.SignTx(cancel, types.LatestSignerForChainID(original.ChainId()), key)
	if err != nil {
		t.Fatal(err)
	}
	setFixtureJournalCandidate(t, f, "Proposed", saved, head.Number)
	if acknowledged {
		f.call(t, &out, "evm_setAutomine", false)
		if err := f.client.ResumeTransactions(f.ctx, false); err != nil {
			t.Fatalf("still-obsolete action should permit cancellation replay: %v", err)
		}
		if got := fixtureSignedTransaction(t, f); got.Hash() != saved.Hash() {
			t.Fatalf("cancellation was not promoted: %s", got.Hash())
		}
		f.call(t, &out, "anvil_dropAllTransactions")
		f.call(t, &out, "evm_setAutomine", true)
	}
	f.send(t, f.owner, f.relay, relay.PackSetRelayer(f.treasury, true))
	f.call(t, &out, "evm_setAutomine", false)
	if !acknowledged {
		if err := f.rpc.SendTransaction(f.ctx, original); err != nil {
			t.Fatal(err)
		}
	}
	restarted := restartFixtureClient(t, f)
	if err := restarted.ResumeTransactions(f.ctx, false); err != nil && !errors.Is(err, chain.ErrTxPending) {
		t.Fatal(err)
	}
	f.mine(t, 1)
	receipt, err := f.rpc.TransactionReceipt(f.ctx, original.Hash())
	if err != nil || receipt.Status != types.ReceiptStatusSuccessful {
		t.Fatalf("restored action was displaced by an obsolete cancellation: %v", err)
	}
	f.waitMark(t, priceUnits(100))
}

func TestAnvilDoesNotReplayLegacyProposalAboveTipCeiling(t *testing.T) {
	t.Run("unsubmitted proposal", func(t *testing.T) { testLegacyReplayTipCeiling(t, false) })
	t.Run("dropped preferred bid", func(t *testing.T) { testLegacyReplayTipCeiling(t, true) })
}

func testLegacyReplayTipCeiling(t *testing.T, preferred bool) {
	t.Helper()
	f := startAnvil(t)
	f.deploy(t)
	var out any
	f.call(t, &out, "anvil_setNextBlockBaseFeePerGas", "0x2540be400")
	f.mine(t, 1)
	f.call(t, &out, "evm_setAutomine", false)
	postFixtureMark(t, f, 100)
	original := fixtureSignedTransaction(t, f)
	head, err := f.client.Head(f.ctx)
	if err != nil {
		t.Fatal(err)
	}

	// The proposal's fee cap is within the ceiling. Its tip alone exceeds it.
	feeCap := new(big.Int).Add(original.GasFeeCap(), new(big.Int).Quo(original.GasFeeCap(), big.NewInt(10)))
	tip := new(big.Int).Mul(original.GasTipCap(), big.NewInt(5))
	proposal := signFixtureBid(t, f, original, feeCap, tip)
	setFixtureJournalCandidate(t, f, "Proposed", proposal, head.Number)
	if preferred {
		f.call(t, &out, "anvil_dropAllTransactions")
		setFixtureJournalCandidate(t, f, "Previous", original, head.Number)
	}
	slot := fixtureTxSlot(t, f)
	if err := f.db.Update(f.ctx, func(tx store.Tx) error {
		var entry map[string]json.RawMessage
		found, err := tx.Get("pending-transactions", slot, &entry)
		if err != nil || !found {
			return fmt.Errorf("read legacy journal entry: found=%t err=%w", found, err)
		}
		delete(entry, "OriginalFees")
		if preferred {
			var candidate struct{ Raw json.RawMessage }
			if err := json.Unmarshal(entry["Proposed"], &candidate); err != nil {
				return fmt.Errorf("decode fixture replacement: %w", err)
			}
			entry["Raw"] = candidate.Raw
			delete(entry, "Proposed")
		}
		return tx.Put("pending-transactions", slot, entry)
	}); err != nil {
		t.Fatal(err)
	}

	restarted := restartFixtureClient(t, f)
	if err := restarted.ResumeTransactions(f.ctx, false); err != nil && !errors.Is(err, chain.ErrTxPending) {
		t.Fatal(err)
	}
	f.mine(t, 1)
	receipt, err := f.rpc.TransactionReceipt(f.ctx, original.Hash())
	if err != nil || receipt.Status != types.ReceiptStatusSuccessful {
		t.Fatalf("legacy over-ceiling proposal displaced the original: %v", err)
	}
	f.waitMark(t, priceUnits(100))
}

func TestAnvilRechecksPendingCancellationBeforeCooldown(t *testing.T) {
	t.Run("acknowledged in journal", func(t *testing.T) { testPendingCancellationCooldown(t, true, true) })
	t.Run("accepted before journal acknowledgement", func(t *testing.T) { testPendingCancellationCooldown(t, false, true) })
	t.Run("action still obsolete", func(t *testing.T) { testPendingCancellationCooldown(t, true, false) })
}

func testPendingCancellationCooldown(t *testing.T, acknowledged, restoreAuthorization bool) {
	t.Helper()
	f := startAnvil(t)
	f.deploy(t)
	relay := bindings.NewRelayedView()
	var out any
	f.call(t, &out, "evm_setAutomine", false)
	postFixtureMark(t, f, 100)
	original := fixtureSignedTransaction(t, f)
	f.call(t, &out, "anvil_dropAllTransactions")
	f.call(t, &out, "evm_setAutomine", true)
	f.send(t, f.owner, f.relay, relay.PackSetRelayer(f.treasury, false))

	head, err := f.client.Head(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	key, err := crypto.LoadECDSA(f.keyPath)
	if err != nil {
		t.Fatal(err)
	}
	bump := func(fee *big.Int) *big.Int {
		return new(big.Int).Add(fee, new(big.Int).Quo(fee, big.NewInt(10)))
	}
	cancel := types.NewTx(&types.DynamicFeeTx{
		ChainID: original.ChainId(), Nonce: original.Nonce(), To: &f.treasury, Gas: 21_000,
		GasFeeCap: bump(original.GasFeeCap()), GasTipCap: bump(original.GasTipCap()),
	})
	saved, err := types.SignTx(cancel, types.LatestSignerForChainID(original.ChainId()), key)
	if err != nil {
		t.Fatal(err)
	}
	signedAt := time.Now()
	setFixtureJournalCandidateAt(t, f, "Proposed", saved, head.Number, signedAt)
	f.call(t, &out, "evm_setAutomine", false)
	if acknowledged {
		if err := f.client.ResumeTransactions(f.ctx, false); err != nil {
			t.Fatalf("broadcast cancellation while action is obsolete: %v", err)
		}
		if got := fixtureSignedTransaction(t, f); got.Hash() != saved.Hash() {
			t.Fatalf("cancellation was not promoted: %s", got.Hash())
		}
	} else if err := f.rpc.SendTransaction(f.ctx, saved); err != nil {
		t.Fatal(err)
	}

	restore := relay.PackSetRelayer(f.treasury, restoreAuthorization)
	gas, err := f.rpc.EstimateGas(f.ctx, ethereum.CallMsg{From: f.owner, To: &f.relay, Data: restore})
	if err != nil {
		t.Fatal(err)
	}
	// Give the authorization transaction priority and restrict the next block to it.
	f.call(t, &out, "evm_setBlockGasLimit", hexutil.EncodeUint64(gas))
	tip := new(big.Int).Lsh(saved.GasTipCap(), 3)
	feeCap := new(big.Int).Add(new(big.Int).Lsh(head.BaseFee, 1), tip)
	var restoreHash common.Hash
	f.call(t, &restoreHash, "eth_sendTransaction", map[string]any{
		"from": f.owner, "to": f.relay, "data": hexutil.Bytes(restore), "gas": hexutil.EncodeUint64(gas),
		"maxPriorityFeePerGas": hexutil.EncodeBig(tip), "maxFeePerGas": hexutil.EncodeBig(feeCap),
	})
	f.mine(t, 1)
	f.call(t, &out, "evm_setBlockGasLimit", hexutil.EncodeUint64(head.GasLimit))
	receipt, err := f.rpc.TransactionReceipt(f.ctx, restoreHash)
	if err != nil || receipt.Status != types.ReceiptStatusSuccessful {
		t.Fatalf("restore authorization in its own block: %v", err)
	}
	_, pending, err := f.rpc.TransactionByHash(f.ctx, saved.Hash())
	if err != nil || !pending {
		t.Fatalf("fixture did not keep cancellation pending: pending=%t err=%v", pending, err)
	}
	latest, err := f.client.Head(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	requiredFee := new(big.Int).Add(latest.BaseFee, saved.GasTipCap())
	if latest.Number.Cmp(head.Number) <= 0 || saved.GasFeeCap().Cmp(requiredFee) < 0 ||
		time.Since(signedAt) >= 15*time.Second {
		t.Fatal("fixture needs a newer block and an adequately priced cancellation within the cooldown")
	}

	restarted := restartFixtureClient(t, f)
	if err := restarted.ResumeTransactions(f.ctx, false); !restoreAuthorization {
		if !errors.Is(err, chain.ErrTxPending) || fixtureSignedTransaction(t, f).Hash() != saved.Hash() {
			t.Fatalf("an obsolete action should leave its cancellation pending: %v", err)
		}
		return
	} else if err != nil {
		t.Fatalf("restore valid action before cancellation cooldown expires: %v", err)
	}
	restored := fixtureSignedTransaction(t, f)
	if restored.Nonce() != original.Nonce() || !bytes.Equal(restored.Data(), original.Data()) ||
		restored.GasTipCap().Cmp(bump(saved.GasTipCap())) < 0 ||
		restored.GasTipCap().Cmp(new(big.Int).Lsh(original.GasTipCap(), 1)) > 0 {
		t.Fatal("restored bid must use the original action and meet the pending cancellation's fee bump and ceiling")
	}
	f.mine(t, 1)
	receipt, err = f.rpc.TransactionReceipt(f.ctx, restored.Hash())
	if err != nil || receipt.Status != types.ReceiptStatusSuccessful {
		t.Fatalf("restored action did not mine: %v", err)
	}
	f.waitMark(t, priceUnits(100))
}

func TestAnvilMeasureFinality(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	t.Cleanup(cancel)

	bin := t.TempDir()
	build := exec.CommandContext(ctx, "go", "build", "-o", bin+string(os.PathSeparator), "./cmd/hedgekeeper")
	build.Dir = "../.."
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build hedgekeeper: %v\n%s", err, out)
	}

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
	startProcess(t, "anvil", append(os.Environ(), "RUST_LOG=error"),
		"--host", "127.0.0.1", "--port", port, "--hardfork", "cancun",
		"--chain-id", "31337", "--slots-in-an-epoch", "1", "--block-time", "1", "--quiet")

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

	csvPath := filepath.Join(t.TempDir(), "finality.csv")
	var stdout, stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, filepath.Join(bin, "hedgekeeper"),
		"--measure-finality", "--duration", "5s", "--interval", "500ms", "--csv", csvPath)
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	var env []string
	for _, entry := range os.Environ() {
		if !strings.HasPrefix(entry, "FLOOR_") && !strings.HasPrefix(entry, "ELYSIUM_") && !strings.HasPrefix(entry, "ANVIL_") {
			env = append(env, entry)
		}
	}
	cmd.Env = append(env,
		"FLOOR_CHAIN_ID=31337",
		"FLOOR_RPC_URL="+endpoint,
		"FLOOR_KEEPER_CONFIG=",
	)
	if err := cmd.Run(); err != nil {
		t.Fatalf("hedgekeeper --measure-finality failed: %v\nstdout:\n%s\nstderr:\n%s", err, stdout.String(), stderr.String())
	}

	var summary finalitySummary
	if err := json.Unmarshal(stdout.Bytes(), &summary); err != nil {
		t.Fatalf("decode stdout JSON: %v\nstdout:\n%s", err, stdout.String())
	}
	if summary.ChainID != 31337 || !summary.Completed {
		t.Fatalf("unexpected chain/completed: %+v", summary)
	}
	if summary.SamplesSucceeded == 0 || summary.RPCErrors != 0 || summary.Anomalies != 0 || summary.Gaps != 0 {
		t.Fatalf("unexpected sample counts: %+v", summary)
	}
	if summary.TimestampLagSeconds.Max == nil || *summary.TimestampLagSeconds.Max < 1 {
		t.Fatalf("expected timestamp lag max >= 1, got %+v", summary.TimestampLagSeconds)
	}
	if summary.TimeToFinalitySeconds.Count == 0 || summary.TimeToFinalitySeconds.Max == nil || *summary.TimeToFinalitySeconds.Max <= 0 {
		t.Fatalf("expected positive TTF samples, got %+v", summary.TimeToFinalitySeconds)
	}
	if summary.HeadStalenessSeconds.Count == 0 {
		t.Fatalf("expected head staleness samples, got %+v", summary.HeadStalenessSeconds)
	}
	if summary.ExecutionBudgetSeconds != 67 {
		t.Fatalf("execution_budget_seconds = %d, want 67", summary.ExecutionBudgetSeconds)
	}
	wantRecommended := recommendTimeoutSeconds(*summary.TimeToFinalitySeconds.Max, 67*time.Second)
	if summary.RecommendedRequestTimeoutSeconds == nil || *summary.RecommendedRequestTimeoutSeconds != wantRecommended || *summary.RecommendedRequestTimeoutSeconds != 120 {
		t.Fatalf("recommended = %v, want %d (120 on anvil)", summary.RecommendedRequestTimeoutSeconds, wantRecommended)
	}
	if !summary.WindowValid {
		t.Fatalf("window_valid = false: %q", summary.WindowError)
	}

	// #nosec G304 -- Test reads its own temporary CSV file.
	rawCSV, err := os.ReadFile(csvPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rawCSV), endpoint) || strings.Contains(string(rawCSV), address) {
		t.Fatalf("CSV leaked RPC URL or address:\n%s", rawCSV)
	}
	rows, err := csv.NewReader(bytes.NewReader(rawCSV)).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) == 0 || rows[0][0] != "sampled_at" {
		t.Fatalf("unexpected CSV header: %v", rows)
	}
	if nonnegativeUint64(int64(len(rows)-1)) != summary.SamplesAttempted {
		t.Fatalf("CSV data rows = %d, want samples_attempted = %d", len(rows)-1, summary.SamplesAttempted)
	}
}
