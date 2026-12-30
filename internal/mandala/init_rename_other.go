//go:build !windows && !(linux && (amd64 || arm64)) && !(darwin && cgo && mandala_darwin_exclusive_rename)

package mandala

import (
	"errors"
	"fmt"
	"os"
)

const preferInitRename = false

func renameInitStateNoReplace(_ *os.Root, _ string, _ os.FileInfo) error {
	return fmt.Errorf("native exclusive rename is unavailable in this build: %w", errors.ErrUnsupported)
}
