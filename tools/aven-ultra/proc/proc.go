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
		return out, &ExitError{Output: out, Dir: dir, Args: append([]string{name}, args...)}
	}

	if err != nil {
		return out, fmt.Errorf("running %s: %w", name, err)
	}

	return out, nil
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
