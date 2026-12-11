// Package version holds build metadata for lann.
package version

// These values are overwritten at build time via -ldflags.
var (
	Version = "0.1.0-dev"
	Commit  = "unknown"
	Date    = "unknown"
)
