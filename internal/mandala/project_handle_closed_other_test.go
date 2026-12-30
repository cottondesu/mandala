//go:build !windows

package mandala

// closedMetadataHandleError is the non-Windows counterpart: os.ErrClosed,
// which metadataHandleIsClosed accepts on every platform, is the only
// closed-handle error these platforms report.
func closedMetadataHandleError(err error) bool {
	return false
}
