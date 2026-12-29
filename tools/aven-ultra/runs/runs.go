// Package runs records the run of each repository on a host, and it writes
// the files of a run.
//
// A run of a skill keeps its state in a directory of its own, the run
// directory. Each host records the path of the run directory of each
// repository, so a later session finds the run without arguments. The
// [Dir] variable names the directory of those records. Sandboxed commands
// can write that directory, but they cannot write the git config of a
// repository. The run directory of one host does not exist on another
// host that mounts the same repository, so each host keeps its own
// records.
//
// Several sessions can run commands on one run at the same time. So a
// command holds the lock of [Lock] around each change of a run, and it
// writes each file with [WriteFile].
package runs

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"go.jacobcolvin.com/dotfiles/tools/aven-ultra/proc"
)

const (
	// Dir is the environment variable that names the directory of the
	// records. home/claude.nix sets it to a directory of the state home
	// that sandboxed commands can write.
	Dir = "DOTFILES_SKILL_RUNS_DIR"

	// SessionID is the environment variable in which Claude Code names
	// the session of each command that it runs.
	SessionID = "CLAUDE_CODE_SESSION_ID"

	// workDir is the directory beside the records that holds the work
	// clone of each repository.
	workDir = "work"
)

var (
	// ErrNoDir reports an environment without the directory of the
	// records.
	ErrNoDir = errors.New("the variable " + Dir + " names no directory")

	// ErrNoRecord reports a repository without a run on this host.
	ErrNoRecord = errors.New("this host records no run of the repository")

	// ErrNoRepo reports a directory outside a git repository.
	ErrNoRepo = errors.New("run this from inside a git repository")

	// errIncomplete reports a record that lacks a field.
	errIncomplete = errors.New("the record names no run directory or no host")
)

// NoRepoError is the [ErrNoRepo] of a git command that found no
// repository. git also refuses some repositories, such as one whose config
// it cannot read, and Stderr then holds the cause.
type NoRepoError struct {
	// Stderr is what git wrote to stderr.
	Stderr string
}

// Error returns the text of [ErrNoRepo].
func (e *NoRepoError) Error() string {
	return ErrNoRepo.Error()
}

// Unwrap returns [ErrNoRepo].
func (e *NoRepoError) Unwrap() error {
	return ErrNoRepo
}

// Session returns the ID of the Claude Code session that runs this
// command. The ID is empty for a command that runs outside a session.
func Session() string {
	return os.Getenv(SessionID)
}

// Records holds the runs of one skill on this host. Create instances with
// [Open].
type Records struct {
	dir string
}

// Record names the run of a repository.
type Record struct {
	Repo string `json:"repo"`

	// Run is the path of the run directory.
	Run string `json:"run"`

	// Host is the host that wrote the record. Several hosts can share the
	// directory of the records.
	Host string `json:"host"`
}

// Local reports whether this host wrote the record.
func (r Record) Local() (bool, error) {
	host, err := os.Hostname()
	if err != nil {
		return false, fmt.Errorf("finding the name of the host: %w", err)
	}

	return r.Host == host, nil
}

// Open returns the records of a skill. The error is [ErrNoDir] when the
// [Dir] variable does not name a directory.
func Open(skill string) (Records, error) {
	top := os.Getenv(Dir)
	if top == "" {
		return Records{}, fmt.Errorf(
			"%w, so the command cannot find the run of this repository. Set %s to the directory in which this host"+
				" records its runs", ErrNoDir, Dir,
		)
	}

	return Records{dir: filepath.Join(top, skill)}, nil
}

// key returns the name of a main checkout and a hash of its path, so that
// each repository of the host has a key of its own.
func key(repo string) string {
	digest := sha256.Sum256([]byte(repo))

	return filepath.Base(repo) + "-" + hex.EncodeToString(digest[:])[:16]
}

// File returns the path of the record of a repository. repo is the path
// of its main checkout.
func (r Records) File(repo string) string {
	return filepath.Join(r.dir, key(repo)+".json")
}

// WorkDir returns the directory for the work clone of a repository. repo
// is the path of its main checkout.
func (r Records) WorkDir(repo string) string {
	return filepath.Join(r.dir, workDir, key(repo))
}

// Read returns the record of a repository. The error is [ErrNoRecord]
// when this host does not record a run of the repository.
func (r Records) Read(repo string) (Record, error) {
	file := r.File(repo)

	data, err := os.ReadFile(file)
	if errors.Is(err, fs.ErrNotExist) {
		return Record{}, fmt.Errorf("%w in %s", ErrNoRecord, file)
	}

	var rec Record

	if err == nil {
		err = json.Unmarshal(data, &rec)
	}

	if err == nil && (rec.Run == "" || rec.Host == "") {
		err = errIncomplete
	}

	if err != nil {
		return Record{}, fmt.Errorf("the command cannot read the record %s (%w)", file, err)
	}

	return rec, nil
}

// Text returns the text of the record that names the run directory of a
// repository.
func (r Records) Text(repo, run string) (string, error) {
	host, err := os.Hostname()
	if err != nil {
		return "", fmt.Errorf("finding the name of the host: %w", err)
	}

	text, err := Encode(Record{Repo: repo, Run: run, Host: host}, "")

	return text + "\n", err
}

// Write records the run directory of a repository on this host.
func (r Records) Write(repo, run string) error {
	text, err := r.Text(repo, run)
	if err != nil {
		return err
	}

	return WriteFile(r.File(repo), text)
}

// Lock takes the lock of a file and creates the file when it does not
// exist. It waits until every other process releases the lock. The caller
// calls the returned function to release it.
func Lock(file string) (func(), error) {
	f, err := os.OpenFile(file, os.O_RDWR|os.O_CREATE, 0o644)
	if err != nil {
		return nil, fmt.Errorf("opening the lock file: %w", err)
	}

	for {
		err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX)
		if !errors.Is(err, syscall.EINTR) {
			break
		}
	}

	if err != nil {
		return nil, errors.Join(fmt.Errorf("locking %s: %w", file, err), f.Close())
	}

	return func() {
		// The command wrote nothing to the lock file, so a failure to
		// close it loses nothing.
		_ = f.Close() //nolint:errcheck // best effort
	}, nil
}

// TryLock takes the lock of a file as [Lock] does, but it does not wait.
// It reports whether it took the lock. The caller calls the returned
// function in either case.
func TryLock(file string) (func(), bool, error) {
	f, err := os.OpenFile(file, os.O_RDWR|os.O_CREATE, 0o644)
	if err != nil {
		return nil, false, fmt.Errorf("opening the lock file: %w", err)
	}

	err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	if err != nil && !errors.Is(err, syscall.EWOULDBLOCK) {
		return nil, false, errors.Join(fmt.Errorf("locking %s: %w", file, err), f.Close())
	}

	return func() {
		_ = f.Close() //nolint:errcheck // best effort, as in Lock
	}, err == nil, nil
}

// MainCheckout returns the main checkout of the repository that holds
// dir. An empty dir stands for the working directory. The error is
// a [*NoRepoError] when git finds no repository that holds dir.
func MainCheckout(dir string) (string, error) {
	out, ok, err := proc.Try(dir, "git", "worktree", "list", "--porcelain")
	if err != nil {
		return "", fmt.Errorf("finding the main checkout: %w", err)
	}

	first, _, _ := strings.Cut(out.Stdout, "\n")

	repo, found := strings.CutPrefix(first, "worktree ")
	if !ok || !found {
		return "", &NoRepoError{Stderr: out.Stderr}
	}

	return repo, nil
}

// Resolve returns the absolute path of a file that might not exist, with
// the links of its existing parents resolved.
func Resolve(path string) (string, error) {
	path, err := filepath.Abs(path)
	if err != nil {
		return "", fmt.Errorf("resolving the path: %w", err)
	}

	var rest []string

	for dir := path; ; dir = filepath.Dir(dir) {
		resolved, err := filepath.EvalSymlinks(dir)
		if err == nil {
			return filepath.Join(append([]string{resolved}, rest...)...), nil
		}

		if dir == filepath.Dir(dir) {
			return path, nil
		}

		rest = append([]string{filepath.Base(dir)}, rest...)
	}
}

// AppendFile appends a text to a file, which it creates when the file does
// not exist.
func AppendFile(file, text string) error {
	f, err := os.OpenFile(file, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return fmt.Errorf("opening the file: %w", err)
	}

	_, err = f.WriteString(text)

	closed := f.Close()
	if err == nil {
		err = closed
	}

	if err != nil {
		return fmt.Errorf("writing %s: %w", file, err)
	}

	return nil
}

// WriteFile writes a file in one step, so that no reader sees a part of
// it. It creates the directory of the file when that does not exist.
func WriteFile(file, text string) error {
	err := os.MkdirAll(filepath.Dir(file), 0o755)
	if err != nil {
		return fmt.Errorf("creating the directory of the file: %w", err)
	}

	tmp := file + "." + strconv.Itoa(os.Getpid()) + ".tmp"

	err = os.WriteFile(tmp, []byte(text), 0o644)
	if err != nil {
		// A full disk leaves a part of the file behind.
		return errors.Join(fmt.Errorf("writing the file: %w", err), remove(tmp))
	}

	err = os.Rename(tmp, file)
	if err != nil {
		return errors.Join(fmt.Errorf("replacing the file: %w", err), remove(tmp))
	}

	return nil
}

// remove deletes a file, if it exists.
func remove(file string) error {
	err := os.Remove(file)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("removing the temporary file: %w", err)
	}

	return nil
}

// Encode returns the JSON text of a value without a final newline. It
// does not escape the HTML characters <, >, and &. An empty indent puts
// the text on one line.
func Encode(value any, indent string) (string, error) {
	var text bytes.Buffer

	enc := json.NewEncoder(&text)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", indent)

	err := enc.Encode(value)
	if err != nil {
		return "", fmt.Errorf("encoding JSON: %w", err)
	}

	return string(bytes.TrimSuffix(text.Bytes(), []byte("\n"))), nil
}
