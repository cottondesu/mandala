package mandala

import (
	"syscall"
	"testing"
)

func TestWindowsProtectedSDDLParses(t *testing.T) {
	own, err := effectiveWindowsSID()
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name    string
		inherit bool
		flags   string
	}{
		{name: "file"},
		{name: "directory", inherit: true, flags: "OICI"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			sddl := protectedSDDL(own, tt.inherit)
			want := "O:" + own + "D:P"
			for _, trustee := range []string{own, "SY", "BA"} {
				want += "(A;" + tt.flags + ";FA;;;" + trustee + ")"
			}
			if sddl != want {
				t.Fatalf("protected SDDL %q, want %q", sddl, want)
			}
			descriptor, err := windowsSecurityDescriptor(sddl)
			if err != nil {
				t.Fatal(err)
			}
			defer syscall.LocalFree(descriptor)
		})
	}
}
