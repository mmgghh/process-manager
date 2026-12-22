// Package buildinfo reports version and build metadata for process-manager.
package buildinfo

import (
	"fmt"
	"runtime"
)

// Build metadata. Version and Commit may be overridden with -ldflags -X.
var (
	Version   = "dev"
	Commit    = "unknown"
	GoVersion = runtime.Version()
)

// Render returns a human-readable, multi-line build information string.
func Render() string {
	return fmt.Sprintf("process-manager %s\ncommit: %s\ngo: %s", Version, Commit, GoVersion)
}
