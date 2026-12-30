//go:build !unix && !windows

package main

import "testing"

func TestOutputDirEstablishmentNotVerifiedWithoutPlatformRule(t *testing.T) {
	_, _, out := reproOutputDir(t)
	if out.establishmentVerified {
		t.Error("the directory is recorded as verified although no platform rule was evaluated")
	}
	if err := out.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
}
