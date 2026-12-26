package main

import (
	"cmp"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func resultText(t *testing.T, result *mcp.CallToolResult) string {
	t.Helper()
	require.NotEmpty(t, result.Content)

	tc, ok := result.Content[0].(*mcp.TextContent)
	require.True(t, ok, "expected TextContent, got %T", result.Content[0])

	return tc.Text
}

// cloneReply holds the parts of the result of a git_clone call that
// succeeded.
type cloneReply struct {
	head   string // what the call did to the shared clone
	name   string // name of the checkout
	path   string // path of the checkout
	commit string // commit of the checkout
}

// cloneOK runs a git_clone call that must succeed, and it reads the
// result.
func cloneOK(t *testing.T, h *handler, input CloneInput) cloneReply {
	t.Helper()

	result, _, err := h.handleClone(t.Context(), nil, input)
	require.NoError(t, err)
	require.False(t, result.IsError, resultText(t, result))

	head, body, found := strings.Cut(resultText(t, result), "\n\n")
	require.True(t, found, resultText(t, result))

	lines := strings.Split(body, "\n")
	require.Len(t, lines, 3, body)

	reply := cloneReply{head: head}

	for i, field := range []struct {
		label string
		value *string
	}{
		{"checkout: ", &reply.name},
		{"path: ", &reply.path},
		{"commit: ", &reply.commit},
	} {
		value, ok := strings.CutPrefix(lines[i], field.label)
		require.True(t, ok, body)

		*field.value = value
	}

	return reply
}

// cloneFails runs a git_clone call that must fail with a tool error,
// and it returns the text of the error.
func cloneFails(t *testing.T, h *handler, input CloneInput) string {
	t.Helper()

	result, _, err := h.handleClone(t.Context(), nil, input)
	require.NoError(t, err)
	require.True(t, result.IsError, resultText(t, result))

	return resultText(t, result)
}

// headOf returns the commit that the repository or the worktree at
// dir has checked out.
func headOf(t *testing.T, dir string) string {
	t.Helper()

	return gitOut(t, "-C", dir, "rev-parse", "HEAD")
}

// requireNoSparseMain requires that the main checkout of the clone at
// dest has no core.sparseCheckout of its own.
func requireNoSparseMain(t *testing.T, dest string) {
	t.Helper()

	//nolint:gosec // test helper
	cmd := exec.CommandContext(t.Context(), "git", "-C", dest, "config", "--worktree", "--get", "core.sparseCheckout")

	out, err := cmd.Output()

	var exitErr *exec.ExitError

	require.ErrorAs(t, err, &exitErr)
	require.Equal(t, 1, exitErr.ExitCode())
	require.Empty(t, string(out))
}

func TestBuildCloneArgs(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		input CloneInput
		want  []string
	}{
		"minimal": {
			input: CloneInput{URL: "https://github.com/a/b", Dest: "/tmp/b"},
			want: []string{
				"clone", "-q", "--origin", "origin", "--no-checkout",
				"--", "https://github.com/a/b", "/tmp/b",
			},
		},
		"with depth": {
			input: CloneInput{URL: "https://github.com/a/b", Dest: "/tmp/b", Depth: 1},
			want: []string{
				"clone", "-q", "--origin", "origin", "--no-checkout", "--depth", "1",
				"--", "https://github.com/a/b", "/tmp/b",
			},
		},
		"with branch": {
			input: CloneInput{URL: "https://github.com/a/b", Dest: "/tmp/b", Branch: "main"},
			want: []string{
				"clone", "-q", "--origin", "origin", "--no-checkout", "--branch", "main",
				"--", "https://github.com/a/b", "/tmp/b",
			},
		},
		"with single branch": {
			input: CloneInput{URL: "https://github.com/a/b", Dest: "/tmp/b", SingleBranch: true},
			want: []string{
				"clone", "-q", "--origin", "origin", "--no-checkout", "--single-branch",
				"--", "https://github.com/a/b", "/tmp/b",
			},
		},
		"all options": {
			input: CloneInput{
				URL: "https://github.com/a/b", Dest: "/tmp/b",
				Depth: 1, Branch: "dev", SingleBranch: true,
			},
			want: []string{
				"clone", "-q", "--origin", "origin", "--no-checkout",
				"--depth", "1", "--branch", "dev", "--single-branch",
				"--", "https://github.com/a/b", "/tmp/b",
			},
		},
		"with sparse bool": {
			input: CloneInput{URL: "https://github.com/a/b", Dest: "/tmp/b", Sparse: true},
			want: []string{
				"clone", "-q", "--origin", "origin", "--no-checkout", "--filter=blob:none",
				"--", "https://github.com/a/b", "/tmp/b",
			},
		},
		"with sparse paths": {
			input: CloneInput{
				URL: "https://github.com/a/b", Dest: "/tmp/b",
				SparsePaths: []string{"src", "docs"},
			},
			want: []string{
				"clone", "-q", "--origin", "origin", "--no-checkout", "--filter=blob:none",
				"--", "https://github.com/a/b", "/tmp/b",
			},
		},
		"sparse with depth": {
			input: CloneInput{
				URL: "https://github.com/a/b", Dest: "/tmp/b",
				Sparse: true, Depth: 1,
			},
			want: []string{
				"clone", "-q", "--origin", "origin", "--no-checkout", "--depth", "1",
				"--", "https://github.com/a/b", "/tmp/b",
			},
		},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			got := buildCloneArgs(tt.input)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestAcquireLock(t *testing.T) {
	t.Parallel()

	dest := filepath.Join(t.TempDir(), "repo")
	lockPath := dest + ".lock"

	cleanup, err := acquireLock(t.Context(), dest)
	require.NoError(t, err)

	_, statErr := os.Stat(lockPath)
	require.NoError(t, statErr, "lock file should exist")

	cleanup()

	_, statErr = os.Stat(lockPath)
	require.ErrorIs(t, statErr, os.ErrNotExist, "lock file should be removed after cleanup")
}

// lockCall holds what one call of [acquireLock] returns.
type lockCall struct {
	release func()
	err     error
}

// startAcquireLock calls [acquireLock] for path in a new goroutine.
// The channel that it returns carries the result of the call when the
// call returns.
func startAcquireLock(ctx context.Context, path string) <-chan lockCall {
	done := make(chan lockCall, 1)

	go func() {
		release, err := acquireLock(ctx, path)

		done <- lockCall{release: release, err: err}
	}()

	return done
}

// requireLockWait fails the test when the call of done returns before
// the wait ends. The wait also gives the call the time to open the
// lock file and to find the lock taken.
func requireLockWait(t *testing.T, done <-chan lockCall, msg string) {
	t.Helper()

	select {
	case <-done:
		require.FailNow(t, msg)
	case <-time.After(300 * time.Millisecond):
	}
}

// requireLock waits for the call of done to take the lock, and it
// returns the function that releases the lock.
func requireLock(t *testing.T, done <-chan lockCall, msg string) func() {
	t.Helper()

	var call lockCall

	select {
	case call = <-done:
	case <-time.After(30 * time.Second):
		require.FailNow(t, msg)
	}

	require.NoError(t, call.err)

	return call.release
}

// A call that waits for the lock opened the lock file of the call that
// holds the lock, and the holder removes that file. A third call then
// creates a new lock file. The waiting call must therefore take the
// lock on a file that the path names, so that the third call waits for
// it.
func TestAcquireLockAfterWaitingCall(t *testing.T) {
	t.Parallel()

	dest := filepath.Join(t.TempDir(), "repo")

	releaseFirst, err := acquireLock(t.Context(), dest)
	require.NoError(t, err)

	second := startAcquireLock(t.Context(), dest)
	requireLockWait(t, second, "the second call takes the lock that the first call holds")

	releaseFirst()

	releaseSecond := requireLock(t, second, "the second call does not take the lock that the first call released")

	third := startAcquireLock(t.Context(), dest)
	requireLockWait(t, third, "the third call takes the lock that the second call holds")

	releaseSecond()

	releaseThird := requireLock(t, third, "the third call does not take the lock that the second call released")
	releaseThird()

	_, statErr := os.Stat(dest + ".lock")
	require.ErrorIs(t, statErr, os.ErrNotExist, "the last call should remove the lock file")
}

// A call whose timeout expires while it waits must return, although the
// holder keeps the lock. It must also leave the lock file to the
// holder, because a later call locks a new file when the path names
// none.
func TestAcquireLockTimeout(t *testing.T) {
	t.Parallel()

	dest := filepath.Join(t.TempDir(), "repo")

	release, err := acquireLock(t.Context(), dest)
	require.NoError(t, err)

	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()

	select {
	case call := <-startAcquireLock(ctx, dest):
		require.ErrorIs(t, call.err, ErrTimeout)
		require.ErrorIs(t, call.err, ErrLocked)
		require.ErrorIs(t, call.err, context.DeadlineExceeded)
		require.ErrorContains(t, call.err, dest+".lock")

	case <-time.After(30 * time.Second):
		require.FailNow(t, "the call does not return when its timeout expires")
	}

	require.FileExists(t, dest+".lock")

	next := startAcquireLock(t.Context(), dest)
	requireLockWait(t, next, "the next call takes the lock that the first call holds")

	release()

	releaseNext := requireLock(t, next, "the next call does not take the lock that the first call released")
	releaseNext()
}

// Each tool must return when its timeout_seconds expires while another
// call holds the lock of the repository. The error must say that
// another call holds the lock.
func TestToolTimeoutDuringLockWait(t *testing.T) {
	t.Parallel()

	// git_fetch and git_worktree_add start git before they take the
	// lock, so their timeout must exceed the time of that command.
	tcs := map[string]struct {
		lock func(work string) string
		call func(ctx context.Context, h *handler, work string) (*mcp.CallToolResult, any, error)
	}{
		"git_clone": {
			lock: func(work string) string { return work },
			call: func(ctx context.Context, h *handler, work string) (*mcp.CallToolResult, any, error) {
				return h.handleClone(ctx, nil, CloneInput{URL: "file:///unused", Dest: work, TimeoutSeconds: 1})
			},
		},
		"git_fetch": {
			lock: func(work string) string { return filepath.Join(work, ".git", "mcp-git") },
			call: func(ctx context.Context, h *handler, work string) (*mcp.CallToolResult, any, error) {
				return h.handleFetch(ctx, nil, FetchInput{Repo: work, TimeoutSeconds: 5})
			},
		},
		"git_worktree_add": {
			lock: func(work string) string { return filepath.Join(work, ".git", "mcp-git") },
			call: func(ctx context.Context, h *handler, work string) (*mcp.CallToolResult, any, error) {
				return h.handleWorktreeAdd(ctx, nil, WorktreeAddInput{
					Repo: work, Path: ".worktrees/new", Start: "HEAD", TimeoutSeconds: 5,
				})
			},
		},
	}

	for name, tc := range tcs {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			_, work := initRepos(t, true, false)

			release, err := acquireLock(t.Context(), tc.lock(work))
			require.NoError(t, err)

			defer release()

			done := make(chan *mcp.CallToolResult, 1)

			go func() {
				result, _, err := tc.call(t.Context(), &handler{allowFileURLs: true}, work)
				assert.NoError(t, err)

				done <- result
			}()

			select {
			case result := <-done:
				require.True(t, result.IsError)

				text := resultText(t, result)
				assert.Contains(t, text, ErrTimeout.Error())
				assert.Contains(t, text, ErrLocked.Error())

			case <-time.After(30 * time.Second):
				require.FailNow(t, "the call does not return when its timeout expires")
			}
		})
	}
}

// Each step of git_clone that takes the lock of the common git
// directory must stop the wait when the timeout of the call expires.
// The steps take the lock before they start git.
func TestCheckoutStepsTimeoutDuringLockWait(t *testing.T) {
	t.Parallel()

	const commit = "HEAD"

	h := &handler{}

	tcs := map[string]func(ctx context.Context, root, commonDir string) error{
		"prune": h.pruneCheckouts,
		"check sparse paths": func(ctx context.Context, root, commonDir string) error {
			return h.checkSparseDirs(ctx, root, commonDir, commit, []string{"src"})
		},
		"populate": func(ctx context.Context, root, commonDir string) error {
			return h.populateCheckout(ctx, CloneInput{}, commonDir, root)
		},
		"move": func(ctx context.Context, root, commonDir string) error {
			return h.moveCheckout(ctx, CloneInput{}, commonDir, root, commit)
		},
	}

	for name, step := range tcs {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			root := t.TempDir()

			release, err := acquireLock(t.Context(), filepath.Join(root, "mcp-git"))
			require.NoError(t, err)

			defer release()

			ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
			defer cancel()

			done := make(chan error, 1)

			go func() { done <- step(ctx, root, root) }()

			select {
			case err := <-done:
				require.ErrorIs(t, err, ErrLocked)
			case <-time.After(30 * time.Second):
				require.FailNow(t, "the step does not return when the timeout expires")
			}
		})
	}
}

// Calls for one path hold the lock one at a time. The calls open the
// lock file, wait for its flock, and remove the file in any order.
func TestAcquireLockExcludesOverlappingCalls(t *testing.T) {
	t.Parallel()

	const (
		callers = 4
		rounds  = 25
	)

	dest := filepath.Join(t.TempDir(), "repo")
	errs := make([]error, callers)

	var (
		wg       sync.WaitGroup
		holders  atomic.Int32
		overlaps atomic.Int32
	)

	for i := range callers {
		wg.Go(func() {
			for range rounds {
				release, err := acquireLock(t.Context(), dest)
				if err != nil {
					errs[i] = err

					return
				}

				if holders.Add(1) > 1 {
					overlaps.Add(1)
				}

				// A second holder takes its lock within this time, so
				// one of the two holders counts the other.
				time.Sleep(time.Millisecond)

				holders.Add(-1)
				release()
			}
		})
	}

	wg.Wait()

	for _, err := range errs {
		require.NoError(t, err)
	}

	assert.Zero(t, overlaps.Load(), "two calls held the lock at the same time")

	_, statErr := os.Stat(dest + ".lock")
	require.ErrorIs(t, statErr, os.ErrNotExist, "the last call should remove the lock file")
}

func TestCheckDest(t *testing.T) {
	t.Parallel()

	h := &handler{
		allowDirs: []string{"/tmp/git", "/private/tmp/git"},
	}

	tests := map[string]struct {
		dest string
		err  error
	}{
		"allowed": {
			dest: "/tmp/git/owner/repo",
		},
		"allowed private": {
			dest: "/private/tmp/git/owner/repo",
		},
		"allowed exact": {
			dest: "/tmp/git",
		},
		"allowed first name starts with two dots": {
			dest: "/tmp/git/..owner/repo",
		},
		"allowed first name of three dots": {
			dest: "/tmp/git/...",
		},
		"allowed later name starts with two dots": {
			dest: "/tmp/git/owner/..repo",
		},
		"denied": {
			dest: "/home/user/repo",
			err:  ErrDeniedDest,
		},
		"denied traversal": {
			dest: "/tmp/git/../../etc/passwd",
			err:  ErrDeniedDest,
		},
		"denied parent": {
			dest: "/tmp/git/..",
			err:  ErrDeniedDest,
		},
		"denied sibling": {
			dest: "/tmp/git/../..owner/repo",
			err:  ErrDeniedDest,
		},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			err := h.checkDest(tt.dest)
			if tt.err != nil {
				require.ErrorIs(t, err, tt.err)
			} else {
				require.NoError(t, err)
			}
		})
	}
}

func TestCheckDestNoRestrictions(t *testing.T) {
	t.Parallel()

	h := &handler{}

	require.NoError(t, h.checkDest("/anywhere/at/all"))
}

func TestHandleValidation(t *testing.T) {
	t.Parallel()

	h := &handler{}

	tests := map[string]struct {
		input CloneInput
		want  string
	}{
		"missing url": {
			input: CloneInput{Dest: "/tmp/x"},
			want:  ErrMissingURL.Error(),
		},
		"missing dest": {
			input: CloneInput{URL: "https://github.com/a/b"},
			want:  ErrMissingDest.Error(),
		},
		"denied ref": {
			input: CloneInput{URL: "https://github.com/a/b", Dest: "/tmp/x", Ref: "--upload-pack=evil"},
			want:  ErrDeniedRef.Error(),
		},
		"ref and branch conflict": {
			input: CloneInput{URL: "https://github.com/a/b", Dest: "/tmp/x", Branch: "main", Ref: "v1"},
			want:  ErrRefConflict.Error(),
		},
		"sparse path with dash": {
			input: CloneInput{URL: "https://github.com/a/b", Dest: "/tmp/x", SparsePaths: []string{"-evil"}},
			want:  "sparse path is invalid: \"-evil\" starts with '-'",
		},
		"sparse path with dotdot": {
			input: CloneInput{URL: "https://github.com/a/b", Dest: "/tmp/x", SparsePaths: []string{"../etc"}},
			want:  "sparse path is invalid: \"../etc\" contains '..'",
		},
		"sparse path absolute": {
			input: CloneInput{URL: "https://github.com/a/b", Dest: "/tmp/x", SparsePaths: []string{"/etc/passwd"}},
			want:  "sparse path is invalid: \"/etc/passwd\" is absolute",
		},
		"sparse path empty string": {
			input: CloneInput{URL: "https://github.com/a/b", Dest: "/tmp/x", SparsePaths: []string{""}},
			want:  "sparse path is invalid: empty path",
		},
		"checkout with a slash": {
			input: CloneInput{URL: "https://github.com/a/b", Dest: "/tmp/x", Checkout: "a/b"},
			want: "checkout name is invalid: \"a/b\" must be one path segment " +
				"that does not start with '-' or '.'",
		},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			result, _, err := h.handleClone(t.Context(), nil, tt.input)
			require.NoError(t, err)
			require.True(t, result.IsError)
			assert.Equal(t, tt.want, resultText(t, result))
		})
	}
}

func TestCredentialArgs(t *testing.T) {
	t.Parallel()

	wantArgs := []string{
		"-c", "credential.https://github.com.helper=",
		"-c", `credential.https://github.com.helper=!f() { echo username=x-access-token; echo password=$GH_TOKEN; }; f`,
	}

	tests := map[string]struct {
		token string
		want  []string
	}{
		"token": {
			token: "ghp_test123",
			want:  wantArgs,
		},
		"no token": {},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			got := (&handler{token: tt.token}).credentialArgs()
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestCheckURL(t *testing.T) {
	t.Parallel()

	h := &handler{}

	tests := map[string]struct {
		url string
		err error
	}{
		"https": {
			url: "https://github.com/a/b",
		},
		"denied http": {
			url: "http://github.com/a/b",
			err: ErrDeniedURL,
		},
		"ssh": {
			url: "ssh://git@github.com/a/b",
		},
		"denied git": {
			url: "git://github.com/a/b",
			err: ErrDeniedURL,
		},
		"scp-style": {
			url: "git@github.com:a/b",
		},
		"denied ext": {
			url: "ext::sh -c 'echo pwned'%s",
			err: ErrDeniedURL,
		},
		"denied file": {
			url: "file:///etc/passwd",
			err: ErrDeniedURL,
		},
		"denied local absolute": {
			url: "/tmp/some/repo",
			err: ErrDeniedURL,
		},
		"denied local relative": {
			url: "../some/repo",
			err: ErrDeniedURL,
		},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			err := h.checkURL(tt.url)
			if tt.err != nil {
				require.ErrorIs(t, err, tt.err)
			} else {
				require.NoError(t, err)
			}
		})
	}
}

func TestCheckURLAllowInsecure(t *testing.T) {
	t.Parallel()

	h := &handler{allowInsecure: true}

	require.NoError(t, h.checkURL("http://github.com/a/b"))
	require.NoError(t, h.checkURL("git://github.com/a/b"))
}

func TestCheckURLAllowFile(t *testing.T) {
	t.Parallel()

	h := &handler{allowFileURLs: true}

	require.NoError(t, h.checkURL("/tmp/some/repo"))
	require.NoError(t, h.checkURL("file:///tmp/some/repo"))
}

func TestCheckDestSymlink(t *testing.T) {
	t.Parallel()

	allowDir := t.TempDir()
	outside := t.TempDir()

	// Create a symlink inside the allowed dir pointing outside.
	link := filepath.Join(allowDir, "escape")
	require.NoError(t, os.Symlink(outside, link))

	h := &handler{allowDirs: mustResolveAllowDirs(t, allowDir)}

	// A path through the symlink should be denied.
	err := h.checkDest(filepath.Join(link, "repo"))
	require.ErrorIs(t, err, ErrDeniedDest)

	// A normal path under the allowed dir should still work.
	require.NoError(t, h.checkDest(filepath.Join(allowDir, "repo")))
}

// [handler.checkDest] reads the target of a symbolic link whose target
// does not exist. It refuses a path through a link in the allowed
// directory that leads outside it, also before someone creates the
// target.
func TestCheckDestSymlinkWithoutTarget(t *testing.T) {
	t.Parallel()

	allowDir := t.TempDir()
	outside := t.TempDir()

	link := filepath.Join(allowDir, "escape")
	require.NoError(t, os.Symlink(filepath.Join(outside, "later"), link))

	h := &handler{allowDirs: mustResolveAllowDirs(t, allowDir)}

	err := h.checkDest(filepath.Join(link, "repo"))
	require.ErrorIs(t, err, ErrDeniedDest)
}

func TestCheckSparsePaths(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		paths []string
		err   error
	}{
		"nil":            {},
		"empty slice":    {paths: []string{}},
		"valid single":   {paths: []string{"src"}},
		"valid nested":   {paths: []string{"src/pkg/foo"}},
		"valid multiple": {paths: []string{"src", "docs"}},
		"dash prefix": {
			paths: []string{"-x"},
			err:   ErrDeniedSparsePath,
		},
		"dotdot": {
			paths: []string{"a/../b"},
			err:   ErrDeniedSparsePath,
		},
		"absolute": {
			paths: []string{"/x"},
			err:   ErrDeniedSparsePath,
		},
		"empty string": {
			paths: []string{""},
			err:   ErrDeniedSparsePath,
		},
		"valid then invalid": {
			paths: []string{"src", ""},
			err:   ErrDeniedSparsePath,
		},
		"null byte": {
			paths: []string{"src\x00evil"},
			err:   ErrDeniedSparsePath,
		},
		"newline": {
			paths: []string{"src\nevil"},
			err:   ErrDeniedSparsePath,
		},
		"carriage return": {
			paths: []string{"src\revil"},
			err:   ErrDeniedSparsePath,
		},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			err := checkSparsePaths(tt.paths)
			if tt.err != nil {
				require.ErrorIs(t, err, tt.err)
			} else {
				require.NoError(t, err)
			}
		})
	}
}

func TestDeniedBranch(t *testing.T) {
	t.Parallel()

	h := &handler{allowFileURLs: true}

	result, _, err := h.handleClone(t.Context(), nil, CloneInput{
		URL:    "/tmp/repo",
		Dest:   filepath.Join(t.TempDir(), "x"),
		Branch: "--upload-pack=evil",
	})
	require.NoError(t, err)
	require.True(t, result.IsError)
	assert.Contains(t, resultText(t, result), "must not start with")
}

func TestDeniedDest(t *testing.T) {
	t.Parallel()

	h := &handler{allowFileURLs: true}

	result, _, err := h.handleClone(t.Context(), nil, CloneInput{
		URL:  "/tmp/repo",
		Dest: "--upload-pack=evil",
	})
	require.NoError(t, err)
	require.True(t, result.IsError)
	assert.Contains(t, resultText(t, result), "must not start with")
}

func TestHandleClone(t *testing.T) {
	t.Parallel()

	bare := initBareRepo(t)
	h := &handler{allowFileURLs: true}

	dest := filepath.Join(t.TempDir(), "cloned")
	input := CloneInput{URL: bare, Dest: dest}

	// First call: clone.
	first := cloneOK(t, h, input)
	assert.Equal(t, "Cloned "+bare+" into "+dest, first.head)
	assert.Equal(t, filepath.Join(dest, ".worktrees", first.name), first.path)
	assert.Equal(t, baseRepos(t).firstCommit, first.commit)
	assert.Equal(t, first.commit, headOf(t, first.path))
	assert.FileExists(t, filepath.Join(first.path, "README"))

	_, statErr := os.Stat(filepath.Join(dest, ".git"))
	require.NoError(t, statErr, ".git directory should exist after clone")

	// Second call: fetch.
	second := cloneOK(t, h, input)
	assert.Equal(t, "Fetched "+bare+" into "+dest, second.head)
}

// Each case names one destination with another spelling, and
// [filepath.Abs] returns the plain path for every spelling.
func TestHandleCloneDestSpelling(t *testing.T) {
	t.Parallel()

	tcs := map[string]struct {
		suffix string
	}{
		"plain":            {},
		"trailing slash":   {suffix: "/"},
		"repeated slashes": {suffix: "//"},
		"dot segment":      {suffix: "/."},
		"dot dot segment":  {suffix: "/sub/.."},
	}

	for name, tc := range tcs {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			bare := initBareRepo(t)
			h := &handler{allowFileURLs: true}

			parent := t.TempDir()
			dest := filepath.Join(parent, "cloned")
			lockPath := dest + ".lock"
			input := CloneInput{URL: bare, Dest: dest + tc.suffix}

			// Two calls exclude each other only when they lock the
			// same file. A directory at the path of the lock file
			// makes the lock fail, and the error names the path that
			// the call locks.
			require.NoError(t, os.Mkdir(lockPath, 0o755))

			result, _, err := h.handleClone(t.Context(), nil, input)
			require.NoError(t, err)
			require.True(t, result.IsError)
			assert.Contains(t, resultText(t, result), "creating lock file: open "+lockPath+":")

			require.NoError(t, os.Remove(lockPath))

			reply := cloneOK(t, h, input)
			assert.Equal(t, "Cloned "+bare+" into "+dest, reply.head)

			// The call leaves no lock file beside the clone or
			// inside it.
			assert.Equal(t, []string{"cloned"}, dirEntries(t, parent))
			assert.Equal(t, []string{".git", ".worktrees"}, dirEntries(t, dest))

			reply = cloneOK(t, h, input)
			assert.Equal(t, "Fetched "+bare+" into "+dest, reply.head)

			assert.Equal(t, []string{"cloned"}, dirEntries(t, parent))
			assert.Equal(t, []string{".git", ".worktrees"}, dirEntries(t, dest))
		})
	}
}

// A directory name can start with two dots. Such a name is not a ".."
// segment, so a dest under that directory remains under the allowed
// directory. The second call fetches, and the fetch checks the path of
// the repository as git_fetch, git_pull, and git_push check it.
func TestHandleCloneDestNameStartsWithTwoDots(t *testing.T) {
	t.Parallel()

	bare := initBareRepo(t)
	allowDir := t.TempDir()

	h := &handler{allowFileURLs: true, allowDirs: mustResolveAllowDirs(t, allowDir)}

	dest := filepath.Join(allowDir, "..owner", "repo")
	input := CloneInput{URL: bare, Dest: dest}

	reply := cloneOK(t, h, input)
	assert.Equal(t, "Cloned "+bare+" into "+dest, reply.head)
	assert.Equal(t, []string{".git", ".worktrees"}, dirEntries(t, dest))

	reply = cloneOK(t, h, input)
	assert.Equal(t, "Fetched "+bare+" into "+dest, reply.head)
}

// [handler.checkDest] removes a ".." segment and the segment before
// it. The OS resolves a symbolic link in that earlier segment first,
// so the uncleaned path names a directory beside the target of the
// link. The clone must take the path that checkDest allows.
func TestHandleCloneDotDotAfterSymlink(t *testing.T) {
	t.Parallel()

	bare := initBareRepo(t)

	root := t.TempDir()
	allowDir := filepath.Join(root, "allowed")
	outside := filepath.Join(root, "outside")

	require.NoError(t, os.Mkdir(allowDir, 0o755))
	require.NoError(t, os.MkdirAll(filepath.Join(outside, "target"), 0o755))
	require.NoError(t, os.Symlink(filepath.Join(outside, "target"), filepath.Join(allowDir, "link")))

	h := &handler{allowFileURLs: true, allowDirs: mustResolveAllowDirs(t, allowDir)}

	result, _, err := h.handleClone(t.Context(), nil, CloneInput{
		URL:  bare,
		Dest: allowDir + "/link/../cloned",
	})
	require.NoError(t, err)
	require.False(t, result.IsError, resultText(t, result))

	_, statErr := os.Stat(filepath.Join(allowDir, "cloned", ".git"))
	require.NoError(t, statErr, "the clone must take the path that checkDest allows")

	assert.Equal(t, []string{"target"}, dirEntries(t, outside))
}

// [handler.checkDest] reads a relative dest against the working
// directory that [os.Getwd] reports. Getwd returns $PWD when $PWD
// names the working directory, and $PWD can pass through a symbolic
// link. The OS resolves a relative path against the physical working
// directory instead. The clone must take the path that checkDest
// allows.
func TestHandleCloneRelativeDestThroughSymlink(t *testing.T) { //nolint:paralleltest // t.Chdir, t.Setenv
	bare := initBareRepo(t)

	root, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)

	allowDir := filepath.Join(root, "allowed")
	outside := filepath.Join(root, "outside")
	target := filepath.Join(outside, "target")
	link := filepath.Join(allowDir, "link")

	require.NoError(t, os.Mkdir(allowDir, 0o755))
	require.NoError(t, os.MkdirAll(target, 0o755))
	require.NoError(t, os.Symlink(target, link))

	t.Chdir(target)
	t.Setenv("PWD", link)

	wd, err := os.Getwd()
	require.NoError(t, err)
	require.Equal(t, link, wd, "Getwd must report the working directory through the link")

	h := &handler{allowFileURLs: true, allowDirs: mustResolveAllowDirs(t, allowDir)}

	reply := cloneOK(t, h, CloneInput{URL: bare, Dest: "../cloned"})

	dest := filepath.Join(allowDir, "cloned")
	assert.Equal(t, "Cloned "+bare+" into "+dest, reply.head)
	assert.Equal(t, filepath.Join(dest, ".worktrees", reply.name), reply.path)
	assert.Equal(t, []string{".git", ".worktrees"}, dirEntries(t, dest))

	// The call leaves no lock file in either directory.
	assert.Equal(t, []string{"cloned", "link"}, dirEntries(t, allowDir))
	assert.Equal(t, []string{"target"}, dirEntries(t, outside))
	assert.Empty(t, dirEntries(t, target))
}

// [filepath.Abs] reads the working directory for a relative dest, and
// [os.Getwd] fails when someone deleted that directory. git_clone then
// returns the error of Getwd.
func TestHandleCloneDestWithoutWorkingDirectory(t *testing.T) { //nolint:paralleltest // t.Chdir
	if runtime.GOOS != "linux" {
		t.Skip("the getcwd of Linux fails with ENOENT for a deleted working directory")
	}

	bare := initBareRepo(t)

	dir := filepath.Join(t.TempDir(), "gone")
	require.NoError(t, os.Mkdir(dir, 0o755))

	t.Chdir(dir)
	require.NoError(t, os.Remove(dir))

	h := &handler{allowFileURLs: true}

	result, _, err := h.handleClone(t.Context(), nil, CloneInput{URL: bare, Dest: "cloned"})
	require.ErrorContains(t, err, "resolving dest path: ")
	require.ErrorIs(t, err, os.ErrNotExist)
	assert.Nil(t, result)
}

func TestHandleCloneWithToken(t *testing.T) {
	t.Parallel()

	bare := initBareRepo(t)
	h := &handler{allowFileURLs: true, token: "ghp_unused"}

	dest := filepath.Join(t.TempDir(), "cloned")

	// Clone with token set. git applies the credential options only to an
	// https connection to github.com, so the clone of a file URL asks for
	// no credential.
	result, _, err := h.handleClone(t.Context(), nil, CloneInput{
		URL:  bare,
		Dest: dest,
	})
	require.NoError(t, err)
	require.False(t, result.IsError)
	assert.Contains(t, resultText(t, result), "Cloned")

	// Fetch with token set.
	result, _, err = h.handleClone(t.Context(), nil, CloneInput{
		URL:  bare,
		Dest: dest,
	})
	require.NoError(t, err)
	require.False(t, result.IsError)
	assert.Contains(t, resultText(t, result), "Fetched")
}

func TestHandleCloneRef(t *testing.T) {
	t.Parallel()

	bare := initBareRepo(t)

	runGitCmds(t, [][]string{{"git", "-C", bare, "tag", "v1.0.0"}})

	h := &handler{allowFileURLs: true}
	dest := filepath.Join(t.TempDir(), "cloned")

	reply := cloneOK(t, h, CloneInput{
		URL:  bare,
		Dest: dest,
		Ref:  "v1.0.0",
	})
	assert.Contains(t, reply.head, "Cloned")

	// Verify HEAD is at the tagged commit.
	//nolint:gosec // test helper
	cmd := exec.CommandContext(t.Context(), "git", "-C", reply.path, "describe", "--tags", "--exact-match", "HEAD")
	out, descErr := cmd.Output()
	require.NoError(t, descErr)
	assert.Equal(t, "v1.0.0", strings.TrimSpace(string(out)))
}

func TestHandleCloneSparse(t *testing.T) {
	t.Parallel()

	// The bare repository holds the directories docs and other.
	bare := initDocsRepo(t, filepath.Join(t.TempDir(), "bare.git")).bare

	h := &handler{allowFileURLs: true}
	input := CloneInput{
		URL:         bare,
		Dest:        filepath.Join(t.TempDir(), "cloned"),
		Checkout:    "a",
		SparsePaths: []string{"docs"},
	}

	// Clone with sparse checkout.
	reply := cloneOK(t, h, input)
	assert.Equal(t, []string{".git", "README", "docs"}, dirEntries(t, reply.path))

	// A later call without sparse inputs keeps the sparse checkout.
	input.SparsePaths = nil

	reply = cloneOK(t, h, input)
	assert.Equal(t, []string{".git", "README", "docs"}, dirEntries(t, reply.path))
}

// The checkouts of a depth-1 clone remain where each caller put them.
// A call that fetches a new commit moves only its own checkout.
func TestHandleCloneKeepsOtherCheckouts(t *testing.T) {
	t.Parallel()

	bare := initBareRepo(t)
	tm := repos(t)

	runGitCmds(t, [][]string{{"git", "-C", bare, "tag", "v1"}})

	h := &handler{allowFileURLs: true}

	// git ignores --depth in a clone from a local path, so the clone
	// reads the bare repository through a file:// URL.
	input := CloneInput{
		URL:      "file://" + bare,
		Dest:     filepath.Join(t.TempDir(), "cloned"),
		Depth:    1,
		Ref:      "v1",
		Checkout: "a",
	}

	old := cloneOK(t, h, input)
	require.FileExists(t, filepath.Join(input.Dest, ".git", "shallow"))

	pushRemoteCommit(t, bare)

	input.Ref = ""
	input.Checkout = "b"

	next := cloneOK(t, h, input)
	assert.Equal(t, tm.remoteCommit, next.commit)
	assert.Equal(t, tm.remoteCommit, headOf(t, next.path))
	assert.FileExists(t, filepath.Join(next.path, remoteFile))

	assert.Equal(t, tm.firstCommit, headOf(t, old.path))
	assert.Equal(t, tm.firstCommit, gitOut(t, "-C", old.path, "rev-parse", "v1^{commit}"))
	assert.NoFileExists(t, filepath.Join(old.path, remoteFile))
}

// An annotated tag is an object of its own, and the checkout must hold
// the commit that the tag names.
func TestHandleCloneAnnotatedTag(t *testing.T) {
	t.Parallel()

	bare := initBareRepo(t)
	tm := repos(t)
	h := &handler{allowFileURLs: true}
	input := CloneInput{URL: "file://" + bare, Dest: filepath.Join(t.TempDir(), "cloned"), Depth: 1}

	cloneOK(t, h, input)

	pushRemoteCommit(t, bare)
	runGitCmds(t, [][]string{{
		"git", "-C", bare, "-c", "user.name=Test", "-c", "user.email=test@test.com",
		"tag", "-a", "-m", "release", "v1", tm.remoteCommit,
	}})
	require.NotEqual(t, tm.remoteCommit, gitOut(t, "-C", bare, "rev-parse", "v1"))

	input.Ref = "v1"

	reply := cloneOK(t, h, input)
	assert.Equal(t, tm.remoteCommit, reply.commit)
	assert.Equal(t, tm.remoteCommit, headOf(t, reply.path))
}

// A call with the name of a checkout moves that checkout to the new
// commit. An untracked file does not block the move.
func TestHandleCloneUpdatesCheckout(t *testing.T) {
	t.Parallel()

	bare := initBareRepo(t)
	h := &handler{allowFileURLs: true}
	input := CloneInput{URL: bare, Dest: filepath.Join(t.TempDir(), "cloned")}

	first := cloneOK(t, h, input)
	require.NoError(t, os.WriteFile(filepath.Join(first.path, "untracked"), []byte("x"), 0o644))

	pushRemoteCommit(t, bare)

	input.Checkout = first.name

	second := cloneOK(t, h, input)
	assert.Equal(t, first.path, second.path)
	assert.Equal(t, repos(t).remoteCommit, headOf(t, second.path))
	assert.FileExists(t, filepath.Join(second.path, remoteFile))
	assert.FileExists(t, filepath.Join(second.path, "untracked"))
	assert.Equal(t, []string{first.name}, dirEntries(t, filepath.Join(input.Dest, ".worktrees")))
}

func TestHandleCloneRefusesDirtyCheckout(t *testing.T) {
	t.Parallel()

	tcs := map[string]struct {
		stage bool
	}{
		"modified file": {},
		"staged change": {stage: true},
	}

	for name, tc := range tcs {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			bare := initBareRepo(t)
			h := &handler{allowFileURLs: true}
			input := CloneInput{URL: bare, Dest: filepath.Join(t.TempDir(), "cloned"), Checkout: "a"}

			reply := cloneOK(t, h, input)
			readme := filepath.Join(reply.path, "README")
			require.NoError(t, os.WriteFile(readme, []byte("my change"), 0o644))

			if tc.stage {
				runGitCmds(t, [][]string{{"git", "-C", reply.path, "add", "README"}})
			}

			pushRemoteCommit(t, bare)

			text := cloneFails(t, h, input)
			assert.Contains(t, text, ErrDirtyCheckout.Error()+": ")
			assert.Contains(t, text, filepath.Join(".worktrees", "a")+": discard them, or omit checkout")

			content, err := os.ReadFile(readme)
			require.NoError(t, err)
			assert.Equal(t, "my change", string(content))
			assert.Equal(t, reply.commit, headOf(t, reply.path))
		})
	}
}

// The main checkout does not hold a file of the repository, and a
// sparse call does not make it sparse. git worktree add copies the
// sparse settings of the main checkout to each later checkout.
func TestHandleCloneEmptyMainCheckout(t *testing.T) {
	t.Parallel()

	bare := initDocsRepo(t, filepath.Join(t.TempDir(), "bare.git")).bare
	h := &handler{allowFileURLs: true}
	dest := filepath.Join(t.TempDir(), "cloned")

	cloneOK(t, h, CloneInput{URL: bare, Dest: dest, SparsePaths: []string{"docs"}})

	assert.Equal(t, []string{".git", ".worktrees"}, dirEntries(t, dest))
	requireNoSparseMain(t, dest)
}

// Each checkout keeps its own sparse settings.
func TestHandleCloneSparsePerCheckout(t *testing.T) {
	t.Parallel()

	bare := initDocsRepo(t, filepath.Join(t.TempDir(), "bare.git")).bare
	h := &handler{allowFileURLs: true}
	input := CloneInput{URL: bare, Dest: filepath.Join(t.TempDir(), "cloned")}

	all := []string{".git", "README", "docs", "other"}
	docs := []string{".git", "README", "docs"}

	input.Checkout, input.SparsePaths = "a", []string{"docs"}
	a := cloneOK(t, h, input)

	input.Checkout, input.SparsePaths = "b", nil
	b := cloneOK(t, h, input)

	assert.Equal(t, all, dirEntries(t, b.path))
	assert.Equal(t, docs, dirEntries(t, a.path))

	pushDocsUpdate(t, bare)

	// A call without sparse inputs keeps the settings of the checkout.
	input.Checkout = "a"
	a = cloneOK(t, h, input)

	assert.Equal(t, docs, dirEntries(t, a.path))

	guide, err := os.ReadFile(filepath.Join(a.path, "docs", "guide"))
	require.NoError(t, err)
	assert.Equal(t, "guide v2", string(guide))

	// A call with sparse inputs changes the settings of an existing
	// checkout. sparse alone keeps only the files at the root.
	input.Checkout, input.SparsePaths = "b", []string{"other"}
	b = cloneOK(t, h, input)

	assert.Equal(t, []string{".git", "README", "other"}, dirEntries(t, b.path))

	input.SparsePaths, input.Sparse = nil, true
	b = cloneOK(t, h, input)

	assert.Equal(t, []string{".git", "README"}, dirEntries(t, b.path))

	// A new checkout of a sparse call without paths does the same.
	input.Checkout = "c"
	c := cloneOK(t, h, input)

	assert.Equal(t, []string{".git", "README"}, dirEntries(t, c.path))
	requireNoSparseMain(t, input.Dest)
}

// A clone that git clone --sparse made has a sparse main checkout, and
// git worktree add copies its settings to each new worktree. A call
// without sparse inputs must still get every file.
func TestHandleCloneSparseMainCheckout(t *testing.T) {
	t.Parallel()

	bare := initDocsRepo(t, filepath.Join(t.TempDir(), "bare.git")).bare
	dest := filepath.Join(t.TempDir(), "cloned")

	runGitCmds(t, [][]string{{"git", "clone", "-q", "--sparse", bare, dest}})
	require.Equal(t, "true", gitOut(t, "-C", dest, "config", "--worktree", "--get", "core.sparseCheckout"))

	reply := cloneOK(t, &handler{allowFileURLs: true}, CloneInput{URL: bare, Dest: dest, Checkout: "new"})

	assert.Equal(t, []string{".git", "README", "docs", "other"}, dirEntries(t, reply.path))
	assert.Equal(t, []string{".git", ".worktrees", "README"}, dirEntries(t, dest),
		"the call must not write the main checkout")
}

// The server makes the name of a checkout when the call names none.
func TestHandleCloneNamesCheckouts(t *testing.T) {
	t.Parallel()

	bare := initBareRepo(t)
	h := &handler{allowFileURLs: true}
	input := CloneInput{URL: bare, Dest: filepath.Join(t.TempDir(), "cloned")}

	first := cloneOK(t, h, input)
	second := cloneOK(t, h, input)

	assert.NotEqual(t, first.name, second.name)

	for _, reply := range []cloneReply{first, second} {
		assert.Regexp(t, `^[a-z0-9]{8}$`, reply.name)
		assert.Equal(t, filepath.Join(input.Dest, ".worktrees", reply.name), reply.path)
		assert.DirExists(t, reply.path)
	}
}

func TestNewCheckoutName(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(root, ".worktrees", "taken"), 0o755))

	names := []string{"taken", "free"}

	got, err := newCheckoutName(root, func() string {
		name := names[0]
		names = names[1:]

		return name
	})
	require.NoError(t, err)
	assert.Equal(t, "free", got)
}

func TestCheckCheckoutName(t *testing.T) {
	t.Parallel()

	tcs := map[string]struct {
		name string
		err  error
	}{
		"omitted":          {name: ""},
		"plain name":       {name: "review"},
		"inner dot":        {name: "v1.2"},
		"inner dash":       {name: "a-b"},
		"two segments":     {name: "a/b", err: ErrDeniedCheckout},
		"trailing slash":   {name: "a/", err: ErrDeniedCheckout},
		"absolute path":    {name: "/a", err: ErrDeniedCheckout},
		"leading dash":     {name: "-a", err: ErrDeniedCheckout},
		"leading dot":      {name: ".a", err: ErrDeniedCheckout},
		"dot":              {name: ".", err: ErrDeniedCheckout},
		"dot dot":          {name: "..", err: ErrDeniedCheckout},
		"git directory":    {name: ".git", err: ErrDeniedCheckout},
		"git in uppercase": {name: ".GIT", err: ErrDeniedCheckout},
	}

	for name, tc := range tcs {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			require.ErrorIs(t, checkCheckoutName(tc.name), tc.err)
		})
	}
}

// writeCheckoutConfig appends text to the config.worktree file of the
// checkout name of the clone at dest.
func writeCheckoutConfig(t *testing.T, dest, name, text string) {
	t.Helper()

	require.NoError(t, appendFile(filepath.Join(dest, ".git", "worktrees", name, "config.worktree"), text))
}

// The caller can write the config.worktree file of its checkout, and
// git runs a filter that the file names when it writes a file.
func TestHandleCloneRefusesCheckoutConfig(t *testing.T) {
	t.Parallel()

	bare := initBareRepo(t)
	h := &handler{allowFileURLs: true}
	input := CloneInput{URL: bare, Dest: filepath.Join(t.TempDir(), "cloned"), Checkout: "a"}

	reply := cloneOK(t, h, input)
	script, marker := markerScript(t)

	writeCheckoutConfig(t, input.Dest, "a", configText("filter.x.smudge", script))

	info := filepath.Join(input.Dest, ".git", "info")
	require.NoError(t, os.MkdirAll(info, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(info, "attributes"), []byte("* filter=x\n"), 0o644))

	pushRemoteCommit(t, bare)

	assert.Contains(t, cloneFails(t, h, input),
		ErrDeniedConfig.Error()+": the repository sets filter.x.smudge.")
	requireNotRun(t, marker)
	assert.Equal(t, reply.commit, headOf(t, reply.path))
}

// core.worktree in the config.worktree file of a checkout names another
// directory. git_clone must still write the files into the checkout.
func TestHandleCloneIgnoresCheckoutWorkTree(t *testing.T) {
	t.Parallel()

	bare := initBareRepo(t)
	parent := t.TempDir()
	outside := t.TempDir()
	h := &handler{allowFileURLs: true, allowDirs: mustResolveAllowDirs(t, parent, outside)}
	input := CloneInput{URL: bare, Dest: filepath.Join(parent, "cloned"), Checkout: "a"}

	cloneOK(t, h, input)
	writeCheckoutConfig(t, input.Dest, "a", configText("core.worktree", outside))
	pushRemoteCommit(t, bare)

	reply := cloneOK(t, h, input)

	requireEmptyDir(t, outside)
	assert.Equal(t, repos(t).remoteCommit, reply.commit)
	assert.FileExists(t, filepath.Join(reply.path, remoteFile))
}

// git status runs git in each populated submodule, with the git config
// of the submodule. The caller can write that config, so a call that
// moves a checkout must not look inside a submodule.
func TestHandleCloneSkipsSubmoduleConfig(t *testing.T) {
	t.Parallel()

	s := initSubmoduleRepos(t)
	h := &handler{allowFileURLs: true}
	input := CloneInput{URL: s.bare, Dest: filepath.Join(t.TempDir(), "cloned"), Checkout: "a"}

	reply := cloneOK(t, h, input)

	runGitCmds(t, [][]string{{
		"git", "-C", reply.path, "-c", "protocol.file.allow=always", "submodule", "--quiet", "update", "--init",
	}})

	script, marker := markerScript(t)
	gitDir := filepath.Join(input.Dest, ".git", "worktrees", "a", "modules", "sub")

	appendGitConfig(t, gitDir, configText("filter.x.clean", script))

	info := filepath.Join(gitDir, "info")
	require.NoError(t, os.MkdirAll(info, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(info, "attributes"), []byte("* filter=x\n"), 0o644))

	// git runs the clean filter to compare a changed file.
	require.NoError(t, os.WriteFile(filepath.Join(reply.path, "sub", "README"), []byte("HELLO"), 0o644))

	cloneOK(t, h, input)
	requireNotRun(t, marker)
}

// A git fetch in the main checkout replaces FETCH_HEAD. git_clone must
// still check out the commit that the call names.
func TestHandleCloneIgnoresFetchHead(t *testing.T) {
	t.Parallel()

	bare := initBareRepo(t)
	tm := repos(t)
	h := &handler{allowFileURLs: true}
	input := CloneInput{URL: bare, Dest: filepath.Join(t.TempDir(), "cloned"), Checkout: "a"}

	cloneOK(t, h, input)
	pushRemoteCommit(t, bare)
	runGitCmds(t, [][]string{
		{"git", "-C", bare, "branch", "other", tm.firstCommit},
		{"git", "-C", input.Dest, "fetch", "-q", "origin", "other"},
	})

	reply := cloneOK(t, h, input)
	assert.Equal(t, tm.remoteCommit, reply.commit)
	assert.Equal(t, tm.remoteCommit, headOf(t, reply.path))
}

// A depth on a later call must not make a full clone shallow, because
// every caller shares the clone.
func TestHandleCloneKeepsFullClone(t *testing.T) {
	t.Parallel()

	bare := initBareRepo(t)
	h := &handler{allowFileURLs: true}
	input := CloneInput{URL: "file://" + bare, Dest: filepath.Join(t.TempDir(), "cloned")}

	cloneOK(t, h, input)
	pushRemoteCommit(t, bare)

	input.Depth, input.Checkout = 1, "b"

	reply := cloneOK(t, h, input)

	assert.NoFileExists(t, filepath.Join(input.Dest, ".git", "shallow"))
	assert.Equal(t, "2", gitOut(t, "-C", bare, "rev-list", "--count", "HEAD"))
	assert.Equal(t, "2", gitOut(t, "-C", reply.path, "rev-list", "--count", "HEAD"))
}

// A call without a depth gets the full history, also when an earlier
// call made the shared clone shallow.
func TestHandleCloneUnshallows(t *testing.T) {
	t.Parallel()

	bare, _ := initRepos(t, true, false)
	h := &handler{allowFileURLs: true}
	input := CloneInput{
		URL:      "file://" + bare,
		Dest:     filepath.Join(t.TempDir(), "cloned"),
		Depth:    1,
		Checkout: "a",
	}

	shallow := cloneOK(t, h, input)
	require.Equal(t, "1", gitOut(t, "-C", shallow.path, "rev-list", "--count", "HEAD"))

	input.Depth, input.Checkout = 0, "b"

	full := cloneOK(t, h, input)
	assert.Equal(t, shallow.commit, full.commit)
	assert.Equal(t, "2", gitOut(t, "-C", full.path, "rev-list", "--count", "HEAD"))
	assert.NoFileExists(t, filepath.Join(input.Dest, ".git", "shallow"))
}

// A depth on a later call must not shorten the history of another
// checkout, because every checkout of the clone shares one shallow file.
// Each branch vN of [initLineRepo] holds N commits.
func TestHandleCloneKeepsHistory(t *testing.T) {
	t.Parallel()

	type call struct {
		ref   string
		depth int
	}

	tcs := map[string]struct {
		calls []call

		// want lists the number of commits that the checkout of each
		// call shows after the last call.
		want []string
	}{
		"smaller depth of the same commit": {
			calls: []call{{"v6", 5}, {"v6", 1}},
			want:  []string{"5", "5"},
		},
		"larger depth of the same commit": {
			calls: []call{{"v6", 1}, {"v6", 3}},
			want:  []string{"3", "3"},
		},
		"older commit": {
			calls: []call{{"v6", 5}, {"v4", 1}},
			want:  []string{"5", "3"},
		},
		"later commit whose history ends inside the old history": {
			calls: []call{{"v5", 3}, {"v6", 2}},
			want:  []string{"3", "4"},
		},
		"later commit whose history ends before the old history": {
			calls: []call{{"v3", 2}, {"v6", 2}},
			want:  []string{"2", "2"},
		},
		"depth that joins two histories": {
			calls: []call{{"v3", 2}, {"v6", 2}, {"v6", 4}},
			want:  []string{"2", "5", "5"},
		},
		// The clone tracks only the branch of the first call, and each
		// call moves the ref of git_clone.
		"old history that only the HEAD of its checkout names": {
			calls: []call{{"v1", 1}, {"v5", 3}, {"v1", 1}, {"v6", 2}},
			want:  []string{"1", "3", "1", "4"},
		},
	}

	for name, tc := range tcs {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			bare := initLineRepo(t)
			h := &handler{allowFileURLs: true}
			dest := filepath.Join(t.TempDir(), "cloned")

			var paths []string

			for _, c := range tc.calls {
				reply := cloneOK(t, h, CloneInput{
					URL: "file://" + bare, Dest: dest, Ref: c.ref, Depth: c.depth,
				})
				paths = append(paths, reply.path)
			}

			var got []string

			for _, path := range paths {
				got = append(got, gitOut(t, "-C", path, "rev-list", "--count", "HEAD"))
			}

			assert.Equal(t, tc.want, got)
			runGitCmds(t, [][]string{{"git", "-C", dest, "fsck", "--connectivity-only"}})
			assert.NoFileExists(t, filepath.Join(dest, ".git", "shallow.lock"))
		})
	}
}

// git writes the shallow file before it writes the fetched ref. The
// history of another checkout must also survive a fetch that fails
// between the two.
func TestHandleCloneKeepsHistoryOnError(t *testing.T) {
	t.Parallel()

	bare := initLineRepo(t)
	h := &handler{allowFileURLs: true}
	input := CloneInput{URL: "file://" + bare, Dest: filepath.Join(t.TempDir(), "cloned"), Ref: "v2", Depth: 1}

	// The clone is shallow, and the checkout holds the whole history.
	cloneOK(t, h, input)

	input.Depth = 2
	reply := cloneOK(t, h, input)
	require.FileExists(t, filepath.Join(input.Dest, ".git", "shallow"))
	require.Equal(t, "2", gitOut(t, "-C", reply.path, "rev-list", "--count", "HEAD"))

	// git cannot replace a ref whose lock file exists.
	require.NoError(t, os.WriteFile(filepath.Join(input.Dest, ".git", fetchedRef+".lock"), nil, 0o644))

	input.Ref = "v3"

	result, _, err := h.handleClone(t.Context(), nil, input)
	require.NoError(t, err)
	require.True(t, result.IsError)
	assert.Equal(t, "2", gitOut(t, "-C", reply.path, "rev-list", "--count", "HEAD"))
}

// A ref whose commit the clone lacks has no history to keep, so it must
// not block a call with a depth.
func TestHandleCloneDepthIgnoresBrokenRef(t *testing.T) {
	t.Parallel()

	bare, _ := initRepos(t, true, false)
	h := &handler{allowFileURLs: true}
	input := CloneInput{URL: "file://" + bare, Dest: filepath.Join(t.TempDir(), "cloned"), Depth: 1}

	cloneOK(t, h, input)
	writeBrokenRef(t, input.Dest)

	input.Depth = 2
	reply := cloneOK(t, h, input)
	assert.Equal(t, "2", gitOut(t, "-C", reply.path, "rev-list", "--count", "HEAD"))
}

// git fetches a missing commit of a partial clone from the promisor
// remote. A call with a depth reads the history before it checks the
// config, so that read must not run the uploadpack of the remote.
func TestHandleCloneDepthSkipsPromisorCommand(t *testing.T) {
	t.Parallel()

	bare, _ := initRepos(t, true, false)
	h := &handler{allowFileURLs: true}
	input := CloneInput{URL: "file://" + bare, Dest: filepath.Join(t.TempDir(), "cloned"), Depth: 1}

	cloneOK(t, h, input)
	writeBrokenRef(t, input.Dest)

	script, marker := markerScript(t)

	setConfig(t, input.Dest, "core.repositoryFormatVersion", "1")
	setConfig(t, input.Dest, "extensions.partialClone", "promisor")
	setConfig(t, input.Dest, "remote.promisor.promisor", "true")
	setConfig(t, input.Dest, "remote.promisor.url", "file://"+bare)
	setConfig(t, input.Dest, "remote.promisor.uploadpack", script)

	assert.Contains(t, cloneFails(t, h, input),
		ErrDeniedConfig.Error()+": the repository sets remote.promisor.uploadpack.")
	requireNotRun(t, marker)
}

// writeBrokenRef writes a branch into the clone at dest that names a
// commit that the clone lacks.
func writeBrokenRef(t *testing.T, dest string) {
	t.Helper()

	path := filepath.Join(dest, ".git", "refs", "heads", "broken")
	require.NoError(t, os.WriteFile(path, []byte(strings.Repeat("1", 40)+"\n"), 0o644))
}

func TestRestoreHistory(t *testing.T) {
	t.Parallel()

	var (
		cut  = strings.Repeat("a", 40)
		end  = strings.Repeat("b", 40)
		long = strings.Repeat("c", 64)
	)

	tcs := map[string]struct {
		shallow string // "" for a clone without the file
		locked  bool
		want    string // "" when the clone must not hold the file
		err     error
	}{
		"no shallow file": {},
		"no commit to remove": {
			shallow: end + "\n" + long + "\n",
			locked:  true,
			want:    end + "\n" + long + "\n",
		},
		"some commits to remove": {
			shallow: cut + "\n" + end + "\n",
			want:    end + "\n",
		},
		// git takes a clone with an empty file for a shallow clone.
		"only commits to remove": {
			shallow: cut + "\n",
		},
		"lock file of another git command": {
			shallow: cut + "\n",
			locked:  true,
			want:    cut + "\n",
			err:     os.ErrExist,
		},
		"line that is not a commit": {
			shallow: cut + "\nsecret\n",
			want:    cut + "\nsecret\n",
			err:     ErrBadBoundary,
		},
	}

	for name, tc := range tcs {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			dir := t.TempDir()
			path := filepath.Join(dir, "shallow")
			lock := path + ".lock"

			if tc.shallow != "" {
				require.NoError(t, os.WriteFile(path, []byte(tc.shallow), 0o644))
			}

			if tc.locked {
				require.NoError(t, os.WriteFile(lock, nil, 0o644))
			}

			err := restoreHistory(dir, map[string]struct{}{cut: {}})
			require.ErrorIs(t, err, tc.err)

			if err != nil {
				assert.NotContains(t, err.Error(), "secret")
			}

			if tc.want == "" {
				assert.NoFileExists(t, path)
			} else {
				got, err := os.ReadFile(path)
				require.NoError(t, err)
				assert.Equal(t, tc.want, string(got))
			}

			if tc.locked {
				assert.FileExists(t, lock)
			} else {
				assert.NoFileExists(t, lock)
			}
		})
	}
}

// cloneTimeoutText calls [handler.handleClone] with input, ends the
// call after git starts to download objects, and returns the text of
// the result. input.URL must name a repository that holds an object
// that the clone at input.Dest lacks.
//
// The hook replaces git pack-objects on the side of the remote. It
// holds the download until the test removes the hold file, and then it
// fails.
func cloneTimeoutText(t *testing.T, h *handler, input CloneInput) string {
	t.Helper()

	dir := t.TempDir()
	hold := filepath.Join(dir, "hold")
	started := filepath.Join(dir, "started")

	require.NoError(t, os.WriteFile(hold, nil, 0o644))

	hook := writeHookIn(t, dir, "pack-objects",
		"#!/bin/sh\n: > '"+started+"'\nwhile [ -e '"+hold+"' ]; do sleep 0.05; done\nexit 1\n")
	setGlobalConfig(t, "[uploadpack]\n\tpackObjectsHook = "+hook+"\n")

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	done := make(chan *mcp.CallToolResult, 1)

	go func() {
		result, _, err := h.handleClone(ctx, nil, input)
		assert.NoError(t, err)

		done <- result
	}()

	require.Eventually(t, func() bool {
		_, err := os.Stat(started)

		return err == nil
	}, 30*time.Second, 10*time.Millisecond, "the download must reach the hook")

	cancel()
	require.NoError(t, os.Remove(hold))

	result := <-done
	require.True(t, result.IsError)

	text := resultText(t, result)
	require.Contains(t, text, ErrTimeout.Error())

	return text
}

// A retry with the same inputs can exceed the same timeout. The error
// of a new clone must therefore name the inputs that let a retry
// succeed. It must not name the depth to a caller that already passed
// one.
func TestHandleCloneNewCloneTimeout(t *testing.T) { //nolint:paralleltest // t.Setenv
	const remedy = "Pass a larger timeout_seconds"

	tcs := map[string]struct {
		depth int
		want  string
	}{
		"without a depth": {want: remedy + ", or pass a depth to fetch less history"},
		"with a depth":    {depth: 1, want: remedy},
	}

	for name, tc := range tcs { //nolint:paralleltest // setGlobalConfig calls t.Setenv.
		t.Run(name, func(t *testing.T) {
			dest := filepath.Join(t.TempDir(), "cloned")

			text := cloneTimeoutText(t, &handler{allowFileURLs: true}, CloneInput{
				URL:   "file://" + initBareRepo(t),
				Dest:  dest,
				Depth: tc.depth,
			})

			assert.True(t, strings.HasPrefix(text, ErrClone.Error()), text)
			assert.True(t, strings.HasSuffix(text, ". "+tc.want), text)
			assert.NoDirExists(t, dest)
		})
	}
}

// The caller does not know that another call made the clone shallow. A
// timeout while git fetches the full history must therefore name the
// cause and the remedy. The text is wrong for every other timeout.
func TestHandleCloneUnshallowTimeout(t *testing.T) { //nolint:paralleltest // t.Setenv
	const hint = "The clone is shallow"

	tcs := map[string]struct {
		firstDepth int
		depth      int
		wantHint   bool
	}{
		"shallow clone without a depth": {firstDepth: 1, wantHint: true},
		"shallow clone with a depth":    {firstDepth: 1, depth: 1},
		"full clone without a depth":    {},
	}

	for name, tc := range tcs { //nolint:paralleltest // setGlobalConfig calls t.Setenv.
		t.Run(name, func(t *testing.T) {
			bare, _ := initRepos(t, true, false)
			h := &handler{allowFileURLs: true}
			input := CloneInput{
				URL:   "file://" + bare,
				Dest:  filepath.Join(t.TempDir(), "cloned"),
				Depth: tc.firstDepth,
			}

			cloneOK(t, h, input)

			// Each fetch must have a commit to download.
			commit := gitOut(t, "-C", bare, "-c", "user.name=Test", "-c", "user.email=test@test.com",
				"commit-tree", "-p", "HEAD", "-m", "next", "HEAD^{tree}")
			runGitCmds(t, [][]string{{"git", "-C", bare, "update-ref", "HEAD", commit}})

			input.Depth = tc.depth
			text := cloneTimeoutText(t, h, input)

			if tc.wantHint {
				assert.Contains(t, text, hint)
				assert.Contains(t, text, "timeout_seconds")
			} else {
				assert.NotContains(t, text, hint)
			}
		})
	}
}

func TestCloneFetchArgs(t *testing.T) {
	t.Parallel()

	tcs := map[string]struct {
		shallow bool
		input   CloneInput
		want    []string
	}{
		"remote HEAD": {
			want: []string{"--", "origin", "+HEAD:refs/mcp-git/fetched"},
		},
		"branch": {
			input: CloneInput{Branch: "dev"},
			want:  []string{"--", "origin", "+dev:refs/mcp-git/fetched"},
		},
		"depth in a shallow clone": {
			shallow: true,
			input:   CloneInput{Depth: 3},
			want:    []string{"--depth", "3", "--", "origin", "+HEAD:refs/mcp-git/fetched"},
		},
		"shallow clone without a depth": {
			shallow: true,
			want:    []string{"--unshallow", "--", "origin", "+HEAD:refs/mcp-git/fetched"},
		},
		"depth in a full clone": {
			input: CloneInput{Depth: 3},
			want:  []string{"--", "origin", "+HEAD:refs/mcp-git/fetched"},
		},
	}

	for name, tc := range tcs {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			repo := initWorkClone(t, initBareRepo(t))

			if tc.shallow {
				shallow := filepath.Join(repo, ".git", "shallow")
				require.NoError(t, os.WriteFile(shallow, []byte(baseRepos(t).firstCommit+"\n"), 0o644))
			}

			got, err := cloneFetchArgs(t.Context(), repo, tc.input)
			require.NoError(t, err)

			want := append([]string{
				"fetch", "--no-recurse-submodules", "--upload-pack=git-upload-pack", "--no-prune",
			}, tc.want...)
			assert.Equal(t, want, got)
		})
	}
}

// The global config can set fetch.prune, and git_clone must still
// fetch a branch or a tag by its short name into its own ref, also
// when an earlier call wrote the ref.
func TestHandleCloneWithFetchPrune(t *testing.T) { //nolint:paralleltest // t.Setenv
	tm := baseRepos(t)

	tcs := map[string]struct {
		ref string
	}{
		"branch":          {ref: tm.branch},
		"lightweight tag": {ref: "light"},
		"annotated tag":   {ref: "annotated"},
	}

	for name, tc := range tcs { //nolint:paralleltest // setGlobalConfig calls t.Setenv.
		t.Run(name, func(t *testing.T) {
			bare := initBareRepo(t)
			runGitCmds(t, [][]string{
				{"git", "-C", bare, "tag", "light"},
				{
					"git", "-C", bare, "-c", "user.name=Test", "-c", "user.email=test@test.com",
					"tag", "-a", "-m", "release", "annotated",
				},
			})
			setGlobalConfig(t, "[fetch]\n\tprune = true\n\tpruneTags = true\n")

			h := &handler{allowFileURLs: true}
			input := CloneInput{URL: bare, Dest: filepath.Join(t.TempDir(), "cloned"), Checkout: "a"}

			cloneOK(t, h, input)

			input.Ref = tc.ref

			for range 2 {
				assert.Equal(t, tm.firstCommit, cloneOK(t, h, input).commit)
			}
		})
	}
}

// git finds the repository of a directory from the directory up, and a
// copy of a checkout holds the .git file of the original. git_clone
// must refuse each such directory, and leave the HEAD of the main
// checkout and of the other checkouts as it was.
func TestHandleCloneRefusesForeignDirectory(t *testing.T) {
	t.Parallel()

	tcs := map[string]struct {
		setup func(t *testing.T, a, b string)
		err   error
	}{
		"plain directory": {
			setup: func(t *testing.T, _, b string) {
				t.Helper()

				require.NoError(t, os.Mkdir(b, 0o755))
			},
			err: ErrNotCheckout,
		},
		"file": {
			setup: func(t *testing.T, _, b string) {
				t.Helper()

				require.NoError(t, os.WriteFile(b, nil, 0o644))
			},
			err: ErrNotCheckout,
		},
		"copy of another checkout": {
			setup: func(t *testing.T, a, b string) {
				t.Helper()

				require.NoError(t, copyTree(a, b))
			},
			err: ErrNotCheckout,
		},
		"symbolic link to another checkout": {
			setup: func(t *testing.T, a, b string) {
				t.Helper()

				require.NoError(t, os.Symlink(a, b))
			},
			err: ErrDeniedWorktreePath,
		},
	}

	for name, tc := range tcs {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			bare := initBareRepo(t)
			h := &handler{allowFileURLs: true}
			input := CloneInput{URL: bare, Dest: filepath.Join(t.TempDir(), "cloned"), Checkout: "a"}

			a := cloneOK(t, h, input)
			main := headOf(t, input.Dest)

			tc.setup(t, a.path, filepath.Join(input.Dest, ".worktrees", "b"))
			pushRemoteCommit(t, bare)

			input.Checkout = "b"

			assert.Contains(t, cloneFails(t, h, input), tc.err.Error())
			assert.Equal(t, a.commit, headOf(t, a.path))
			assert.Equal(t, main, headOf(t, input.Dest))
			assert.NoFileExists(t, filepath.Join(input.Dest, remoteFile))
		})
	}
}

// git clone succeeds on an empty repository, which does not hold a
// commit to check out.
func TestHandleCloneEmptyRepository(t *testing.T) {
	t.Parallel()

	tcs := map[string]struct {
		corrupt bool
	}{
		"new dest":     {},
		"corrupt dest": {corrupt: true},
	}

	for name, tc := range tcs {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			bare := filepath.Join(t.TempDir(), "bare.git")
			initEmptyBare(t, bare)

			h := &handler{allowFileURLs: true}
			input := CloneInput{URL: bare, Dest: filepath.Join(t.TempDir(), "cloned"), Checkout: "a"}

			if tc.corrupt {
				require.NoError(t, os.MkdirAll(filepath.Join(input.Dest, ".git"), 0o755))
			}

			result, _, err := h.handleClone(t.Context(), nil, input)
			require.NoError(t, err)

			text := resultText(t, result)
			require.False(t, result.IsError, text)

			head, detail, _ := strings.Cut(text, "\n\n")
			assert.True(t, strings.HasPrefix(head, "Cloned "), text)
			assert.Equal(t, "The repository is empty, so git_clone made no checkout", detail)
			assert.Equal(t, tc.corrupt, strings.Contains(head, ". "+asideNote(input.Dest+".corrupt-")), text)
			assert.NoDirExists(t, filepath.Join(input.Dest, ".worktrees"))

			// The same dest gives a checkout after the first push.
			pushRemoteCommit(t, bare)

			reply := cloneOK(t, h, input)
			assert.Equal(t, repos(t).remoteCommit, headOf(t, reply.path))
			assert.FileExists(t, filepath.Join(reply.path, remoteFile))
		})
	}
}

// git sparse-checkout set refuses a file only when the index holds it.
// git_clone refuses it for a new checkout too, and it leaves an existing
// checkout where it is.
func TestHandleCloneRefusesSparseFile(t *testing.T) {
	t.Parallel()

	docs := func(t *testing.T) string {
		t.Helper()

		return initDocsRepo(t, filepath.Join(t.TempDir(), "bare.git")).bare
	}
	submodule := func(t *testing.T) string {
		t.Helper()

		return initSubmoduleRepos(t).bare
	}

	tcs := map[string]struct {
		repo     func(t *testing.T) string
		path     string
		existing bool
	}{
		"file on a new checkout":       {repo: docs, path: "docs/guide"},
		"file on an existing checkout": {repo: docs, path: "docs/guide", existing: true},
		"file at the root":             {repo: docs, path: "README"},
		"submodule":                    {repo: submodule, path: "sub"},
	}

	for name, tc := range tcs {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			bare := tc.repo(t)
			h := &handler{allowFileURLs: true}
			input := CloneInput{URL: bare, Dest: filepath.Join(t.TempDir(), "cloned"), Checkout: "a"}

			var before cloneReply

			if tc.existing {
				before = cloneOK(t, h, input)
				pushDocsUpdate(t, bare)
			}

			input.SparsePaths = []string{tc.path}

			assert.Contains(t, cloneFails(t, h, input),
				fmt.Sprintf("%s: %q is not a directory in commit ", ErrDeniedSparsePath, tc.path))

			checkout := filepath.Join(input.Dest, ".worktrees", "a")

			if tc.existing {
				assert.Equal(t, before.commit, headOf(t, checkout))
			} else {
				assert.NoDirExists(t, checkout)
			}
		})
	}
}

// A directory can end with a slash, and a path that the commit does not
// hold passes, as both do for git sparse-checkout set.
func TestHandleCloneSparsePathForms(t *testing.T) {
	t.Parallel()

	bare := initDocsRepo(t, filepath.Join(t.TempDir(), "bare.git")).bare
	h := &handler{allowFileURLs: true}
	input := CloneInput{
		URL:         bare,
		Dest:        filepath.Join(t.TempDir(), "cloned"),
		Checkout:    "a",
		SparsePaths: []string{"docs/", "missing"},
	}

	for range 2 {
		reply := cloneOK(t, h, input)
		assert.Equal(t, []string{".git", "README", "docs"}, dirEntries(t, reply.path))
	}
}

// git refuses a pattern as a sparse path, after the checkout moved.
func TestHandleCloneSparseFailureNamesCommit(t *testing.T) {
	t.Parallel()

	bare := initDocsRepo(t, filepath.Join(t.TempDir(), "bare.git")).bare
	h := &handler{allowFileURLs: true}
	input := CloneInput{URL: bare, Dest: filepath.Join(t.TempDir(), "cloned"), Checkout: "a"}

	reply := cloneOK(t, h, input)
	pushDocsUpdate(t, bare)

	commit := gitOut(t, "-C", bare, "rev-parse", "HEAD")
	require.NotEqual(t, reply.commit, commit)

	input.SparsePaths = []string{"do*"}

	assert.Contains(t, cloneFails(t, h, input), "which is now at "+commit+": ")
	assert.Equal(t, commit, headOf(t, reply.path))
}

// The checkouts go into dest. A .git directory that is a symbolic link
// gives the clone another main checkout.
func TestHandleCloneRefusesLinkedGitDir(t *testing.T) {
	t.Parallel()

	bare := initBareRepo(t)
	h := &handler{allowFileURLs: true}
	other := filepath.Join(t.TempDir(), "other")

	cloneOK(t, h, CloneInput{URL: bare, Dest: other, Checkout: "a"})

	dest := filepath.Join(t.TempDir(), "cloned")
	require.NoError(t, os.Mkdir(dest, 0o755))
	require.NoError(t, os.Symlink(filepath.Join(other, ".git"), filepath.Join(dest, ".git")))

	assert.Contains(t, cloneFails(t, h, CloneInput{URL: bare, Dest: dest, Checkout: "b"}),
		ErrNoMainCheckout.Error()+": the git directory of "+dest)
	assert.NoDirExists(t, filepath.Join(dest, ".worktrees"))
	assert.Equal(t, []string{"a"}, dirEntries(t, filepath.Join(other, ".worktrees")))
}

// With worktree.useRelativePaths, the gitdir file of a checkout holds a
// relative path.
func TestHandleCloneWithRelativeWorktreePaths(t *testing.T) { //nolint:paralleltest // t.Setenv
	setGlobalConfig(t, "[worktree]\n\tuseRelativePaths = true\n")

	bare := initBareRepo(t)
	h := &handler{allowFileURLs: true}
	input := CloneInput{URL: bare, Dest: filepath.Join(t.TempDir(), "cloned"), Checkout: "a"}

	cloneOK(t, h, input)

	link, err := os.ReadFile(filepath.Join(input.Dest, ".git", "worktrees", "a", "gitdir"))
	require.NoError(t, err)
	require.False(t, filepath.IsAbs(string(link)), string(link))

	pushRemoteCommit(t, bare)

	reply := cloneOK(t, h, input)
	assert.Equal(t, repos(t).remoteCommit, headOf(t, reply.path))
}

// With submodule.recurse, git checkout and git reset also update each
// submodule, with the git config of the submodule. git_clone must leave
// the submodules alone.
func TestHandleCloneSkipsSubmoduleUpdate(t *testing.T) { //nolint:paralleltest // t.Setenv
	setGlobalConfig(t, "[submodule]\n\trecurse = true\n")

	// The upstream of the parent holds a commit that moves the
	// submodule, and the commit before it adds the submodule.
	s := initAdvancedSubmoduleRepos(t)
	runGitCmds(t, [][]string{{"git", "-C", s.bare, "tag", "old", s.bareHead + "~1"}})

	h := &handler{allowFileURLs: true}
	input := CloneInput{URL: s.bare, Dest: filepath.Join(t.TempDir(), "cloned"), Checkout: "a", Ref: "old"}

	reply := cloneOK(t, h, input)
	sub := filepath.Join(reply.path, "sub")

	runGitCmds(t, [][]string{
		{"git", "-C", reply.path, "-c", "protocol.file.allow=always", "submodule", "--quiet", "update", "--init"},
		{"git", "-C", sub, "fetch", "-q", "origin"},
	})
	require.Equal(t, s.subHead, headOf(t, sub))
	require.NotEqual(t, s.subHead, gitOut(t, "-C", s.bare, "rev-parse", s.bareHead+":sub"))

	input.Ref = ""

	moved := cloneOK(t, h, input)
	assert.Equal(t, s.bareHead, moved.commit)
	assert.Equal(t, s.subHead, headOf(t, sub))

	// The submodule is now active in the config of the clone, and a
	// new checkout must not populate it.
	input.Checkout = "b"

	added := cloneOK(t, h, input)
	requireEmptyDir(t, filepath.Join(added.path, "sub"))
}

// git refuses to add a worktree at the path of a worktree that it still
// records, so git_clone prunes the record of a deleted checkout.
func TestHandleCloneReplacesDeletedCheckout(t *testing.T) {
	t.Parallel()

	bare := initBareRepo(t)
	h := &handler{allowFileURLs: true}
	input := CloneInput{URL: bare, Dest: filepath.Join(t.TempDir(), "cloned"), Checkout: "a"}

	first := cloneOK(t, h, input)
	require.NoError(t, os.RemoveAll(first.path))

	second := cloneOK(t, h, input)
	assert.Equal(t, first.path, second.path)
	assert.FileExists(t, filepath.Join(second.path, "README"))
}

// A step after git worktree add can fail, such as a required filter of
// the global config. git_clone then removes the new checkout. When the
// removal fails as well, such as after the step added a refused key to
// the config of the clone, the error says that the checkout is left.
func TestHandleCloneRemovesFailedCheckout(t *testing.T) { //nolint:paralleltest // t.Setenv
	tcs := map[string]struct {
		// smudge returns the script of the filter, for the clone at
		// dest.
		smudge func(dest string) string

		want    string
		removed bool
	}{
		"removes the checkout": {
			smudge:  func(string) string { return "#!/bin/sh\nexit 1\n" },
			want:    "\n\ngit_clone removed the checkout",
			removed: true,
		},
		"cannot remove the checkout": {
			smudge: func(dest string) string {
				return "#!/bin/sh\nprintf '[filter \"y\"]\\n\\tsmudge = y\\n' >> '" +
					filepath.Join(dest, ".git", "config") + "'\nexit 1\n"
			},
			want: "\n\ngit_clone could not remove the checkout, so remove it with git_worktree_remove and force: " +
				ErrDeniedConfig.Error(),
		},
	}

	for name, tc := range tcs { //nolint:paralleltest // setGlobalConfig calls t.Setenv.
		t.Run(name, func(t *testing.T) {
			bare := initFilterRepo(t)
			h := &handler{allowFileURLs: true}
			input := CloneInput{URL: bare, Dest: filepath.Join(t.TempDir(), "cloned"), Checkout: "a"}

			smudge := writeHookIn(t, t.TempDir(), "smudge", tc.smudge(input.Dest))
			setGlobalConfig(t, configText("filter.x.smudge", smudge)+configText("filter.x.required", "true"))

			text := cloneFails(t, h, input)
			assert.Contains(t, text, "smudge filter x failed")
			assert.Contains(t, text, tc.want)

			checkout := filepath.Join(input.Dest, ".worktrees", "a")
			gitDir := filepath.Join(input.Dest, ".git", "worktrees", "a")

			if !tc.removed {
				assert.DirExists(t, checkout)
				assert.DirExists(t, gitDir)

				return
			}

			assert.NoDirExists(t, checkout)
			assert.NoDirExists(t, gitDir)

			setGlobalConfig(t, "")

			reply := cloneOK(t, h, input)
			assert.FileExists(t, filepath.Join(reply.path, "a.txt"))
		})
	}
}

// The removal of a checkout that git_clone could not fill must work
// after the call used its time budget, and whatever config the checkout
// holds.
func TestRemoveCheckout(t *testing.T) {
	t.Parallel()

	bare := initBareRepo(t)
	input := CloneInput{URL: bare, Dest: filepath.Join(t.TempDir(), "cloned"), Checkout: "a"}

	reply := cloneOK(t, &handler{allowFileURLs: true}, input)
	writeCheckoutConfig(t, input.Dest, "a", configText("filter.x.smudge", "false"))

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	h := &handler{allowFileURLs: true, timeout: time.Nanosecond}
	require.NoError(t, h.removeCheckout(ctx, input.Dest, reply.path))

	assert.NoDirExists(t, reply.path)
	assert.NoDirExists(t, filepath.Join(input.Dest, ".git", "worktrees", "a"))
}

func TestHandleOriginMismatch(t *testing.T) {
	t.Parallel()

	bare := initBareRepo(t)
	h := &handler{allowFileURLs: true}

	dest := filepath.Join(t.TempDir(), "cloned")

	// Clone the repo.
	result, _, err := h.handleClone(t.Context(), nil, CloneInput{
		URL:  bare,
		Dest: dest,
	})
	require.NoError(t, err)
	require.False(t, result.IsError)

	// Try to fetch with a different URL.
	result, _, err = h.handleClone(t.Context(), nil, CloneInput{
		URL:  "/tmp/different-repo",
		Dest: dest,
	})
	require.NoError(t, err)
	require.True(t, result.IsError)
	assert.Contains(t, resultText(t, result), "origin URL mismatch")
}

// A destination can hold a repository that has no origin remote, such
// as the repository that git init creates. Its git config can also
// define the origin remote without a URL. The error must name the
// destination and what the repository lacks, and git_clone must leave
// the destination in place.
func TestHandleCloneDestWithoutOrigin(t *testing.T) {
	t.Parallel()

	tcs := map[string]struct {
		setup func(t *testing.T, bare, dest string)
		err   error
	}{
		"repository of git init": {
			setup: func(t *testing.T, _, dest string) {
				t.Helper()

				initRepoAt(t, dest)
			},
			err: ErrNoOrigin,
		},
		"clone that lost its origin": {
			setup: func(t *testing.T, bare, dest string) {
				t.Helper()

				initCloneAt(t, bare, dest)
				runGitCmds(t, [][]string{{"git", "-C", dest, "remote", "remove", "origin"}})
			},
			err: ErrNoOrigin,
		},
		"repository with another remote": {
			setup: func(t *testing.T, bare, dest string) {
				t.Helper()

				initRepoAt(t, dest)
				appendGitConfig(t, dest, remoteConfig("upstream", bare))
			},
			err: ErrNoOrigin,
		},
		"origin with a push URL and no URL": {
			setup: func(t *testing.T, bare, dest string) {
				t.Helper()

				initRepoAt(t, dest)
				setConfig(t, dest, "remote.origin.pushurl", bare)
			},
			err: ErrNoOriginURL,
		},
		"origin with a fetch refspec and no URL": {
			setup: func(t *testing.T, _, dest string) {
				t.Helper()

				initRepoAt(t, dest)
				appendGitConfig(t, dest, fetchOnlyOrigin)
			},
			err: ErrNoOriginURL,
		},
		"clone that lost the URL of its origin": {
			setup: func(t *testing.T, bare, dest string) {
				t.Helper()

				initCloneAt(t, bare, dest)
				unsetOriginURL(t, dest, bare)
			},
			err: ErrNoOriginURL,
		},
	}

	for name, tc := range tcs {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			bare := initBareRepo(t)
			dest := filepath.Join(t.TempDir(), "cloned")

			tc.setup(t, bare, dest)

			result, _, err := (&handler{allowFileURLs: true}).handleClone(t.Context(), nil, CloneInput{
				URL:  bare,
				Dest: dest,
			})
			require.NoError(t, err)
			require.True(t, result.IsError)

			assert.Equal(t,
				tc.err.Error()+": "+dest+": choose another dest, or delete the directory and retry",
				resultText(t, result),
			)

			assert.DirExists(t, filepath.Join(dest, ".git"))

			asides, err := filepath.Glob(dest + ".corrupt-*")
			require.NoError(t, err)
			assert.Empty(t, asides)
		})
	}
}

// aliasPrefix is the URL prefix that the rewrite of [rewriteConfig]
// replaces.
const aliasPrefix = "https://example.invalid/"

// aliasURL returns the URL under aliasPrefix that git rewrites to bare
// when the git config holds the rewrite of [rewriteConfig].
func aliasURL(bare string) string {
	return aliasPrefix + filepath.Base(bare)
}

// rewriteConfig returns git config text with a url.<base>.insteadOf
// rewrite. The rewrite replaces aliasPrefix in a URL with the
// directory that holds bare.
func rewriteConfig(bare string) string {
	return "[url \"" + filepath.Dir(bare) + "/\"]\n\tinsteadOf = " + aliasPrefix + "\n"
}

// addRewrite adds the rewrite of [rewriteConfig] to the git config of
// the repository at dest.
func addRewrite(t *testing.T, bare, dest string) {
	t.Helper()

	appendGitConfig(t, dest, rewriteConfig(bare))
}

// aliasOrigin adds the rewrite of [rewriteConfig] to the git config of
// the repository at dest, a clone of [initWorkClone] of bare. It also
// stores the URL of [aliasURL] as the URL of origin. git clone stores
// that URL when the caller clones the alias.
func aliasOrigin(t *testing.T, bare, dest string) {
	t.Helper()

	addRewrite(t, bare, dest)
	setOriginURL(t, dest, bare, aliasURL(bare))
}

// setGlobalRewrite points the global git config at a file that holds
// the rewrite of [rewriteConfig]. It sets an environment variable, so
// the test must not run in parallel.
func setGlobalRewrite(t *testing.T, bare string) {
	t.Helper()

	setGlobalConfig(t, rewriteConfig(bare))
}

// setGlobalConfig points the global git config at a file that holds
// text. It sets an environment variable, so the test must not run in
// parallel.
func setGlobalConfig(t *testing.T, text string) {
	t.Helper()

	global := filepath.Join(t.TempDir(), "gitconfig")

	require.NoError(t, os.WriteFile(global, []byte(text), 0o644))
	t.Setenv("GIT_CONFIG_GLOBAL", global)
}

func TestCheckOrigin(t *testing.T) {
	t.Parallel()

	tcs := map[string]struct {
		setup func(t *testing.T, bare, dest string)
		url   func(bare string) string
		err   error
	}{
		"origin has the URL": {
			url: func(bare string) string { return bare },
		},
		"URL without the .git suffix": {
			url: func(bare string) string { return strings.TrimSuffix(bare, ".git") },
		},
		"origin has another URL": {
			url: func(bare string) string { return bare + "-other" },
			err: ErrOriginMismatch,
		},
		// git clone stores the url input in origin, so a second
		// git_clone call finds the alias in both places.
		"alias in the URL and in the origin": {
			setup: aliasOrigin,
			url:   aliasURL,
		},
		"alias in the URL": {
			setup: addRewrite,
			url:   aliasURL,
		},
		"alias in the origin": {
			setup: aliasOrigin,
			url:   func(bare string) string { return bare },
		},
		"alias of another URL": {
			setup: aliasOrigin,
			url:   func(bare string) string { return aliasURL(bare + "-other") },
			err:   ErrOriginMismatch,
		},
		"no origin": {
			setup: func(t *testing.T, _, dest string) {
				t.Helper()

				runGitCmds(t, [][]string{{"git", "-C", dest, "remote", "remove", "origin"}})
			},
			url: func(bare string) string { return bare },
			err: ErrNoOrigin,
		},
	}

	for name, tc := range tcs {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			bare := initBareRepo(t)
			dest := initWorkClone(t, bare)

			if tc.setup != nil {
				tc.setup(t, bare, dest)
			}

			// git reads a local path as the URL of origin in each
			// case, and checkOrigin compares that URL only when
			// checkURL accepts it.
			err := (&handler{allowFileURLs: true}).checkOrigin(t.Context(), tc.url(bare), dest)
			if tc.err != nil {
				require.ErrorIs(t, err, tc.err)

				return
			}

			require.NoError(t, err)
		})
	}
}

// mirrorRewrite is git config text with a url.<base>.insteadOf
// rewrite whose base starts with the prefix that the rewrite replaces.
// A URL that starts with the base also starts with that prefix, so git
// applies the rewrite to the output of the rewrite.
const mirrorRewrite = "[url \"" + aliasPrefix + "mirror/\"]\n\tinsteadOf = " + aliasPrefix + "\n"

// chainRewrite is git config text with two url.<base>.insteadOf
// rewrites. The second rewrite replaces the base of the first rewrite.
// git applies one rewrite to a URL. It therefore applies the second
// rewrite to the output of the first rewrite only when a caller passes
// that output as a URL.
const chainRewrite = "[url \"https://first.invalid/\"]\n\tinsteadOf = " + aliasPrefix + "\n" +
	"[url \"https://second.invalid/\"]\n\tinsteadOf = https://first.invalid/\n"

// remoteNamed returns git config text that stores url as a URL of the
// remote name. When name is itself a URL, git reads a url input that
// holds name as the name of that remote, and not as a URL.
func remoteNamed(name, url string) string {
	return "[remote \"" + name + "\"]\n\turl = " + url + "\n"
}

// suffixRewrite is git config text with a url.<base>.insteadOf
// rewrite that matches https://example.invalid/a only together with
// its ".git" suffix.
const suffixRewrite = "[url \"" + aliasPrefix + "mirror/a.git\"]\n\tinsteadOf = " + aliasPrefix + "a.git\n"

// The mismatch error names for origin the URL that the git config
// stores, before the rewrites, and it names the url input. It names
// each URL without a trailing ".git" suffix, unless the URL without
// the suffix does not match the checkout or equals the other URL. A
// call that passes the first URL as the url input must match the
// checkout. The URL that git reads for origin does not always match,
// because git applies the rewrites to that URL again.
func TestCheckOriginMismatchNamesStoredURL(t *testing.T) {
	t.Parallel()

	tcs := map[string]struct {
		config string
		origin string
		url    string
		got    string
		want   string
	}{
		"no rewrite": {
			origin: aliasPrefix + "a.git",
			url:    aliasPrefix + "b.git",
			got:    "https://example.invalid/a",
			want:   "https://example.invalid/b",
		},
		"rewrite changes the origin and the url input": {
			config: mirrorRewrite,
			origin: aliasPrefix + "a.git",
			url:    aliasPrefix + "b.git",
			got:    "https://example.invalid/a",
			want:   "https://example.invalid/b",
		},
		"url input is the URL that git reads for origin": {
			config: mirrorRewrite,
			origin: aliasPrefix + "a.git",
			url:    aliasPrefix + "mirror/a",
			got:    "https://example.invalid/a",
			want:   "https://example.invalid/mirror/a",
		},
		"second rewrite changes the URL that git reads for origin": {
			config: chainRewrite,
			origin: aliasPrefix + "a.git",
			url:    "https://first.invalid/a",
			got:    "https://example.invalid/a",
			want:   "https://first.invalid/a",
		},
		// git fetches from the first URL of a remote.
		"origin has two URLs": {
			config: remoteNamed("origin", aliasPrefix+"c.git"),
			origin: aliasPrefix + "a.git",
			url:    aliasPrefix + "b.git",
			got:    "https://example.invalid/a",
			want:   "https://example.invalid/b",
		},
		// An empty value of remote.<name>.url clears the URLs that the
		// git config stores before it, in git 2.46 and later.
		"empty value clears the first URL of origin": {
			config: remoteNamed("origin", "") + remoteNamed("origin", aliasPrefix+"c.git"),
			origin: aliasPrefix + "a.git",
			url:    aliasPrefix + "b.git",
			got:    "https://example.invalid/c",
			want:   "https://example.invalid/b",
		},
		// The rewrite points one repository at a fork. It does not
		// match the stored URL without its ".git" suffix.
		"rewrite matches the stored URL with its .git suffix": {
			config: "[url \"" + aliasPrefix + "me/fork.git\"]\n\tinsteadOf = " + aliasPrefix + "org/repo.git\n",
			origin: aliasPrefix + "org/repo.git",
			url:    aliasPrefix + "org/other",
			got:    "https://example.invalid/org/repo.git",
			want:   "https://example.invalid/org/other",
		},
		"stored URL and url input differ only in the .git suffix": {
			config: suffixRewrite,
			origin: aliasPrefix + "a.git",
			url:    aliasPrefix + "a",
			got:    "https://example.invalid/a.git",
			want:   "https://example.invalid/a",
		},
		"url input differs from the stored URL only in the .git suffix": {
			config: suffixRewrite,
			origin: aliasPrefix + "a",
			url:    aliasPrefix + "a.git",
			got:    "https://example.invalid/a",
			want:   "https://example.invalid/a.git",
		},
	}

	for name, tc := range tcs {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			dest := initOriginRepo(t, tc.origin, tc.config)
			h := &handler{}

			err := h.checkOrigin(t.Context(), tc.url, dest)
			require.ErrorIs(t, err, ErrOriginMismatch)
			require.EqualError(t, err, "origin URL mismatch: got "+tc.got+", want "+tc.want)

			require.NoError(t, h.checkOrigin(t.Context(), tc.got, dest))
		})
	}
}

// sshRewrite is git config text with a url.<base>.insteadOf rewrite
// that turns each https URL under aliasPrefix into an ssh URL.
const sshRewrite = "[url \"ssh://git@example.invalid/\"]\n\tinsteadOf = " + aliasPrefix + "\n"

// shorthandChain is git config text with two url.<base>.insteadOf
// rewrites. The first rewrite expands the alias gh:org/repo to an
// https URL under aliasPrefix, and git reads that URL for an origin
// that stores the alias. The second rewrite changes that https URL to
// an ssh URL when a caller passes it as the url input. git_clone
// refuses the alias as the url input.
const shorthandChain = shorthandRewrite + sshRewrite

// The git config does not always store for origin a URL that matches
// the checkout as the url input. The mismatch error then names another
// url input that matches. A call that passes the first URL of the
// error as the url input must match the checkout.
func TestCheckOriginMismatchNamesMatchingInput(t *testing.T) {
	t.Parallel()

	tcs := map[string]struct {
		files  map[string]string
		config string
		origin string
		url    string
		got    string
		want   string
	}{
		// git reads the url input "https://example.invalid/a.git" as
		// the remote of that name, so that input does not match the
		// checkout.
		"git config defines a remote whose name is the stored URL": {
			config: remoteNamed(aliasPrefix+"a.git", aliasPrefix+"c.git"),
			origin: aliasPrefix + "a.git",
			url:    aliasPrefix + "b.git",
			got:    "https://example.invalid/a",
			want:   "https://example.invalid/b",
		},
		"rewrite adds a credential to each URL": {
			config: credentialRewrite + remoteNamed(aliasPrefix+"a.git", aliasPrefix+"c.git"),
			origin: aliasPrefix + "a.git",
			url:    aliasPrefix + "b.git",
			got:    "https://example.invalid/a",
			want:   "https://example.invalid/b",
		},
		// git reads the url input "https://example.invalid/org/a" as
		// the remote of that name.
		"URL that git reads for origin matches only with its .git suffix": {
			config: shorthandRewrite + remoteNamed(aliasPrefix+"org/a", aliasPrefix+"c.git"),
			origin: "gh:org/a.git",
			url:    aliasPrefix + "b.git",
			got:    "https://example.invalid/org/a.git",
			want:   "https://example.invalid/b",
		},
		// The rewrites change the URL that git reads for origin, and
		// they change another URL to it.
		"third rewrite changes another URL to the URL of origin": {
			config: shorthandChain + "[url \"" + aliasPrefix + "\"]\n\tinsteadOf = https://other.invalid/\n",
			origin: "gh:org/a.git",
			url:    aliasPrefix + "org/a",
			got:    "https://other.invalid/org/a",
			want:   "https://example.invalid/org/a",
		},
		"rewrite changes another URL to the URL of origin with its .git suffix": {
			config: shorthandChain +
				"[url \"" + aliasPrefix + "org/a.git\"]\n\tinsteadOf = https://other.invalid/a\n",
			origin: "gh:org/a.git",
			url:    aliasPrefix + "org/a",
			got:    "https://other.invalid/a",
			want:   "https://example.invalid/org/a",
		},
		// git reads the url input "https://name.invalid/x" as the
		// remote of that name, and that remote has the URL of origin.
		"git config defines another remote with the URL of origin": {
			config: shorthandChain + remoteNamed("https://name.invalid/x", "gh:org/a.git"),
			origin: "gh:org/a.git",
			url:    aliasPrefix + "org/a",
			got:    "https://name.invalid/x",
			want:   "https://example.invalid/org/a",
		},
		"file under .git/remotes defines another remote with the URL of origin": {
			files:  map[string]string{"remotes/git@name.invalid:x": "URL: gh:org/a.git\n"},
			config: shorthandChain,
			origin: "gh:org/a.git",
			url:    aliasPrefix + "org/a",
			got:    "git@name.invalid:x",
			want:   "https://example.invalid/org/a",
		},
	}

	for name, tc := range tcs {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			dest := initOriginRepo(t, tc.origin, tc.config)
			writeGitDirFiles(t, dest, tc.files)

			h := &handler{}

			err := h.checkOrigin(t.Context(), tc.url, dest)
			require.ErrorIs(t, err, ErrOriginMismatch)
			require.EqualError(t, err, "origin URL mismatch: got "+tc.got+", want "+tc.want)

			require.NoError(t, h.checkURL(tc.got))
			require.NoError(t, h.checkOrigin(t.Context(), tc.got, dest))
		})
	}
}

// writeGitDirFiles writes each file of files under the git directory
// of the repository at repo. A key of files is the path of a file
// under that directory, and its value is the content of the file.
func writeGitDirFiles(t *testing.T, repo string, files map[string]string) {
	t.Helper()

	for name, content := range files {
		path := filepath.Join(repo, ".git", name)

		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
		require.NoError(t, os.WriteFile(path, []byte(content), 0o644))
	}
}

// The origin remote can match no url input that git_clone accepts. In
// each case, git_clone refuses the alias that the git config stores
// for origin. git also reads another URL for the URL of origin when a
// caller passes that URL as the url input. The error must say that no
// url input matches, whatever the url input holds, and it must not
// name a URL.
func TestCheckOriginUnmatched(t *testing.T) {
	t.Parallel()

	tcs := map[string]struct {
		files  map[string]string
		config string
		origin string
		urls   []string
	}{
		"second rewrite changes the URL that git reads for origin": {
			config: shorthandChain,
			origin: "gh:org/a.git",
			urls: []string{
				aliasPrefix + "org/a",
				aliasPrefix + "org/a.git",
				"ssh://git@example.invalid/org/a",
				aliasPrefix + "b.git",
			},
		},
		"rewrite changes its own output": {
			config: shorthandRewrite + mirrorRewrite,
			origin: "gh:org/a.git",
			urls: []string{
				aliasPrefix + "org/a",
				aliasPrefix + "mirror/org/a",
				aliasPrefix + "b.git",
			},
		},
		// git reads each url input that holds the URL of origin as the
		// remote of that name.
		"git config defines a remote for each form of the URL of origin": {
			config: shorthandRewrite +
				remoteNamed(aliasPrefix+"org/a", aliasPrefix+"c.git") +
				remoteNamed(aliasPrefix+"org/a.git", aliasPrefix+"c.git"),
			origin: "gh:org/a.git",
			urls: []string{
				aliasPrefix + "org/a",
				aliasPrefix + "org/a.git",
				aliasPrefix + "b.git",
			},
		},
		// git reads the URL of the file for the url input
		// "git@name.invalid:x", and that URL is not the URL of origin.
		"file under .git/remotes defines a remote with another URL": {
			files:  map[string]string{"remotes/git@name.invalid:x": "URL: gh:org/c.git\n"},
			config: shorthandChain,
			origin: "gh:org/a.git",
			urls:   []string{aliasPrefix + "org/a", "git@name.invalid:x"},
		},
	}

	for name, tc := range tcs {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			dest := initOriginRepo(t, tc.origin, tc.config)
			writeGitDirFiles(t, dest, tc.files)

			for _, url := range tc.urls {
				err := (&handler{}).checkOrigin(t.Context(), url, dest)
				require.ErrorIs(t, err, ErrUnmatchedOrigin)
				require.NotErrorIs(t, err, ErrOriginMismatch)
				assert.EqualError(t, err,
					"dest holds a repository whose origin remote matches no url input that git_clone accepts: "+dest+
						": choose another dest, or delete the directory and retry",
				)
			}
		})
	}
}

// A caller cannot make git_clone fetch into a destination whose origin
// remote matches no url input. git_clone must return the same error
// for each url input that it accepts, and it must leave the
// destination in place. It refuses the alias that the git config
// stores for origin before it reads the destination.
func TestHandleCloneUnmatchedOrigin(t *testing.T) {
	t.Parallel()

	dest := initOriginRepo(t, "gh:org/repo.git", shorthandChain)
	h := &handler{}

	unmatched := "dest holds a repository whose origin remote matches no url input that git_clone accepts: " + dest +
		": choose another dest, or delete the directory and retry"

	for _, tc := range []struct {
		url  string
		want string
	}{
		{url: aliasPrefix + "org/repo", want: unmatched},
		{url: aliasPrefix + "org/repo.git", want: unmatched},
		{url: "ssh://git@example.invalid/org/repo", want: unmatched},
		{url: "gh:org/repo.git", want: "url scheme not allowed: gh:org/repo.git"},
	} {
		result, _, err := h.handleClone(t.Context(), nil, CloneInput{URL: tc.url, Dest: dest})
		require.NoError(t, err)
		require.True(t, result.IsError)
		assert.Equal(t, tc.want, resultText(t, result))
	}

	assert.DirExists(t, filepath.Join(dest, ".git"))

	asides, err := filepath.Glob(dest + ".corrupt-*")
	require.NoError(t, err)
	assert.Empty(t, asides)
}

func TestRewriteSources(t *testing.T) {
	t.Parallel()

	tcs := map[string]struct {
		config  string
		targets []string
		want    []string
	}{
		"git config without a rewrite": {
			targets: []string{aliasPrefix + "a", aliasPrefix + "a.git"},
		},
		"base starts each target": {
			config:  shorthandRewrite,
			targets: []string{aliasPrefix + "a", aliasPrefix + "a.git"},
			want:    []string{"gh:a", "gh:a.git"},
		},
		"base starts only the target with the .git suffix": {
			config:  suffixRewrite,
			targets: []string{aliasPrefix + "mirror/a", aliasPrefix + "mirror/a.git"},
			want:    []string{aliasPrefix + "a.git"},
		},
		"base starts no target": {
			config:  sshRewrite,
			targets: []string{aliasPrefix + "a", aliasPrefix + "a.git"},
		},
		"base has two insteadOf values": {
			config:  shorthandRewrite + "[url \"" + aliasPrefix + "\"]\n\tinsteadOf = https://other.invalid/\n",
			targets: []string{aliasPrefix + "a"},
			want:    []string{"gh:a", "https://other.invalid/a"},
		},
		"base and insteadOf value hold a space": {
			config:  "[url \"" + aliasPrefix + "my org/\"]\n\tinsteadOf = \"my alias:\"\n",
			targets: []string{aliasPrefix + "my org/a"},
			want:    []string{"my alias:a"},
		},
	}

	for name, tc := range tcs {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			dest := initConfigRepo(t, tc.config)

			got, err := rewriteSources(t.Context(), dest, tc.targets)
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}
}

// The git config can define a remote with a URL, and so can a file
// under .git/remotes or .git/branches. remoteNames must return the name
// of each of these remotes, exactly as the config or the file spells
// it. It also returns a name that defines no URL, and the caller reads
// each name with rewriteURL.
func TestRemoteNames(t *testing.T) {
	t.Parallel()

	tcs := map[string]struct {
		files  map[string]string
		config string
		want   []string
	}{
		"repository without a remote": {},
		"remotes of the git config": {
			config: remoteNamed("origin", aliasPrefix+"a.git") +
				remoteNamed("https://name.invalid/x", aliasPrefix+"b.git"),
			want: []string{"origin", "https://name.invalid/x"},
		},
		"remote with two URLs": {
			config: remoteNamed("origin", aliasPrefix+"a.git") + remoteNamed("origin", aliasPrefix+"b.git"),
			want:   []string{"origin"},
		},
		"remote without a URL": {
			config: pushOnlyOrigin,
		},
		// From git 2.46, an empty value clears the URLs that the config
		// stores for the remote before it.
		"remote whose URLs an empty value clears": {
			config: remoteNamed("x", aliasPrefix+"a.git") + "[remote \"x\"]\n\turl =\n",
			want:   []string{"x"},
		},
		"name ends with a space": {
			config: remoteNamed("git@name.invalid:x ", aliasPrefix+"a.git"),
			want:   []string{"git@name.invalid:x "},
		},
		"files under .git/remotes and .git/branches": {
			files: map[string]string{
				"remotes/git@name.invalid:x": "URL: " + aliasPrefix + "b.git\n",
				"branches/mirror":            aliasPrefix + "c.git\n",
			},
			config: remoteNamed("origin", aliasPrefix+"a.git"),
			want:   []string{"origin", "git@name.invalid:x", "mirror"},
		},
		"file without a URL": {
			files: map[string]string{"remotes/nourl": "Push: refs/heads/main\n"},
			want:  []string{"nourl"},
		},
		// git reads no file under a path that names a file.
		".git/remotes is a file": {
			files:  map[string]string{"remotes": "URL: " + aliasPrefix + "b.git\n"},
			config: remoteNamed("origin", aliasPrefix+"a.git"),
			want:   []string{"origin"},
		},
	}

	for name, tc := range tcs {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			dest := initConfigRepo(t, tc.config)

			// The template directory of git can hold these directories.
			for _, dir := range []string{"remotes", "branches"} {
				require.NoError(t, os.RemoveAll(filepath.Join(dest, ".git", dir)))
			}

			writeGitDirFiles(t, dest, tc.files)

			got, err := remoteNames(t.Context(), dest)
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}
}

// A rewrite with an empty insteadOf value changes the empty url input
// to its base. handleClone refuses an empty url input, so
// matchingInput must not return it.
func TestMatchingInputSkipsEmptyURL(t *testing.T) {
	t.Parallel()

	const base = aliasPrefix + "org/a"

	dest := initConfigRepo(t, "[url \""+base+"\"]\n\tinsteadOf = \"\"\n")

	// With allowFileURLs, checkURL accepts every candidate. The rewrite
	// puts its base before each candidate, so it changes the empty
	// candidate and the candidate ".git" to the URL of origin.
	got, err := (&handler{allowFileURLs: true}).matchingInput(t.Context(), dest, base)
	require.NoError(t, err)
	assert.Equal(t, ".git", got)
}

// initConfigRepo creates a repository as git init creates it, adds
// config to its git config, and returns its path.
func initConfigRepo(t *testing.T, config string) string {
	t.Helper()

	dest := filepath.Join(t.TempDir(), "cloned")

	initRepoAt(t, dest)
	appendGitConfig(t, dest, config)

	return dest
}

// pushOnlyOrigin is git config text that defines the origin remote
// with a push URL and without a URL.
const pushOnlyOrigin = "[remote \"origin\"]\n\tpushurl = " + aliasPrefix + "p.git\n"

// The git config can define the origin remote without a URL. git then
// uses the name of the remote as its URL, and git remote get-url
// prints origin. The error must say that the remote has no URL
// whatever the url input holds, and it must not name origin as a URL.
func TestCheckOriginWithoutURL(t *testing.T) {
	t.Parallel()

	tcs := map[string]struct {
		h      *handler
		config string
		url    string
	}{
		"git config sets only a push URL": {
			h:      &handler{},
			config: pushOnlyOrigin,
			url:    aliasPrefix + "b.git",
		},
		"git config sets only a fetch refspec": {
			h:      &handler{},
			config: "[remote \"origin\"]\n\tfetch = +refs/heads/*:refs/remotes/origin/*\n",
			url:    aliasPrefix + "b.git",
		},
		// An empty value of remote.<name>.url clears the URLs that the
		// git config stores before it, in git 2.46 and later.
		"empty value clears the URL of origin": {
			h:      &handler{},
			config: remoteNamed("origin", aliasPrefix+"a.git") + remoteNamed("origin", ""),
			url:    aliasPrefix + "a.git",
		},
		// git reads the url input "origin" as the name of the remote,
		// so the two URLs that checkOrigin compares are equal.
		"url input is the name of the remote": {
			h:      &handler{allowFileURLs: true},
			config: pushOnlyOrigin,
			url:    "origin",
		},
	}

	for name, tc := range tcs {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			dest := initConfigRepo(t, tc.config)

			err := tc.h.checkOrigin(t.Context(), tc.url, dest)
			require.ErrorIs(t, err, ErrNoOriginURL)
			assert.EqualError(t, err,
				"dest holds a repository whose origin remote has no URL: "+dest+
					": choose another dest, or delete the directory and retry",
			)
		})
	}
}

// The git config can store the word origin as the URL of the origin
// remote. git reads the same URL for that remote as for an origin
// remote without a URL. The remote has a URL, so checkOrigin must
// compare that URL with the url input.
func TestCheckOriginStoredRemoteName(t *testing.T) {
	t.Parallel()

	dest := initOriginRepo(t, "origin", "")
	h := &handler{allowFileURLs: true}

	err := h.checkOrigin(t.Context(), aliasPrefix+"b.git", dest)
	require.ErrorIs(t, err, ErrOriginMismatch)
	require.EqualError(t, err, "origin URL mismatch: got origin, want https://example.invalid/b")

	require.NoError(t, h.checkOrigin(t.Context(), "origin", dest))
}

// git applies the rewrites of the git config to the name that it uses
// as the URL of a remote without a URL. When a rewrite changes the
// name, git reads another URL for origin than the name. checkOrigin
// must compare that URL with the url input, as it compares every other
// URL of origin.
func TestCheckOriginRewrittenRemoteName(t *testing.T) {
	t.Parallel()

	dest := initConfigRepo(t, pushOnlyOrigin+"[url \""+aliasPrefix+"\"]\n\tinsteadOf = ori\n")
	h := &handler{}

	err := h.checkOrigin(t.Context(), aliasPrefix+"b.git", dest)
	require.ErrorIs(t, err, ErrOriginMismatch)
	require.EqualError(t, err, "origin URL mismatch: got https://example.invalid/gin, want https://example.invalid/b")

	require.NoError(t, h.checkOrigin(t.Context(), aliasPrefix+"gin", dest))
}

// The git config of a repository can lack remote.origin.url, such as
// when a file under .git/remotes defines origin. storedOrigin then
// returns no URL.
func TestStoredOriginWithoutConfigURL(t *testing.T) {
	t.Parallel()

	dest := initConfigRepo(t, "")

	stored, err := (&handler{}).storedOrigin(t.Context(), dest, aliasPrefix+"a.git")
	require.NoError(t, err)
	assert.Empty(t, stored)
}

// credentialPrefix is aliasPrefix with a user and a password.
const credentialPrefix = "https://user:s3cret@example.invalid/"

// credentialRewrite is git config text with a url.<base>.insteadOf
// rewrite. The rewrite adds the user and the password of
// credentialPrefix to each URL under aliasPrefix.
const credentialRewrite = "[url \"" + credentialPrefix + "\"]\n\tinsteadOf = " + aliasPrefix + "\n"

// initOriginRepo creates a repository whose origin remote has the URL
// origin, and returns its path. It adds config to the git config of
// the repository.
func initOriginRepo(t *testing.T, origin, config string) string {
	t.Helper()

	return initConfigRepo(t, remoteConfig("origin", origin)+config)
}

// The tool result holds the mismatch error, so the error must name
// each URL without the credential that the URL embeds.
func TestCheckOriginMismatchOmitsCredential(t *testing.T) {
	t.Parallel()

	const differ = ": the URLs differ only in a user or a password that this message leaves out"

	tcs := map[string]struct {
		config string
		origin string
		url    string
		want   string
	}{
		"rewrite adds a credential to the origin": {
			config: credentialRewrite,
			origin: aliasPrefix + "a.git",
			url:    aliasPrefix + "b.git",
			want:   "origin URL mismatch: got https://example.invalid/a, want https://example.invalid/b",
		},
		"origin stores a credential": {
			origin: credentialPrefix + "a.git",
			url:    aliasPrefix + "b.git",
			want:   "origin URL mismatch: got https://example.invalid/a, want https://example.invalid/b",
		},
		"url input holds a credential": {
			origin: aliasPrefix + "a.git",
			url:    credentialPrefix + "b.git",
			want:   "origin URL mismatch: got https://example.invalid/a, want https://example.invalid/b",
		},
		"origin stores a credential that the url input lacks": {
			origin: credentialPrefix + "a.git",
			url:    aliasPrefix + "a.git",
			want:   "origin URL mismatch: got https://example.invalid/a, want https://example.invalid/a" + differ,
		},
		"rewrite adds another credential than the one of the url input": {
			config: credentialRewrite,
			origin: aliasPrefix + "a.git",
			url:    "https://other@example.invalid/a.git",
			want:   "origin URL mismatch: got https://example.invalid/a, want https://example.invalid/a" + differ,
		},
		"ssh URLs differ only in the password": {
			origin: "ssh://git:s3cret@example.invalid/a.git",
			url:    "ssh://git@example.invalid/a.git",
			want:   "origin URL mismatch: got ssh://git@example.invalid/a, want ssh://git@example.invalid/a" + differ,
		},
		// The user of an ssh URL is a login name, and the caller needs
		// it to see how the two URLs differ.
		"ssh URLs differ only in the user": {
			origin: "ssh://git@example.invalid/a.git",
			url:    "ssh://other@example.invalid/a.git",
			want:   "origin URL mismatch: got ssh://git@example.invalid/a, want ssh://other@example.invalid/a",
		},
		"SCP-style URLs": {
			origin: "git@example.invalid:org/a.git",
			url:    "git@example.invalid:org/b.git",
			want:   "origin URL mismatch: got git@example.invalid:org/a, want git@example.invalid:org/b",
		},
		// git reads the url input that holds the stored URL as the
		// remote of that name. The error therefore names the URL that
		// git reads for origin, which holds the credential.
		"URL that git reads for origin holds a credential that the url input lacks": {
			config: remoteNamed(credentialPrefix+"a.git", aliasPrefix+"c.git"),
			origin: credentialPrefix + "a.git",
			url:    aliasPrefix + "a.git",
			want:   "origin URL mismatch: got https://example.invalid/a, want https://example.invalid/a" + differ,
		},
	}

	for name, tc := range tcs {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			dest := initOriginRepo(t, tc.origin, tc.config)

			err := (&handler{}).checkOrigin(t.Context(), tc.url, dest)
			require.ErrorIs(t, err, ErrOriginMismatch)
			assert.EqualError(t, err, tc.want)
		})
	}
}

// The global git config can hold a rewrite whose base embeds a
// credential. git applies the rewrite to the URL of origin, and the
// result of git_clone must not hold that credential.
func TestHandleCloneMismatchOmitsCredential(t *testing.T) { //nolint:paralleltest // t.Setenv
	setGlobalConfig(t, credentialRewrite)

	dest := initOriginRepo(t, aliasPrefix+"a.git", "")

	result, _, err := (&handler{}).handleClone(t.Context(), nil, CloneInput{
		URL:  aliasPrefix + "b.git",
		Dest: dest,
	})
	require.NoError(t, err)
	require.True(t, result.IsError)
	assert.Equal(t,
		"origin URL mismatch: got https://example.invalid/a, want https://example.invalid/b",
		resultText(t, result),
	)
}

// git applies a rewrite of the git config to a URL that already holds
// the output of the rewrite. A caller that passes the URL that git
// reads for origin therefore does not match the checkout. The result
// of git_clone must name the URL that matches, and it must name two
// URLs that differ.
func TestHandleCloneMismatchNamesStoredURL(t *testing.T) {
	t.Parallel()

	dest := initOriginRepo(t, aliasPrefix+"a.git", mirrorRewrite)
	h := &handler{}

	for _, tc := range []struct {
		url  string
		want string
	}{
		{
			url:  aliasPrefix + "b.git",
			want: "origin URL mismatch: got https://example.invalid/a, want https://example.invalid/b",
		},
		{
			url:  aliasPrefix + "mirror/a",
			want: "origin URL mismatch: got https://example.invalid/a, want https://example.invalid/mirror/a",
		},
	} {
		result, _, err := h.handleClone(t.Context(), nil, CloneInput{URL: tc.url, Dest: dest})
		require.NoError(t, err)
		require.True(t, result.IsError)
		assert.Equal(t, tc.want, resultText(t, result))
	}
}

// shorthandRewrite is git config text with a url.<base>.insteadOf
// rewrite that expands the alias gh:org/repo to an https URL under
// aliasPrefix.
const shorthandRewrite = "[url \"" + aliasPrefix + "\"]\n\tinsteadOf = gh:\n"

// httpRewrite is git config text with a url.<base>.insteadOf rewrite
// that turns each http URL of example.invalid into an https URL.
const httpRewrite = "[url \"" + aliasPrefix + "\"]\n\tinsteadOf = http://example.invalid/\n"

// The git config can store for origin a URL that git_clone refuses as
// a url input, such as an alias that a rewrite expands. The mismatch
// error must not name that URL. A call that passes the URL that the
// error names for origin must pass the checks that git_clone runs on
// the url input before it fetches.
func TestHandleCloneMismatchSkipsRefusedStoredURL(t *testing.T) {
	t.Parallel()

	tcs := map[string]struct {
		h      *handler
		config string
		origin string
		url    string
		got    string
		want   string
	}{
		"alias that a rewrite expands": {
			h:      &handler{},
			config: shorthandRewrite,
			origin: "gh:org/repo.git",
			url:    aliasPrefix + "other.git",
			got:    "https://example.invalid/org/repo",
			want:   "https://example.invalid/other",
		},
		"http URL that a rewrite turns into an https URL": {
			h:      &handler{},
			config: httpRewrite,
			origin: "http://example.invalid/a.git",
			url:    aliasPrefix + "b.git",
			got:    "https://example.invalid/a",
			want:   "https://example.invalid/b",
		},
		"local path that a rewrite turns into an https URL": {
			h:      &handler{},
			config: "[url \"" + aliasPrefix + "\"]\n\tinsteadOf = /srv/\n",
			origin: "/srv/a.git",
			url:    aliasPrefix + "b.git",
			got:    "https://example.invalid/a",
			want:   "https://example.invalid/b",
		},
		// git reads origin from the first value of remote.origin.url.
		// The second value gives the same URL after the rewrites.
		"origin also stores a URL that git_clone accepts": {
			h:      &handler{},
			config: shorthandRewrite + remoteNamed("origin", aliasPrefix+"org/repo.git"),
			origin: "gh:org/repo.git",
			url:    aliasPrefix + "other.git",
			got:    "https://example.invalid/org/repo",
			want:   "https://example.invalid/other",
		},
		"server accepts http URLs": {
			h:      &handler{allowInsecure: true},
			config: httpRewrite,
			origin: "http://example.invalid/a.git",
			url:    aliasPrefix + "b.git",
			got:    "http://example.invalid/a",
			want:   "https://example.invalid/b",
		},
	}

	for name, tc := range tcs {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			dest := initOriginRepo(t, tc.origin, tc.config)

			result, _, err := tc.h.handleClone(t.Context(), nil, CloneInput{URL: tc.url, Dest: dest})
			require.NoError(t, err)
			require.True(t, result.IsError)
			require.Equal(t,
				"origin URL mismatch: got "+tc.got+", want "+tc.want,
				resultText(t, result),
			)

			// handleClone runs these checks on the url input before it
			// fetches. The test runs them without handleClone, because
			// the fetch contacts the remote.
			require.NoError(t, tc.h.checkURL(tc.got))
			require.NoError(t, tc.h.checkOrigin(t.Context(), tc.got, dest))
		})
	}
}

// insecureRewrite is git config text with a url.<base>.insteadOf
// rewrite that turns each https URL under aliasPrefix into an http
// URL.
const insecureRewrite = "[url \"http://example.invalid/\"]\n\tinsteadOf = " + aliasPrefix + "\n"

// A destination can hold a repository whose origin remote has a URL
// that git_clone refuses as the url input. git_clone does not fetch
// from such a URL, also when a rewrite changes the url input to that
// URL. The error must therefore say that git_clone refuses the URL of
// origin, whatever the url input holds. It must not name the URL, and
// git_clone must leave the destination in place.
func TestHandleCloneDeniedOriginURL(t *testing.T) {
	t.Parallel()

	tcs := map[string]struct {
		h      *handler
		config string
		origin string
		url    string
	}{
		"http URL": {
			h:      &handler{},
			origin: "http://example.invalid/a.git",
			url:    aliasPrefix + "b.git",
		},
		"http URL that differs from the url input only in the scheme": {
			h:      &handler{},
			origin: "http://example.invalid/a.git",
			url:    aliasPrefix + "a.git",
		},
		"http URL with a credential": {
			h:      &handler{},
			origin: "http://user:s3cret@example.invalid/a.git",
			url:    aliasPrefix + "b.git",
		},
		"git URL": {
			h:      &handler{},
			origin: "git://example.invalid/a.git",
			url:    aliasPrefix + "b.git",
		},
		"local path": {
			h:      &handler{},
			origin: "/srv/a.git",
			url:    aliasPrefix + "b.git",
		},
		"file URL": {
			h:      &handler{},
			origin: "file:///srv/a.git",
			url:    aliasPrefix + "b.git",
		},
		"local path when the server accepts http URLs": {
			h:      &handler{allowInsecure: true},
			origin: "/srv/a.git",
			url:    aliasPrefix + "b.git",
		},
		// checkURL refuses the alias, and no rewrite expands it.
		"alias that no rewrite expands": {
			h:      &handler{},
			origin: "gh:org/repo.git",
			url:    aliasPrefix + "org/repo.git",
		},
		// The two URLs that checkOrigin compares are equal after the
		// rewrite. git_clone refuses to fetch from an http URL, so the
		// url input does not make it fetch into the destination.
		"rewrite turns the url input into the http URL of origin": {
			h:      &handler{},
			config: insecureRewrite,
			origin: "http://example.invalid/a.git",
			url:    aliasPrefix + "a.git",
		},
		"rewrite turns the url input into another http URL": {
			h:      &handler{},
			config: insecureRewrite,
			origin: "http://example.invalid/a.git",
			url:    aliasPrefix + "b.git",
		},
		// The git config stores a URL that git_clone accepts as the
		// url input. git reads an http URL for origin, and git_clone
		// refuses to fetch from it.
		"rewrite turns the stored URL into an http URL": {
			h:      &handler{},
			config: insecureRewrite,
			origin: aliasPrefix + "a.git",
			url:    aliasPrefix + "b.git",
		},
		"rewrite turns the stored URL and the url input into one http URL": {
			h:      &handler{},
			config: insecureRewrite,
			origin: aliasPrefix + "a.git",
			url:    aliasPrefix + "a.git",
		},
	}

	for name, tc := range tcs {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			dest := initOriginRepo(t, tc.origin, tc.config)

			result, _, err := tc.h.handleClone(t.Context(), nil, CloneInput{URL: tc.url, Dest: dest})
			require.NoError(t, err)
			require.True(t, result.IsError)

			assert.Equal(t,
				"dest holds a repository whose origin remote has a URL that git_clone refuses: "+dest+
					": choose another dest, or delete the directory and retry",
				resultText(t, result),
			)

			assert.DirExists(t, filepath.Join(dest, ".git"))

			asides, err := filepath.Glob(dest + ".corrupt-*")
			require.NoError(t, err)
			assert.Empty(t, asides)
		})
	}
}

// checkOrigin refuses the URL of origin only when checkURL refuses it.
// With --allow-insecure, the server accepts an http URL and a git URL
// as the url input. checkOrigin must then compare the URL of origin
// with the url input. A call that passes the URL that the error names
// for origin must match the checkout.
func TestCheckOriginComparesInsecureURL(t *testing.T) {
	t.Parallel()

	tcs := map[string]struct {
		origin string
		got    string
	}{
		"http URL": {
			origin: "http://example.invalid/a.git",
			got:    "http://example.invalid/a",
		},
		"git URL": {
			origin: "git://example.invalid/a.git",
			got:    "git://example.invalid/a",
		},
	}

	for name, tc := range tcs {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			dest := initOriginRepo(t, tc.origin, "")
			h := &handler{allowInsecure: true}

			err := h.checkOrigin(t.Context(), aliasPrefix+"b.git", dest)
			require.ErrorIs(t, err, ErrOriginMismatch)
			require.EqualError(t, err, "origin URL mismatch: got "+tc.got+", want https://example.invalid/b")

			require.NoError(t, h.checkURL(tc.got))
			require.NoError(t, h.checkOrigin(t.Context(), tc.got, dest))
		})
	}
}

// The error for a URL of origin that checkURL refuses does not depend
// on the url input. checkOrigin must return it for a url input that
// equals the URL of origin, which handleClone refuses before it calls
// checkOrigin.
func TestCheckOriginDeniedURLIgnoresURLInput(t *testing.T) {
	t.Parallel()

	const origin = "http://example.invalid/a.git"

	dest := initOriginRepo(t, origin, "")

	for _, url := range []string{origin, aliasPrefix + "b.git"} {
		err := (&handler{}).checkOrigin(t.Context(), url, dest)
		require.ErrorIs(t, err, ErrDeniedOriginURL)
		require.NotErrorIs(t, err, ErrOriginMismatch)
	}
}

func TestStripCredential(t *testing.T) {
	t.Parallel()

	tcs := map[string]struct {
		url  string
		want string
	}{
		"https with a user and a password": {
			url:  "https://user:s3cret@example.invalid/org/repo",
			want: "https://example.invalid/org/repo",
		},
		"https with a token as the user": {
			url:  "https://s3cret@example.invalid/org/repo",
			want: "https://example.invalid/org/repo",
		},
		"https with a port": {
			url:  "https://user:s3cret@example.invalid:8443/org/repo",
			want: "https://example.invalid:8443/org/repo",
		},
		"https with an at sign in the password": {
			url:  "https://user:s3@cret@example.invalid/org/repo",
			want: "https://example.invalid/org/repo",
		},
		"https with a user and an at sign in the path": {
			url:  "https://user:s3cret@example.invalid/org/repo@v2",
			want: "https://example.invalid/org/repo@v2",
		},
		"https without a path": {
			url:  "https://user:s3cret@example.invalid",
			want: "https://example.invalid",
		},
		"https without a user": {
			url:  "https://example.invalid/org/repo",
			want: "https://example.invalid/org/repo",
		},
		"https with an at sign in the path": {
			url:  "https://example.invalid/org/repo@v2",
			want: "https://example.invalid/org/repo@v2",
		},
		"https with an at sign in the query": {
			url:  "https://example.invalid?ref=a@b",
			want: "https://example.invalid?ref=a@b",
		},
		"https with an at sign in the fragment": {
			url:  "https://example.invalid#a@b",
			want: "https://example.invalid#a@b",
		},
		"http with a user and a password": {
			url:  "http://user:s3cret@example.invalid/org/repo",
			want: "http://example.invalid/org/repo",
		},
		"ssh with a user": {
			url:  "ssh://git@example.invalid:2222/org/repo",
			want: "ssh://git@example.invalid:2222/org/repo",
		},
		"ssh with a user and a password": {
			url:  "ssh://git:s3cret@example.invalid:2222/org/repo",
			want: "ssh://git@example.invalid:2222/org/repo",
		},
		"ssh with an at sign in the password": {
			url:  "ssh://git:s3@cret@example.invalid/org/repo",
			want: "ssh://git@example.invalid/org/repo",
		},
		"ssh without a user": {
			url:  "ssh://example.invalid/org/repo",
			want: "ssh://example.invalid/org/repo",
		},
		"file with an at sign in the path": {
			url:  "file:///srv/user@host/repo",
			want: "file:///srv/user@host/repo",
		},
		"SCP-style with a user": {
			url:  "git@example.invalid:org/repo",
			want: "git@example.invalid:org/repo",
		},
		"SCP-style with a user and a password": {
			url:  "git:s3cret@example.invalid:org/repo",
			want: "git@example.invalid:org/repo",
		},
		"SCP-style with a user and an IPv6 host": {
			url:  "git@[::1]:org/repo",
			want: "git@[::1]:org/repo",
		},
		"SCP-style with a user and an at sign in the path": {
			url:  "git@example.invalid:org/repo@v2",
			want: "git@example.invalid:org/repo@v2",
		},
		"SCP-style without a user": {
			url:  "example.invalid:org/repo",
			want: "example.invalid:org/repo",
		},
		"SCP-style with an at sign in the path": {
			url:  "example.invalid:org/repo@v2",
			want: "example.invalid:org/repo@v2",
		},
		"local path": {
			url:  "/srv/git/repo",
			want: "/srv/git/repo",
		},
		"local path with a colon on each side of an at sign": {
			url:  "/srv/a:b@host:git/repo",
			want: "/srv/a:b@host:git/repo",
		},
		"relative path with an at sign": {
			url:  "user@host/repo",
			want: "user@host/repo",
		},
		"empty": {},
	}

	for name, tc := range tcs {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			assert.Equal(t, tc.want, stripCredential(tc.url))
		})
	}
}

// git rejects an empty URL when checkOrigin applies the rewrites to
// it. checkOrigin compared no URL then, so the error must not report
// another URL.
func TestCheckOriginUnresolvedURL(t *testing.T) {
	t.Parallel()

	dest := initWorkClone(t, initBareRepo(t))

	// The URL of origin is a local path, and checkOrigin applies the
	// rewrites to the url input only when checkURL accepts the URL of
	// origin.
	err := (&handler{allowFileURLs: true}).checkOrigin(t.Context(), "", dest)
	require.Error(t, err)
	require.NotErrorIs(t, err, ErrOriginMismatch)
	assert.ErrorContains(t, err, "applying the URL rewrites of the git config of "+dest)
}

// git can open a repository whose config gives the URL of origin no
// value, but git remote get-url rejects that config. The remote
// exists, so the error must not report a missing remote or another
// URL.
func TestCheckOriginUnreadableRemote(t *testing.T) {
	t.Parallel()

	bare := initBareRepo(t)
	dest := initWorkClone(t, bare)

	unsetOriginURL(t, dest, bare)
	appendGitConfig(t, dest, valuelessOriginURL)

	err := (&handler{}).checkOrigin(t.Context(), "https://example.invalid/r.git", dest)
	require.Error(t, err)
	require.NotErrorIs(t, err, ErrNoOrigin)
	require.NotErrorIs(t, err, ErrOriginMismatch)
	assert.ErrorContains(t, err, "reading the origin remote of "+dest)
}

// The git config can rewrite the URL of a clone to a transport that
// the server denies, after checkURL accepts the URL. git itself must
// refuse the transport.
func TestHandleCloneRefusesRewrittenURL(t *testing.T) { //nolint:paralleltest // t.Setenv
	bare := initBareRepo(t)

	setGlobalRewrite(t, bare)

	input := CloneInput{
		URL:  aliasURL(bare),
		Dest: filepath.Join(t.TempDir(), "cloned"),
	}

	result, _, err := (&handler{}).handleClone(t.Context(), nil, input)
	require.NoError(t, err)
	require.True(t, result.IsError, "git must refuse the file transport")
	assert.Contains(t, resultText(t, result), "transport 'file' not allowed")

	// The rewrite reaches the bare repository, so the refusal is what
	// kept git from cloning it.
	result, _, err = (&handler{allowFileURLs: true}).handleClone(t.Context(), nil, input)
	require.NoError(t, err)
	require.False(t, result.IsError, resultText(t, result))
}

// git clone stores the url input as the URL of origin. git applies the
// rewrite of the global config each time it reads that URL. A second
// git_clone call with the same inputs must still fetch.
func TestHandleCloneFetchesRewrittenURL(t *testing.T) { //nolint:paralleltest // t.Setenv
	bare := initBareRepo(t)

	setGlobalRewrite(t, bare)

	h := &handler{allowFileURLs: true}

	input := CloneInput{
		URL:  aliasURL(bare),
		Dest: filepath.Join(t.TempDir(), "cloned"),
	}

	result, _, err := h.handleClone(t.Context(), nil, input)
	require.NoError(t, err)
	require.False(t, result.IsError, resultText(t, result))
	assert.Contains(t, resultText(t, result), "Cloned")

	assert.Equal(t, input.URL, gitOut(t, "-C", input.Dest, "config", "--get", "remote.origin.url"),
		"git clone must store the URL without the rewrite")

	result, _, err = h.handleClone(t.Context(), nil, input)
	require.NoError(t, err)
	require.False(t, result.IsError, resultText(t, result))
	assert.Contains(t, resultText(t, result), "Fetched")
}

// git clone names the remote of a new clone after
// clone.defaultRemoteName of the git config. git_clone fetches from
// origin, so the remote of its clone must have that name whatever the
// key says. A second git_clone call with the same checkout must then
// fetch. A sparse clone without a depth leaves out each blob that no
// checkout holds. git fetches each blob that a checkout needs from the
// remote of the clone, both when it adds the checkout and when the
// second call moves it.
func TestHandleCloneIgnoresDefaultRemoteName(t *testing.T) { //nolint:paralleltest // t.Setenv
	tcs := map[string]struct {
		sparsePaths []string
		// partial reports whether the clone lacks the blob of
		// other/x, a file outside the sparse paths.
		partial bool
	}{
		"full clone":   {},
		"sparse clone": {sparsePaths: []string{"docs"}, partial: true},
	}

	for name, tc := range tcs { //nolint:paralleltest // setGlobalConfig calls t.Setenv.
		t.Run(name, func(t *testing.T) {
			// The bare repository holds the files docs/guide and
			// other/x.
			docs := initDocsRepo(t, filepath.Join(t.TempDir(), "bare.git"))
			bare := docs.bare

			setConfig(t, bare, "uploadpack.allowFilter", "true")
			setGlobalConfig(t, "[clone]\n\tdefaultRemoteName = upstream\n")

			h := &handler{allowFileURLs: true}

			// git ignores --filter in a clone from a local path, so the
			// clone reads the bare repository through a file:// URL.
			input := CloneInput{
				URL:         "file://" + bare,
				Dest:        filepath.Join(t.TempDir(), "cloned"),
				SparsePaths: tc.sparsePaths,
				Checkout:    "a",
			}

			reply := cloneOK(t, h, input)
			assert.Contains(t, reply.head, "Cloned")

			assert.Equal(t, defaultRemote, gitOut(t, "-C", input.Dest, "remote"))
			assert.FileExists(t, filepath.Join(reply.path, "docs", "guide"))

			objects := gitOut(t, "-C", reply.path, "rev-list", "--objects", "--missing=print", "HEAD")

			want := docs.otherBlob
			if tc.partial {
				want = "?" + docs.otherBlob
			}

			assert.Contains(t, strings.Fields(objects), want)

			pushDocsUpdate(t, bare)

			reply = cloneOK(t, h, input)
			assert.Contains(t, reply.head, "Fetched")

			got, err := os.ReadFile(filepath.Join(reply.path, "docs", "guide"))
			require.NoError(t, err)
			assert.Equal(t, "guide v2", string(got))
		})
	}
}

// authProxy is an HTTP proxy that tunnels each CONNECT request to one
// https server. The server records each credential that it receives,
// and it passes each request to the backend of [startAuthProxy].
type authProxy struct {
	// url is the URL of the proxy.
	url   string
	hosts []string
	creds []string
	mu    sync.Mutex
}

// unauthorized answers every request with 401. git then asks the
// credential helpers for a credential, sends the request again with
// the credential, and fails.
var unauthorized http.Handler = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("WWW-Authenticate", `Basic realm="test"`)
	w.WriteHeader(http.StatusUnauthorized)
})

// requireCredential passes each request that carries cred, as
// user:password, to next. It answers every other request with 401.
func requireCredential(cred string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, password, ok := r.BasicAuth()
		if !ok || user+":"+password != cred {
			unauthorized.ServeHTTP(w, r)

			return
		}

		next.ServeHTTP(w, r)
	})
}

// requireHostCredential passes each request that carries the
// credential of its host to next. creds maps the name of each host to
// that credential, as user:password. It answers every other request
// with 401.
func requireHostCredential(creds map[string]string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cred, ok := creds[r.Host]
		if !ok {
			unauthorized.ServeHTTP(w, r)

			return
		}

		requireCredential(cred, next).ServeHTTP(w, r)
	})
}

// gitBackend serves each bare repository under root over smart HTTP
// with git http-backend. The repository at <root>/a/b.git answers for
// the path /a/b.git.
//
// [cgi.Handler] starts git http-backend with the Env field of the
// handler and with variables that the handler adds, such as PATH. The
// variables of [TestMain] do not reach git http-backend, so the Env
// field sets variables of its own. With them, git skips the system
// config and the system attributes file, and it reads an empty global
// config.
func gitBackend(t *testing.T, root string) *cgi.Handler {
	t.Helper()

	git, err := exec.LookPath("git")
	require.NoError(t, err)

	return &cgi.Handler{
		Path: git,
		Args: []string{"http-backend"},
		Env: []string{
			"GIT_PROJECT_ROOT=" + root,
			"GIT_HTTP_EXPORT_ALL=1",
			"GIT_CONFIG_NOSYSTEM=1",
			"GIT_CONFIG_GLOBAL=" + os.DevNull,
			"GIT_ATTR_NOSYSTEM=1",
			"HOME=" + root,
		},
	}
}

// startAuthProxy starts an [authProxy] for the lifetime of the test.
// Its server passes each request to backend.
func startAuthProxy(t *testing.T, backend http.Handler) *authProxy {
	t.Helper()

	p := &authProxy{}

	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, password, ok := r.BasicAuth()
		if ok {
			p.mu.Lock()

			p.creds = append(p.creds, user+":"+password)
			p.mu.Unlock()
		}

		backend.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)

	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect {
			http.Error(w, "the proxy serves only CONNECT", http.StatusMethodNotAllowed)

			return
		}

		p.mu.Lock()

		p.hosts = append(p.hosts, r.Host)
		p.mu.Unlock()

		upstream, err := (&net.Dialer{}).DialContext(r.Context(), "tcp", server.Listener.Addr().String())
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)

			return
		}
		defer upstream.Close() //nolint:errcheck // The tunnel ends when either side closes.

		conn, buf, err := http.NewResponseController(w).Hijack()
		if err != nil {
			return
		}
		defer conn.Close() //nolint:errcheck // The tunnel ends when either side closes.

		_, err = conn.Write([]byte("HTTP/1.1 200 Connection established\r\n\r\n"))
		if err != nil {
			return
		}

		// Each copy ends when one side closes its connection, and its
		// error reports only that close.
		copied := make(chan error, 2)

		go func() {
			_, copyErr := io.Copy(upstream, buf)

			copied <- copyErr
		}()

		go func() {
			_, copyErr := io.Copy(conn, upstream)

			copied <- copyErr
		}()

		<-copied //nolint:errcheck // The error reports only that close.
	}))
	t.Cleanup(proxy.Close)

	p.url = proxy.URL

	return p
}

// requests returns each host that git asked the proxy to connect to,
// with each repeat removed, and each credential that the server
// received, as user:password.
func (p *authProxy) requests() ([]string, []string) {
	p.mu.Lock()
	defer p.mu.Unlock()

	return slices.Compact(slices.Clone(p.hosts)), slices.Clone(p.creds)
}

// config returns git config text that sends each https connection
// through the proxy and trusts the certificate of its server. The
// curloptResolve keys point github.com and gitlab.com at the loopback
// address, so git cannot reach either host when it skips the proxy.
func (p *authProxy) config() string {
	return "[http]\n" +
		"\tproxy = " + p.url + "\n" +
		"\tsslVerify = false\n" +
		"\tcurloptResolve = github.com:443:127.0.0.1\n" +
		"\tcurloptResolve = gitlab.com:443:127.0.0.1\n"
}

// setProxyEnv sets GH_TOKEN to token, and it points the global git
// config at a file that holds config. It clears each variable of the
// environment that changes how git reaches a host or where git finds a
// credential. [TestMain] keeps the git config of the developer from
// every test, so a credential helper or a proxy of the developer never
// overrides config. setProxyEnv sets environment variables, so the
// test must not run in parallel.
func setProxyEnv(t *testing.T, token, config string) {
	t.Helper()

	t.Setenv("GH_TOKEN", token)
	t.Setenv("NO_PROXY", "")
	t.Setenv("no_proxy", "")
	// An empty GIT_ASKPASS keeps git from asking a program of the
	// environment for a credential. gitEnv keeps the empty value, so
	// git also skips the program that SSH_ASKPASS names.
	t.Setenv("GIT_ASKPASS", "")
	// gitEnv keeps a GIT_SSH_COMMAND that is set. git then fails
	// without a connection to a host when no rewrite changes an
	// SCP-style URL to an https URL.
	t.Setenv("GIT_SSH_COMMAND", "false")
	setGlobalConfig(t, config)
}

// githubHTTPSRewrite is git config text with a url.<base>.insteadOf
// rewrite that turns an SCP-style URL of GitHub into an https URL.
const githubHTTPSRewrite = "[url \"https://github.com/\"]\n\tinsteadOf = git@github.com:\n"

// globalHelper is git config text with a credential helper that
// answers for every host.
const globalHelper = "[credential]\n\thelper = \"!f() { echo username=global; echo password=secret; }; f\"\n"

// git clone connects to the url input after every rewrite of the git
// config. The token must reach each https connection to github.com,
// and the credential helpers of the git config must answer for every
// other host.
func TestHandleCloneCredential(t *testing.T) { //nolint:paralleltest // t.Setenv
	const (
		token      = "ghp_test123"
		tokenCred  = "x-access-token:" + token
		globalCred = "global:secret"
		github     = "github.com:443"
		gitlab     = "gitlab.com:443"
	)

	tests := map[string]struct {
		token string
		url   string
		// config is text that the test adds to the global config.
		config string
		// include is the text of a config file that the global config
		// includes only for a git directory under the parent of dest.
		include string
		host    string
		creds   []string
	}{
		"https URL of GitHub": {
			token: token,
			url:   "https://github.com/a/b",
			host:  github,
			creds: []string{tokenCred},
		},
		"SCP-style URL that the global config rewrites": {
			token:  token,
			url:    "git@github.com:a/b",
			config: githubHTTPSRewrite,
			host:   github,
			creds:  []string{tokenCred},
		},
		"SCP-style URL that a conditional include rewrites": {
			token:   token,
			url:     "git@github.com:a/b",
			include: githubHTTPSRewrite,
			host:    github,
			creds:   []string{tokenCred},
		},
		"GitHub with a helper in the global config": {
			token:  token,
			url:    "https://github.com/a/b",
			config: globalHelper,
			host:   github,
			creds:  []string{tokenCred},
		},
		"another host with a helper in the global config": {
			token:  token,
			url:    "https://gitlab.com/a/b",
			config: globalHelper,
			host:   gitlab,
			creds:  []string{globalCred},
		},
		"another host": {
			token: token,
			url:   "https://gitlab.com/a/b",
			host:  gitlab,
		},
		"no token": {
			url:    "git@github.com:a/b",
			config: githubHTTPSRewrite + globalHelper,
			host:   github,
			creds:  []string{globalCred},
		},
	}

	for name, tt := range tests { //nolint:paralleltest // setProxyEnv calls t.Setenv.
		t.Run(name, func(t *testing.T) {
			proxy := startAuthProxy(t, unauthorized)

			// git matches the pattern of an includeIf gitdir condition
			// against the git directory with each symbolic link
			// resolved. The temporary directory of macOS lies under
			// such a link.
			parent, err := filepath.EvalSymlinks(t.TempDir())
			require.NoError(t, err)

			config := proxy.config() + tt.config

			if tt.include != "" {
				include := filepath.Join(t.TempDir(), "include")
				require.NoError(t, os.WriteFile(include, []byte(tt.include), 0o644))

				config += "[includeIf \"gitdir:" + parent + "/\"]\n\tpath = " + include + "\n"
			}

			setProxyEnv(t, tt.token, config)

			input := CloneInput{URL: tt.url, Dest: filepath.Join(parent, "dest")}

			result, _, err := (&handler{token: tt.token}).handleClone(t.Context(), nil, input)
			require.NoError(t, err)
			require.True(t, result.IsError, resultText(t, result))

			hosts, creds := proxy.requests()
			assert.Equal(t, []string{tt.host}, hosts)
			assert.Equal(t, tt.creds, creds)
		})
	}
}

// A sparse clone without a depth leaves out each blob that no checkout
// holds. git reset then fetches the blobs of a new checkout from
// origin, and that fetch must take the token as well.
func TestHandleCloneSparseCredential(t *testing.T) { //nolint:paralleltest // t.Setenv
	const token = "ghp_test123"

	// The bare repository holds the files docs/guide and other/x.
	root := t.TempDir()
	docs := initDocsRepo(t, filepath.Join(root, "a", "b.git"))

	setConfig(t, docs.bare, "uploadpack.allowFilter", "true")

	proxy := startAuthProxy(t, requireCredential("x-access-token:"+token, gitBackend(t, root)))
	setProxyEnv(t, token, proxy.config()+githubHTTPSRewrite)

	dest := filepath.Join(t.TempDir(), "cloned")

	reply := cloneOK(t, &handler{token: token}, CloneInput{
		URL:         "git@github.com:a/b.git",
		Dest:        dest,
		SparsePaths: []string{"docs"},
	})

	assert.FileExists(t, filepath.Join(reply.path, "docs", "guide"))
	assert.NoFileExists(t, filepath.Join(reply.path, "other", "x"))

	// The clone lacks the blob of a path outside the sparse checkout.
	// git clone therefore left out the blobs, and the new checkout
	// fetched the blob of docs/guide.
	missing := gitOut(t, "-C", dest, "rev-list", "--objects", "--missing=print", "HEAD")
	assert.Contains(t, strings.Fields(missing), "?"+docs.otherBlob)
}

// A new clone holds the hook files of the template directory, and git
// fires hooks when it writes the index of a checkout, such as when it
// sets the sparse checkout.
func TestHandleCloneSkipsHooks(t *testing.T) { //nolint:paralleltest // t.Setenv
	bare := initBareRepo(t)
	script, marker := markerScript(t)
	template := t.TempDir()

	for _, event := range hookEvents {
		writeHookIn(t, filepath.Join(template, "hooks"), event, "#!/bin/sh\nexec '"+script+"'\n")
	}

	t.Setenv("GIT_TEMPLATE_DIR", template)

	dest := filepath.Join(t.TempDir(), "cloned")

	result, _, err := (&handler{allowFileURLs: true}).handleClone(t.Context(), nil, CloneInput{
		URL:         bare,
		Dest:        dest,
		SparsePaths: []string{"docs"},
	})
	require.NoError(t, err)
	require.False(t, result.IsError, resultText(t, result))

	requireNotRun(t, marker)
	assert.FileExists(t, filepath.Join(dest, ".git", "hooks", "post-checkout"),
		"the clone must hold the hook files of the template")
}

// A hook of the global config runs in the new clone, and the remote
// chose each file of that clone. git fires hooks when it writes the
// index of a checkout, such as when it sets the sparse checkout.
func TestHandleCloneSkipsGlobalHooks(t *testing.T) { //nolint:paralleltest // t.Setenv
	bare := initBareRepo(t)
	script, marker := markerScript(t)

	global := filepath.Join(t.TempDir(), "gitconfig")
	require.NoError(t, os.WriteFile(global, []byte(hookConfig(script, "check", "x=y")), 0o644))
	t.Setenv("GIT_CONFIG_GLOBAL", global)

	result, _, err := (&handler{allowFileURLs: true}).handleClone(t.Context(), nil, CloneInput{
		URL:         bare,
		Dest:        filepath.Join(t.TempDir(), "cloned"),
		SparsePaths: []string{"docs"},
	})
	require.NoError(t, err)
	require.False(t, result.IsError, resultText(t, result))

	requireNotRun(t, marker)
}

// git clone reads no config of a repository that holds its working
// directory, so [readUserHooks] does not list the hooks of such a
// repository. The caller can write that config when the server starts
// in a repository of the caller.
func TestHandleCloneIgnoresConfigOfWorkingDirectory(t *testing.T) { //nolint:paralleltest // t.Chdir
	bare := initBareRepo(t)
	script, marker := markerScript(t)

	cwd := initRepo(t, t.TempDir())

	setConfig(t, cwd, "core.fsmonitor", script)
	appendGitConfig(t, cwd, hookConfig(script, "check"))

	t.Chdir(cwd)

	result, _, err := (&handler{allowFileURLs: true}).handleClone(t.Context(), nil, CloneInput{
		URL:         bare,
		Dest:        filepath.Join(t.TempDir(), "cloned"),
		SparsePaths: []string{"docs"},
	})
	require.NoError(t, err)
	require.False(t, result.IsError, resultText(t, result))

	requireNotRun(t, marker)
}

// The environment of the server can set variables that point git at a
// repository, such as GIT_DIR and GIT_WORK_TREE. git_clone must still
// clone into the destination of the call, and a second call must fetch
// there. Both calls must leave the repository that the variables name
// as it was.
//
// The environment of each call sets every variable that the server
// must remove, as [serverRepositoryPaths] lists them.
func TestHandleCloneSkipsRepositoryVariables(t *testing.T) { //nolint:paralleltest // t.Setenv
	// other stands for the repository that the variables name. Its
	// setup does not run git commit in other. A commit starts git
	// maintenance in the background, and maintenance writes under the
	// git directory.
	other := initWorkClone(t, initBareRepo(t))
	env := serverRepositoryPaths(t)

	bare := initBareRepo(t)
	tm := repos(t)
	before := readTree(t, other)

	h := &handler{allowFileURLs: true}
	input := CloneInput{URL: bare, Dest: filepath.Join(t.TempDir(), "cloned"), Checkout: "a"}
	checkout := filepath.Join(input.Dest, ".worktrees", "a")

	unset := setRepositoryEnv(t, other, env)
	result, _, err := h.handleClone(t.Context(), nil, input)

	unset()

	require.NoError(t, err)
	assert.Equal(t, before, readTree(t, other), "the clone must not write the other repository")
	require.False(t, result.IsError, resultText(t, result))
	assert.Contains(t, resultText(t, result), "Cloned")
	assert.FileExists(t, filepath.Join(checkout, "README"))
	assert.Equal(t, tm.firstCommit, headOf(t, checkout))

	pushRemoteCommit(t, bare)

	unset = setRepositoryEnv(t, other, env)
	result, _, err = h.handleClone(t.Context(), nil, input)

	unset()

	require.NoError(t, err)
	assert.Equal(t, before, readTree(t, other), "the fetch must not write the other repository")
	require.False(t, result.IsError, resultText(t, result))
	assert.Contains(t, resultText(t, result), "Fetched")
	assert.FileExists(t, filepath.Join(checkout, remoteFile))
	assert.Equal(t, tm.remoteCommit, headOf(t, checkout))
}

// The caller can write the git config of the shared clone, which every
// checkout reads. git_clone must refuse a filter there before it adds a
// checkout or moves one.
func TestHandleCloneRefusesConfigCommands(t *testing.T) {
	t.Parallel()

	tcs := map[string]struct {
		checkout string
	}{
		"call that moves a checkout": {checkout: "a"},
		"call that adds a checkout":  {checkout: "b"},
	}

	for name, tc := range tcs {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			bare := initBareRepo(t)
			h := &handler{allowFileURLs: true}
			input := CloneInput{URL: bare, Dest: filepath.Join(t.TempDir(), "cloned"), Checkout: "a"}

			cloneOK(t, h, input)

			script, marker := markerScript(t)

			setConfig(t, input.Dest, "filter.x.smudge", script)

			input.Checkout = tc.checkout

			assert.Contains(t, cloneFails(t, h, input),
				ErrDeniedConfig.Error()+": the repository sets filter.x.smudge.")
			requireNotRun(t, marker)
		})
	}
}

const (
	// cutNumberConfig is the config file of a new clone, cut short
	// after the key of a number. git says that it cannot parse the
	// number, and it names the file.
	cutNumberConfig = "[core]\n\trepositoryformatversion"

	// cutBooleanConfig is the config file of a new clone, cut short
	// inside the value of a boolean. git says that it cannot parse the
	// boolean, and it does not name the file.
	cutBooleanConfig = "[core]\n\trepositoryformatversion = 0\n\tfilemode = tr"

	// cutExtensionConfig is the config file of a sparse clone, cut
	// short inside the name of the worktreeConfig extension. git says
	// that it does not know the extension work.
	cutExtensionConfig = "[core]\n\trepositoryformatversion = 1\n[extensions]\n\twork"

	// missingValueConfig is a config file whose last key has no value.
	// git says that the key needs a value, and it names the file.
	missingValueConfig = "[core]\n\trepositoryformatversion = 0\n\texcludesfile"
)

func TestHandleCloneCorruptDest(t *testing.T) {
	t.Parallel()

	tcs := map[string]struct {
		// remove names the files to delete from the .git directory.
		remove []string

		// config, when set, replaces the file of the .git directory
		// that file names.
		config string

		// file names the file of the .git directory that config
		// replaces. It defaults to config.
		file string

		// worktreeConfig makes git read config.worktree of the .git
		// directory, which config then replaces.
		worktreeConfig bool
	}{
		"missing HEAD and config":      {remove: []string{"HEAD", "config"}},
		"missing HEAD":                 {remove: []string{"HEAD"}},
		"missing config":               {remove: []string{"config"}},
		"config that git cannot parse": {config: unparseableConfig},

		// A crash can leave a config file that holds only NUL bytes.
		"config that holds only NUL bytes": {config: string(make([]byte, 64))},

		// A crash can also cut the config file short inside a value
		// or inside the name of an extension.
		"config cut short in a number":                 {config: cutNumberConfig},
		"config cut short in a boolean":                {config: cutBooleanConfig},
		"config cut short in the name of an extension": {config: cutExtensionConfig},

		// git also fails on a value that it cannot use, such as a key
		// without a value.
		"config with a key that has no value": {config: missingValueConfig},

		// git reads config.worktree, a second config file of the .git
		// directory, when extensions.worktreeConfig is set.
		"config.worktree that holds only NUL bytes": {
			config:         string(make([]byte, 64)),
			file:           "config.worktree",
			worktreeConfig: true,
		},
	}

	for name, tc := range tcs {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			bare := initBareRepo(t)
			h := &handler{allowFileURLs: true}

			// A repository encloses dest, so the check must not
			// walk up and accept the parent as the checkout.
			parent := t.TempDir()
			initRepoAt(t, parent)

			input := CloneInput{URL: bare, Dest: filepath.Join(parent, "cloned")}
			dest := input.Dest

			initCloneAt(t, bare, dest)

			if tc.worktreeConfig {
				setConfig(t, dest, "extensions.worktreeConfig", "true")
				require.NoError(t, os.WriteFile(filepath.Join(dest, ".git", "config.worktree"), nil, 0o644))
			}

			for _, f := range tc.remove {
				require.NoError(t, os.Remove(filepath.Join(dest, ".git", f)))
			}

			if tc.config != "" {
				file := cmp.Or(tc.file, "config")
				path := filepath.Join(dest, ".git", file)

				// The file must exist, so that config replaces it.
				require.FileExists(t, path)
				require.NoError(t, os.WriteFile(path, []byte(tc.config), 0o644))
			}

			require.NoError(t, os.WriteFile(filepath.Join(dest, "local.txt"), []byte("keep"), 0o644))

			reply := cloneOK(t, h, input)
			assert.Contains(t, reply.head, "Cloned")

			asides, err := filepath.Glob(dest + ".corrupt-*")
			require.NoError(t, err)
			require.Len(t, asides, 1)
			assert.Contains(t, reply.head, asides[0])

			kept, err := os.ReadFile(filepath.Join(asides[0], "local.txt"))
			require.NoError(t, err)
			assert.Equal(t, "keep", string(kept))

			// The new clone is a working repository again. git_clone
			// fetches into a destination that passes this check, and
			// [TestHandleClone] covers that fetch.
			require.NoError(t, checkGitDir(t.Context(), filepath.Join(dest, ".git")))
			assert.FileExists(t, filepath.Join(reply.path, "README"))
		})
	}
}

// The clone that follows a move aside can fail, such as when git
// cannot read the remote. The destination then does not hold the old
// checkout, so the error must name the path that holds it.
func TestHandleCloneCorruptDestCloneFails(t *testing.T) {
	t.Parallel()

	tcs := map[string]struct {
		// removeRemote deletes the bare repository before the call
		// that moves the checkout aside, so git clone fails.
		removeRemote bool

		// sparsePaths, when set, makes that call a sparse clone of
		// these paths.
		sparsePaths []string

		// want is the failure that the error starts with.
		want string
	}{
		"git clone fails": {
			removeRemote: true,
			want:         "git clone failed: running git: exit status 128: ",
		},
		// git refuses a sparse path that holds a pattern character,
		// so the clone succeeds and the sparse checkout then fails.
		"sparse checkout fails after the clone": {
			sparsePaths: []string{"do*cs"},
			want:        "filling the checkout ",
		},
	}

	for name, tc := range tcs {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			bare := initBareRepo(t)
			h := &handler{allowFileURLs: true}
			dest := filepath.Join(t.TempDir(), "cloned")

			initCloneAt(t, bare, dest)
			require.NoError(t, os.Remove(filepath.Join(dest, ".git", "HEAD")))
			require.NoError(t, os.WriteFile(filepath.Join(dest, "local.txt"), []byte("keep"), 0o644))

			if tc.removeRemote {
				require.NoError(t, os.RemoveAll(bare))
			}

			result, _, err := h.handleClone(t.Context(), nil, CloneInput{
				URL:         bare,
				Dest:        dest,
				SparsePaths: tc.sparsePaths,
			})
			require.NoError(t, err)
			require.True(t, result.IsError, resultText(t, result))

			asides, err := filepath.Glob(dest + ".corrupt-*")
			require.NoError(t, err)
			require.Len(t, asides, 1)

			// The path ends the text, so that no other text follows
			// it.
			text := resultText(t, result)
			note := "\n\nThe previous clone had a corrupt .git directory and moved to " + asides[0]

			if len(tc.sparsePaths) > 0 {
				assert.Contains(t, text, ": setting the sparse checkout: running git: exit status 128: ")
				assert.Contains(t, text, "git_clone removed the checkout")
			}

			assert.True(t, strings.HasPrefix(text, tc.want), text)
			assert.True(t, strings.HasSuffix(text, note), text)

			kept, err := os.ReadFile(filepath.Join(asides[0], "local.txt"))
			require.NoError(t, err)
			assert.Equal(t, "keep", string(kept))

			assert.NoFileExists(t, filepath.Join(dest, "local.txt"))
		})
	}
}

// A failure before git clone starts, such as a timeout, also comes
// after the move aside. The error of clone names the path of the old
// checkout for that failure too, and it adds nothing when no checkout
// moved aside.
func TestCloneFailureNamesAside(t *testing.T) {
	t.Parallel()

	const (
		failure = "git operation timed out: context canceled"
		aside   = "/tmp/cloned.corrupt-20060102T150405.000000000Z"
	)

	tcs := map[string]struct {
		aside string
		want  string
	}{
		"no checkout moved aside": {want: failure},
		"checkout moved aside": {
			aside: aside,
			want:  failure + "\n\nThe previous clone had a corrupt .git directory and moved to " + aside,
		},
	}

	for name, tc := range tcs {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			// The server starts no git command in a context that is
			// done, so the call fails before it writes dest.
			ctx, cancel := context.WithCancel(t.Context())
			cancel()

			h := &handler{allowFileURLs: true}
			input := CloneInput{URL: "/nonexistent/bare.git", Dest: filepath.Join(t.TempDir(), "cloned")}

			result, _, err := h.clone(ctx, input, tc.aside)
			require.NoError(t, err)
			require.True(t, result.IsError)
			assert.Equal(t, tc.want, resultText(t, result))
			assert.NoDirExists(t, input.Dest)
		})
	}
}

func TestHandleCloneCorruptDestOutsideAllowDir(t *testing.T) {
	t.Parallel()

	bare := initBareRepo(t)
	dest := filepath.Join(t.TempDir(), "cloned")

	// dest is the allowed directory itself, so its sibling is not
	// an allowed path and the checkout must remain in place.
	h := &handler{allowFileURLs: true, allowDirs: mustResolveAllowDirs(t, dest)}

	initCloneAt(t, bare, dest)
	require.NoError(t, os.Remove(filepath.Join(dest, ".git", "HEAD")))

	result, _, err := h.handleClone(t.Context(), nil, CloneInput{URL: bare, Dest: dest})
	require.NoError(t, err)
	require.True(t, result.IsError)
	assert.Contains(t, resultText(t, result), ErrCorruptDest.Error())

	_, statErr := os.Stat(filepath.Join(dest, ".git"))
	require.NoError(t, statErr)
}

// checkGitDir must report a corrupt git directory in these cases:
//
//   - git says that the directory is not a git repository.
//   - git cannot parse a config file of the directory, or a value of
//     that file.
//   - The config file names an extension that git does not know.
//   - The directory has no config file.
//
// For every other failure of git, the error must say that git could
// not open the repository, and it must hold the message of git.
func TestCheckGitDir(t *testing.T) {
	t.Parallel()

	// worktreeConfig makes git read config.worktree of the git
	// directory at gitDir, as a sparse clone does, and writes text to
	// that file.
	worktreeConfig := func(t *testing.T, gitDir, text string) {
		t.Helper()

		setConfig(t, gitDir, "extensions.worktreeConfig", "true")
		require.NoError(t, os.WriteFile(filepath.Join(gitDir, "config.worktree"), []byte(text), 0o644))
	}

	tcs := map[string]struct {
		// change changes the git directory at gitDir before the check.
		change func(t *testing.T, gitDir string)

		// err is set when the check must report a corrupt git
		// directory.
		err error

		// want is text that the message of git holds. The error must
		// hold the message after the path of the git directory.
		want string
	}{
		"git directory of a new repository": {},
		"missing HEAD": {
			change: func(t *testing.T, gitDir string) {
				t.Helper()

				require.NoError(t, os.Remove(filepath.Join(gitDir, "HEAD")))
			},
			err: ErrNotRepo,
		},
		"missing objects directory": {
			change: func(t *testing.T, gitDir string) {
				t.Helper()

				require.NoError(t, os.RemoveAll(filepath.Join(gitDir, "objects")))
			},
			err: ErrNotRepo,
		},
		"missing config": {
			change: func(t *testing.T, gitDir string) {
				t.Helper()

				require.NoError(t, os.Remove(filepath.Join(gitDir, "config")))
			},
			err: ErrNotRepo,
		},
		"config that git cannot parse": {
			change: func(t *testing.T, gitDir string) {
				t.Helper()

				appendGitConfig(t, filepath.Dir(gitDir), unparseableConfig)
			},
			err:  ErrNotRepo,
			want: "fatal: bad config line ",
		},
		"config that holds only NUL bytes": {
			change: func(t *testing.T, gitDir string) {
				t.Helper()

				config := filepath.Join(gitDir, "config")

				require.NoError(t, os.WriteFile(config, make([]byte, 64), 0o644))
			},
			err:  ErrNotRepo,
			want: "fatal: bad config line ",
		},
		"config cut short in a number": {
			change: func(t *testing.T, gitDir string) {
				t.Helper()

				config := filepath.Join(gitDir, "config")

				require.NoError(t, os.WriteFile(config, []byte(cutNumberConfig), 0o644))
			},
			err:  ErrNotRepo,
			want: "fatal: bad numeric config value '' for 'core.repositoryformatversion' in file ",
		},
		"config cut short in a boolean": {
			change: func(t *testing.T, gitDir string) {
				t.Helper()

				config := filepath.Join(gitDir, "config")

				require.NoError(t, os.WriteFile(config, []byte(cutBooleanConfig), 0o644))
			},
			err:  ErrNotRepo,
			want: "fatal: bad boolean config value 'tr' for 'core.filemode'",
		},
		// git parses core.bare when it opens the git directory, so
		// every git command fails on that value, whatever key the
		// command reads.
		"config cut short in the boolean of core.bare": {
			change: func(t *testing.T, gitDir string) {
				t.Helper()

				config := filepath.Join(gitDir, "config")
				text := "[core]\n\trepositoryformatversion = 0\n\tbare = fal"

				require.NoError(t, os.WriteFile(config, []byte(text), 0o644))
			},
			err:  ErrNotRepo,
			want: "fatal: bad boolean config value 'fal' for 'core.bare'",
		},
		"config with a key that has no value": {
			change: func(t *testing.T, gitDir string) {
				t.Helper()

				config := filepath.Join(gitDir, "config")

				require.NoError(t, os.WriteFile(config, []byte(missingValueConfig), 0o644))
			},
			err: ErrNotRepo,
			want: "error: missing value for 'core.excludesfile'\n" +
				"fatal: bad config variable 'core.excludesfile' in file '",
		},
		"config with a value that git cannot use": {
			change: func(t *testing.T, gitDir string) {
				t.Helper()

				appendGitConfig(t, filepath.Dir(gitDir), "[core]\n\tcheckstat = defa\n")
			},
			err: ErrNotRepo,
			want: "error: invalid value for 'core.checkstat': 'defa'\n" +
				"fatal: bad config variable 'core.checkstat' in file '",
		},
		"config cut short in the name of an extension": {
			change: func(t *testing.T, gitDir string) {
				t.Helper()

				config := filepath.Join(gitDir, "config")

				require.NoError(t, os.WriteFile(config, []byte(cutExtensionConfig), 0o644))
			},
			err:  ErrNotRepo,
			want: "fatal: unknown repository extension found:\n\twork",
		},
		"config that names two extensions that git does not know": {
			change: func(t *testing.T, gitDir string) {
				t.Helper()

				config := filepath.Join(gitDir, "config")
				text := "[core]\n\trepositoryformatversion = 1\n[extensions]\n\tfoo = bar\n\tbaz\n"

				require.NoError(t, os.WriteFile(config, []byte(text), 0o644))
			},
			err:  ErrNotRepo,
			want: "fatal: unknown repository extensions found:\n\tfoo\n\tbaz",
		},
		"config.worktree that holds only NUL bytes": {
			change: func(t *testing.T, gitDir string) {
				t.Helper()

				worktreeConfig(t, gitDir, string(make([]byte, 64)))
			},
			err:  ErrNotRepo,
			want: "fatal: bad config line 1 in file ",
		},
		"config.worktree with a number that git cannot parse": {
			change: func(t *testing.T, gitDir string) {
				t.Helper()

				worktreeConfig(t, gitDir, "[core]\n\tcompression = x\n")
			},
			err:  ErrNotRepo,
			want: "fatal: bad numeric config value 'x' for 'core.compression' in file ",
		},
		"config.worktree cut short in a boolean": {
			change: func(t *testing.T, gitDir string) {
				t.Helper()

				worktreeConfig(t, gitDir, "[core]\n\tsparseCheckout = tr")
			},
			err:  ErrNotRepo,
			want: "fatal: bad boolean config value 'tr' for 'core.sparsecheckout'",
		},
		"config.worktree with a key that has no value": {
			change: func(t *testing.T, gitDir string) {
				t.Helper()

				worktreeConfig(t, gitDir, "[core]\n\tcommentChar")
			},
			err: ErrNotRepo,
			want: "error: missing value for 'core.commentchar'\n" +
				"fatal: bad config variable 'core.commentchar' in file '",
		},
		"included config file with a number that git cannot parse": {
			change: func(t *testing.T, gitDir string) {
				t.Helper()

				included := filepath.Join(t.TempDir(), "included")

				require.NoError(t, os.WriteFile(included, []byte("[core]\n\tcompression = x\n"), 0o644))
				appendGitConfig(t, filepath.Dir(gitDir), "[include]\n\tpath = "+included+"\n")
			},
			want: "fatal: bad numeric config value 'x' for 'core.compression' in file ",
		},
		"included config file that git cannot parse": {
			change: func(t *testing.T, gitDir string) {
				t.Helper()

				included := filepath.Join(t.TempDir(), "included")

				require.NoError(t, os.WriteFile(included, []byte(unparseableConfig), 0o644))
				appendGitConfig(t, filepath.Dir(gitDir), "[include]\n\tpath = "+included+"\n")
			},
			want: "fatal: bad config line ",
		},
		"included config file with a key that has no value": {
			change: func(t *testing.T, gitDir string) {
				t.Helper()

				included := filepath.Join(t.TempDir(), "included")

				require.NoError(t, os.WriteFile(included, []byte("[core]\n\texcludesfile\n"), 0o644))
				appendGitConfig(t, filepath.Dir(gitDir), "[include]\n\tpath = "+included+"\n")
			},
			want: "error: missing value for 'core.excludesfile'\n" +
				"fatal: bad config variable 'core.excludesfile' in file '",
		},
		// git does not name the file of a boolean that it cannot
		// parse.
		"included config file with a boolean that git cannot parse": {
			change: func(t *testing.T, gitDir string) {
				t.Helper()

				included := filepath.Join(t.TempDir(), "included")

				require.NoError(t, os.WriteFile(included, []byte("[core]\n\tfilemode = tr\n"), 0o644))
				appendGitConfig(t, filepath.Dir(gitDir), "[include]\n\tpath = "+included+"\n")
			},
			want: "fatal: bad boolean config value 'tr' for 'core.filemode'",
		},
		// git reads booleans from config as well when
		// extensions.worktreeConfig is set.
		"config with a boolean that git cannot parse beside config.worktree": {
			change: func(t *testing.T, gitDir string) {
				t.Helper()

				worktreeConfig(t, gitDir, "[core]\n\tsparseCheckout = true\n")
				appendGitConfig(t, filepath.Dir(gitDir), "[core]\n\tfilemode = tr\n")
			},
			err:  ErrNotRepo,
			want: "fatal: bad boolean config value 'tr' for 'core.filemode'",
		},
		"file that config.worktree includes with a boolean that git cannot parse": {
			change: func(t *testing.T, gitDir string) {
				t.Helper()

				included := filepath.Join(t.TempDir(), "included")

				require.NoError(t, os.WriteFile(included, []byte("[core]\n\tsparseCheckout = tr\n"), 0o644))
				worktreeConfig(t, gitDir, "[include]\n\tpath = "+included+"\n")
			},
			want: "fatal: bad boolean config value 'tr' for 'core.sparsecheckout'",
		},
		"repository format that git does not know": {
			change: func(t *testing.T, gitDir string) {
				t.Helper()

				// git reads the last value that the config file holds
				// for the key.
				setConfig(t, gitDir, "core.repositoryformatversion", "99")
			},
			want: "fatal: Expected git repo version",
		},
	}

	for name, tc := range tcs {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			gitDir := filepath.Join(initConfigRepo(t, ""), ".git")

			if tc.change != nil {
				tc.change(t, gitDir)
			}

			err := checkGitDir(t.Context(), gitDir)

			if tc.err != nil {
				require.ErrorIs(t, err, tc.err)

				if tc.want != "" {
					require.ErrorContains(t, err, gitDir+": "+tc.want)
				}

				return
			}

			if tc.want == "" {
				require.NoError(t, err)

				return
			}

			require.NotErrorIs(t, err, ErrNotRepo)
			require.ErrorContains(t, err,
				"opening the repository at "+gitDir+": running git: exit status 128: "+tc.want,
			)
		})
	}
}

// git_clone moves a destination aside only when its .git directory is
// corrupt. The check of that directory can fail for another reason.
// For example, the server cannot start git, or the kernel kills git to
// free memory. git_clone must then return the failure and leave the
// destination in place, because the checkout can be healthy.
func TestHandleCloneKeepsDestWhenCheckFails(t *testing.T) { //nolint:paralleltest // t.Setenv
	tcs := map[string]struct {
		// setup makes the check of the checkout at dest fail.
		setup func(t *testing.T, dest string)

		// want is the cause that the error names after the path of the
		// git directory.
		want string
	}{
		"git cannot start": {
			setup: func(t *testing.T, _ string) {
				t.Helper()

				gitStandIn(t, "")
			},
			want: `running git: exec: "git": executable file not found in $PATH`,
		},
		"signal kills git": {
			setup: func(t *testing.T, _ string) {
				t.Helper()

				gitStandIn(t, "#!/bin/sh\nkill -KILL $$\n")
			},
			want: "running git: signal: killed",
		},
		"git exits with an error and prints nothing": {
			setup: func(t *testing.T, _ string) {
				t.Helper()

				gitStandIn(t, "#!/bin/sh\nexit 128\n")
			},
			want: "running git: exit status 128",
		},
		"global config that git cannot parse": {
			setup: func(t *testing.T, _ string) {
				t.Helper()

				setGlobalConfig(t, unparseableConfig)
			},
			want: "running git: exit status 128: fatal: bad config line ",
		},
		"global config with a number that git cannot parse": {
			setup: func(t *testing.T, _ string) {
				t.Helper()

				setGlobalConfig(t, "[core]\n\tcompression = x\n")
			},
			want: "running git: exit status 128: fatal: bad numeric config value 'x' for 'core.compression' in file ",
		},
		"global config with a key that has no value": {
			setup: func(t *testing.T, _ string) {
				t.Helper()

				setGlobalConfig(t, "[core]\n\texcludesfile\n")
			},
			want: "running git: exit status 128: error: missing value for 'core.excludesfile'\n" +
				"fatal: bad config variable 'core.excludesfile' in file ",
		},
		// git checks the values of the global config first and stops at
		// its key. The clone after a move aside fails on the same key.
		"global config and config of the destination with keys that have no value": {
			setup: func(t *testing.T, dest string) {
				t.Helper()

				appendGitConfig(t, dest, "[core]\n\tcommentChar\n")
				setGlobalConfig(t, "[core]\n\texcludesfile\n")
			},
			want: "running git: exit status 128: error: missing value for 'core.excludesfile'\n" +
				"fatal: bad config variable 'core.excludesfile' in file ",
		},
		// git does not name the file of a boolean that it cannot
		// parse. The clone after a move aside fails on the same value.
		"global config with a boolean that git cannot parse": {
			setup: func(t *testing.T, _ string) {
				t.Helper()

				setGlobalConfig(t, "[core]\n\tfilemode = tr\n")
			},
			want: "running git: exit status 128: fatal: bad boolean config value 'tr' for 'core.filemode'",
		},
		"config from the environment with a boolean that git cannot parse": {
			setup: func(t *testing.T, _ string) {
				t.Helper()

				t.Setenv("GIT_CONFIG_COUNT", "1")
				t.Setenv("GIT_CONFIG_KEY_0", "core.filemode")
				t.Setenv("GIT_CONFIG_VALUE_0", "tr")
			},
			want: "running git: exit status 128: fatal: bad boolean config value 'tr' for 'core.filemode'",
		},
		// git -c passes its config in GIT_CONFIG_PARAMETERS.
		"config of git -c with a boolean that git cannot parse": {
			setup: func(t *testing.T, _ string) {
				t.Helper()

				t.Setenv("GIT_CONFIG_PARAMETERS", "'core.filemode'='tr'")
			},
			want: "running git: exit status 128: fatal: bad boolean config value 'tr' for 'core.filemode'",
		},
		// git parses the global config first and stops at its value.
		// The clone after a move aside fails on the same value.
		"global config and config of the destination with booleans that git cannot parse": {
			setup: func(t *testing.T, dest string) {
				t.Helper()

				appendGitConfig(t, dest, "[core]\n\tfilemode = fals\n")
				setGlobalConfig(t, "[core]\n\tfilemode = tr\n")
			},
			want: "running git: exit status 128: fatal: bad boolean config value 'tr' for 'core.filemode'",
		},
		// The user can include a file outside the .git directory in
		// the config of the destination. The clone after a move aside
		// drops that include directive.
		"included config file with a boolean that git cannot parse": {
			setup: func(t *testing.T, dest string) {
				t.Helper()

				included := filepath.Join(t.TempDir(), "user.gitconfig")

				require.NoError(t, os.WriteFile(included, []byte("[core]\n\tfilemode = tr\n"), 0o644))
				appendGitConfig(t, dest, "[include]\n\tpath = "+included+"\n")
			},
			want: "running git: exit status 128: fatal: bad boolean config value 'tr' for 'core.filemode'",
		},
		// git parses the global config first and names it. The
		// clone after a move aside fails on the same file.
		"global config and config of the destination that git cannot parse": {
			setup: func(t *testing.T, dest string) {
				t.Helper()

				appendGitConfig(t, dest, unparseableConfig)
				setGlobalConfig(t, unparseableConfig)
			},
			want: "running git: exit status 128: fatal: bad config line ",
		},
	}

	for name, tc := range tcs { //nolint:paralleltest // t.Setenv
		t.Run(name, func(t *testing.T) {
			bare := initBareRepo(t)
			h := &handler{allowFileURLs: true}
			dest := filepath.Join(t.TempDir(), "cloned")

			initCloneAt(t, bare, dest)
			require.NoError(t, os.WriteFile(filepath.Join(dest, "local.txt"), []byte("keep"), 0o644))

			tc.setup(t, dest)

			result, _, err := h.handleClone(t.Context(), nil, CloneInput{URL: bare, Dest: dest})
			require.NoError(t, err)
			require.True(t, result.IsError)
			assert.Contains(t, resultText(t, result),
				"opening the repository at "+filepath.Join(dest, ".git")+": "+tc.want,
			)

			// A config file of the destination that git cannot parse
			// moves the destination aside, so it must not be the
			// cause.
			assert.NotContains(t, resultText(t, result), filepath.Join(dest, ".git", "config"))

			asides, err := filepath.Glob(dest + ".corrupt-*")
			require.NoError(t, err)
			assert.Empty(t, asides)

			kept, err := os.ReadFile(filepath.Join(dest, "local.txt"))
			require.NoError(t, err)
			assert.Equal(t, "keep", string(kept))
		})
	}
}

// git translates its messages into the language of the locale, and
// git_clone reads the message of git to find a corrupt .git directory.
// It must move a corrupt checkout aside whatever the locale of the
// server is.
func TestHandleCloneCorruptDestIgnoresLocale(t *testing.T) { //nolint:paralleltest // t.Setenv
	// LANGUAGE names the language of the messages in every locale
	// except the C locale.
	t.Setenv("LANGUAGE", "de")
	t.Setenv("LC_ALL", "en_US.UTF-8")

	bare := initBareRepo(t)
	h := &handler{allowFileURLs: true}
	dest := filepath.Join(t.TempDir(), "cloned")
	gitDir := filepath.Join(dest, ".git")

	initCloneAt(t, bare, dest)
	require.NoError(t, os.Remove(filepath.Join(gitDir, "HEAD")))

	// The check needs a git that prints a translated message here. git
	// does not translate when it has no German messages, or when the
	// host lacks the locale that LC_ALL names.
	//nolint:gosec // test helper
	cmd := exec.CommandContext(t.Context(), "git", "--git-dir", gitDir, "rev-parse", "--git-dir")

	out, err := cmd.CombinedOutput()
	require.Error(t, err)

	if strings.Contains(string(out), noRepoMessage) {
		t.Skip("git does not translate its messages in this environment")
	}

	result, _, err := h.handleClone(t.Context(), nil, CloneInput{URL: bare, Dest: dest})
	require.NoError(t, err)
	require.False(t, result.IsError, resultText(t, result))

	asides, err := filepath.Glob(dest + ".corrupt-*")
	require.NoError(t, err)
	require.Len(t, asides, 1)
	assert.Contains(t, resultText(t, result), asides[0])
}

func TestEffectiveTimeout(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		handlerTimeout time.Duration
		perCallSecs    int
		want           time.Duration
	}{
		"per-call wins over default": {
			handlerTimeout: time.Minute,
			perCallSecs:    5,
			want:           5 * time.Second,
		},
		"default used when per-call zero": {
			handlerTimeout: time.Minute,
			perCallSecs:    0,
			want:           time.Minute,
		},
		"zero everywhere": {
			handlerTimeout: 0,
			perCallSecs:    0,
			want:           0,
		},
		"large per-call over small default": {
			handlerTimeout: time.Second,
			perCallSecs:    600,
			want:           10 * time.Minute,
		},
		"per-call when default disabled": {
			handlerTimeout: 0,
			perCallSecs:    10,
			want:           10 * time.Second,
		},
		"negative per-call falls back to default": {
			handlerTimeout: time.Minute,
			perCallSecs:    -1,
			want:           time.Minute,
		},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			h := &handler{timeout: tt.handlerTimeout}
			assert.Equal(t, tt.want, h.effectiveTimeout(tt.perCallSecs))
		})
	}
}

func TestHandleCloneTimeout(t *testing.T) {
	t.Parallel()

	bare := initBareRepo(t)
	h := &handler{allowFileURLs: true, timeout: time.Nanosecond}

	dest := filepath.Join(t.TempDir(), "cloned")

	result, _, err := h.handleClone(t.Context(), nil, CloneInput{
		URL:  bare,
		Dest: dest,
	})
	require.NoError(t, err)
	require.True(t, result.IsError)
	assert.Contains(t, resultText(t, result), "timed out")
}

func TestHandleCloneFetchTimeout(t *testing.T) {
	t.Parallel()

	bare := initBareRepo(t)
	dest := filepath.Join(t.TempDir(), "cloned")

	// First call clones with no timeout configured.
	cloneH := &handler{allowFileURLs: true}

	result, _, err := cloneH.handleClone(t.Context(), nil, CloneInput{
		URL:  bare,
		Dest: dest,
	})
	require.NoError(t, err)
	require.False(t, result.IsError, resultText(t, result))

	// Second call takes the fetch branch and trips the timeout.
	fetchH := &handler{allowFileURLs: true, timeout: time.Nanosecond}

	result, _, err = fetchH.handleClone(t.Context(), nil, CloneInput{
		URL:  bare,
		Dest: dest,
	})
	require.NoError(t, err)
	require.True(t, result.IsError)
	assert.Contains(t, resultText(t, result), "timed out")
}
