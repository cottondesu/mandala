//go:build windows

package mandala

import (
	"os"
	"syscall"
)

// excludeFileHasMultipleLinks reports whether the opened exclude file is
// known to have more than one name. The count is read from the opened file
// itself, never from a path; an unreadable count is reported as multiple
// links, so the append is refused rather than allowed.
func excludeFileHasMultipleLinks(file *os.File, info os.FileInfo) bool {
	var details syscall.ByHandleFileInformation
	if err := syscall.GetFileInformationByHandle(syscall.Handle(file.Fd()), &details); err != nil {
		return true
	}
	return details.NumberOfLinks > 1
}
