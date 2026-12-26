//go:build !unix

package main

import "testing"

type descriptorReading struct{}

// openDescriptorCount: this platform does not report the open descriptors of
// the process through a directory that could be read with portable means.
func openDescriptorCount(*testing.T) (descriptorReading, bool) { return descriptorReading{}, false }

// assertNoDescriptorLeak is a no-op where the platform does not report the
// open descriptors.
func assertNoDescriptorLeak(*testing.T, descriptorReading, bool) {}

// checkForNewDescriptors is a no-op for platforms without a descriptor list.
func checkForNewDescriptors(*testing.T) func() { return func() {} }
