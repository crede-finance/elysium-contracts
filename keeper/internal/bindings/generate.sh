#!/bin/sh
set -eu

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
cd ../contracts
forge build --skip test --skip script >/dev/null
abi() {
	jq --arg names "$2" '
		.abi | map(select(.type == "constructor" or (.name as $name | $names | split(" ") | index($name))))
		| {contracts: {($contract): {abi: ., "userdoc": {}, "devdoc": {}}}}
	' --arg contract "$1" "out/$1.sol/$1.json"
}
abi FloorMarket 'getRequest getLoan params underlying paused priceScale deploymentBlock hedgeTreasury attestor usdc fundLoan rejectRequest cancelRequest settleHedge startAuction resolve requestLoan repay buy claimCollateral claimableCollateral LoanRequested LoanFunded CollateralClaimableCredited CollateralClaimed' > "$work/market"
abi HedgeAttestor 'isSigner threshold signerSetEpoch fillDigest settlementDigest' > "$work/attestor"
abi RelayedView 'mark postMark setRelayer isRelayer RelayedMarkPosted' > "$work/relay"
abi IERC20 'approve allowance balanceOf' > "$work/token"
jq -s 'reduce .[] as $item ({}; . * $item)' "$work/market" "$work/attestor" "$work/relay" "$work/token" > "$work/abi.json"
cd ../keeper
version=$(go list -m -f '{{.Version}}' github.com/ethereum/go-ethereum)
GOBIN="$work" go install "github.com/ethereum/go-ethereum/cmd/abigen@$version"
"$work/abigen" --v2 --combined-json "$work/abi.json" --pkg bindings --out internal/bindings/contracts.gen.go
chmod 644 internal/bindings/contracts.gen.go
