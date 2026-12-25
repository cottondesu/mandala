//go:build !darwin || cgo

package main

// errACLVerifierUnavailable stays nil wherever no refusal applies: on every
// platform other than darwin, and in the darwin build with cgo. Only the
// darwin build without cgo sets it (acl_verifier_darwin_nocgo.go).
var errACLVerifierUnavailable error
