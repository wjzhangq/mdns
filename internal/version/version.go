// Package version holds the version both binaries report.
package version

import "runtime/debug"

// Version is set at build time with -ldflags "-X".
var Version string

// String returns the release version, or what Go recorded for builds without
// one, such as `go install`.
func String() string {
	if Version != "" {
		return Version
	}
	if bi, ok := debug.ReadBuildInfo(); ok && bi.Main.Version != "" {
		return bi.Main.Version
	}
	return "(devel)"
}
