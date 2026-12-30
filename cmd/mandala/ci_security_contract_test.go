package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func TestCISecurityContractVerifier(t *testing.T) {
	python := findCIPython(t)
	script := filepath.Join(t.TempDir(), "contract-verifier.py")
	program := readCIWorkflowScript(t, `"$PYTHON_BIN" - <<'PY_SECURITY'`, "PY_SECURITY")
	if err := os.WriteFile(script, []byte(program), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, runner := range []string{"Linux", "macOS", "Windows"} {
		t.Run(runner, func(t *testing.T) {
			t.Setenv("RUNNER_OS", runner)
			dir := t.TempDir()
			list := runCIVerifier(t, python, script, dir, "--list")
			got := parseCIListOutput(list.stdout)
			want := sourceSecurityContractCases(t, runner)
			if list.code != 0 || list.stderr != "" || !slices.Equal(got, want) {
				t.Fatalf("required cases for %s: exit=%d stderr=%q\n%s", runner, list.code, list.stderr, ciFirstListDifference(got, want))
			}

			names := make([]ciRequiredName, 0, len(want))
			for _, name := range want {
				names = append(names, ciRequiredName{pkg: ciCLIPackage, test: name})
			}
			const subtest = "TestSecurityP07OtherUpdatablePathRejected/ancestor"
			complete := ciCompleteStream(names)
			fixtures := []struct {
				name   string
				events []ciTestEvent
				error  string
			}{
				{"complete", complete, ""},
				{"missing_filesystem_case", ciDropTest(complete, ciCLIPackage, "TestSecurityI04UnsupportedFilesystem"), "never started on this runner"},
				{"missing_subtest", ciDropTest(complete, ciCLIPackage, subtest), "subtest never started on this runner"},
				{"skipped_subtest", ciReplaceAction(complete, ciCLIPackage, subtest, "pass", "skip"), "did not run and pass exactly once (run, skip)"},
			}
			for _, fixture := range fixtures {
				t.Run(fixture.name, func(t *testing.T) {
					if err := os.WriteFile(filepath.Join(dir, ciEventFile), []byte(ciWriteEvents(fixture.events)), 0o600); err != nil {
						t.Fatal(err)
					}
					result := runCIVerifier(t, python, script, dir)
					if fixture.error == "" {
						if result.code != 0 || result.stderr != "" || !strings.Contains(result.stdout, "executed and passed without skips") {
							t.Fatalf("complete stream: %+v", result)
						}
					} else if result.code == 0 || !strings.Contains(result.stderr, fixture.error) {
						t.Fatalf("incomplete stream was not rejected as expected: %+v", result)
					}
				})
			}
		})
	}
}

func sourceSecurityContractCases(t *testing.T, runner string) []string {
	t.Helper()
	files := []string{"security_contract_test.go"}
	switch runner {
	case "Linux":
		files = append(files, "security_contract_unix_test.go", "security_hook_linux_test.go")
	case "macOS":
		files = append(files, "security_contract_unix_test.go", "security_contract_darwin_test.go", "security_hook_darwin_test.go")
	case "Windows":
		files = append(files, "security_contract_windows_test.go", "security_hook_windows_test.go")
	}
	var names []string
	for _, path := range files {
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || !strings.HasPrefix(fn.Name.Name, "TestSecurity") {
				continue
			}
			names = append(names, fn.Name.Name)
			ast.Inspect(fn.Body, func(node ast.Node) bool {
				call, ok := node.(*ast.CallExpr)
				if !ok {
					return true
				}
				method, ok := call.Fun.(*ast.SelectorExpr)
				if !ok || method.Sel.Name != "Run" || len(call.Args) != 2 {
					return true
				}
				name, ok := call.Args[0].(*ast.BasicLit)
				if !ok || name.Kind != token.STRING {
					t.Fatalf("%s must give mandatory subtests literal names", fn.Name.Name)
				}
				sub, err := strconv.Unquote(name.Value)
				if err != nil {
					t.Fatal(err)
				}
				full := fn.Name.Name + "/" + sub
				if runner != "Windows" || (full != "TestSecurityC04EmptyBoundaryDoesNotFallThrough/discovery" &&
					full != "TestSecurityI01SafeBoundaryCreatedAndReused/existing_private_boundary") {
					names = append(names, full)
				}
				return true
			})
		}
	}
	slices.Sort(names)
	return names
}
