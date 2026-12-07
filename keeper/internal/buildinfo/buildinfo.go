// Package buildinfo carries the binary identity shared by every keeper command.
package buildinfo

import "fmt"

// Version is overridden at link time with -ldflags "-X .../buildinfo.Version=<tag>".
var Version = "dev"

// Banner returns the binary name and version printed by --version.
func Banner(name string) string {
	return fmt.Sprintf("%s %s", name, Version)
}
