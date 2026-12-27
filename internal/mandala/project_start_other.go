//go:build !linux && !darwin

package mandala

import "os"

// validatedProjectIdentity establishes no identity before the first
// observation on these platforms.
//
// The working directory of the process is known here only as a pathname, so
// an earlier observation would add no evidence to the one the selection
// already takes. The selection stays as it was: the first observation is
// compared with the root that is then opened, and the state directory is
// proven against the root through which it was opened.
func validatedProjectIdentity(_ os.FileInfo, _ bool) (os.FileInfo, error) {
	return nil, nil
}
