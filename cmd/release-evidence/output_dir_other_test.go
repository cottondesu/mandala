//go:build !unix

package main

import "testing"

// openDescriptorCount: this platform does not report the open descriptors of
// the process through a directory that could be read with portable means.
func openDescriptorCount(*testing.T) (int, bool) { return 0, false }

// assertNoDescriptorLeak is a no-op where the platform does not report the
// open descriptors.
func assertNoDescriptorLeak(t *testing.T, before int, countable bool) {}

// checkForNewDescriptors is a no-op for platforms without a descriptor list.
func checkForNewDescriptors(*testing.T) func() { return func() {} }
