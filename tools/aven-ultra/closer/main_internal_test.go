package closer

import (
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"go.jacobcolvin.com/dotfiles/tools/aven-ultra/cli"
)

const (
	// commandEnv makes the test binary run a command of the program
	// instead of the tests, so that a test can set the directory and the
	// variables of the command.
	commandEnv = "AVEN_ULTRA_TEST_COMMAND"

	// lockWaitEnv and graceEnv shorten the waits of a landing, such as
	// "500ms".
	lockWaitEnv = "AVEN_ULTRA_TEST_LOCK_WAIT"
	graceEnv    = "AVEN_ULTRA_TEST_GRACE"

	// memoryRootEnv, memoryWaitEnv, and memoryPollEnv set where a landing
	// reads the memory and how it waits for memory.
	memoryRootEnv = "AVEN_ULTRA_TEST_MEMORY_ROOT"
	memoryWaitEnv = "AVEN_ULTRA_TEST_MEMORY_WAIT"
	memoryPollEnv = "AVEN_ULTRA_TEST_MEMORY_POLL"

	// stepEnv makes the test binary run as a step of a landing that hangs.
	// The step writes its process ID, or that of its child, to the file that
	// PROCESS names.
	stepEnv = "AVEN_ULTRA_TEST_STEP"

	// stepManager is a step that stands in for lefthook. It runs a process
	// in a process group of its own, and it ends that process only after
	// SIGINT.
	stepManager = "manager"

	// stepOutlasts is a step that keeps running after SIGINT. It adds a line
	// to the file that INTERRUPTED names for each SIGINT.
	stepOutlasts = "outlasts"

	// hang is how long a step hangs, in seconds. It is more than any wait of
	// a test, so a step that a test finds ended did not end by itself.
	hang = "60"
)

// These paths come from TestMain. go test repeats a package when a variable
// that its tests read has another value, and PATH differs in each worktree.
// It does not record what TestMain reads before it runs the tests.
var (
	// testBinary is the path of the test binary, which also runs the
	// commands and the stubs.
	testBinary string

	// gitPath is the path of git.
	gitPath string

	// systemPath is the PATH of the test binary.
	systemPath string

	// root is set for a test that runs as root. root writes a directory
	// whose mode refuses the write.
	root bool
)

func TestMain(m *testing.M) {
	// The stubs are links to the test binary.
	switch filepath.Base(os.Args[0]) {
	case "aven":
		os.Exit(stub(avenStub(os.Args[1:])))
	case "git":
		os.Exit(stub(gitStub(os.Args[1:])))
	}

	switch {
	case os.Getenv(commandEnv) != "":
		os.Exit(runCommand(os.Args[1:]))
	case os.Getenv(stepEnv) != "":
		os.Exit(stub(hangingStep(os.Getenv(stepEnv))))
	}

	os.Exit(runTests(m))
}

// runTests runs the tests and removes the template that they build.
func runTests(m *testing.M) int {
	var err error

	testBinary, err = os.Executable()
	if err == nil {
		gitPath, err = exec.LookPath("git")
	}

	if err == nil {
		templateDir, err = os.MkdirTemp("", "aven-ultra-close-")
	}

	if err != nil {
		return stub(err)
	}

	defer func() { _ = os.RemoveAll(templateDir) }() //nolint:errcheck // best effort

	systemPath = os.Getenv("PATH")
	root = os.Geteuid() == 0

	return m.Run()
}

// runCommand runs a command of the program as main does.
func runCommand(args []string) int {
	memoryRoot = os.Getenv(memoryRootEnv)

	for name, wait := range map[string]*time.Duration{
		lockWaitEnv: &lockWait, graceEnv: &grace, memoryWaitEnv: &memoryWait, memoryPollEnv: &memoryPoll,
	} {
		if value := os.Getenv(name); value != "" {
			parsed, err := time.ParseDuration(value)
			must(err)

			*wait = parsed
		}
	}

	err := Run(args, os.Stdout, os.Stderr)

	status, printed := cli.Status(err)
	if printed {
		fmt.Fprintf(os.Stderr, "aven-ultra: %v\n", err)
	}

	return status
}

// stub returns the exit status of a program that ended with an error.
func stub(err error) int {
	if err != nil {
		fmt.Fprintf(os.Stderr, "aven-ultra: %v\n", err)

		return 1
	}

	return 0
}

// hangingStep runs a step that hangs, as [stepManager] or [stepOutlasts]
// says.
func hangingStep(kind string) error {
	interrupts := make(chan os.Signal, 1)
	signal.Notify(interrupts, os.Interrupt)

	if kind == stepManager {
		child := exec.Command("sleep", hang) //nolint:noctx // the step ends the child
		child.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		must(child.Start())
		recordProcess(child.Process.Pid)
		<-interrupts
		must(child.Process.Kill())

		_ = child.Wait() //nolint:errcheck // the kill ends the child

		return stubError("interrupted")
	}

	recordProcess(os.Getpid())

	for range interrupts {
		f, err := os.OpenFile(os.Getenv("INTERRUPTED"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
		must(err)

		_, err = f.WriteString("SIGINT\n")
		must(err)
		must(f.Close())
	}

	return nil
}

// recordProcess writes a process ID to the file that PROCESS names.
func recordProcess(id int) {
	must(os.WriteFile(os.Getenv("PROCESS"), fmt.Appendf(nil, "%d\n", id), 0o644))
}
