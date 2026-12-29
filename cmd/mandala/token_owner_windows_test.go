//go:build windows

package main

import (
	"fmt"
	"os"
	"syscall"
	"unsafe"
)

// Tests on Windows may run from an elevated process, whose default owner is
// BUILTIN\Administrators. mandala requires the project directory, the state
// directory and the state to be owned by the effective user, so fixtures
// created by such a process would be refused for their ownership alone. The
// test process names the effective user as the default owner of its own
// token: the fixtures then carry the ownership a standard user's would, the
// binary under test inherits the token, and no rule in the binary is
// relaxed. The owner rule itself is exercised by
// TestSecurityWindowsAdministratorsOwnedProjectRefused.
var setTokenInformation = syscall.NewLazyDLL("advapi32.dll").NewProc("SetTokenInformation")

func init() {
	if err := nameEffectiveUserAsDefaultOwner(); err != nil {
		fmt.Fprintf(os.Stderr, "test process keeps its default token owner: %v\n", err)
	}
}

func nameEffectiveUserAsDefaultOwner() error {
	token, err := syscall.OpenCurrentProcessToken()
	if err != nil {
		return err
	}
	defer token.Close()
	defer token.Close()
	user, err := token.GetTokenUser()
	if err != nil {
		return err
	}
	adjustable, err := openOwnToken(syscall.TOKEN_QUERY | syscall.TOKEN_ADJUST_DEFAULT)
	if err != nil {
		return err
	}
	defer adjustable.Close()
	if owner, err := tokenOwner(adjustable); err == nil && sameSID(owner, user.User.Sid) {
		return nil
	}
	// The API takes one buffer holding TOKEN_OWNER followed by the SID it names.
	sidLength := syscall.GetLengthSid(user.User.Sid)
	pointerSize := uint32(unsafe.Sizeof(uintptr(0)))
	buffer := make([]byte, pointerSize+sidLength)
	owner := (*struct{ sid *syscall.SID })(unsafe.Pointer(&buffer[0]))
	owner.sid = (*syscall.SID)(unsafe.Pointer(&buffer[pointerSize]))
	if err := syscall.CopySid(sidLength, owner.sid, user.User.Sid); err != nil {
		return err
	}
	if result, _, err := setTokenInformation.Call(uintptr(adjustable), uintptr(syscall.TokenOwner), uintptr(unsafe.Pointer(&buffer[0])), uintptr(len(buffer))); result == 0 {
		return err
	}
	return nil
}

func openOwnToken(access uint32) (syscall.Token, error) {
	process, err := syscall.GetCurrentProcess()
	if err != nil {
		return 0, err
	}
	var token syscall.Token
	err = syscall.OpenProcessToken(process, access, &token)
	return token, err
}

// tokenOwner reads the SID a token names as the default owner of new objects.
func tokenOwner(token syscall.Token) (*syscall.SID, error) {
	var buffer [256]byte
	var returned uint32
	if err := syscall.GetTokenInformation(token, syscall.TokenOwner, &buffer[0], uint32(len(buffer)), &returned); err != nil {
		return nil, err
	}
	owner := (*struct{ sid *syscall.SID })(unsafe.Pointer(&buffer[0]))
	return owner.sid, nil
}

// sameSID compares two SIDs by their text form.
func sameSID(a, b *syscall.SID) bool {
	if a == nil || b == nil {
		return false
	}
	aText, aErr := a.String()
	bText, bErr := b.String()
	return aErr == nil && bErr == nil && aText == bText
}
