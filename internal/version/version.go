// Package version holds build metadata injected via -ldflags.
package version

// Set at build time: -ldflags "-X cocon/internal/version.Version=v0.1.0 -X cocon/internal/version.Commit=abc123".
var (
	Version = "dev"
	Commit  = "none"
)
