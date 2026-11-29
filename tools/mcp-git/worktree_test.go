package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// realTempDir returns a new temporary directory, spelled as git prints
// it. The OS can reach the temporary directory through a symbolic
// link, as /tmp on macOS does.
func realTempDir(t *testing.T) string {
	t.Helper()

	dir, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)

	return dir
}

func TestResolveWorktreePath(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		// setup prepares the main checkout at root, and it returns the
		// path input of the call.
		setup func(t *testing.T, root string) string

		// want is the worktree path relative to root.
		want string
		err  error
	}{
		"relative path in .worktrees": {
			setup: func(*testing.T, string) string { return ".worktrees/a" },
			want:  ".worktrees/a",
		},
		"relative path in .claude/worktrees": {
			setup: func(*testing.T, string) string { return ".claude/worktrees/a" },
			want:  ".claude/worktrees/a",
		},
		"absolute path": {
			setup: func(_ *testing.T, root string) string { return filepath.Join(root, ".worktrees", "a") },
			want:  ".worktrees/a",
		},
		"trailing slash": {
			setup: func(*testing.T, string) string { return ".worktrees/a/" },
			want:  ".worktrees/a",
		},
		"existing worktree directories": {
			setup: func(t *testing.T, root string) string {
				t.Helper()

				require.NoError(t, os.MkdirAll(filepath.Join(root, ".claude", "worktrees", "a"), 0o755))

				return ".claude/worktrees/a"
			},
			want: ".claude/worktrees/a",
		},
		// /tmp on macOS is a symbolic link above the main checkout.
		"root through a symbolic link above it": {
			setup: func(t *testing.T, root string) string {
				t.Helper()

				link := filepath.Join(t.TempDir(), "link")
				require.NoError(t, os.Symlink(root, link))

				return filepath.Join(link, ".worktrees", "a")
			},
			want: ".worktrees/a",
		},
		"dot dot segment": {
			setup: func(*testing.T, string) string { return ".worktrees/../.worktrees/a" },
			err:   ErrDeniedWorktreePath,
		},
		"dot dot segment that leaves root": {
			setup: func(*testing.T, string) string { return "../other/.worktrees/a" },
			err:   ErrDeniedWorktreePath,
		},
		"nested directory": {
			setup: func(*testing.T, string) string { return ".worktrees/a/b" },
			err:   ErrDeniedWorktreePath,
		},
		"worktree directory itself": {
			setup: func(*testing.T, string) string { return ".worktrees" },
			err:   ErrDeniedWorktreePath,
		},
		"main checkout": {
			setup: func(*testing.T, string) string { return "." },
			err:   ErrDeniedWorktreePath,
		},
		"other directory of root": {
			setup: func(*testing.T, string) string { return "src/a" },
			err:   ErrDeniedWorktreePath,
		},
		"worktrees directory of another checkout": {
			setup: func(t *testing.T, _ string) string {
				t.Helper()

				return filepath.Join(t.TempDir(), ".worktrees", "a")
			},
			err: ErrDeniedWorktreePath,
		},
		"git directory name": {
			setup: func(*testing.T, string) string { return ".worktrees/.GIT" },
			err:   ErrDeniedWorktreePath,
		},
		"symbolic link as worktree directory": {
			setup: func(t *testing.T, root string) string {
				t.Helper()

				require.NoError(t, os.Symlink(t.TempDir(), filepath.Join(root, ".worktrees")))

				return ".worktrees/a"
			},
			err: ErrDeniedWorktreePath,
		},
		"symbolic link as .claude": {
			setup: func(t *testing.T, root string) string {
				t.Helper()

				require.NoError(t, os.Symlink(t.TempDir(), filepath.Join(root, ".claude")))

				return ".claude/worktrees/a"
			},
			err: ErrDeniedWorktreePath,
		},
		"symbolic link as worktree": {
			setup: func(t *testing.T, root string) string {
				t.Helper()

				require.NoError(t, os.MkdirAll(filepath.Join(root, ".worktrees"), 0o755))
				require.NoError(t, os.Symlink(t.TempDir(), filepath.Join(root, ".worktrees", "a")))

				return ".worktrees/a"
			},
			err: ErrDeniedWorktreePath,
		},
		// A link inside root that leads back to root names root, but
		// the OS reads it below root.
		"root through a symbolic link inside it": {
			setup: func(t *testing.T, root string) string {
				t.Helper()

				link := filepath.Join(root, "self")
				require.NoError(t, os.Symlink(root, link))

				return filepath.Join(link, ".worktrees", "a")
			},
			err: ErrDeniedWorktreePath,
		},
		"root through a relative symbolic link inside it": {
			setup: func(t *testing.T, root string) string {
				t.Helper()

				require.NoError(t, os.Symlink(".", filepath.Join(root, "self")))

				return "self/.worktrees/a"
			},
			err: ErrDeniedWorktreePath,
		},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			root := filepath.Join(realTempDir(t), "repo")
			require.NoError(t, os.Mkdir(root, 0o755))

			got, err := resolveWorktreePath(root, tt.setup(t, root))
			if tt.err != nil {
				require.ErrorIs(t, err, tt.err)

				return
			}

			require.NoError(t, err)
			assert.Equal(t, filepath.Join(root, filepath.FromSlash(tt.want)), got)
		})
	}
}

func TestMainCheckout(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		// commonDir returns the common git directory, relative to a
		// new temporary directory.
		commonDir string

		// gitDir, when set, names a directory relative to the
		// temporary directory that gets the entries of a git
		// directory.
		gitDir string

		want string
		err  error
	}{
		"main checkout": {
			commonDir: "repo/.git",
			want:      "repo",
		},
		"bare repository": {
			commonDir: "repo.git",
			err:       ErrNoMainCheckout,
		},
		"submodule": {
			commonDir: "repo/.git/modules/sub",
			err:       ErrNoMainCheckout,
		},
		"checkout inside a git directory": {
			commonDir: "outer/.git/hooks/repo/.git",
			err:       ErrNoMainCheckout,
		},
		"checkout inside a git directory with another name": {
			commonDir: "outer.git/repo/.git",
			gitDir:    "outer.git",
			err:       ErrNoMainCheckout,
		},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			dir := realTempDir(t)

			if tt.gitDir != "" {
				gitDir := filepath.Join(dir, tt.gitDir)
				require.NoError(t, os.MkdirAll(filepath.Join(gitDir, "objects"), 0o755))
				require.NoError(t, os.MkdirAll(filepath.Join(gitDir, "refs"), 0o755))
				require.NoError(t, os.WriteFile(filepath.Join(gitDir, "HEAD"), []byte("ref: refs/heads/main\n"), 0o644))
			}

			commonDir := filepath.Join(dir, filepath.FromSlash(tt.commonDir))
			require.NoError(t, os.MkdirAll(commonDir, 0o755))

			got, err := mainCheckout(commonDir)
			if tt.err != nil {
				require.ErrorIs(t, err, tt.err)

				return
			}

			require.NoError(t, err)
			assert.Equal(t, filepath.Join(dir, tt.want), got)
		})
	}
}

func TestBuildWorktreeAddArgs(t *testing.T) {
	t.Parallel()

	const target = "/repo/.worktrees/a"

	tests := map[string]struct {
		input WorktreeAddInput
		want  []string
		err   error
	}{
		"existing branch": {
			input: WorktreeAddInput{Branch: "feature"},
			want:  []string{"worktree", "add", "--", target, "feature"},
		},
		"new branch at HEAD": {
			input: WorktreeAddInput{Branch: "feature", CreateBranch: true},
			want:  []string{"worktree", "add", "-b", "feature", "--", target},
		},
		"new branch at start": {
			input: WorktreeAddInput{Branch: "feature", CreateBranch: true, Start: "origin/main"},
			want:  []string{"worktree", "add", "-b", "feature", "--", target, "origin/main"},
		},
		"detached HEAD": {
			input: WorktreeAddInput{Start: "v1.0"},
			want:  []string{"worktree", "add", "--detach", "--", target, "v1.0"},
		},
		"detached HEAD without a checkout": {
			input: WorktreeAddInput{Start: "v1.0", noCheckout: true},
			want:  []string{"worktree", "add", "--no-checkout", "--detach", "--", target, "v1.0"},
		},
		// The start commit comes after "--", so git never reads it as
		// an option.
		"start that looks like an option": {
			input: WorktreeAddInput{Start: "--force"},
			want:  []string{"worktree", "add", "--detach", "--", target, "--force"},
		},
		"no branch and no start": {
			input: WorktreeAddInput{},
			err:   ErrWorktreeTarget,
		},
		"create_branch without branch": {
			input: WorktreeAddInput{CreateBranch: true, Start: "main"},
			err:   ErrWorktreeTarget,
		},
		"start with an existing branch": {
			input: WorktreeAddInput{Branch: "feature", Start: "main"},
			err:   ErrWorktreeTarget,
		},
		"branch that looks like an option": {
			input: WorktreeAddInput{Branch: "-B", CreateBranch: true},
			err:   ErrDeniedRefName,
		},
		"branch with a dot dot": {
			input: WorktreeAddInput{Branch: "a..b"},
			err:   ErrDeniedRefName,
		},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			err := checkWorktreeTarget(tt.input)
			if tt.err != nil {
				require.ErrorIs(t, err, tt.err)

				return
			}

			require.NoError(t, err)
			assert.Equal(t, tt.want, buildWorktreeAddArgs(target, tt.input))
		})
	}
}

func TestBuildWorktreeRemoveArgs(t *testing.T) {
	t.Parallel()

	const target = "/repo/.worktrees/a"

	tests := map[string]struct {
		input WorktreeRemoveInput
		want  []string
	}{
		"remove": {
			input: WorktreeRemoveInput{},
			want:  []string{"worktree", "remove", "--", target},
		},
		"force": {
			input: WorktreeRemoveInput{Force: true},
			want:  []string{"worktree", "remove", "--force", "--", target},
		},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			assert.Equal(t, tt.want, buildWorktreeRemoveArgs(target, tt.input))
		})
	}
}

func TestCheckWorktreeInputs(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		repo string
		path string
		err  error
	}{
		"valid":       {repo: "/repo", path: ".worktrees/a"},
		"no repo":     {path: ".worktrees/a", err: ErrMissingRepo},
		"dash repo":   {repo: "-c", path: ".worktrees/a", err: ErrDeniedRepoPrefix},
		"no path":     {repo: "/repo", err: ErrMissingPath},
		"both absent": {err: ErrMissingRepo},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			err := checkWorktreeInputs(tt.repo, tt.path)
			if tt.err != nil {
				require.ErrorIs(t, err, tt.err)

				return
			}

			require.NoError(t, err)
		})
	}
}

// git_worktree_add and git_worktree_remove do not run a hook or the
// command of core.fsmonitor. The result of each call names each hook that the
// call skipped, so that the caller can run the steps of the hook
// itself. git_worktree_remove keeps the branch of the worktree.
func TestWorktreeToolsSkipHooks(t *testing.T) {
	t.Parallel()

	_, work := initRepos(t, false, false)

	// The note names a hook file below the resolved repository path.
	work, err := filepath.EvalSymlinks(work)
	require.NoError(t, err)

	script, marker := markerScript(t)
	hookScript := "#!/bin/sh\nexec '" + script + "'\n"

	var hookLines []string

	for _, event := range addHookEvents {
		hookLines = append(hookLines, "- the "+event+" hook file "+writeHook(t, work, event, hookScript))
	}

	setConfig(t, work,
		"hook.check.command", script,
		"hook.check.event", "post-checkout",
		"core.fsmonitor", script,
	)

	configLine := "- the post-checkout hook check in git config (hook.check.command)"
	h := &handler{}

	result, _, err := h.handleWorktreeAdd(t.Context(), nil, WorktreeAddInput{
		Repo:         work,
		Path:         ".worktrees/feature",
		Branch:       "feature",
		CreateBranch: true,
	})
	require.NoError(t, err)
	require.False(t, result.IsError, resultText(t, result))
	requireNotRun(t, marker)

	worktree := filepath.Join(work, ".worktrees", "feature")
	assert.FileExists(t, filepath.Join(worktree, "README"))
	assert.Equal(t, "feature", gitOut(t, "-C", worktree, "branch", "--show-current"))

	text := resultText(t, result)
	assert.Contains(t, text, "Added the worktree "+worktree+" to "+work)
	assert.Contains(t, text, "so it skips these hooks:")
	assert.Contains(t, text, "Run the steps of each hook in Bash, in the new worktree.")

	for _, line := range append(hookLines, configLine) {
		assert.Contains(t, text, "\n"+line+"\n")
	}

	result, _, err = h.handleWorktreeRemove(t.Context(), nil, WorktreeRemoveInput{
		Repo: work,
		Path: worktree,
	})
	require.NoError(t, err)
	require.False(t, result.IsError, resultText(t, result))
	requireNotRun(t, marker)

	assert.NoDirExists(t, worktree)
	assert.Equal(t, gitOut(t, "-C", work, "rev-parse", "HEAD"),
		gitOut(t, "-C", work, "rev-parse", "refs/heads/feature"),
		"git_worktree_remove must keep the branch of the worktree")

	// git worktree remove fires post-index-change alone, and the note
	// of the result ends with the line of that hook.
	text = resultText(t, result)
	assert.Contains(t, text, "Removed the worktree "+worktree+" from "+work)
	assert.True(t, strings.HasSuffix(text, "\n- the post-index-change hook file "+
		filepath.Join(work, ".git", "hooks", "post-index-change")), text)
	assert.NotContains(t, text, "post-checkout")
}

// git_worktree_add checks out an existing branch, and it checks out a
// start commit on a detached HEAD. A repository without hooks gets a
// result without a note.
func TestHandleWorktreeAddTargets(t *testing.T) {
	t.Parallel()

	_, work := initRepos(t, false, false)
	allowDirs, err := resolveAllowDirs([]string{filepath.Dir(work)})
	require.NoError(t, err)

	h := &handler{allowDirs: allowDirs}
	head := gitOut(t, "-C", work, "rev-parse", "HEAD")

	result, _, err := h.handleWorktreeAdd(t.Context(), nil, WorktreeAddInput{
		Repo:  work,
		Path:  ".claude/worktrees/detached",
		Start: head,
	})
	require.NoError(t, err)
	require.False(t, result.IsError, resultText(t, result))
	assert.NotContains(t, resultText(t, result), "so it skips these hooks")

	detached := filepath.Join(work, ".claude", "worktrees", "detached")
	assert.Empty(t, gitOut(t, "-C", detached, "branch", "--show-current"))
	assert.Equal(t, head, gitOut(t, "-C", detached, "rev-parse", "HEAD"))

	// A call from the detached worktree creates the branch made, and
	// git_worktree_remove then frees the branch. A last call checks out
	// that branch.
	result, _, err = h.handleWorktreeAdd(t.Context(), nil, WorktreeAddInput{
		Repo:         detached,
		Path:         filepath.Join(work, ".worktrees", "made"),
		Branch:       "made",
		CreateBranch: true,
		Start:        head,
	})
	require.NoError(t, err)
	require.False(t, result.IsError, resultText(t, result))

	result, _, err = h.handleWorktreeRemove(t.Context(), nil, WorktreeRemoveInput{
		Repo:  work,
		Path:  ".worktrees/made",
		Force: true,
	})
	require.NoError(t, err)
	require.False(t, result.IsError, resultText(t, result))

	// A tag passes as a ref name, but it is not a branch. git checks
	// out a tag on a detached HEAD.
	require.NoError(t, os.WriteFile(filepath.Join(work, ".git", "refs", "tags", "v1"), []byte(head+"\n"), 0o644))

	result, _, err = h.handleWorktreeAdd(t.Context(), nil, WorktreeAddInput{
		Repo:   work,
		Path:   ".worktrees/tag",
		Branch: "v1",
	})
	require.NoError(t, err)
	require.True(t, result.IsError, resultText(t, result))
	assert.Contains(t, resultText(t, result), ErrWorktreeTarget.Error()+": the branch v1 does not exist")
	assert.NoDirExists(t, filepath.Join(work, ".worktrees", "tag"))

	result, _, err = h.handleWorktreeAdd(t.Context(), nil, WorktreeAddInput{
		Repo:   work,
		Path:   ".worktrees/existing",
		Branch: "made",
	})
	require.NoError(t, err)
	require.False(t, result.IsError, resultText(t, result))
	assert.Equal(t, "made", gitOut(t, "-C", filepath.Join(work, ".worktrees", "existing"), "branch", "--show-current"))
}

// git_worktree_add and git_worktree_remove refuse the path of a
// worktree outside the worktree directories of the main checkout. They
// refuse it before git runs.
func TestWorktreeToolsRefusePath(t *testing.T) {
	t.Parallel()

	_, work := initRepos(t, false, false)
	outside := filepath.Join(t.TempDir(), "a")
	h := &handler{}

	result, _, err := h.handleWorktreeAdd(t.Context(), nil, WorktreeAddInput{
		Repo: work, Path: outside, Branch: "a", CreateBranch: true,
	})
	require.NoError(t, err)
	require.True(t, result.IsError)
	assert.Contains(t, resultText(t, result), ErrDeniedWorktreePath.Error())
	assert.NoDirExists(t, outside)

	result, _, err = h.handleWorktreeRemove(t.Context(), nil, WorktreeRemoveInput{
		Repo: work, Path: ".worktrees/../src",
	})
	require.NoError(t, err)
	require.True(t, result.IsError)
	assert.Contains(t, resultText(t, result), ErrDeniedWorktreePath.Error())
}

// git_worktree_add and git_worktree_remove refuse a call when the
// repository, its common git directory, or the worktree lies outside
// every allowed directory. Each case fails only one of the three
// checks.
func TestWorktreeToolsRefuseOutsideAllowDir(t *testing.T) {
	t.Parallel()

	tcs := map[string]struct {
		// setup adds the worktrees that the case needs, and it returns
		// the allowed directories and the repo of the call.
		setup func(t *testing.T, work string) ([]string, string)
	}{
		// The common git directory and the worktree lie under an
		// allowed directory, but the main checkout does not.
		"repo outside": {
			setup: func(t *testing.T, work string) ([]string, string) {
				t.Helper()

				return []string{filepath.Join(work, ".git"), filepath.Join(work, ".worktrees")}, work
			},
		},
		"common git directory outside": {
			setup: func(t *testing.T, work string) ([]string, string) {
				t.Helper()

				addWorktree(t, work, ".worktrees/b")

				return []string{filepath.Join(work, ".worktrees")}, filepath.Join(work, ".worktrees", "b")
			},
		},
		"worktree outside": {
			setup: func(t *testing.T, work string) ([]string, string) {
				t.Helper()

				return []string{filepath.Join(work, ".git")}, filepath.Join(work, ".git")
			},
		},
	}

	for name, tc := range tcs {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			t.Run("git_worktree_add", func(t *testing.T) {
				t.Parallel()

				_, work := initRepos(t, false, false)
				dirs, repo := tc.setup(t, work)
				allowDirs, err := resolveAllowDirs(dirs)
				require.NoError(t, err)

				h := &handler{allowDirs: allowDirs}

				result, _, err := h.handleWorktreeAdd(t.Context(), nil, WorktreeAddInput{
					Repo: repo, Path: ".worktrees/a", Branch: "a", CreateBranch: true,
				})
				require.NoError(t, err)
				require.True(t, result.IsError, resultText(t, result))
				assert.Contains(t, resultText(t, result), ErrDeniedDest.Error())
				assert.NoDirExists(t, filepath.Join(work, ".worktrees", "a"))
			})

			t.Run("git_worktree_remove", func(t *testing.T) {
				t.Parallel()

				_, work := initRepos(t, false, false)
				dirs, repo := tc.setup(t, work)
				allowDirs, err := resolveAllowDirs(dirs)
				require.NoError(t, err)

				h := &handler{allowDirs: allowDirs}

				result, _, err := h.handleWorktreeRemove(t.Context(), nil, WorktreeRemoveInput{
					Repo: repo, Path: ".worktrees/a", Force: true,
				})
				require.NoError(t, err)
				require.True(t, result.IsError, resultText(t, result))
				assert.Contains(t, resultText(t, result), ErrDeniedDest.Error())
			})
		})
	}
}

// addWorktree adds the worktree at path, relative to the main checkout
// work, on a new branch named after its last element. It uses a
// handler without allowed directories.
func addWorktree(t *testing.T, work, path string) {
	t.Helper()

	h := &handler{}

	result, _, err := h.handleWorktreeAdd(t.Context(), nil, WorktreeAddInput{
		Repo: work, Path: path, Branch: filepath.Base(path), CreateBranch: true,
	})
	require.NoError(t, err)
	require.False(t, result.IsError, resultText(t, result))
}

// git_worktree_add and git_worktree_remove refuse a repository whose
// config sets a key that names a command, or a key that changes how
// git connects to a remote. A checkout runs the filters of the config,
// and it can download objects. The error names every key, and it does
// not send the caller to git in Bash.
func TestWorktreeToolsRefuseConfigKeys(t *testing.T) {
	t.Parallel()

	keys := []string{
		"credential.helper",
		"remote.origin.uploadpack",
		"http.proxy",
		"remote.origin.proxy",
		"filter.x.clean",
		"filter.x.smudge",
		"filter.x.process",
		"merge.x.driver",
		"gpg.program",
		"lfs.extension.x.smudge",
		"lfs.customtransfer.x.path",
		"lfs.storage",
	}

	calls := map[string]func(h *handler, work string) (string, bool){
		"git_worktree_add": func(h *handler, work string) (string, bool) {
			result, _, err := h.handleWorktreeAdd(t.Context(), nil, WorktreeAddInput{
				Repo: work, Path: ".worktrees/a", Branch: "a", CreateBranch: true,
			})
			require.NoError(t, err)

			return resultText(t, result), result.IsError
		},
		"git_worktree_remove": func(h *handler, work string) (string, bool) {
			result, _, err := h.handleWorktreeRemove(t.Context(), nil, WorktreeRemoveInput{
				Repo: work, Path: ".worktrees/a", Force: true,
			})
			require.NoError(t, err)

			return resultText(t, result), result.IsError
		},
	}

	for name, call := range calls {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			_, work := initRepos(t, false, false)
			script, marker := markerScript(t)

			for _, key := range keys {
				setConfig(t, work, key, script)
			}

			text, isError := call(&handler{}, work)
			require.True(t, isError, "the tool must refuse the repository")
			requireNotRun(t, marker)

			// The error names the keys of a remote first.
			want := slices.Concat(
				[]string{"credential.helper", "remote.origin.uploadpack", "http.proxy", "remote.origin.proxy"},
				keys[4:],
			)
			assert.Contains(t, text, ErrDeniedConfig.Error()+": the repository sets "+strings.Join(want, ", ")+".")
			assert.True(t, strings.HasSuffix(text, removeKeyAdvice), text)
			assert.NotContains(t, text, script, "the message must name the keys, never their values")
			assert.NoDirExists(t, filepath.Join(work, ".worktrees"))
		})
	}
}

// git_worktree_add and git_worktree_remove refuse a conditional
// include in the config of the repository. git reads the included file
// with the git directory and the branch of the worktree, so the
// listing of the main checkout lacks the filter that the file defines.
func TestWorktreeToolsRefuseConditionalInclude(t *testing.T) {
	t.Parallel()

	_, work := initRepos(t, false, false)
	script, marker := markerScript(t)

	included := filepath.Join(t.TempDir(), "filter.cfg")
	require.NoError(t, os.WriteFile(included, []byte(configText("filter.x.smudge", script)+
		configText("filter.x.clean", script)), 0o644))
	require.NoError(t, os.MkdirAll(filepath.Join(work, ".git", "info"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(work, ".git", "info", "attributes"), []byte("* filter=x\n"), 0o644))

	setConfig(t, work,
		"includeIf.gitdir:**/worktrees/**.path", included,
		"includeIf.onbranch:a.path", included,
	)

	want := ErrDeniedConfig.Error() +
		": the repository sets includeif.gitdir:**/worktrees/**.path, includeif.onbranch:a.path."
	h := &handler{}

	result, _, err := h.handleWorktreeAdd(t.Context(), nil, WorktreeAddInput{
		Repo: work, Path: ".worktrees/a", Branch: "a", CreateBranch: true,
	})
	require.NoError(t, err)
	require.True(t, result.IsError, resultText(t, result))
	assert.Contains(t, resultText(t, result), want)

	result, _, err = h.handleWorktreeRemove(t.Context(), nil, WorktreeRemoveInput{
		Repo: work, Path: ".worktrees/a",
	})
	require.NoError(t, err)
	require.True(t, result.IsError, resultText(t, result))
	assert.Contains(t, resultText(t, result), want)

	requireNotRun(t, marker)
	assert.NoDirExists(t, filepath.Join(work, ".worktrees"))
}

// git_worktree_remove reads the config of the worktree that it
// removes. The status of a removal reads the worktree config of that
// worktree, which the listing of the main checkout lacks.
func TestWorktreeRemoveReadsWorktreeConfig(t *testing.T) {
	t.Parallel()

	_, work := initRepos(t, false, false)
	h := &handler{}

	result, _, err := h.handleWorktreeAdd(t.Context(), nil, WorktreeAddInput{
		Repo: work, Path: ".worktrees/a", Branch: "a", CreateBranch: true,
	})
	require.NoError(t, err)
	require.False(t, result.IsError, resultText(t, result))

	script, marker := markerScript(t)

	setConfig(t, work, "extensions.worktreeConfig", "true")
	require.NoError(t, os.WriteFile(filepath.Join(work, ".git", "worktrees", "a", "config.worktree"),
		[]byte(configText("filter.x.clean", script)), 0o644))

	result, _, err = h.handleWorktreeRemove(t.Context(), nil, WorktreeRemoveInput{
		Repo: work, Path: ".worktrees/a",
	})
	require.NoError(t, err)
	require.True(t, result.IsError, resultText(t, result))
	assert.Contains(t, resultText(t, result), ErrDeniedConfig.Error()+": the repository sets filter.x.clean.")
	requireNotRun(t, marker)
	assert.DirExists(t, filepath.Join(work, ".worktrees", "a"))
}

// git_worktree_remove removes a worktree whose directory is missing,
// which git lists as prunable. git does not read the status of such a
// worktree, so the result does not name the post-index-change hook.
func TestWorktreeRemoveMissingDir(t *testing.T) {
	t.Parallel()

	_, work := initRepos(t, false, false)
	h := &handler{}

	script, marker := markerScript(t)
	writeHook(t, work, "post-index-change", "#!/bin/sh\nexec '"+script+"'\n")

	result, _, err := h.handleWorktreeAdd(t.Context(), nil, WorktreeAddInput{
		Repo: work, Path: ".worktrees/a", Branch: "a", CreateBranch: true,
	})
	require.NoError(t, err)
	require.False(t, result.IsError, resultText(t, result))
	require.NoError(t, os.RemoveAll(filepath.Join(work, ".worktrees", "a")))

	result, _, err = h.handleWorktreeRemove(t.Context(), nil, WorktreeRemoveInput{
		Repo: work, Path: ".worktrees/a",
	})
	require.NoError(t, err)
	require.False(t, result.IsError, resultText(t, result))
	requireNotRun(t, marker)

	text := resultText(t, result)
	assert.Contains(t, text, "Removed the worktree ")
	assert.NotContains(t, text, "post-index-change")
	assert.NotContains(t, gitOut(t, "-C", work, "worktree", "list", "--porcelain"),
		string(filepath.Separator)+filepath.Join(".worktrees", "a"))
}
