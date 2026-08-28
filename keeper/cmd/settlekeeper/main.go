// Command settlekeeper is a placeholder for hedge settlement.
package main

import (
	"os"

	"github.com/crede-finance/elysium-contracts/keeper/internal/buildinfo"
)

func main() {
	os.Exit(buildinfo.Run("settlekeeper", os.Stderr))
}
