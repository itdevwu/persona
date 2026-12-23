// Package sessionprofile owns validation, framing, persistence, and safe compatibility
// degradation for explicit assistant session profiles (starting with independent router
// sessions and their optional custom system prompt). Tool restrictions reuse the existing
// tool_visibility role and session allowlist without introducing a parallel filter chain.
//
//persona:layer library
package sessionprofile
