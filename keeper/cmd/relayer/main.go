// Command relayer runs the Floor relayer service.
package main

import (
	"os"

	"github.com/crede-finance/elysium-contracts/keeper/internal/command"
)

func main() {
	os.Exit(command.Main("relayer"))
}
