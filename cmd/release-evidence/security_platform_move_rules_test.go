package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestReproAncestorMoveRules(t *testing.T) {
	from := filepath.Join(t.TempDir(), "ancestor")
	to := from + "-moved"
	child := filepath.Join(from, "descendant")
	if err := os.MkdirAll(child, 0700); err != nil {
		t.Fatal(err)
	}
	handle, err := os.OpenRoot(child)
	if err != nil {
		t.Fatal(err)
	}
	moveErr := os.Rename(from, to)
	if err := handle.Close(); err != nil {
		t.Fatalf("close held descendant: %v", err)
	}
	if moveErr == nil {
		t.Logf("MANDALA_MOVE_PATH=moved test=%s", t.Name())
		if err := os.Rename(to, from); err != nil {
			t.Fatalf("restore ancestor after closing the handle: %v", err)
		}
	} else {
		errno, name := nativeReproMoveErrno(moveErr)
		if name == "" {
			t.Fatalf("rename ancestor while holding its descendant: %v", moveErr)
		}
		t.Logf("MANDALA_MOVE_PATH=os_refused errno=%d name=%s test=%s", errno, name, t.Name())
	}
	if err := os.Rename(from, to); err != nil {
		t.Fatalf("repeat ancestor rename after closing the descendant handle: %v", err)
	}
	t.Log("repeat ancestor rename after close succeeded")
}
