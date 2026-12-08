# Floor on Elysium

Floor is a prototype for fixed-term stablecoin loans against tokenized stocks. The design pairs each loan with a put sized to the collateral and timed to the loan's expiry. The borrower pays the hedge premium out of the advance and can repay during the term to reclaim the collateral.

**[Read the Floor lightpaper](LIGHTPAPER.md)** for the loan mechanics, pricing examples, and risks for borrowers and lenders.

## Repository

- [`contracts/`](contracts/) contains the Solidity lending market, liquidity vault, and hedge attestation verifier.
- [`keeper/`](keeper/README.md) contains the Go services for price relays, hedge execution, and settlement.
- [`app/`](app/) contains the web app, and [`research/`](research/) contains the Python research workspace.

## Run locally

The local integration suite uses mock assets, static price marks, and a simulated hedge venue.

With Go and Foundry installed, run the Anvil suite from the repository root:

```sh
git submodule update --init --recursive
make -C keeper integration
```

See the [keeper guide](keeper/README.md) for configuration and instructions for running the services against a local deployment.

## License

[Business Source License 1.1](LICENSE).
