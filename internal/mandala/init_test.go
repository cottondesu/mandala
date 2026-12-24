package mandala

import (
	"encoding/json"
	"testing"
)

// TestInitNormalSuccessControl is the control of the init tests of design
// section 6.8: a normal init succeeds with exit 0 and empty stdout, and
// state.json holds the new state as contracted.
func TestInitNormalSuccessControl(t *testing.T) {
	const contract = "init control"
	root := t.TempDir()
	code, out, diagnostics := runTestCommand(root, "init", "init control")
	if code != 0 || out != "" || diagnostics != "" {
		t.Fatalf("init: exit=%d stdout=%q stderr=%q", code, out, diagnostics)
	}
	requireOnlyStateFile(t, root)

	want, err := NewState("init control")
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.MarshalIndent(want, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	requireStateFileBytes(t, contract, batchStatePath(root), append(data, '\n'))

	loaded, err := Load(root)
	if err != nil || loaded.Goal != want.Goal || loaded.SchemaVersion != want.SchemaVersion || len(loaded.Cells) != 0 {
		t.Fatalf("load after init: %#v, err = %v", loaded, err)
	}
}
