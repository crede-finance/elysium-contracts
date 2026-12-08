// Command relayer runs the Floor relayer service.
package main

import (
	"os"

	"github.com/crede-finance/floor/keeper/internal/command"
)

func main() {
	os.Exit(command.Main("relayer"))
}
