// Command hedgekeeper is a placeholder for hedge execution.
package main

import (
	"os"

	"github.com/crede-finance/elysium-contracts/keeper/internal/buildinfo"
)

func main() {
	os.Exit(buildinfo.Run("hedgekeeper", os.Stderr))
}
