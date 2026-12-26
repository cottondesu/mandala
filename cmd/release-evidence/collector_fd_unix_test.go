//go:build unix

package main

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"syscall"
	"testing"
)

type descriptorIdentity struct {
	device, inode uint64
	fileType      uint32
}

// checkForNewDescriptors captures the descriptors before the collector runs
// and returns the check to run after it and its output handles are closed.
// An earlier subprocess's pidfd may disappear between those observations.
// Compare the object at each descriptor number so an unrelated close cannot
// hide a newly open descriptor, even when the number is reused. Fstat cannot
// distinguish two opens of the same object at the same number.
func checkForNewDescriptors(t *testing.T) func() {
	t.Helper()
	before, beforeErr := readDescriptorIdentities()
	return func() {
		t.Helper()
		if beforeErr != nil {
			t.Fatalf("descriptor leak check NOT_RUN: before collection: %v", beforeErr)
		}
		after, err := readDescriptorIdentities()
		if err != nil {
			t.Fatalf("descriptor leak check NOT_RUN: after collection: %v", err)
		}
		if err := descriptorIdentityLeak(before, after); err != nil {
			t.Error(err)
		}
	}
}

func descriptorIdentityLeak(before, after map[int]descriptorIdentity) error {
	for fd, identity := range after {
		if previous, ok := before[fd]; !ok || previous != identity {
			return fmt.Errorf("descriptor %d (device %d, inode %d) is newly open: a handle was not closed", fd, identity.device, identity.inode)
		}
	}
	return nil
}

func readDescriptorIdentities() (map[int]descriptorIdentity, error) {
	if pollerStartErr != nil {
		return nil, pollerStartErr
	}
	var reasons []string
	for _, dir := range descriptorDirectories {
		names, err := listDescriptorNames(dir)
		if err != nil {
			reasons = append(reasons, err.Error())
			continue
		}
		identities := make(map[int]descriptorIdentity, len(names))
		for _, name := range names {
			fd, err := strconv.Atoi(name)
			if err != nil {
				return nil, fmt.Errorf("read a descriptor number in %s: %w", dir, err)
			}
			var stat syscall.Stat_t
			err = syscall.Fstat(fd, &stat)
			if errors.Is(err, syscall.EBADF) {
				// The listing itself is closed, and another descriptor
				// may also have closed since its number was listed.
				continue
			}
			if err != nil {
				return nil, fmt.Errorf("fstat descriptor %d: %w", fd, err)
			}
			identities[fd] = descriptorIdentity{uint64(stat.Dev), uint64(stat.Ino), uint32(stat.Mode) & syscall.S_IFMT}
		}
		if len(identities) == 0 {
			// At least the runtime poller should still be open.
			reasons = append(reasons, dir+" reported no open descriptors")
			continue
		}
		return identities, nil
	}
	return nil, fmt.Errorf("none of the descriptor directories could be read: %s", strings.Join(reasons, "; "))
}
