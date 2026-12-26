//go:build unix

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
)

const descriptorIdentityMarker = "release-evidence-descriptor-identity-helper"

func testDescriptorIdentityControls(t *testing.T) {
	fixtureFD := regexp.MustCompile(`leaked fixture uses descriptor (\d+)`)
	type control struct {
		name string
		leak bool
	}
	cases := []control{
		{"normal release", false},
		{"unrelated close", false},
		{"new leak", true},
		{"unrelated close and new leak", true},
		{"reused descriptor number", true},
	}
	if runtime.GOOS == "linux" {
		cases = append(cases, control{"output directory: unrelated close", false}, control{"output directory: unrelated close and new leak", true})
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Run each fixture without subprocesses from earlier tests, so
			// the descriptor closed by the fixture is the one reused.
			exit, stdout, stderr := reproRunHelper(t, "^TestOutputDirDescriptorLeakCheck$", descriptorIdentityMarker, t.TempDir(), os.Environ(), tc.name)
			if !tc.leak {
				if exit != 0 || strings.Contains(stdout+stderr, "NOT_RUN") {
					t.Fatalf("exit=%d stdout=%q stderr=%q, want an observed pass", exit, stdout, stderr)
				}
				return
			}
			match := fixtureFD.FindStringSubmatch(stdout)
			if exit != 1 || match == nil || !strings.Contains(stdout, "descriptor "+match[1]+" (device ") ||
				!strings.Contains(stdout, "is newly open: a handle was not closed") || strings.Contains(stdout+stderr, "NOT_RUN") {
				t.Fatalf("exit=%d stdout=%q stderr=%q, want failure naming the leaked fixture descriptor", exit, stdout, stderr)
			}
			t.Logf("deliberate leak rejected with exit %d:\n%s", exit, stdout)
		})
	}

	for _, when := range []string{"before", "after"} {
		t.Run("unobservable "+when, func(t *testing.T) {
			exit, stdout, stderr := reproRunHelper(t, "^TestOutputDirDescriptorLeakCheck$", descriptorIdentityMarker, t.TempDir(), os.Environ(), "unobservable "+when)
			want := fmt.Sprintf("descriptor leak check NOT_RUN: %s collection: none of the descriptor directories could be read: ", when)
			if exit != 1 || !strings.Contains(stdout, want) {
				t.Fatalf("exit=%d stdout=%q stderr=%q, want exit 1 and %q", exit, stdout, stderr, want)
			}
		})
	}
}

func testDescriptorIdentityControl(t *testing.T, scenario string) {
	dir := t.TempDir()
	if scenario == "unobservable before" {
		descriptorDirectories = []string{filepath.Join(dir, "no-descriptors")}
		checkForNewDescriptors(t)()
		return
	}
	if scenario == "unobservable after" {
		check := checkForNewDescriptors(t)
		descriptorDirectories = []string{filepath.Join(dir, "no-descriptors")}
		check()
		return
	}

	existing := createDescriptorFixture(t, filepath.Join(dir, "existing"))
	existingFD := existing.Fd()
	var check func()
	if outputDirScenario, ok := strings.CutPrefix(scenario, "output directory: "); ok {
		scenario = outputDirScenario
		before, countable := openDescriptorCount(t)
		check = func() { assertNoDescriptorLeak(t, before, countable) }
	} else {
		check = checkForNewDescriptors(t)
	}
	if scenario == "reused descriptor number" {
		closeDescriptorFixture(t, existing)
	}
	acquired := createDescriptorFixture(t, filepath.Join(dir, "acquired"))
	switch scenario {
	case "normal release":
		closeDescriptorFixture(t, acquired)
	case "unrelated close":
		closeDescriptorFixture(t, acquired)
		closeDescriptorFixture(t, existing)
	case "new leak":
		t.Logf("leaked fixture uses descriptor %d", acquired.Fd())
	case "unrelated close and new leak":
		closeDescriptorFixture(t, existing)
		t.Logf("leaked fixture uses descriptor %d", acquired.Fd())
	case "reused descriptor number":
		if acquired.Fd() != existingFD {
			t.Fatalf("acquired descriptor %d, want reuse of %d", acquired.Fd(), existingFD)
		}
		t.Logf("leaked fixture uses descriptor %d", acquired.Fd())
	default:
		t.Fatalf("unknown descriptor scenario %q", scenario)
	}
	check()
}

func createDescriptorFixture(t *testing.T, path string) *os.File {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() })
	return f
}

func closeDescriptorFixture(t *testing.T, f *os.File) {
	t.Helper()
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}
