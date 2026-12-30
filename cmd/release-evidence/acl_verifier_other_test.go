//go:build !darwin || cgo

package main

// validRequestRefusal is what the real command stops with, in a test whose
// PATH holds no git, for a request that passes argument validation: the git
// probe that finds the repository. The darwin build without cgo stops one
// step earlier, see acl_verifier_darwin_nocgo_test.go.
func validRequestRefusal() string {
	return "launching git to find the repo root"
}
