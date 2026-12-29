package closer

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"go.jacobcolvin.com/dotfiles/tools/aven-ultra/cli"
)

var (
	// grace is how long a landing waits for the processes of a step to end
	// after each signal that it sends them. The tests shorten the wait.
	grace = 5 * time.Second

	// endSignals lists the signals that end the land command. The command
	// stops the step that runs before it ends.
	endSignals = []os.Signal{syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP}
)

// stepResult says how a step of a landing ended.
type stepResult struct {
	// log is the path of the file that holds the output of the step.
	log string

	// status is the exit status. It is not 0 for a step that a signal ended
	// or that the landing stopped.
	status int

	// stopped says whether the landing stopped the step at its time limit.
	stopped bool
}

// passed reports whether the step succeeded.
func (s *stepResult) passed() bool {
	return s.status == 0
}

// text returns the log of the step. Each carriage return ends a line, so
// each update of a progress meter is a line of its own.
func (s *stepResult) text() string {
	data, err := os.ReadFile(s.log)
	if err != nil {
		return ""
	}

	text := strings.NewReplacer("\r\n", "\n", "\r", "\n").Replace(string(data))

	return strings.ToValidUTF8(text, "\uFFFD")
}

// tail returns the last lines of the log.
func (s *stepResult) tail() string {
	const most = 40

	lines := strings.Split(strings.TrimSuffix(s.text(), "\n"), "\n")

	return strings.Join(lines[max(0, len(lines)-most):], "\n")
}

// runStep runs one step of a landing in dir. It writes the output of the
// step to the log file.
//
// The step leads a session and a process group of its own, so that the
// landing can stop the step together with each process that the step
// started. When the step runs longer than limit, the function stops that
// group, as [stopGroup] says. A limit of 0 gives the step no time limit.
//
// The function also stops the group when a signal of endSignals ends the
// land command during the step. It then returns a [cli.StatusError]. A
// signal that comes while the function stops the group ends the command
// after the group stops. Between the steps, a signal ends the command at
// once, and the git command that the land command runs then keeps running
// until it ends. A killed git command can leave a lock file of git in the
// main checkout. A SIGINT or a SIGHUP that the caller ignores remains
// ignored.
func runStep(dir, log string, limit time.Duration, args ...string) (*stepResult, error) {
	file, err := os.Create(log)
	if err != nil {
		return nil, fmt.Errorf("creating the log of the step: %w", err)
	}

	defer func() { _ = file.Close() }() //nolint:errcheck // the step wrote the file

	signals := make(chan os.Signal, len(endSignals))

	for _, sig := range endSignals {
		if !signal.Ignored(sig) {
			signal.Notify(signals, sig)
		}
	}

	defer signal.Stop(signals)

	cmd := exec.CommandContext(context.Background(), args[0], args[1:]...) //nolint:gosec // a command of the run config
	cmd.Dir = dir
	cmd.Stdout = file
	cmd.Stderr = file
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}

	err = cmd.Start()
	if err != nil {
		return nil, fmt.Errorf("starting %s: %w", args[0], err)
	}

	ended := make(chan error, 1)

	// The leader of the group remains in the group until the landing reads
	// its exit status.
	go func() { ended <- cmd.Wait() }()

	var timeout <-chan time.Time

	if limit > 0 {
		timer := time.NewTimer(limit)
		defer timer.Stop()

		timeout = timer.C
	}

	result := &stepResult{log: log}

	select {
	case err = <-ended:
		// The error says only that the status is not 0.
		if cmd.ProcessState == nil {
			return nil, fmt.Errorf("waiting for %s: %w", args[0], err)
		}

		result.status = cmd.ProcessState.ExitCode()

	case <-timeout:
		stopGroup(cmd.Process.Pid)

		result.status, result.stopped = -1, true

	case sig := <-signals:
		stopGroup(cmd.Process.Pid)

		return nil, signaled(sig)
	}

	signal.Stop(signals)

	select {
	case sig := <-signals:
		return nil, signaled(sig)
	default:
		return result, nil
	}
}

// signaled returns the error that ends the command after a signal, with
// the status that a shell gives for the signal.
func signaled(sig os.Signal) error {
	const base = 128

	number, ok := sig.(syscall.Signal)
	if !ok {
		return cli.StatusError(1) //nolint:wrapcheck // the status ends the program
	}

	return cli.StatusError(base + int(number)) //nolint:wrapcheck // the status ends the program
}

// stopGroup ends every process of a process group.
//
// The group first gets SIGINT, the signal of an interrupt from the
// keyboard. git then removes its lock files. lefthook 2.2 runs some hook
// commands in process groups of their own, and it ends those groups only
// after SIGINT. The processes that still run [grace] later get SIGTERM, and
// the processes that run [grace] after SIGTERM get SIGKILL. The function
// waits [grace] at most for the processes that it kills. A process that
// left the group keeps running when no process of the group ends it.
func stopGroup(group int) {
	const poll = 50 * time.Millisecond

	for _, sig := range []syscall.Signal{syscall.SIGINT, syscall.SIGTERM, syscall.SIGKILL} {
		deadline := time.Now().Add(grace)

		for err := syscall.Kill(-group, sig); ; err = syscall.Kill(-group, 0) {
			if err != nil {
				// The group holds no process, or no process that the landing
				// can signal.
				return
			}

			if !time.Now().Before(deadline) {
				break
			}

			time.Sleep(poll)
		}
	}
}
