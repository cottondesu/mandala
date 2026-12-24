//go:build unix

package mandala

import (
	"os"
	"syscall"
)

// excludeFileHasMultipleLinks reports whether the opened exclude file is
// known to have more than one name. The count is the one of the opened file,
// never of a path; an unreadable count is reported as multiple links, so
// the append is refused rather than allowed.
func excludeFileHasMultipleLinks(file *os.File, info os.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return !ok || stat.Nlink > 1
}
