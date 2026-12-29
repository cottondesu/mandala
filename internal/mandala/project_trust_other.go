//go:build !linux && !darwin && !windows

package mandala

import (
	"errors"
	"os"
)

var errTrustVerifierUnavailable = errors.New("project directory protection cannot be verified on this platform")

// The design allows project operations only on Linux, macOS and Windows, where
// the owner, mode, ACL and filesystem of a held directory can be verified.
func verifyDirectoryTrust(f *os.File, path string, role trustRole) error {
	return errTrustVerifierUnavailable
}

func verifyStateTrust(f *os.File) error {
	return untrustedState(errTrustVerifierUnavailable)
}
