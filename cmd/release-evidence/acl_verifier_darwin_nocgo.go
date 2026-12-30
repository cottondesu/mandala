//go:build darwin && !cgo

package main

import (
	"errors"
	"os"
)

// This build refuses valid collection requests before creating any output.
var errACLVerifierUnavailable = errors.New("cannot verify macOS extended ACLs in this build; this build refuses before creating any output, so no evidence was written")

func verifyAncestorACL(*os.Root, os.FileInfo) error { return errACLVerifierUnavailable }
