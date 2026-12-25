//go:build !darwin || cgo

package main

// errACLVerifierUnavailable stays nil wherever no refusal applies: on every
// platform other than darwin, and in the darwin build with cgo. Only the
// darwin build without cgo sets it (acl_verifier_darwin_nocgo.go). A nil
// value does not mean that a macOS ACL verifier exists: the darwin build
// with cgo has none either and collects without one, until an owner-approved
// cgo/SDK bridge exists.
var errACLVerifierUnavailable error
