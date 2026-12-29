//go:build linux

package mandala

import (
	"encoding/binary"
	"strings"
	"testing"
)

func TestVerifyPosixACLUsesEffectiveMask(t *testing.T) {
	for _, test := range []struct {
		name     string
		mask     []uint16
		boundary bool
		refusal  string
	}{
		{name: "masked_named_write", mask: []uint16{4}},
		{name: "effective_named_write", mask: []uint16{6}, refusal: "lets another principal write"},
		{name: "boundary_with_named_entry", mask: []uint16{0}, boundary: true, refusal: "names another principal"},
		{name: "absent_mask", refusal: "named entries without a mask"},
		{name: "duplicate_mask", mask: []uint16{4, 4}, refusal: "more than one mask"},
	} {
		t.Run(test.name, func(t *testing.T) {
			acl := binary.LittleEndian.AppendUint32(nil, posixACLXattrVersion)
			add := func(tag, permission uint16, id uint32) {
				acl = binary.LittleEndian.AppendUint16(acl, tag)
				acl = binary.LittleEndian.AppendUint16(acl, permission)
				acl = binary.LittleEndian.AppendUint32(acl, id)
			}
			const undefined = ^uint32(0)
			add(posixACLUserObj, 7, undefined)
			add(posixACLUser, 6, 65534)
			add(posixACLGroupObj, 0, undefined)
			for _, mask := range test.mask {
				add(posixACLMask, mask, undefined)
			}
			add(posixACLOther, 0, undefined)
			err := verifyPosixACL(acl, test.boundary)
			if test.refusal == "" {
				if err != nil {
					t.Fatalf("a masked grant has no effective write access: %v", err)
				}
			} else if err == nil || !strings.Contains(err.Error(), test.refusal) {
				t.Fatalf("ACL check = %v, want %q", err, test.refusal)
			}
		})
	}
}
