//go:build !darwin && !linux

package main

import (
	"errors"
	"os"
)

// inspectOutputParentFilesystem refuses every output parent: the file system
// eligibility of this platform has not been verified. Windows establishes its
// output directory through its own native rule instead.
func inspectOutputParentFilesystem(*os.File) (string, error) {
	return "", errors.New("file system eligibility is not verified on this platform")
}
