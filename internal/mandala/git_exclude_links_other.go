//go:build !unix && !windows

package mandala

import "os"

// Other platforms keep the baseline behavior: the link count of the opened
// exclude file is not available here, so the multiple-link refusal that the
// Unix and Windows files implement does not apply.
func excludeFileHasMultipleLinks(file *os.File, info os.FileInfo) bool {
	return false
}
