//go:build darwin && cgo && mandala_darwin_exclusive_rename

package mandala

/*
#include <errno.h>
#include <stdio.h>
#include <stdlib.h>

static int mandala_rename_exclusive(int fd, const char *from, const char *to) {
	if (renameatx_np(fd, from, fd, to, RENAME_EXCL) == 0)
		return 0;
	return errno;
}
*/
import "C"

import (
	"fmt"
	"os"
	"syscall"
	"unsafe"
)

const preferInitRename = false

func renameInitStateNoReplace(dir *os.Root, name string, _ os.FileInfo) error {
	parent, err := dir.Open(".")
	if err != nil {
		return err
	}
	defer parent.Close()

	from := C.CString(name)
	defer C.free(unsafe.Pointer(from))
	to := C.CString("state.json")
	defer C.free(unsafe.Pointer(to))
	if errno := C.mandala_rename_exclusive(C.int(parent.Fd()), from, to); errno != 0 {
		return fmt.Errorf("renameatx_np: %w", syscall.Errno(errno))
	}
	return nil
}
