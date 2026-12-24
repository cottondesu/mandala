//go:build !windows

package main

// isSharingViolation is never true outside Windows: no other platform refuses
// the rename of a directory this code holds a handle on with a sharing
// violation, so no test may take the sharing-denied branch there.
func isSharingViolation(error) bool {
	return false
}
