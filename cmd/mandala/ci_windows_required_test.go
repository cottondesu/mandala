package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

// The CI workflow (.github/workflows/ci.yml) checks the "go test -json"
// stream of its native Windows runners against a list of mandatory tests and
// subtests. That list is a specification: it is read from the test sources in
// advance, never from the output of a run, and a name is never dropped because
// a run did not execute it. Two tests keep the embedded verifier honest
// without a Windows runner:
//
//   - TestCIWindowsRequiredListMatchesSources reads the list out of the
//     workflow and checks it against the test functions of this module.
//   - TestCIWindowsRequiredVerifierFixtures runs the embedded script against
//     synthetic event streams. A complete stream passes. A name that never
//     started, a skip, a failure, a missing terminal event, a duplicate or a
//     contradictory event, an unlisted subtest and a broken stream are
//     rejected.
//
// Set MANDALA_CI_VERIFIER_EVIDENCE_DIR to keep every synthetic stream next to
// the output of the verifier. Use a directory outside the repository.

const (
	ciWorkflowRelPath = "../../.github/workflows/ci.yml"
	ciModulePrefix    = "github.com/cottondesu/mandala/"
	ciVerifierCommand = "python - <<'PY'"
	ciVerifierEnd     = "PY"
	ciListOpen        = "REQUIRED = {"
	ciEventFile       = "mandala-tests.jsonl"
	ciSuccessLine     = "All required native Windows regressions executed and passed without skips"
	ciProblemPrefix   = "Required native Windows regressions: "
	ciEvidenceEnv     = "MANDALA_CI_VERIFIER_EVIDENCE_DIR"

	ciMandalaPackage  = ciModulePrefix + "internal/mandala"
	ciCLIPackage      = ciModulePrefix + "cmd/mandala"
	ciEvidencePackage = ciModulePrefix + "cmd/release-evidence"
)

// ciWindowsRequiredFloor are the top-level tests the workflow required before
// v0.5.2 R4 enumerated the mandatory subtests. The workflow must keep every
// one of them, whichever runner executes it.
var ciWindowsRequiredFloor = map[string][]string{
	ciCLIPackage: {
		"TestCLIBatchWindowsSaveFailure",
	},
	ciEvidencePackage: {
		"TestOutputDirWindowsLocalTemp",
		"TestOutputDirWindowsAnchoredCreate",
		"TestOutputDirWindowsRejectsSubstitution",
		"TestOutputDirWindowsProtectedACL",
		"TestOutputDirWindowsRefusesUnsupportedPlacement",
		"TestOutputDirSplitAnchor",
		"TestOutputDirEstablishedAndClosed",
		"TestOutputDirRetainedCreationIdentity",
		"TestCollectReportTempCollision",
		"TestCollectWriteFailures",
		"TestCollectHandlesClosedOnEarlyReturn",
		"TestCollectBindingLostAncestorSwap",
		"TestCollectBindingFailureIsLatched",
		"TestDarwinOutputParentFilesystemSupported",
		"TestDarwinFilesystemName",
		"TestLinuxOutputParentFilesystemSupported",
	},
	ciMandalaPackage: {
		"TestBatchInputSamePathReplacement",
		"TestBatchInputWindowsSymlink",
		"TestBatchInputWindowsLongPath",
		"TestInitNormalSuccessControl",
		"TestInitDoesNotReplaceStateAppearingBeforePublication",
		"TestInitLinkFailureKeepsExistingStateAndRemovesTemp",
		"TestInitUnexpectedPublicationErrorStops",
		"TestInitUnsupportedPublicationReportsCauseWithoutNewState",
		"TestInitReportsCommittedStateWhenTempRemovalFails",
		"TestInitNativeRenameDoesNotReplaceState",
		"TestInitNativeRenamePublishesCompleteState",
		"TestInitRenameFailureClassification",
		"TestB5StateRoundTripStable",
		"TestB5BatchRoundTripByteIdentical",
		"TestB5BatchDryRunWritesNothing",
		"TestInitUntrustedGitdirFileLeavesUnrelatedRepositoryUntouched",
		"TestInitCommandUntrustedGitdirFileLeavesUnrelatedRepositoryUntouched",
		"TestInitUntrustedCommondirFileLeavesUnrelatedRepositoryUntouched",
		"TestInitForeignLinkedWorktreeGitdirLeavesOtherRepositoryUntouched",
		"TestInitDoesNotLetGitEnvironmentRedirectExcludeTarget",
		"TestInitLegitimateLayoutsStillReceiveExcludeRule",
		"TestInitUnverifiedGitLayoutNoticesByDefault",
		"TestInitUnverifiedGitLayoutRefusesUnderRefusalVariant",
		"TestInitUnverifiedGitLayoutNoticesUnderOmissionVariant",
		"TestInitUnverifiedGitLayoutNoticesThroughCommandByDefault",
		"TestInitUnverifiedGitLayoutsProduceDecisionWithoutWritingGitMetadata",
		"TestInitManualExcludeRuleWorkaround",
		"TestInitRefusesTruncatedGitRecords",
		"TestInitLinkedWorktreeLeavesMainRepositoryExcludeUntouched",
		"TestLimitedOutputFlagsTruncation",
		"TestRunGitCommandReportsTruncatedOutput",
		"TestFramedGitPathAcceptsOneCompleteRecord",
	},
}

type ciRequiredName struct {
	pkg  string
	test string
}

func (name ciRequiredName) String() string {
	return name.pkg + " " + name.test
}

type ciVerifier struct {
	script string
	names  []ciRequiredName
}

var (
	ciListEntry    = regexp.MustCompile(`^\s*\('([^']+)', '([^']+)'\),?\s*$`)
	ciTestNamePart = regexp.MustCompile(`^[^/\s'"]+(?:/[^/\s'"]+)*$`)
)

// readCIVerifier returns the Python script the workflow runs on its Windows
// runners and the mandatory names it lists, in file order.
func readCIWorkflowScript(t *testing.T, command, endMarker string) string {
	t.Helper()
	data, err := os.ReadFile(ciWorkflowRelPath)
	if err != nil {
		t.Fatalf("read %s: %v", ciWorkflowRelPath, err)
	}
	lines := strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n")
	start := -1
	for index, line := range lines {
		if strings.TrimSpace(line) == command {
			if start >= 0 {
				t.Fatalf("%s has more than one %q heredoc", ciWorkflowRelPath, command)
			}
			start = index
		}
	}
	if start < 0 {
		t.Fatalf("%s does not run a %q heredoc", ciWorkflowRelPath, command)
	}
	indent := lines[start][:len(lines[start])-len(strings.TrimLeft(lines[start], " "))]
	var body []string
	end := -1
	for index := start + 1; index < len(lines); index++ {
		line := lines[index]
		if strings.TrimSpace(line) == endMarker {
			end = index
			break
		}
		if strings.TrimSpace(line) != "" && !strings.HasPrefix(line, indent) {
			t.Fatalf("line %d of %s is less indented than the heredoc command", index+1, ciWorkflowRelPath)
		}
		body = append(body, strings.TrimPrefix(line, indent))
	}
	if end < 0 {
		t.Fatalf("the %q heredoc in %s is not terminated", command, ciWorkflowRelPath)
	}

	return strings.Join(body, "\n") + "\n"
}

func readCIVerifier(t *testing.T) ciVerifier {
	t.Helper()
	script := readCIWorkflowScript(t, ciVerifierCommand, ciVerifierEnd)
	body := strings.Split(strings.TrimSuffix(script, "\n"), "\n")

	var names []ciRequiredName
	inList := false
	for number, line := range body {
		text := strings.TrimSpace(line)
		switch {
		case !inList && text == ciListOpen:
			inList = true
		case !inList:
		case text == "}":
			inList = false
		case text == "" || strings.HasPrefix(text, "#"):
		default:
			entry := ciListEntry.FindStringSubmatch(line)
			if entry == nil {
				t.Fatalf("%s: unexpected line inside the mandatory list: %q", ciWorkflowRelPath, line)
			}
			names = append(names, ciRequiredName{pkg: entry[1], test: entry[2]})
		}
		if number == len(body)-1 && inList {
			t.Fatalf("%s: the mandatory list is not closed", ciWorkflowRelPath)
		}
	}
	if len(names) == 0 {
		t.Fatalf("%s lists no mandatory tests", ciWorkflowRelPath)
	}
	return ciVerifier{script: script, names: names}
}

// packageTestFunctions returns the top-level test functions declared in the
// _test.go files of pkg, whatever their build constraints: the list covers
// files that run on Windows only.
func packageTestFunctions(t *testing.T, pkg string) map[string]string {
	t.Helper()
	dir := filepath.Join("..", "..", strings.TrimPrefix(pkg, ciModulePrefix))
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Errorf("read the directory of %s: %v", pkg, err)
		return nil
	}
	functions := make(map[string]string)
	fset := token.NewFileSet()
	for _, entry := range entries {
		if !strings.HasSuffix(entry.Name(), "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, filepath.Join(dir, entry.Name()), nil, 0)
		if err != nil {
			t.Errorf("parse %s: %v", entry.Name(), err)
			continue
		}
		for _, declaration := range file.Decls {
			function, ok := declaration.(*ast.FuncDecl)
			if !ok || function.Recv != nil || !strings.HasPrefix(function.Name.Name, "Test") {
				continue
			}
			functions[function.Name.Name] = entry.Name()
		}
	}
	return functions
}

func TestCIWindowsRequiredListMatchesSources(t *testing.T) {
	verifier := readCIVerifier(t)

	seen := make(map[ciRequiredName]bool)
	for _, name := range verifier.names {
		if !strings.HasPrefix(name.pkg, ciModulePrefix) || !ciTestNamePart.MatchString(name.test) {
			t.Errorf("malformed entry in the mandatory list: %q", name.String())
			continue
		}
		if seen[name] {
			t.Errorf("the mandatory list names %s twice", name.String())
		}
		seen[name] = true
	}

	topLevel := make(map[ciRequiredName]bool)
	declared := make(map[string]map[string]string)
	for _, name := range verifier.names {
		if strings.Contains(name.test, "/") {
			continue
		}
		topLevel[name] = true
		if _, known := declared[name.pkg]; !known {
			declared[name.pkg] = packageTestFunctions(t, name.pkg)
		}
		if _, ok := declared[name.pkg][name.test]; !ok {
			t.Errorf("the mandatory list requires %s, but that package declares no such top-level test function", name.String())
		}
	}
	for _, name := range verifier.names {
		if index := strings.Index(name.test, "/"); index >= 0 {
			parent := ciRequiredName{pkg: name.pkg, test: name.test[:index]}
			if !topLevel[parent] {
				t.Errorf("the mandatory list requires the subtest %s without its top-level test %s",
					name.String(), parent.String())
			}
		}
	}
	if len(declared) < 2 {
		t.Errorf("the mandatory list covers %d package, want at least the CLI and the library", len(declared))
	}
	for pkg, tests := range ciWindowsRequiredFloor {
		for _, test := range tests {
			if !topLevel[ciRequiredName{pkg: pkg, test: test}] {
				t.Errorf("the mandatory list no longer requires %s %s: a required test is never dropped because a run did not execute it",
					pkg, test)
			}
		}
	}
}

// ciTestEvent is one line of a "go test -json" stream.
type ciTestEvent struct {
	Time    string  `json:"Time"`
	Action  string  `json:"Action"`
	Package string  `json:"Package"`
	Test    string  `json:"Test,omitempty"`
	Output  string  `json:"Output,omitempty"`
	Elapsed float64 `json:"Elapsed,omitempty"`
}

// ciFixture is one synthetic stream: the complete stream, changed by edit,
// then rendered and changed again by text. problem is empty when the
// verifier must accept the stream; otherwise it is the problem it must
// report.
type ciFixture struct {
	name    string
	edit    func(stream []ciTestEvent) []ciTestEvent
	text    func(text string) string
	problem string
}

func ciEvent(action, pkg, test, output string) ciTestEvent {
	return ciTestEvent{Time: "2026-01-01T00:00:00.000000Z", Action: action, Package: pkg, Test: test, Output: output}
}

// ciCompleteStream is the stream of a healthy Windows run for every mandatory
// name, in the order "go test -json" reports them, followed by results the
// list does not cover.
func ciCompleteStream(names []ciRequiredName) []ciTestEvent {
	var packages []string
	for _, name := range names {
		if !slices.Contains(packages, name.pkg) {
			packages = append(packages, name.pkg)
		}
	}
	var stream []ciTestEvent
	for _, pkg := range packages {
		stream = append(stream, ciEvent("start", pkg, "", ""), ciEvent("build-output", pkg, "", "go: building package\n"))
		for _, top := range names {
			if top.pkg != pkg || strings.Contains(top.test, "/") {
				continue
			}
			stream = append(stream, ciEvent("run", pkg, top.test, ""), ciEvent("pause", pkg, top.test, ""),
				ciEvent("cont", pkg, top.test, ""))
			for _, sub := range names {
				if sub.pkg == pkg && strings.HasPrefix(sub.test, top.test+"/") {
					stream = append(stream, ciEvent("run", pkg, sub.test, ""), ciEvent("output", pkg, sub.test, "=== RUN   "+sub.test+"\n"),
						ciEvent("pass", pkg, sub.test, "    --- PASS: "+sub.test+"\n"))
				}
			}
			stream = append(stream, ciEvent("output", pkg, top.test, "--- PASS: "+top.test+"\n"), ciEvent("pass", pkg, top.test, ""))
		}
		stream = append(stream, ciEvent("pass", pkg, "", "PASS\n"))
	}
	// Results outside the list are the business of "go test" itself.
	stream = append(stream, ciEvent("run", ciCLIPackage, "TestCLIWorkflowAndCleanup", ""), ciEvent("pass", ciCLIPackage, "TestCLIWorkflowAndCleanup", ""))
	stream = append(stream, ciEvent("start", "example.org/unrelated", "", ""), ciEvent("run", "example.org/unrelated", "TestUnrelated", ""),
		ciEvent("fail", "example.org/unrelated", "TestUnrelated", ""), ciEvent("fail", "example.org/unrelated", "", "FAIL\n"))
	return stream
}

func ciDropTest(stream []ciTestEvent, pkg, test string) []ciTestEvent {
	return slices.DeleteFunc(slices.Clone(stream), func(event ciTestEvent) bool {
		return event.Package == pkg && event.Test == test
	})
}

func ciDropPackage(stream []ciTestEvent, pkg string) []ciTestEvent {
	return slices.DeleteFunc(slices.Clone(stream), func(event ciTestEvent) bool {
		return event.Package == pkg
	})
}

func ciReplaceAction(stream []ciTestEvent, pkg, test, from, to string) []ciTestEvent {
	stream = slices.Clone(stream)
	for index, event := range stream {
		if event.Package == pkg && event.Test == test && event.Action == from {
			stream[index].Action = to
			break
		}
	}
	return stream
}

// ciInsertTest adds events of test after its first event, or before the
// result of its package when the stream does not know the test yet.
func ciInsertTest(stream []ciTestEvent, pkg, test string, actions ...string) []ciTestEvent {
	stream = slices.Clone(stream)
	index := len(stream)
	for position, event := range stream {
		if event.Package == pkg && event.Test == test {
			index = position + 1
			break
		}
		if event.Package == pkg && event.Test == "" && (event.Action == "pass" || event.Action == "fail") {
			index = position
			break
		}
	}
	extra := make([]ciTestEvent, 0, len(actions))
	for _, action := range actions {
		extra = append(extra, ciEvent(action, pkg, test, ""))
	}
	return slices.Concat(stream[:index], extra, stream[index:])
}

func ciWriteEvents(stream []ciTestEvent) string {
	var text strings.Builder
	for _, event := range stream {
		line, err := json.Marshal(event)
		if err != nil {
			panic(err)
		}
		text.Write(line)
		text.WriteByte('\n')
	}
	return text.String()
}

func ciVerifierFixtures() []ciFixture {
	legitimate := ciRequiredName{pkg: ciMandalaPackage, test: "TestInitLegitimateLayoutsStillReceiveExcludeRule/plain_repository"}
	return []ciFixture{
		{name: "complete stream", edit: func(stream []ciTestEvent) []ciTestEvent { return stream }},
		{
			name: "complete stream with an intermediate subtest level",
			edit: func(stream []ciTestEvent) []ciTestEvent {
				return ciInsertTest(stream, ciMandalaPackage, "TestInitManualExcludeRuleWorkaround/refusal", "run", "pass")
			},
		},
		{
			name: "blank lines between events",
			edit: func(stream []ciTestEvent) []ciTestEvent { return stream },
			text: func(text string) string { return "\n \n" + strings.Replace(text, "\n", "\n\n", 1) },
		},
		{
			name:    "subtest never started",
			edit:    func(stream []ciTestEvent) []ciTestEvent { return ciDropTest(stream, legitimate.pkg, legitimate.test) },
			problem: "never started on this runner: " + legitimate.String(),
		},
		{
			name: "test never started",
			edit: func(stream []ciTestEvent) []ciTestEvent {
				return ciDropTest(stream, ciMandalaPackage, "TestB5StateRoundTripStable")
			},
			problem: "never started on this runner: " + ciMandalaPackage + " TestB5StateRoundTripStable",
		},
		{
			name: "test skips",
			edit: func(stream []ciTestEvent) []ciTestEvent {
				return ciReplaceAction(stream, ciMandalaPackage, "TestInitNormalSuccessControl", "pass", "skip")
			},
			problem: "did not run and pass exactly once (run, skip): " + ciMandalaPackage + " TestInitNormalSuccessControl",
		},
		{
			name: "subtest skips",
			edit: func(stream []ciTestEvent) []ciTestEvent {
				return ciReplaceAction(stream, ciMandalaPackage, "TestInitRefusesTruncatedGitRecords/empty_record", "pass", "skip")
			},
			problem: "did not run and pass exactly once (run, skip): " + ciMandalaPackage + " TestInitRefusesTruncatedGitRecords/empty_record",
		},
		{
			name: "test fails",
			edit: func(stream []ciTestEvent) []ciTestEvent {
				return ciReplaceAction(stream, ciMandalaPackage, "TestFramedGitPathAcceptsOneCompleteRecord", "pass", "fail")
			},
			problem: "did not run and pass exactly once (run, fail): " + ciMandalaPackage + " TestFramedGitPathAcceptsOneCompleteRecord",
		},
		{
			name: "subtest fails",
			edit: func(stream []ciTestEvent) []ciTestEvent {
				return ciReplaceAction(stream, ciEvidencePackage, "TestCollectWriteFailures/report_sync", "pass", "fail")
			},
			problem: "did not run and pass exactly once (run, fail): " + ciEvidencePackage + " TestCollectWriteFailures/report_sync",
		},
		{
			name: "test without a terminal event",
			edit: func(stream []ciTestEvent) []ciTestEvent {
				return ciReplaceAction(stream, ciMandalaPackage, "TestLimitedOutputFlagsTruncation", "pass", "output")
			},
			problem: "started but has no terminal event: " + ciMandalaPackage + " TestLimitedOutputFlagsTruncation",
		},
		{
			name: "subtest without a terminal event",
			edit: func(stream []ciTestEvent) []ciTestEvent {
				return ciReplaceAction(stream, ciEvidencePackage, "TestCollectBindingFailureIsLatched/restored_before_the_end", "pass", "output")
			},
			problem: "started but has no terminal event: " + ciEvidencePackage + " TestCollectBindingFailureIsLatched/restored_before_the_end",
		},
		{
			name: "test runs twice",
			edit: func(stream []ciTestEvent) []ciTestEvent {
				return ciInsertTest(stream, ciCLIPackage, "TestCLIBatchWindowsSaveFailure", "run")
			},
			problem: "did not run and pass exactly once (run, run, pass): " + ciCLIPackage + " TestCLIBatchWindowsSaveFailure",
		},
		{
			name: "test passes twice",
			edit: func(stream []ciTestEvent) []ciTestEvent {
				return ciInsertTest(stream, ciEvidencePackage, "TestOutputDirSplitAnchor", "pass")
			},
			problem: "did not run and pass exactly once (run, pass, pass): " + ciEvidencePackage + " TestOutputDirSplitAnchor",
		},
		{
			name: "test passes without a run event",
			edit: func(stream []ciTestEvent) []ciTestEvent {
				return ciReplaceAction(stream, ciMandalaPackage, "TestInitRenameFailureClassification", "run", "output")
			},
			problem: "did not run and pass exactly once (pass): " + ciMandalaPackage + " TestInitRenameFailureClassification",
		},
		{
			name: "test fails and passes",
			edit: func(stream []ciTestEvent) []ciTestEvent {
				return ciInsertTest(stream, ciMandalaPackage, "TestInitNormalSuccessControl", "fail")
			},
			problem: "did not run and pass exactly once (run, fail, pass): " + ciMandalaPackage + " TestInitNormalSuccessControl",
		},
		{
			name: "unlisted subtest under a required test",
			edit: func(stream []ciTestEvent) []ciTestEvent {
				return ciInsertTest(stream, ciMandalaPackage, "TestInitNormalSuccessControl/unlisted", "run", "pass")
			},
			problem: "unexpected test under a required Windows regression (the list and the source disagree): " + ciMandalaPackage + " TestInitNormalSuccessControl/unlisted (run)",
		},
		{
			name: "intermediate subtest level without a terminal event",
			edit: func(stream []ciTestEvent) []ciTestEvent {
				return ciInsertTest(stream, ciMandalaPackage, "TestInitManualExcludeRuleWorkaround/omission", "run")
			},
			problem: "intermediate level did not run and pass exactly once (run): " + ciMandalaPackage + " TestInitManualExcludeRuleWorkaround/omission",
		},
		{
			name: "package fails",
			edit: func(stream []ciTestEvent) []ciTestEvent {
				return ciReplaceAction(stream, ciCLIPackage, "", "pass", "fail")
			},
			problem: "package did not pass exactly once (fail): " + ciCLIPackage,
		},
		{
			name: "package does not build",
			edit: func(stream []ciTestEvent) []ciTestEvent {
				without := ciDropPackage(stream, ciMandalaPackage)
				return ciInsertTest(without, ciMandalaPackage, "", "start", "build-output", "build-fail")
			},
			problem: "package did not pass exactly once (build-fail): " + ciMandalaPackage,
		},
		{
			name:    "package never reports a result",
			edit:    func(stream []ciTestEvent) []ciTestEvent { return ciDropTest(stream, ciEvidencePackage, "") },
			problem: "package did not pass exactly once (): " + ciEvidencePackage,
		},
		{
			name:    "line that is not an event",
			edit:    func(stream []ciTestEvent) []ciTestEvent { return stream },
			text:    func(text string) string { return "this is not a go test -json event\n" + text },
			problem: "line 1 of mandala-tests.jsonl is not a go test -json event",
		},
		{
			name: "event without an action",
			edit: func(stream []ciTestEvent) []ciTestEvent { return stream },
			text: func(text string) string {
				return "{\"Time\":\"2026-01-01T00:00:00.000000Z\",\"Package\":\"x\",\"Test\":\"TestWithoutAction\"}\n" + text
			},
			problem: "line 1 of mandala-tests.jsonl has no Action",
		},
		{
			name:    "empty stream",
			edit:    func(stream []ciTestEvent) []ciTestEvent { return stream },
			text:    func(string) string { return "" },
			problem: "never started on this runner: " + ciMandalaPackage + " TestBatchInputSamePathReplacement",
		},
	}
}

type ciVerifierResult struct {
	code   int
	stdout string
	stderr string
}

// findCIPython returns an interpreter that runs Python 3, the language of the
// verifier. The workflow needs one on every runner; elsewhere the fixtures
// are skipped.
func findCIPython(t *testing.T) string {
	t.Helper()
	candidates := []string{"python3", "python"}
	if runtime.GOOS == "windows" {
		// "python3" can be the Microsoft Store alias there, which is not an
		// interpreter.
		candidates = []string{"python", "python3"}
	}
	for _, name := range candidates {
		path, err := exec.LookPath(name)
		if err != nil {
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		output, err := exec.CommandContext(ctx, path, "--version").CombinedOutput()
		cancel()
		if err == nil && strings.HasPrefix(strings.ToLower(strings.TrimSpace(string(output))), "python 3") {
			return path
		}
	}
	if os.Getenv("GITHUB_ACTIONS") == "true" {
		t.Fatalf("the workflow verifies its Windows runners with Python, but neither python3 nor python runs Python 3 here")
	}
	t.Skip("neither python3 nor python runs Python 3 here, so the verifier fixtures were not run")
	return ""
}

// runCIVerifier runs the embedded script the way the workflow does, with
// RUNNER_TEMP pointing at dir.
func runCIVerifier(t *testing.T, python, script, dir string, args ...string) ciVerifierResult {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	command := exec.CommandContext(ctx, python, append([]string{script}, args...)...)
	command.Dir = dir
	env := make([]string, 0, len(os.Environ())+1)
	for _, entry := range os.Environ() {
		if !strings.HasPrefix(strings.ToUpper(entry), "RUNNER_TEMP=") {
			env = append(env, entry)
		}
	}
	command.Env = append(env, "RUNNER_TEMP="+dir)
	var stdout, stderr bytes.Buffer
	command.Stdout, command.Stderr = &stdout, &stderr
	err := command.Run()
	if ctx.Err() != nil {
		t.Fatalf("the verifier did not finish: %v", ctx.Err())
	}
	if err == nil {
		return ciVerifierResult{stdout: stdout.String(), stderr: stderr.String()}
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return ciVerifierResult{code: exit.ExitCode(), stdout: stdout.String(), stderr: stderr.String()}
	}
	t.Fatalf("run the verifier: %v", err)
	return ciVerifierResult{}
}

// keepCIFixture stores a synthetic stream with the verifier's answer when
// MANDALA_CI_VERIFIER_EVIDENCE_DIR names a directory.
func keepCIFixture(t *testing.T, fixture ciFixture, stream string, result ciVerifierResult) {
	t.Helper()
	root := os.Getenv(ciEvidenceEnv)
	if root == "" {
		return
	}
	dir := filepath.Join(root, strings.NewReplacer(" ", "_", "/", "_").Replace(fixture.name))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Errorf("create %s: %v", dir, err)
		return
	}
	expected := "exit 0\n"
	if fixture.problem != "" {
		expected = "exit 1, stderr contains " + ciProblemPrefix + fixture.problem + "\n"
	}
	files := map[string][]byte{
		ciEventFile:    []byte(stream),
		"stdout.txt":   []byte(result.stdout),
		"stderr.txt":   []byte(result.stderr),
		"exit.txt":     []byte(fmt.Sprintf("%d\n", result.code)),
		"expected.txt": []byte(expected),
	}
	for name, content := range files {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, content, 0o600); err != nil {
			t.Errorf("write %s: %v", path, err)
		}
	}
}

// parseCIListOutput accepts either line ending and removes one final line
// terminator. All other whitespace and any empty lines remain for comparison.
func parseCIListOutput(stdout string) []string {
	stdout = strings.ReplaceAll(stdout, "\r\n", "\n")
	return strings.Split(strings.TrimSuffix(stdout, "\n"), "\n")
}

// ciFirstListDifference names the first entry where a parsed --list output
// differs from the required names, so a failed comparison reports the
// offending line and not only two counts.
func ciFirstListDifference(got, want []string) string {
	for index := 0; index < len(got) && index < len(want); index++ {
		if got[index] != want[index] {
			return fmt.Sprintf("first difference: got[%d] %q want[%d] %q", index, got[index], index, want[index])
		}
	}
	if len(got) < len(want) {
		return fmt.Sprintf("missing: %q", want[len(got)])
	}
	return fmt.Sprintf("unexpected: %q", got[len(want)])
}

func TestCIWindowsRequiredListDifference(t *testing.T) {
	for _, row := range []struct {
		name   string
		got    []string
		want   []string
		expect string
	}{
		{"stray_CR", []string{"pkg TestA\r", "pkg TestB"}, []string{"pkg TestA", "pkg TestB"},
			`first difference: got[0] "pkg TestA\r" want[0] "pkg TestA"`},
		{"later_entry", []string{"pkg TestA", "pkg TestC"}, []string{"pkg TestA", "pkg TestB"},
			`first difference: got[1] "pkg TestC" want[1] "pkg TestB"`},
		{"missing", []string{"pkg TestA"}, []string{"pkg TestA", "pkg TestB"}, `missing: "pkg TestB"`},
		{"unexpected", []string{"pkg TestA", "pkg TestB", "pkg TestC"}, []string{"pkg TestA", "pkg TestB"},
			`unexpected: "pkg TestC"`},
		{"empty", nil, []string{"pkg TestA"}, `missing: "pkg TestA"`},
	} {
		t.Run(row.name, func(t *testing.T) {
			if got := ciFirstListDifference(row.got, row.want); got != row.expect {
				t.Fatalf("difference %q, want %q", got, row.expect)
			}
		})
	}
}

func TestCIWindowsRequiredListOutput(t *testing.T) {
	const first, second = "pkg TestA", "pkg TestB"
	want := []string{first, second}
	for _, row := range []struct {
		name   string
		stdout string
		match  bool
	}{
		{"LF", first + "\n" + second + "\n", true},
		{"CRLF", first + "\r\n" + second + "\r\n", true},
		{"bare_CR", first + "\r" + second + "\n", false},
		{"trailing_space", first + " \n" + second + "\n", false},
		{"tab_in_name", "pkg\tTestA\n" + second + "\n", false},
		{"blank_line", first + "\n\n" + second + "\n", false},
		{"trailing_blank_line", first + "\n" + second + "\n\n", false},
		{"missing_name", first + "\n", false},
		{"duplicate_name", first + "\n" + first + "\n" + second + "\n", false},
		{"reordered_names", second + "\n" + first + "\n", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			got := parseCIListOutput(row.stdout)
			if slices.Equal(got, want) != row.match {
				t.Fatalf("parsed --list output %q, want equality with %q to be %t", got, want, row.match)
			}
		})
	}
}

func TestCIWindowsRequiredVerifierFixtures(t *testing.T) {
	verifier := readCIVerifier(t)
	python := findCIPython(t)
	root := t.TempDir()
	script := filepath.Join(root, "verify.py")
	if err := os.WriteFile(script, []byte(verifier.script), 0o600); err != nil {
		t.Fatalf("write the verifier script: %v", err)
	}

	want := make([]string, 0, len(verifier.names))
	for _, name := range verifier.names {
		want = append(want, name.String())
	}
	slices.Sort(want)
	checkList := func(t *testing.T, result ciVerifierResult) {
		t.Helper()
		got := parseCIListOutput(result.stdout)
		if result.code != 0 || result.stderr != "" || !slices.Equal(got, want) {
			t.Fatalf("--list: exit=%d stderr=%q\n got %d names\nwant %d names\n%s",
				result.code, result.stderr, len(got), len(want), ciFirstListDifference(got, want))
		}
	}
	t.Run("list", func(t *testing.T) {
		result := runCIVerifier(t, python, script, t.TempDir(), "--list")
		checkList(t, result)
		if evidence := os.Getenv(ciEvidenceEnv); evidence != "" {
			path := filepath.Join(evidence, "list.txt")
			if err := os.MkdirAll(evidence, 0o700); err == nil {
				_ = os.WriteFile(path, []byte(result.stdout), 0o600)
			}
		}
	})
	t.Run("list_CRLF", func(t *testing.T) {
		const crlfStdout = `import io
import sys
sys.stdout = io.TextIOWrapper(sys.stdout.buffer, encoding=sys.stdout.encoding, newline="\r\n")
`
		crlfScript := filepath.Join(root, "verify-crlf.py")
		if err := os.WriteFile(crlfScript, []byte(crlfStdout+verifier.script), 0o600); err != nil {
			t.Fatalf("write the CRLF verifier script: %v", err)
		}
		result := runCIVerifier(t, python, crlfScript, t.TempDir(), "--list")
		checkList(t, result)
		if count := strings.Count(result.stdout, "\r\n"); count != len(want) {
			t.Fatalf("--list: got %d CRLF line endings, want %d", count, len(want))
		}
	})

	events := filepath.Join(root, "events")
	if err := os.Mkdir(events, 0o700); err != nil {
		t.Fatalf("create %s: %v", events, err)
	}
	for _, fixture := range ciVerifierFixtures() {
		t.Run(fixture.name, func(t *testing.T) {
			stream := ciWriteEvents(fixture.edit(ciCompleteStream(verifier.names)))
			if fixture.text != nil {
				stream = fixture.text(stream)
			}
			if err := os.WriteFile(filepath.Join(events, ciEventFile), []byte(stream), 0o600); err != nil {
				t.Fatalf("write the synthetic stream: %v", err)
			}
			result := runCIVerifier(t, python, script, events)
			output := result.stdout + result.stderr
			reported := strings.Contains(output, ciSuccessLine)
			switch {
			case fixture.problem == "":
				if result.code != 0 || !reported || strings.Contains(output, ciProblemPrefix) {
					t.Fatalf("the verifier did not accept the stream: exit=%d\n%s%s", result.code, result.stdout, result.stderr)
				}
			case result.code == 0 || reported || !strings.Contains(output, ciProblemPrefix+fixture.problem):
				t.Fatalf("the verifier did not report %q: exit=%d\n%s%s",
					ciProblemPrefix+fixture.problem, result.code, result.stdout, result.stderr)
			}
			keepCIFixture(t, fixture, stream, result)
		})
	}
}
