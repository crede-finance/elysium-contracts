// Package buildinfo carries the binary identity shared by every keeper command.
package buildinfo

import (
	"errors"
	"fmt"
	"io"
)

// Version is overridden at link time with -ldflags "-X .../buildinfo.Version=<tag>".
var Version = "dev"

// ErrNotImplemented is returned by placeholder commands.
var ErrNotImplemented = errors.New("not implemented")

// Banner returns the one-line identity a command prints on start.
func Banner(name string) string {
	return fmt.Sprintf("%s %s", name, Version)
}

// Pending reports that the named command has no behaviour yet.
func Pending(name string) error {
	return fmt.Errorf("%s: %w", name, ErrNotImplemented)
}

// Run is the whole body of a placeholder command: it writes the banner and the pending error to w and returns the process exit code.
func Run(name string, w io.Writer) int {
	// Write errors are dropped: w is the process's stderr and there is nowhere else to report them.
	_, _ = fmt.Fprintln(w, Banner(name))
	if err := Pending(name); err != nil {
		_, _ = fmt.Fprintln(w, err)
		return 1
	}
	return 0
}
