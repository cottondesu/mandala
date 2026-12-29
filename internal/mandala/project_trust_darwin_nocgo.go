//go:build darwin && !cgo

package mandala

import (
	"errors"
	"os"
)

var errDarwinACLVerifierUnavailable = errors.New("this build cannot verify macOS extended ACLs; build with cgo enabled")

// Without cgo the macOS extended ACL of a held directory cannot be read, so
// the protection of no project directory can be proven. Every project
// operation is refused rather than trusted on its mode bits alone.
func verifyDirectoryTrust(f *os.File, path string, role trustRole) error {
	return errDarwinACLVerifierUnavailable
}

func verifyStateTrust(f *os.File) error {
	return untrustedState(errDarwinACLVerifierUnavailable)
}
