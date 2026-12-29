package review

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"go.jacobcolvin.com/dotfiles/tools/aven-ultra/launch"
)

const (
	// commandEnv makes the test binary run a command of the program
	// instead of the tests, so that a test can set the directory and the
	// variables of the command. When the variable names a file, each launch
	// of the command ends at once with the result in that file. So a test
	// applies a result without the agents that lead to it.
	commandEnv = "AVEN_ULTRA_TEST_COMMAND"

	// realLoop is the value of commandEnv for a command that runs
	// [reviewTask].
	realLoop = "loop"
)

// These paths come from TestMain. go test repeats a package when a
// variable that its tests read has another value, and PATH differs in each
// worktree. It does not record what TestMain reads before it runs the
// tests.
var (
	// testBinary is the path of the test binary, which also runs the
	// commands and the stubs.
	testBinary string

	// gitPath is the path of git. It is empty on a host without git.
	gitPath string

	// systemPath is the PATH of the test binary.
	systemPath string
)

func TestMain(m *testing.M) {
	// The stubs are links to the test binary.
	switch filepath.Base(os.Args[0]) {
	case "aven":
		os.Exit(avenStub(os.Args[1:]))
	case "git":
		os.Exit(gitStub(os.Args[1:]))
	}

	if result := os.Getenv(commandEnv); result != "" {
		os.Exit(runCommand(result, os.Args[1:]))
	}

	os.Exit(runTests(m))
}

// runTests runs the tests and removes the templates that they build.
func runTests(m *testing.M) int {
	var err error

	testBinary, err = os.Executable()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)

		return 1
	}

	systemPath = os.Getenv("PATH")

	gitPath, err = exec.LookPath("git")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)

		return 1
	}

	templateDir, err = os.MkdirTemp("", "aven-ultra-review-")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)

		return 1
	}

	defer func() { _ = os.RemoveAll(templateDir) }() //nolint:errcheck // best effort

	return m.Run()
}

// runCommand runs a command of the program as main does.
func runCommand(result string, args []string) int {
	loop := reviewTask
	if result != realLoop {
		loop = canned(result)
	}

	err := newProgram(loop).Run(args, os.Stdout, os.Stderr)
	if err != nil {
		fmt.Fprintf(os.Stderr, "aven-ultra: %v\n", err)

		return 1
	}

	return 0
}

// canned returns a loop that does not start an agent and returns the result in a
// file.
func canned(file string) launch.Loop[launchInput, result] {
	return func(launchInput, launch.Ask) (result, error) {
		var value result

		data, err := os.ReadFile(file)
		must(err)
		must(json.Unmarshal(data, &value))

		return value, nil
	}
}
