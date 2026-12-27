//go:build linux || darwin

package mandala

import (
	"fmt"
	"os"
)

// validatedProjectIdentity returns the identity established for a start
// directory before its first observation.
//
// A named path yields what the type check observed: the comparison that
// follows only shows that the first observation still reaches the directory
// the type check named.
//
// The working directory of the process is observed through the process
// itself, which does not depend on a pathname. That observation must be the
// validated directory; otherwise the path that named the start directory no
// longer leads to the directory the process works in, and nothing is opened.
func validatedProjectIdentity(validated os.FileInfo, bindCWD bool) (os.FileInfo, error) {
	if !bindCWD {
		return validated, nil
	}
	cwd, err := os.Stat(".")
	if err != nil {
		return nil, fmt.Errorf("inspect working directory: %w", err)
	}
	if !os.SameFile(cwd, validated) {
		return nil, errSelectionChanged
	}
	return cwd, nil
}
