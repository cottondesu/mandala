//go:build !windows

package main

import "syscall"

func nativeReproMoveErrno(error) (syscall.Errno, string) {
	return 0, ""
}
