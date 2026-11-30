//go:build !fm11fault

package app

// validateDurabilityBuild is intentionally a no-op in production builds.
func validateDurabilityBuild(Config) error { return nil }
