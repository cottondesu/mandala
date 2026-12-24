//go:build unix

package mandala

import (
	"os"
	"syscall"
)

// openRootedNoBlock opens name inside dir for reading without the FIFO
// rendezvous. Unix blocks an open for reading of a FIFO until a writer opens
// it, so a FIFO in place of state.json would hang the read. O_NONBLOCK
// returns from that open at once; a regular file ignores the flag.
func openRootedNoBlock(dir *os.Root, name string) (*os.File, error) {
	return dir.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK, 0)
}
