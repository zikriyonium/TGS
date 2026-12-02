// Package buildinfo exposes build-time metadata that is injected with
// -ldflags at release time. Defaults are used for local and CI builds.
package buildinfo

import "fmt"

// These variables are overridden at link time, for example:
//
//	go build -ldflags "-X github.com/zikriyonium/TGS/internal/platform/buildinfo.Version=1.0.0"
var (
	Version = "dev"
	Commit  = "unknown"
	Date    = "unknown"
)

// String returns a single-line description of the running build.
func String() string {
	return fmt.Sprintf("version=%s commit=%s date=%s", Version, Commit, Date)
}
