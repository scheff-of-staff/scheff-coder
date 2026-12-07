package main

import "testing"

// The version is stamped at build time (Makefile VERSION through the
// Dockerfile's -ldflags); a plain build must say "dev", never a number
// that can go stale in the source.
func TestVersionIsSetAtBuildNotInSource(t *testing.T) {
	if version != "dev" {
		t.Fatalf("version = %q; it is set with -ldflags, not in main.go", version)
	}
}
