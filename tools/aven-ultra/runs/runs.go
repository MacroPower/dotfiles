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
	"syscall"
)

const (
	// Dir is the environment variable that names the directory of the
	// records. home/claude.nix sets it to a directory of the state home
	// that sandboxed commands can write.
	// configs/claude/skills/aven-ultraclose/scripts/ultraclose.py reads
	// the same variable, and its record_file(), record_text(),
	// recorded_run(), and record_run() write and read the same files as
	// [Records], so update both together.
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

	// errIncomplete reports a record that lacks a field.
	errIncomplete = errors.New("the record names no run directory or no host")
)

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

// Write records the run directory of a repository on this host.
func (r Records) Write(repo, run string) error {
	host, err := os.Hostname()
	if err != nil {
		return fmt.Errorf("finding the name of the host: %w", err)
	}

	text, err := Encode(Record{Repo: repo, Run: run, Host: host}, "")
	if err != nil {
		return err
	}

	return WriteFile(r.File(repo), text+"\n")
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
