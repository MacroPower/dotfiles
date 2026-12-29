// Package proc runs other programs, such as git and aven.
//
// Each program runs to its end, and [Run] returns its output as text. A
// program that ends with another status than 0 gives an [ExitError]. The
// text of that error quotes the command for a shell, so the reader can
// paste the command to run it again.
package proc

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"strings"
)

// unsafeInShell matches a character that a shell might not read as
// itself.
var unsafeInShell = regexp.MustCompile(`[^\w@%+=:,./-]`)

// Output holds what a program wrote.
type Output struct {
	Stdout string
	Stderr string
}

// ExitError reports a program that ended with another status than 0.
type ExitError struct {
	Output

	// Dir is the directory in which the program ran.
	Dir string

	// Args holds the name of the program and its arguments.
	Args []string

	// Status is the exit status. It is -1 for a program that a signal
	// ended.
	Status int
}

// Error implements error.
func (e *ExitError) Error() string {
	return fmt.Sprintf("%s failed in %s:\n%s%s", Join(e.Args...), e.Dir, e.Stdout, e.Stderr)
}

// Run runs a program in dir with stdin as its standard input. The error
// is an [*ExitError] when the program ends with another status than 0.
// The output is complete in that case too.
func Run(dir, stdin, name string, args ...string) (Output, error) {
	var stdout, stderr bytes.Buffer

	cmd := exec.CommandContext(context.Background(), name, args...) //nolint:gosec // the purpose of the package
	cmd.Dir = dir
	cmd.Stdin = strings.NewReader(stdin)
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	err := cmd.Run()
	out := Output{Stdout: stdout.String(), Stderr: stderr.String()}

	var exit *exec.ExitError

	if errors.As(err, &exit) {
		return out, &ExitError{Output: out, Dir: dir, Args: append([]string{name}, args...), Status: exit.ExitCode()}
	}

	if err != nil {
		return out, fmt.Errorf("running %s: %w", name, err)
	}

	return out, nil
}

// Text runs a program in dir and returns its output without the white
// space around it.
func Text(dir, name string, args ...string) (string, error) {
	out, err := Run(dir, "", name, args...)
	if err != nil {
		return "", err
	}

	return strings.TrimSpace(out.Stdout), nil
}

// Try runs a program in dir and reports whether it succeeded. The error
// is set only when the program cannot start.
func Try(dir, name string, args ...string) (Output, bool, error) {
	out, err := Run(dir, "", name, args...)

	var exit *ExitError

	if errors.As(err, &exit) {
		return out, false, nil
	}

	return out, err == nil, err
}

// Quote returns a text as one word of a shell command.
func Quote(text string) string {
	if text != "" && !unsafeInShell.MatchString(text) {
		return text
	}

	return "'" + strings.ReplaceAll(text, "'", `'"'"'`) + "'"
}

// Join returns the shell command that passes each text as one word.
func Join(words ...string) string {
	quoted := make([]string, 0, len(words))
	for _, word := range words {
		quoted = append(quoted, Quote(word))
	}

	return strings.Join(quoted, " ")
}
