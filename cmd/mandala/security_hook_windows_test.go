package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Windows protection hooks drive the real ACLs of the fixture through
// icacls, so the refusals and the "unchanged" assertions are judged on the
// protection the binary actually inspects. Everyone (S-1-1-0) stands in for
// an untrusted principal.

func icacls(t *testing.T, args ...string) string {
	t.Helper()
	out, err := exec.Command("icacls", args...).CombinedOutput()
	if err != nil {
		t.Fatalf("icacls %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return string(out)
}

// Add a read-only ACE by SID. icacls rejects this fixture before setting the
// ACL because the SID cannot be looked up by name.
func grantUnresolvedSID(t *testing.T, dir, sid string) string {
	t.Helper()
	const script = `
$ErrorActionPreference = 'Stop'
$path = $env:MANDALA_TEST_ACL_PATH
$acl = Get-Acl -LiteralPath $path
$sid = [System.Security.Principal.SecurityIdentifier]::new($env:MANDALA_TEST_ACL_SID)
$rule = [System.Security.AccessControl.FileSystemAccessRule]::new($sid, 'ReadAndExecute', 'Allow')
$acl.AddAccessRule($rule)
Set-Acl -LiteralPath $path -AclObject $acl
`
	cmd := exec.Command("powershell", "-NoProfile", "-NonInteractive", "-Command", script)
	cmd.Env = append(os.Environ(), "MANDALA_TEST_ACL_PATH="+dir, "MANDALA_TEST_ACL_SID="+sid)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("set fixture ACL by SID: %v: %s", err, out)
	}
	sddl := readFixtureSDDL(t, dir)
	if !strings.Contains(sddl, ";;;"+sid+")") {
		t.Fatal("the boundary ACL does not contain the unresolved SID")
	}
	return sddl
}

func readFixtureSDDL(t *testing.T, dir string) string {
	t.Helper()
	cmd := exec.Command("powershell", "-NoProfile", "-NonInteractive", "-Command",
		"$ErrorActionPreference = 'Stop'; (Get-Acl -LiteralPath $env:MANDALA_TEST_ACL_PATH).Sddl")
	cmd.Env = append(os.Environ(), "MANDALA_TEST_ACL_PATH="+dir)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("read fixture security descriptor: %v: %s", err, out)
	}
	return strings.TrimSpace(string(out))
}

// ownSID returns the SID of the account running the tests.
func ownSID(t *testing.T) string {
	t.Helper()
	out, err := exec.Command("powershell", "-NoProfile", "-NonInteractive", "-Command",
		"[System.Security.Principal.WindowsIdentity]::GetCurrent().User.Value").Output()
	if err != nil {
		t.Fatalf("current user SID: %v", err)
	}
	return strings.TrimSpace(string(out))
}

func makeProjectRootUntrusted(t *testing.T, project string) {
	t.Helper()
	icacls(t, project, "/grant", "*S-1-1-0:(OI)(CI)M")
}

func makeProjectRootTrusted(t *testing.T, project string) {
	t.Helper()
	icacls(t, project, "/remove:g", "*S-1-1-0")
}

func makeAncestorUntrusted(t *testing.T, ancestor string) {
	t.Helper()
	icacls(t, ancestor, "/grant", "*S-1-1-0:M")
}

func makeAncestorTrusted(t *testing.T, ancestor string) {
	t.Helper()
	icacls(t, ancestor, "/remove:g", "*S-1-1-0")
}

func makeBoundaryReadableByOthers(t *testing.T, boundary string) {
	t.Helper()
	icacls(t, boundary, "/grant", "*S-1-1-0:(OI)(CI)RX")
}

func makeBoundaryPrivate(t *testing.T, boundary string) {
	t.Helper()
	icacls(t, boundary, "/remove:g", "*S-1-1-0")
}

func makeBoundaryUnwritable(t *testing.T, boundary string) {
	t.Helper()
	icacls(t, boundary, "/deny", "*"+ownSID(t)+":(WD)")
}

func makeBoundaryWritable(t *testing.T, boundary string) {
	t.Helper()
	icacls(t, boundary, "/remove:d", "*"+ownSID(t))
}

func protectionSnapshot(t *testing.T, dir string) map[string]string {
	t.Helper()
	return map[string]string{
		"acl":   strings.TrimSpace(strings.ReplaceAll(icacls(t, dir), "\r", "")),
		"owner": ownerDescription(t, dir),
	}
}

func requireSameProtection(t *testing.T, dir string, before map[string]string) {
	t.Helper()
	after := protectionSnapshot(t, dir)
	if after["acl"] != before["acl"] || after["owner"] != before["owner"] {
		t.Fatalf("%s changed protection:\nbefore %q / %q\nafter  %q / %q", dir, before["acl"], before["owner"], after["acl"], after["owner"])
	}
}

func ownerUID(t *testing.T, dir string) string {
	t.Helper()
	out, err := exec.Command("powershell", "-NoProfile", "-NonInteractive", "-Command",
		"(Get-Acl -LiteralPath '"+strings.ReplaceAll(dir, "'", "''")+"').Owner").Output()
	if err != nil {
		t.Fatalf("owner of %s: %v", dir, err)
	}
	return strings.TrimSpace(string(out))
}

func ownerDescription(t *testing.T, dir string) string {
	t.Helper()
	return ownerUID(t, dir)
}

// verifyNewBoundaryProtection requires the boundary mandala created to be
// protected: no inherited entries, and nothing granted to Everyone.
func verifyNewBoundaryProtection(t *testing.T, root string) {
	t.Helper()
	out := icacls(t, boundaryPath(root))
	if strings.Contains(out, "(I)") {
		t.Fatalf("new boundary inherits access entries:\n%s", out)
	}
	if strings.Contains(out, "S-1-1-0") || strings.Contains(out, "Everyone") {
		t.Fatalf("new boundary grants access to Everyone:\n%s", out)
	}
	info, err := os.Stat(boundaryPath(root))
	if err != nil {
		t.Fatal(err)
	}
	if !info.IsDir() {
		t.Fatalf("boundary %s is not a directory", boundaryPath(root))
	}
}

// Provision only a disposable volume on the Windows hosted CI runner.
func TestSecurityI04UnsupportedFilesystem(t *testing.T) {
	if os.Getenv("GITHUB_ACTIONS") != "true" || os.Getenv("RUNNER_ENVIRONMENT") != "github-hosted" {
		t.Skip("FAT32 image fixture runs on the disposable Windows CI runner")
	}
	binary := buildCLI(t)
	script, err := filepath.Abs("../../.github/scripts/windows-filesystem-fixture.ps1")
	if err != nil {
		t.Fatal(err)
	}
	if output, err := exec.Command("pwsh", "-NoLogo", "-NoProfile", "-NonInteractive", "-File", script,
		"-Binary", binary, "-Scratch", t.TempDir()).CombinedOutput(); err != nil {
		t.Fatalf("FAT32 fixture: %v: %s", err, output)
	} else {
		t.Log(string(output))
	}
}
