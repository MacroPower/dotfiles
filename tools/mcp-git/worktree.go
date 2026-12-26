package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

var (
	// ErrWorktreeAdd wraps the underlying git worktree add failure.
	ErrWorktreeAdd = errors.New("git worktree add failed")

	// ErrWorktreeRemove wraps the underlying git worktree remove
	// failure.
	ErrWorktreeRemove = errors.New("git worktree remove failed")

	// ErrMissingPath is returned when the path field is empty.
	ErrMissingPath = errors.New("path is required")

	// ErrDeniedWorktreePath is returned when a worktree path does not
	// name a directory directly inside a worktree directory of the
	// main checkout. It is also returned for a path that passes
	// through a symbolic link below the main checkout.
	ErrDeniedWorktreePath = errors.New("worktree path is denied")

	// ErrNoMainCheckout is returned when the common git directory of a
	// repository is not the .git directory of a main checkout, as in a
	// bare repository.
	ErrNoMainCheckout = errors.New("repository has no main checkout")

	// ErrWorktreeTarget is returned when a git_worktree_add call names
	// neither a branch nor a start commit, or names them in a
	// combination that the tool does not take.
	ErrWorktreeTarget = errors.New("worktree target is invalid")

	// worktreeDirs names each directory that holds the linked
	// worktrees of a repository, relative to its main checkout.
	// workmux creates its worktrees in .worktrees, and Claude Code
	// creates its worktrees in .claude/worktrees.
	worktreeDirs = []string{checkoutDir, filepath.Join(".claude", "worktrees")}

	// addHookEvents names each hook event that git worktree add
	// fires. The checkout of the new worktree writes its index and
	// fires post-checkout, and each ref update fires
	// reference-transaction.
	addHookEvents = []string{"post-checkout", "post-index-change", "reference-transaction"}

	// removeHookEvents names each hook event that git worktree remove
	// fires without --force. git reads the status of the worktree
	// first, and the status can write the index of the worktree.
	removeHookEvents = []string{"post-index-change"}
)

// WorktreeAddInput is the JSON input schema for the git_worktree_add
// tool.
type WorktreeAddInput struct {
	Repo   string `json:"repo"            jsonschema:"Path to an existing local git repository: its main checkout or one of its linked worktrees"`
	Path   string `json:"path"            jsonschema:"Path of the new worktree, directly inside .worktrees/ or .claude/worktrees/ of the main checkout. A relative path starts at the main checkout"`
	Branch string `json:"branch,omitzero" jsonschema:"Branch to check out in the new worktree, or to create when create_branch is set"`
	Start  string `json:"start,omitzero"  jsonschema:"Commit to start from. With create_branch, the new branch starts there. Without branch, the worktree checks out start on a detached HEAD"`

	// TimeoutSeconds overrides the server default for this call.
	// Zero means the server default, and a call cannot disable the
	// timeout.
	TimeoutSeconds int `json:"timeout_seconds,omitzero" jsonschema:"Timeout of this call in seconds. 0 means the server default, which is 600 unless the server runs with another --timeout. A call that waits for another call on the same repository can take longer"`

	CreateBranch bool `json:"create_branch,omitzero" jsonschema:"Create branch at start, or at the HEAD of repo when start is empty. Fails when the branch exists"`

	// noCheckout makes the worktree without a checkout of files. Only
	// git_clone sets it, and the git_worktree_add tool does not take
	// it.
	noCheckout bool
}

// WorktreeRemoveInput is the JSON input schema for the
// git_worktree_remove tool.
type WorktreeRemoveInput struct {
	Repo  string `json:"repo"           jsonschema:"Path to an existing local git repository: its main checkout or one of its linked worktrees"`
	Path  string `json:"path"           jsonschema:"Path of the worktree to remove, directly inside .worktrees/ or .claude/worktrees/ of the main checkout. A relative path starts at the main checkout"`
	Force bool   `json:"force,omitzero" jsonschema:"Remove the worktree even when it holds changes or untracked files, and lose them"`

	// TimeoutSeconds overrides the server default for this call.
	// Zero means the server default, and a call cannot disable the
	// timeout.
	TimeoutSeconds int `json:"timeout_seconds,omitzero" jsonschema:"Timeout of this call in seconds. 0 means the server default, which is 600 unless the server runs with another --timeout. A call that waits for another call on the same repository can take longer"`
}

// worktreeOp describes one git worktree subcommand.
type worktreeOp struct {
	// args returns the git args after "-C <repo>" for the worktree at
	// the absolute path target.
	args func(target string) []string

	repo string // local repository path, checked against allowDirs
	path string // worktree path of the call, as [resolveWorktreePath] reads it

	// branch names a branch that must exist before git runs, or "" for
	// none.
	branch string

	// hookEvents names each hook event that the subcommand skips. The
	// output of a successful command ends with a note that names each
	// hook of these events, followed by hookAdvice.
	hookAdvice string
	hookEvents []string

	timeout int // per-call timeout override in seconds

	// inTarget is set for a subcommand that runs git commands in an
	// existing worktree. runWorktree then reads the config and the
	// hooks of that worktree. When the directory of the worktree is
	// missing, runWorktree reads them in repo, and the output does not
	// name a hook.
	inTarget bool
}

func (h *handler) handleWorktreeAdd(
	ctx context.Context,
	_ *mcp.CallToolRequest,
	input WorktreeAddInput,
) (*mcp.CallToolResult, any, error) {
	inputErr := checkWorktreeInputs(input.Repo, input.Path)
	if inputErr == nil {
		inputErr = checkWorktreeTarget(input)
	}

	if inputErr != nil {
		return toolError(inputErr), nil, nil
	}

	op := worktreeOp{
		repo:    input.Repo,
		path:    input.Path,
		timeout: input.TimeoutSeconds,
		args: func(target string) []string {
			return buildWorktreeAddArgs(target, input)
		},
		hookEvents: addHookEvents,
		hookAdvice: "Run the steps of each hook in Bash, in the new worktree.",
	}

	// git checks out any commit that the branch input names. A branch
	// that exists only on a remote becomes a new branch that tracks
	// it, and a tag or a commit hash gets a detached HEAD.
	if !input.CreateBranch {
		op.branch = input.Branch
	}

	target, out, err := h.runWorktree(ctx, op)
	if err != nil {
		return toolError(fmt.Errorf("%w: %w", ErrWorktreeAdd, err)), nil, nil
	}

	return remoteResult(
		fmt.Sprintf("Added the worktree %s to %s", target, input.Repo),
		out,
	), nil, nil
}

func (h *handler) handleWorktreeRemove(
	ctx context.Context,
	_ *mcp.CallToolRequest,
	input WorktreeRemoveInput,
) (*mcp.CallToolResult, any, error) {
	inputErr := checkWorktreeInputs(input.Repo, input.Path)
	if inputErr != nil {
		return toolError(inputErr), nil, nil
	}

	op := worktreeOp{
		repo:     input.Repo,
		path:     input.Path,
		timeout:  input.TimeoutSeconds,
		inTarget: true,
		args: func(target string) []string {
			return buildWorktreeRemoveArgs(target, input)
		},
	}

	// git worktree remove --force does not read the status of the
	// worktree, so it does not fire a hook. runWorktree drops the
	// events when the directory of the worktree is missing.
	if !input.Force {
		op.hookEvents = removeHookEvents
	}

	target, out, err := h.runWorktree(ctx, op)
	if err != nil {
		return toolError(fmt.Errorf("%w: %w", ErrWorktreeRemove, err)), nil, nil
	}

	return remoteResult(
		fmt.Sprintf("Removed the worktree %s from %s", target, input.Repo),
		out,
	), nil, nil
}

// checkWorktreeInputs validates the fields that the worktree tools
// share: the repository path and the worktree path.
func checkWorktreeInputs(repo, path string) error {
	err := checkRepoInput(repo)
	if err != nil {
		return err
	}

	if path == "" {
		return ErrMissingPath
	}

	return nil
}

// checkWorktreeTarget verifies that input names what the new worktree
// checks out in a form that the tool takes. The call names a branch to
// check out, a branch to create, or a start commit for a detached
// HEAD. A branch is a plain name, as [checkRefName] requires. A branch
// to check out must also exist, which [handler.runWorktree] checks.
func checkWorktreeTarget(input WorktreeAddInput) error {
	switch {
	case input.Branch == "" && input.CreateBranch:
		return fmt.Errorf("%w: create_branch needs a branch", ErrWorktreeTarget)
	case input.Branch == "" && input.Start == "":
		return fmt.Errorf("%w: name a branch or a start commit", ErrWorktreeTarget)
	case input.Branch != "" && !input.CreateBranch && input.Start != "":
		return fmt.Errorf("%w: start needs create_branch when the call names a branch", ErrWorktreeTarget)
	}

	if input.Branch != "" {
		return checkRefName(input.Branch)
	}

	return nil
}

// buildWorktreeAddArgs converts a [WorktreeAddInput] into the argument
// list for git worktree add, which adds the worktree at the absolute
// path target. [checkWorktreeTarget] must accept input.
//
// The path and the commit come after "--", so git reads neither as an
// option. -b never moves a branch that exists, and the list never
// holds -B or --force. With noCheckout, git does not write any file
// into the new worktree.
func buildWorktreeAddArgs(target string, input WorktreeAddInput) []string {
	args := []string{gitWorktree, "add"}
	if input.noCheckout {
		args = append(args, "--no-checkout")
	}

	switch {
	case input.CreateBranch:
		args = append(args, "-b", input.Branch, "--", target)
		if input.Start != "" {
			args = append(args, input.Start)
		}

		return args

	case input.Branch != "":
		return append(args, "--", target, input.Branch)
	default:
		return append(args, "--detach", "--", target, input.Start)
	}
}

// buildWorktreeRemoveArgs converts a [WorktreeRemoveInput] into the
// argument list for git worktree remove, which removes the worktree at
// the absolute path target. git worktree remove deletes the files and
// the git directory of the worktree, and it keeps the branch of the
// worktree.
func buildWorktreeRemoveArgs(target string, input WorktreeRemoveInput) []string {
	args := []string{gitWorktree, "remove"}
	if input.Force {
		args = append(args, "--force")
	}

	return append(args, "--", target)
}

// runWorktree validates the repository and the worktree path of op,
// bounds the call by the effective timeout, and locks the common git
// directory of the repository. It then runs the git command of op, and
// it returns the absolute path of the worktree and the combined output
// of git.
//
// The repository, its common git directory, and the worktree must lie
// under an allowed directory. runWorktree reads the paths of the
// repository with [readRepoPaths], and it finds the main checkout with
// [mainCheckout]. [resolveWorktreePath] confines the worktree to a
// directory of worktreeDirs.
//
// git runs with the privileges of the server, outside the sandbox of
// the caller, and the caller can write the git config of the
// repository. runWorktree therefore refuses a repository whose config
// sets a key that [repoConfig.checkWorktree] refuses. A git worktree
// remove reads the status in the worktree that it removes, with the
// config of that worktree. That config adds the worktree config of the
// worktree. For an op with inTarget, runWorktree therefore reads the
// config and the hooks in the worktree when its directory exists. git
// does not read the status of a worktree whose directory is missing,
// so the output of such a removal does not name a hook.
//
// The options of [guardOptions] and [hookOptions] turn off the hooks
// and the commands of the fixed keys. git passes those options on to
// each git command that git worktree add starts, such as the checkout
// of the new worktree.
//
// git_clone also adds and removes its checkouts with runWorktree.
func (h *handler) runWorktree(ctx context.Context, op worktreeOp) (string, string, error) {
	if d := h.effectiveTimeout(op.timeout); d > 0 {
		var cancel context.CancelFunc

		ctx, cancel = context.WithTimeout(ctx, d)
		defer cancel()
	}

	abs, err := filepath.Abs(op.repo)
	if err != nil {
		return "", "", fmt.Errorf("resolving repo path: %w", err)
	}

	err = h.checkDest(abs)
	if err != nil {
		return "", "", err
	}

	paths, err := readRepoPaths(ctx, abs)
	if err != nil {
		return "", "", err
	}

	err = h.checkDest(paths.commonDir)
	if err != nil {
		return "", "", err
	}

	root, err := mainCheckout(paths.commonDir)
	if err != nil {
		return "", "", err
	}

	target, err := resolveWorktreePath(root, op.path)
	if err != nil {
		return "", "", err
	}

	err = h.checkDest(target)
	if err != nil {
		return "", "", err
	}

	cleanup, err := acquireLock(filepath.Join(paths.commonDir, "mcp-git"))
	if err != nil {
		return "", "", err
	}
	defer cleanup()

	configDir := abs

	if op.inTarget {
		info, err := os.Lstat(target)
		if err == nil && info.IsDir() {
			configDir = target
		} else {
			// git does not read the status, so it does not fire a hook.
			op.hookEvents = nil
		}
	}

	if op.branch != "" {
		err = checkBranchExists(ctx, abs, op.branch)
		if err != nil {
			return "", "", err
		}
	}

	var note string

	if len(op.hookEvents) > 0 {
		note, err = skippedHookNote(ctx, configDir, op.hookEvents, op.hookAdvice)
		if err != nil {
			return "", "", err
		}
	}

	// The config is read last, so that the caller has the least time
	// to change it before git reads it.
	cfg, err := readRepoConfig(ctx, configDir)
	if err != nil {
		return "", "", err
	}

	err = cfg.checkWorktree()
	if err != nil {
		return "", "", err
	}

	opts := slices.Concat(h.credentialArgs(), guardOptions(), hookOptions(cfg.hooks), []string{"-C", abs})

	out, err := h.runGit(ctx, slices.Concat(opts, op.args(target))...)
	if err != nil {
		return "", "", err
	}

	out = truncateOutput(out)

	if note != "" {
		out = strings.TrimSpace(out + "\n\n" + note)
	}

	return target, out, nil
}

// checkBranchExists returns an error that wraps [ErrWorktreeTarget]
// when the repository at repo has no local branch with the name
// branch.
func checkBranchExists(ctx context.Context, repo, branch string) error {
	_, err := gitValue(ctx, "-C", repo, "show-ref", "--verify", "--quiet", "refs/heads/"+branch)
	if err == nil {
		return nil
	}

	// git show-ref --verify exits 1 when the ref does not exist.
	var exitErr *exec.ExitError

	if errors.As(err, &exitErr) && exitErr.ExitCode() == 1 {
		return fmt.Errorf("%w: the branch %s does not exist. Set create_branch to create it", ErrWorktreeTarget, branch)
	}

	if errors.Is(err, ErrTimeout) {
		return err
	}

	return fmt.Errorf("reading the branch %s: %w", branch, err)
}

// mainCheckout returns the main checkout of the repository whose
// common git directory is commonDir. The main checkout is the
// directory that holds commonDir, and commonDir must have the name
// .git. A bare repository, a submodule, and a repository of git init
// --separate-git-dir have no such directory.
//
// The main checkout must lie outside every git directory, as
// [enclosingGitDir] finds it. The caller cannot then make git write a
// worktree into a git directory whose hooks it cannot write.
func mainCheckout(commonDir string) (string, error) {
	if filepath.Base(commonDir) != ".git" {
		return "", fmt.Errorf("%w: the common git directory %s is not a .git directory", ErrNoMainCheckout, commonDir)
	}

	root := filepath.Dir(commonDir)

	if enclosing := enclosingGitDir(root); enclosing != "" {
		return "", fmt.Errorf("%w: the main checkout %s lies inside the git directory %s",
			ErrNoMainCheckout, root, enclosing)
	}

	return root, nil
}

// resolveWorktreePath returns the absolute path of the worktree that
// path names in the repository whose main checkout is root. A relative
// path starts at root. The worktree must be a directory directly
// inside one of worktreeDirs, and its name must not be .git in any
// case.
//
// resolveWorktreePath refuses a path with a ".." segment, and a path
// that passes through a symbolic link below root, as
// [checkWorktreeLinks] decides. An absolute path can spell root
// through a symbolic link above root, such as /tmp on macOS, and
// [spellsRoot] accepts such a spelling. The returned path spells root
// as git prints it.
func resolveWorktreePath(root, path string) (string, error) {
	if slices.Contains(strings.Split(filepath.ToSlash(path), "/"), "..") {
		return "", fmt.Errorf("%w: %s has a .. segment", ErrDeniedWorktreePath, path)
	}

	abs := filepath.Clean(path)
	if !filepath.IsAbs(abs) {
		abs = filepath.Join(root, abs)
	}

	name := filepath.Base(abs)
	parent := filepath.Dir(abs)

	for _, dir := range worktreeDirs {
		base, found := strings.CutSuffix(parent, string(filepath.Separator)+dir)
		if !found || !spellsRoot(base, root) {
			continue
		}

		if strings.EqualFold(name, ".git") {
			return "", fmt.Errorf("%w: a worktree must not have the name %s", ErrDeniedWorktreePath, name)
		}

		target := filepath.Join(root, dir, name)

		err := checkWorktreeLinks(root, target)
		if err != nil {
			return "", err
		}

		return target, nil
	}

	allowed := make([]string, 0, len(worktreeDirs))
	for _, dir := range worktreeDirs {
		allowed = append(allowed, filepath.Join(root, dir))
	}

	return "", fmt.Errorf("%w: %s must name a directory directly inside %s",
		ErrDeniedWorktreePath, path, strings.Join(allowed, " or "))
}

// spellsRoot reports whether the absolute path base names the
// directory root, and whether the OS reaches root from base without a
// symbolic link below root. base is the spelling of root in a worktree
// path. A symbolic link above root, such as /tmp on macOS, can lead to
// root. A link inside root lies below root for this check. spellsRoot
// reports false for a spelling that the OS resolves through such a
// link.
func spellsRoot(base, root string) bool {
	if base == root {
		return true
	}

	if !sameDir(base, root) {
		return false
	}

	// The OS reads every element of base except the last before it
	// reaches root. A link below root therefore leaves the directory
	// of base inside root.
	parent, err := filepath.EvalSymlinks(filepath.Dir(base))
	if err != nil {
		return false
	}

	realRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		return false
	}

	rel, err := filepath.Rel(realRoot, parent)

	return err == nil && !filepath.IsLocal(rel)
}

// checkWorktreeLinks returns an error that wraps
// [ErrDeniedWorktreePath] when an element of target below root is a
// symbolic link. target is a path inside root. git follows a link in a
// path, so a link there can lead git to write the worktree outside
// root, or to delete another directory. An element that does not exist
// ends the check, because no element after it exists.
func checkWorktreeLinks(root, target string) error {
	rel, err := filepath.Rel(root, target)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrDeniedWorktreePath, err)
	}

	path := root

	for elem := range strings.SplitSeq(rel, string(filepath.Separator)) {
		path = filepath.Join(path, elem)

		info, err := os.Lstat(path)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}

		if err != nil {
			return fmt.Errorf("%w: %w", ErrDeniedWorktreePath, err)
		}

		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("%w: %s is a symbolic link", ErrDeniedWorktreePath, path)
		}
	}

	return nil
}
