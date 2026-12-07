// Command hedgekeeper runs the Floor hedgekeeper service.
package main

import (
	"os"

	"github.com/crede-finance/elysium-contracts/keeper/internal/command"
)

func main() {
	os.Exit(command.Main("hedgekeeper"))
}
