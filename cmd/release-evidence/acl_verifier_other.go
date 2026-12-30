//go:build !darwin

package main

import "os"

var errACLVerifierUnavailable error

func verifyAncestorACL(*os.Root, os.FileInfo) error { return nil }
