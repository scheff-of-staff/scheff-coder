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

// The engine pin is one number in three places (here, the Makefile,
// sandbox.example.env); it must at least look like one.
func TestDefaultEngineVersionIsAVersion(t *testing.T) {
	if !versionRe.MatchString(defaultEngineVersion) {
		t.Fatalf("defaultEngineVersion = %q", defaultEngineVersion)
	}
}
