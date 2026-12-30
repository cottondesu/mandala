//go:build !unix

package mandala

import (
	"errors"
	"testing"
)

// On a platform that does not list the open descriptors of the process, the
// descriptor part of the handle check cannot run. The per-handle accounting
// of the ledger is the check there, and the reading says that it did not
// run, so that a NOT_RUN is visible and never mistaken for a pass.
func readProjectHandleDescriptors(t *testing.T) projectHandleDescriptorReading {
	t.Helper()
	reason := errors.New("this platform does not list the open descriptors of the process; the per-handle accounting is the check")
	t.Log("descriptor leak check NOT_RUN: " + reason.Error())
	return projectHandleDescriptorReading{err: reason}
}

func requireNoNewProjectHandleDescriptors(*testing.T, projectHandleDescriptorReading) {}
