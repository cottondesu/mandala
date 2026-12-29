package mandala

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

const rootHelp = `Usage: mandala [--project DIR] <command> [flags] [arguments]
       mandala --version

Commands: init, add, mark, done, status, gaps, show, clean, batch
Use "mandala <command> --help" for command syntax.
`

func Run(args []string, start string, stdout, stderr io.Writer) int {
	return run(args, start, os.Stdin, stdout, stderr, currentModuleVersion())
}

// RunCurrentDirectory is Run for the working directory of the process. That
// directory is the only start the process can observe without a pathname, so
// the selection binds the project it establishes to it before anything is
// opened (see validatedProjectIdentity). A start passed by name, as Run and
// run receive it, is not bound: a caller that names a directory is
// responsible for the name.
func RunCurrentDirectory(args []string, stdout, stderr io.Writer) int {
	start, err := os.Getwd()
	if err != nil {
		fmt.Fprintf(stderr, "mandala: E_IO: get working directory: %v\n", err)
		return 2
	}
	return runWithProjectStart(args, projectStart{path: start, processCWD: true}, os.Stdin, stdout, stderr, currentModuleVersion())
}

func run(args []string, start string, stdin io.Reader, stdout, stderr io.Writer, moduleVersion string) int {
	return runWithProjectStart(args, projectStart{path: start}, stdin, stdout, stderr, moduleVersion)
}

// validateProjectStart is the platform's judgment of the project selection a
// command line asks for, made once the command's syntax and input are
// accepted and before any project is resolved: whether the start and the
// override it names can be verified at all. Windows replaces it to accept
// only an explicit, fully qualified local drive path.
var validateProjectStart = func(start projectStart, project string) error {
	if !start.processCWD || project == "" || filepath.IsAbs(project) {
		return nil
	}
	// Relative selection first proves that the process still occupies the
	// protected directory used as the base for the override.
	_, root, err := openInitialDirectory(start.path, true)
	if err != nil {
		return selectionFailure(err)
	}
	return root.Close()
}

// runWithProjectStart is run for a start that may be the working directory
// of the process.
func runWithProjectStart(args []string, start projectStart, stdin io.Reader, stdout, stderr io.Writer, moduleVersion string) int {
	rootFlags := flag.NewFlagSet("mandala", flag.ContinueOnError)
	rootFlags.SetOutput(io.Discard)
	project := rootFlags.String("project", "", "project root directory")
	version := rootFlags.Bool("version", false, "report CLI build version")
	parseErr := rootFlags.Parse(args)
	projectSpecified, versionSpecified := false, false
	rootFlags.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "project":
			projectSpecified = true
		case "version":
			versionSpecified = true
		}
	})
	if versionSpecified && len(args) != 1 {
		return writeError(stderr, problem("E_USAGE", "--version must be used alone"))
	}
	if parseErr != nil {
		if errors.Is(parseErr, flag.ErrHelp) {
			return writeResult(stdout, stderr, rootHelp, 0)
		}
		return writeError(stderr, problem("E_USAGE", "%v", parseErr))
	}
	remaining := rootFlags.Args()
	if *version {
		return writeResult(stdout, stderr, renderVersion(moduleVersion), 0)
	}
	if projectSpecified && *project == "" {
		return writeError(stderr, problem("E_USAGE", "--project requires a directory"))
	}
	if len(remaining) == 0 {
		return writeError(stderr, problem("E_USAGE", "missing command; use --help"))
	}
	output, code, err := execute(remaining[0], remaining[1:], start, *project, stdin, stderr)
	if err != nil {
		return writeError(stderr, err)
	}
	return writeResult(stdout, stderr, output, code)
}

func execute(name string, args []string, start projectStart, project string, stdin io.Reader, stderr io.Writer) (string, int, error) {
	switch name {
	case "init", "add", "mark", "done", "status", "gaps", "show", "clean", "batch":
	default:
		return "", 0, problem("E_USAGE", "unknown command %q", name)
	}
	if name == "batch" {
		return executeBatch(args, start, project, stdin)
	}
	flags := flag.NewFlagSet(name, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	var optional, requiredOnly, jsonOutput *bool
	switch name {
	case "add":
		optional = flags.Bool("optional", false, "make this cell optional")
	case "gaps":
		requiredOnly = flags.Bool("required", false, "show only required gaps")
		jsonOutput = flags.Bool("json", false, "write JSON")
	case "status", "show":
		jsonOutput = flags.Bool("json", false, "write JSON")
	}
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return commandHelp(name), 0, nil
		}
		return "", 0, problem("E_USAGE", "%v", err)
	}
	positional := flags.Args()
	want := 0
	switch name {
	case "init", "add", "done":
		want = 1
	case "mark":
		want = 2
	}
	if len(positional) != want {
		return "", 0, problem("E_USAGE", "%s expects %d argument(s); use --help", name, want)
	}
	// The platform decides here whether the project selection the command
	// asks for can be verified at all; syntax errors above come first.
	if err := validateProjectStart(start, project); err != nil {
		return "", 0, err
	}
	if name == "init" {
		s, err := NewState(positional[0])
		if err != nil {
			return "", 0, problem("E_USAGE", "%v", err)
		}
		root := projectPath(start.path, project)
		if project == "" {
			root = start.path
		}
		// The start is bound to the working directory of the process only
		// while no --project names another directory.
		return initCommandAt(root, project == "" && start.processCWD, s, stderr)
	}
	if name == "clean" {
		return "", 0, cleanAtPath(start.path, start.processCWD, project)
	}
	p, err := selectProjectAt(start, project)
	if err != nil {
		return "", 0, err
	}
	defer p.Close()
	s, err := p.load()
	if err != nil {
		return "", 0, err
	}
	switch name {
	case "add":
		if err := s.Add(positional[0], *optional); err != nil {
			return "", 0, err
		}
		return "", 0, saveState(p, s)
	case "mark":
		if err := s.Mark(positional[0], Status(positional[1])); err != nil {
			return "", 0, err
		}
		return "", 0, saveState(p, s)
	case "done":
		if err := s.Mark(positional[0], Done); err != nil {
			return "", 0, err
		}
		return "", 0, saveState(p, s)
	case "status":
		code := 0
		if s.Counts().RequiredOpen > 0 {
			code = 1
		}
		if *jsonOutput {
			output, err := renderStatusJSON(s)
			return output, code, err
		}
		return renderStatus(s), code, nil
	case "gaps":
		code := 0
		if s.Counts().RequiredOpen > 0 {
			code = 1
		}
		output, err := renderGaps(s, *requiredOnly, *jsonOutput)
		return output, code, err
	case "show":
		output, err := renderShow(s, *jsonOutput)
		return output, 0, err
	}
	return "", 0, problem("E_USAGE", "unknown command %q", name)
}

func commandHelp(name string) string {
	switch name {
	case "init":
		return "Usage: mandala [--project DIR] init <goal>\n"
	case "add":
		return "Usage: mandala [--project DIR] add [--optional] <id>\n"
	case "mark":
		return "Usage: mandala [--project DIR] mark <id> <open|done|na>\n"
	case "done":
		return "Usage: mandala [--project DIR] done <id>\n"
	case "status":
		return "Usage: mandala [--project DIR] status [--json]\n"
	case "gaps":
		return "Usage: mandala [--project DIR] gaps [--required] [--json]\n"
	case "show":
		return "Usage: mandala [--project DIR] show [--json]\n"
	case "batch":
		return "Usage: mandala [--project DIR] batch --file <file|-> [--dry-run] [--json]\n"
	default:
		return fmt.Sprintf("Usage: mandala [--project DIR] %s\n", name)
	}
}

func writeResult(stdout, stderr io.Writer, output string, code int) int {
	if _, err := io.WriteString(stdout, output); err != nil {
		return writeError(stderr, fmt.Errorf("write stdout: %w", err))
	}
	return code
}

func writeError(stderr io.Writer, err error) int {
	code := "E_IO"
	var p *Problem
	if errors.As(err, &p) {
		code = p.Code
	}
	fmt.Fprintf(stderr, "mandala: %s: %s\n", code, err)
	return 2
}
