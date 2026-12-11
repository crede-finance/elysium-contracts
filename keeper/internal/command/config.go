package command

import (
	"crypto/ecdsa"
	"errors"
	"fmt"
	"io"
	"math"
	"math/big"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/crypto"
	"go.yaml.in/yaml/v3"

	"github.com/crede-finance/floor/keeper/internal/chain"
)

type config struct {
	RPC                 string        `yaml:"rpc_url"`
	ChainID             uint64        `yaml:"chain_id"`
	Market              string        `yaml:"market"`
	DeploymentBlock     uint64        `yaml:"deployment_block"`
	StatePath           string        `yaml:"state_path"`
	AllowTestnet        bool          `yaml:"allow_testnet"`
	PollInterval        time.Duration `yaml:"poll_interval"`
	RPCTimeout          time.Duration `yaml:"rpc_timeout"`
	RecoveryTipFloorWei uint64        `yaml:"recovery_tip_floor_wei"`
	SignatureTTL        time.Duration `yaml:"signature_ttl"`
	Relay               string        `yaml:"simulated_settlement_relay"`
	RelayTargets        []string      `yaml:"relay_targets"`
	StaticPrice         string        `yaml:"static_price"`
	MarkSource          string        `yaml:"mark_source"`
	MarkInterval        time.Duration `yaml:"mark_interval"`
	MoveBPS             uint64        `yaml:"mark_move_bps"`
	Volatility          float64       `yaml:"implied_volatility"`
	SpreadBPS           uint64        `yaml:"spread_bps"`
	QuoteTTL            time.Duration `yaml:"quote_ttl"`
	QuoteCSVs           []string      `yaml:"quote_csvs"`
	Observability       string        `yaml:"observability_addr"`
}

func defaultConfig() config {
	return config{
		ChainID: 31337, PollInterval: time.Second, RPCTimeout: 10 * time.Second,
		SignatureTTL: 30 * time.Second, MarkInterval: 15 * time.Second, MoveBPS: 100, QuoteTTL: 15 * time.Second,
		Volatility: 0.6, MarkSource: "static", RecoveryTipFloorWei: chain.DefaultRecoveryTipFloorWei,
	}
}

func decodeConfigFile(path string, dst *config) error {
	// #nosec G304,G703 -- The operator supplies the local configuration path through FLOOR_KEEPER_CONFIG.
	file, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("open FLOOR_KEEPER_CONFIG: %w", err)
	}
	defer func() { _ = file.Close() }()
	decoder := yaml.NewDecoder(file)
	decoder.KnownFields(true)
	if err := decoder.Decode(dst); err != nil {
		return fmt.Errorf("invalid keeper YAML configuration: %w", err)
	}
	var extra any
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		return errors.New("keeper configuration must contain one YAML document")
	}
	return nil
}

func (c *config) applyRPCFallback() {
	if c.RPC != "" {
		return
	}
	if c.ChainID == 99801 {
		c.RPC = os.Getenv("ELYSIUM_TESTNET_RPC_URL")
	} else {
		c.RPC = os.Getenv("ANVIL_RPC_URL")
	}
}

func loadConfig(path string) (config, error) {
	c := defaultConfig()
	if err := decodeConfigFile(path, &c); err != nil {
		return c, err
	}
	if err := c.applyOverrides(); err != nil {
		return c, err
	}
	c.applyRPCFallback()
	dir := filepath.Dir(path)
	c.StatePath = resolvePath(dir, c.StatePath)
	for i, quotePath := range c.QuoteCSVs {
		c.QuoteCSVs[i] = resolvePath(dir, quotePath)
	}
	return c, c.validate()
}

func loadFinalityConfig(path string) (config, error) {
	c := defaultConfig()
	if path != "" {
		if err := decodeConfigFile(path, &c); err != nil {
			return c, err
		}
	}
	if err := c.applyOverrides(); err != nil {
		return c, err
	}
	c.applyRPCFallback()
	return c, c.validateFinality()
}

func (c *config) applyOverrides() error {
	for key, dst := range map[string]*string{
		"FLOOR_RPC_URL": &c.RPC, "FLOOR_MARKET": &c.Market, "FLOOR_STATE_PATH": &c.StatePath,
		"FLOOR_SIMULATED_SETTLEMENT_RELAY": &c.Relay, "FLOOR_STATIC_PRICE": &c.StaticPrice,
		"FLOOR_MARK_SOURCE": &c.MarkSource, "FLOOR_OBSERVABILITY_ADDR": &c.Observability,
	} {
		if value, ok := os.LookupEnv(key); ok {
			*dst = value
		}
	}
	for key, dst := range map[string]*uint64{
		"FLOOR_CHAIN_ID": &c.ChainID, "FLOOR_DEPLOYMENT_BLOCK": &c.DeploymentBlock,
		"FLOOR_MARK_MOVE_BPS": &c.MoveBPS, "FLOOR_SPREAD_BPS": &c.SpreadBPS,
		"FLOOR_RECOVERY_TIP_FLOOR_WEI": &c.RecoveryTipFloorWei,
	} {
		if value, ok := os.LookupEnv(key); ok {
			n, err := strconv.ParseUint(value, 10, 64)
			if err != nil {
				return fmt.Errorf("%s requires a nonnegative integer", key)
			}
			*dst = n
		}
	}
	for key, dst := range map[string]*time.Duration{
		"FLOOR_POLL_INTERVAL": &c.PollInterval, "FLOOR_RPC_TIMEOUT": &c.RPCTimeout,
		"FLOOR_SIGNATURE_TTL": &c.SignatureTTL, "FLOOR_MARK_INTERVAL": &c.MarkInterval,
		"FLOOR_QUOTE_TTL": &c.QuoteTTL,
	} {
		if value, ok := os.LookupEnv(key); ok {
			d, err := time.ParseDuration(value)
			if err != nil {
				return fmt.Errorf("%s requires a duration", key)
			}
			*dst = d
		}
	}
	if value, ok := os.LookupEnv("FLOOR_ALLOW_TESTNET"); ok {
		allowed, err := strconv.ParseBool(value)
		if err != nil {
			return errors.New("FLOOR_ALLOW_TESTNET requires a boolean")
		}
		c.AllowTestnet = allowed
	}
	if value, ok := os.LookupEnv("FLOOR_IMPLIED_VOLATILITY"); ok {
		vol, err := strconv.ParseFloat(value, 64)
		if err != nil {
			return errors.New("FLOOR_IMPLIED_VOLATILITY requires a number")
		}
		c.Volatility = vol
	}
	if value, ok := os.LookupEnv("FLOOR_RELAY_TARGETS"); ok {
		c.RelayTargets = splitList(value)
	}
	if value, ok := os.LookupEnv("FLOOR_QUOTE_CSVS"); ok {
		c.QuoteCSVs = splitList(value)
	}
	return nil
}

func splitList(value string) []string {
	var result []string
	for part := range strings.SplitSeq(value, ",") {
		if part = strings.TrimSpace(part); part != "" {
			result = append(result, part)
		}
	}
	return result
}

func (c config) validateEndpoint() error {
	endpoint, err := url.Parse(c.RPC)
	if err != nil || endpoint.Hostname() == "" {
		return errors.New("keeper RPC must be an HTTP or WebSocket URL")
	}
	switch endpoint.Scheme {
	case "http", "https", "ws", "wss":
	default:
		return errors.New("keeper RPC must be an HTTP or WebSocket URL")
	}
	switch {
	case c.ChainID == 31337:
		host := endpoint.Hostname()
		ip := net.ParseIP(host)
		if host != "localhost" && (ip == nil || !ip.IsLoopback()) {
			return errors.New("the Anvil endpoint must be loopback")
		}
	case c.ChainID != 99801:
		return errors.New("keeper supports local Anvil and Elysium testnet")
	}
	return nil
}

func (c config) validateFinality() error {
	if err := c.validateEndpoint(); err != nil {
		return err
	}
	if c.RPCTimeout <= 0 || c.PollInterval <= 0 || c.SignatureTTL < time.Second || c.QuoteTTL < time.Second {
		return errors.New("keeper requires positive rpc_timeout, poll_interval, signature_ttl, and quote_ttl")
	}
	return nil
}

func (c config) validate() error {
	if err := c.validateEndpoint(); err != nil {
		return err
	}
	if c.StatePath == "" || !nonzeroAddress(c.Market) || !nonzeroAddress(c.Relay) {
		return errors.New("keeper requires state_path, market, and simulated_settlement_relay")
	}
	for _, address := range c.RelayTargets {
		if !nonzeroAddress(address) {
			return errors.New("relay_targets contains an invalid address")
		}
	}
	if c.RPCTimeout <= 0 || c.PollInterval <= 0 || c.SignatureTTL < time.Second || c.QuoteTTL < time.Second ||
		c.MarkInterval < time.Second || !(c.Volatility > 0) || math.IsInf(c.Volatility, 0) {
		return errors.New("keeper requires positive durations and finite positive implied_volatility")
	}
	return nil
}

func nonzeroAddress(address string) bool {
	return common.IsHexAddress(address) && common.HexToAddress(address) != (common.Address{})
}

func resolvePath(dir, path string) string {
	if path == "" || filepath.IsAbs(path) {
		return path
	}
	return filepath.Join(dir, path)
}

func readKey(env string) (*ecdsa.PrivateKey, error) {
	path := os.Getenv(env)
	if !filepath.IsAbs(path) {
		return nil, fmt.Errorf("%s must point to an absolute key file outside the repository", env)
	}
	path, err := filepath.EvalSymlinks(path)
	if err != nil {
		return nil, fmt.Errorf("%s key file is unavailable", env)
	}
	for dir := filepath.Dir(path); ; dir = filepath.Dir(dir) {
		// #nosec G703 -- Walk ancestors of the operator-supplied key path to reject repository files.
		if _, err := os.Stat(filepath.Join(dir, ".git")); err == nil {
			return nil, fmt.Errorf("%s key file must be outside the repository", env)
		}
		if dir == filepath.Dir(dir) {
			break
		}
	}
	// #nosec G703 -- The operator-supplied key path has been resolved and verified outside the repository.
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s must point to a regular key file", env)
	}
	// #nosec G304,G703 -- The operator supplies a key path outside the repository.
	file, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("%s key file could not be opened", env)
	}
	defer func() { _ = file.Close() }()
	opened, err := file.Stat()
	if err != nil || !os.SameFile(info, opened) || opened.Mode().Perm()&0o077 != 0 {
		return nil, fmt.Errorf("%s key file must be accessible only to its owner", env)
	}
	raw, err := io.ReadAll(io.LimitReader(file, 67))
	if err != nil || len(raw) > 66 {
		return nil, fmt.Errorf("%s key file could not be loaded", env)
	}
	key, err := crypto.HexToECDSA(strings.TrimRight(string(raw), "\r\n"))
	if err != nil {
		return nil, fmt.Errorf("%s key file could not be loaded", env)
	}
	return key, nil
}

func (c config) relayTargets() []common.Address {
	targets := []common.Address{common.HexToAddress(c.Relay)}
	for _, address := range c.RelayTargets {
		targets = append(targets, common.HexToAddress(address))
	}
	return targets
}

func (c config) staticPrice() (*big.Int, error) {
	price, ok := new(big.Int).SetString(c.StaticPrice, 10)
	if !ok || price.Sign() <= 0 || price.BitLen() > 256 {
		return nil, errors.New("static_price requires a positive decimal uint256 in 1e18 units")
	}
	return price, nil
}
