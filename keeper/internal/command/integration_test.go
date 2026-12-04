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
	t.Run("clean-and-reorg", func(t *testing.T) { testLifecycle(t, bin, true) })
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

func testLifecycle(t *testing.T, bin string, reorg bool) {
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

	hedge := startProcess(t, filepath.Join(bin, "hedgekeeper"), env)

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
