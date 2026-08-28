// Command relayer is a placeholder for relaying market data.
package main

import (
	"os"

	"github.com/crede-finance/elysium-contracts/keeper/internal/buildinfo"
)

func main() {
	os.Exit(buildinfo.Run("relayer", os.Stderr))
}
