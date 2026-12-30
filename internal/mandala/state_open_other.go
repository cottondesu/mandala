//go:build !unix

package mandala

import "os"

// openRootedNoBlock opens name inside dir for reading. The O_NONBLOCK guard
// is Unix-only (state_open_unix.go); here the open is the plain one.
func openRootedNoBlock(dir *os.Root, name string) (*os.File, error) {
	return dir.Open(name)
}
