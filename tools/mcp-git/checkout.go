package main

import (
	"cmp"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	// checkoutDir names the directory of a shared clone that holds the
	// checkouts of git_clone. It is also one of the directories that
	// the worktree tools accept.
	checkoutDir = ".worktrees"

	// checkoutNameLength is the number of characters in a checkout name
	// that [newCheckoutName] makes.
	checkoutNameLength = 8

	// fetchedRef is the ref of a shared clone that holds what the last
	// fetch of git_clone got. Only git_clone writes it, and it does so
	// under the flock of the destination. The clone has one FETCH_HEAD,
	// which git_fetch and git fetch in Bash also write, so git_clone
	// does not read FETCH_HEAD.
	fetchedRef = "refs/mcp-git/fetched"

	// unshallowFlag is the git fetch option that makes a shallow clone
	// full.
	unshallowFlag = "--unshallow"

	// depthFlag is the git fetch option that limits the history to a
	// number of commits.
	depthFlag = "--depth"
)

var (
	// ErrDeniedCheckout is returned when the checkout input is not a
	// name that git_clone takes.
	ErrDeniedCheckout = errors.New("checkout name is invalid")

	// ErrNotCheckout is returned when the directory of a checkout name
	// is not the linked worktree of that name in the shared clone.
	ErrNotCheckout = errors.New("directory is not a checkout of the clone")

	// ErrBadBoundary is returned when the shallow file of a clone holds
	// a line that is not a commit ID.
	ErrBadBoundary = errors.New("shallow file is malformed")

	// ErrDirtyCheckout is returned when the checkout that a call names
	// holds uncommitted changes.
	ErrDirtyCheckout = errors.New("checkout holds uncommitted changes")

	// commitIDPattern matches the SHA-1 and the SHA-256 ID of a commit.
	commitIDPattern = regexp.MustCompile(`^(?:[0-9a-f]{40}|[0-9a-f]{64})$`)
)

// checkout describes the checkout that a git_clone call returns.
type checkout struct {
	name   string // name of the directory under checkoutDir
	path   string // absolute path, spelled from the dest of the call
	commit string // commit that the call checked out
}

// checkCheckoutName verifies that name is empty or one path segment
// that starts with neither '-' nor '.'. A name that starts with '.'
// includes "..", and ".git" in any case, which git_worktree_add also
// refuses.
func checkCheckoutName(name string) error {
	if strings.ContainsRune(name, filepath.Separator) ||
		strings.HasPrefix(name, "-") ||
		strings.HasPrefix(name, ".") {
		return fmt.Errorf("%w: %q must be one path segment that does not start with '-' or '.'",
			ErrDeniedCheckout, name)
	}

	return nil
}

// newCheckoutName returns a name from generate that names nothing in
// the checkout directory of the clone whose main checkout is root.
//
// The server makes the name because nothing else keeps it unique.
// Every agent of a session shares one server process, so the server
// cannot tell them apart.
func newCheckoutName(root string, generate func() string) (string, error) {
	for {
		name := generate()

		_, err := os.Lstat(filepath.Join(root, checkoutDir, name))
		if errors.Is(err, os.ErrNotExist) {
			return name, nil
		}

		if err != nil {
			return "", fmt.Errorf("choosing a checkout name: %w", err)
		}
	}
}

// randomCheckoutName returns random lowercase letters and digits.
func randomCheckoutName() string {
	return strings.ToLower(rand.Text()[:checkoutNameLength])
}

// syncCheckout fetches into the shared clone at input.Dest, and it puts
// the checkout of the caller at the fetched commit. input.Dest holds
// the absolute path of the clone, and the caller must hold its flock.
//
// The fetch runs through [handler.runRemote], with the arguments of
// [cloneFetchArgs]. After a fetch with a depth, syncCheckout runs
// [restoreHistory], also when the fetch fails, because git can fail
// after it wrote the shallow file.
//
// syncCheckout never updates the main checkout, and it does not write
// any checkout of another name. It runs git worktree prune after the
// fetch, so that a checkout directory that someone deleted does not
// block its name. It refuses a sparse path as [handler.checkSparseDirs]
// does, before it changes a checkout.
//
// A call that does not name a checkout gets a new one. A checkout
// that does not exist passes through [handler.addCheckout], and one
// that exists passes through [handler.moveCheckout].
func (h *handler) syncCheckout(ctx context.Context, input CloneInput) (checkout, error) {
	var (
		unshallow bool
		parented  map[string]struct{}
	)

	_, err := h.runRemote(ctx, remoteOp{
		repo:    input.Dest,
		remote:  defaultRemote,
		timeout: input.TimeoutSeconds,
		buildArgs: func(ctx context.Context, repo string) ([]string, error) {
			args, err := cloneFetchArgs(ctx, repo, input)
			if err != nil {
				return nil, err
			}

			unshallow = slices.Contains(args, unshallowFlag)

			if slices.Contains(args, depthFlag) {
				parented, err = parentedCommits(ctx, repo)
			}

			return args, err
		},
		after: func(commonDir string) error {
			return restoreHistory(commonDir, parented)
		},
	})
	if err != nil {
		// Another caller can have made the clone shallow, so this caller
		// might not know why the fetch takes so long. git does not
		// resume the download, so a retry starts it from the beginning.
		if unshallow && errors.Is(err, ErrTimeout) {
			return checkout{}, fmt.Errorf("fetching into %s: %w. The clone is shallow, "+
				"and a call without a depth fetches the full history. "+
				"Pass a larger timeout_seconds, or pass a depth to keep the clone shallow",
				input.Dest, err)
		}

		return checkout{}, fmt.Errorf("fetching into %s: %w", input.Dest, err)
	}

	paths, err := readRepoPaths(ctx, input.Dest)
	if err != nil {
		return checkout{}, err
	}

	root, err := mainCheckout(paths.commonDir)
	if err != nil {
		return checkout{}, err
	}

	// The checkouts go into the main checkout, which must be dest.
	// A .git directory that is a symbolic link leads elsewhere.
	if !sameDir(root, input.Dest) {
		return checkout{}, fmt.Errorf("%w: the git directory of %s is %s",
			ErrNoMainCheckout, input.Dest, paths.commonDir)
	}

	// ^{commit} peels an annotated tag to its commit.
	commit, err := gitValue(ctx, "-C", input.Dest, "rev-parse", "--verify", fetchedRef+"^{commit}")
	if err != nil {
		return checkout{}, fmt.Errorf("resolving the fetched commit of %s: %w", input.Dest, err)
	}

	err = h.checkSparseDirs(ctx, root, paths.commonDir, commit, input.SparsePaths)
	if err != nil {
		return checkout{}, err
	}

	err = h.pruneCheckouts(ctx, root, paths.commonDir)
	if err != nil {
		return checkout{}, fmt.Errorf("pruning the worktrees of %s: %w", input.Dest, err)
	}

	name := input.Checkout
	if name == "" {
		name, err = newCheckoutName(root, randomCheckoutName)
		if err != nil {
			return checkout{}, err
		}
	}

	target, err := resolveWorktreePath(root, filepath.Join(checkoutDir, name))
	if err != nil {
		return checkout{}, err
	}

	err = h.checkDest(target)
	if err != nil {
		return checkout{}, err
	}

	_, err = os.Lstat(target)

	switch {
	case errors.Is(err, os.ErrNotExist):
		err = h.addCheckout(ctx, input, paths.commonDir, target, commit)
	case err == nil:
		err = h.moveCheckout(ctx, input, paths.commonDir, target, commit)
	}

	if err != nil {
		return checkout{}, err
	}

	return checkout{name: name, path: filepath.Join(input.Dest, checkoutDir, name), commit: commit}, nil
}

// cloneFetchArgs returns the arguments of the git fetch that a
// git_clone call runs in the shared clone at repo. The fetch stores
// the branch or the tag that the call names in fetchedRef, or the HEAD
// of the remote when the call names neither. A fetch by name works in
// a clone of one branch or of one tag.
//
// The fetch takes the depth of the call only in a shallow clone. In a
// full clone, git fetch --depth makes the clone shallow, and every
// caller then sees a part of the history. In a shallow clone, the
// option can also cut off history that the clone holds, and
// [restoreHistory] then restores it.
//
// A call without a depth expects the full history. In a clone that an
// earlier call made shallow, the fetch therefore takes --unshallow,
// which makes the clone full. git refuses that option in a full clone.
//
// --no-prune wins over fetch.prune and remote.origin.prune. With
// either key set, git takes fetchedRef for a stale ref when the call
// names a branch or a tag by its short name. git then deletes the ref
// in the same fetch, and the fetch fails or does not leave a ref.
//
// The list always holds the options of [fetchGuardArgs].
func cloneFetchArgs(ctx context.Context, repo string, input CloneInput) ([]string, error) {
	args := append([]string{"fetch"}, fetchGuardArgs()...)
	args = append(args, "--no-prune")

	shallow, err := gitValue(ctx, "-C", repo, "rev-parse", "--is-shallow-repository")
	if err != nil {
		return nil, fmt.Errorf("checking whether %s is shallow: %w", repo, err)
	}

	switch {
	case shallow != "true":
	case input.Depth > 0:
		args = append(args, depthFlag, strconv.Itoa(input.Depth))
	default:
		args = append(args, unshallowFlag)
	}

	name := cmp.Or(input.Branch, "HEAD")

	return append(args, "--", defaultRemote, "+"+name+":"+fetchedRef), nil
}

// parentedCommits returns the ID of each commit whose parents the
// shallow clone at repo holds. It reads the history of every ref and of
// the HEAD of every checkout. git shows a commit at the boundary of a
// shallow clone without parents, so the result leaves it out.
//
// A ref whose commit the clone lacks has no history to keep, so
// --ignore-missing skips it.
//
// parentedCommits runs before [handler.runRemote] checks the git config
// of the repository. In a partial clone, git fetches a missing object
// from the promisor remote, and that fetch runs the commands that the
// config names. --no-lazy-fetch turns that fetch off.
func parentedCommits(ctx context.Context, repo string) (map[string]struct{}, error) {
	out, err := gitValue(ctx, "--no-lazy-fetch", "-C", repo,
		"rev-list", "--ignore-missing", "--all", "--min-parents=1")
	if err != nil {
		return nil, fmt.Errorf("reading the history of %s: %w", repo, err)
	}

	commits := make(map[string]struct{})

	for commit := range strings.SplitSeq(out, "\n") {
		commits[commit] = struct{}{}
	}

	return commits, nil
}

// restoreHistory restores the history that a git fetch with --depth cut
// off in the shallow clone whose common git directory is commonDir.
// parented holds the result of [parentedCommits] from before the fetch.
// It is nil after a fetch without --depth, which never cuts history off.
//
// The shallow file lists the commits at the boundary of the history,
// and git shows each of them without parents. Every checkout of the
// clone shares the file. git fetch --depth adds each commit that lies
// the depth away from the fetched commit, although the clone already
// holds its parents. A checkout of another caller then loses the
// history behind that commit. restoreHistory therefore removes each
// commit of parented from the file. The clone still holds the objects,
// because git fetch does not delete them.
//
// restoreHistory writes the file as git does. It writes shallow.lock,
// which must not exist, and renames it. git deletes the shallow file of
// a full clone, so restoreHistory deletes a file without a commit.
func restoreHistory(commonDir string, parented map[string]struct{}) error {
	if parented == nil {
		return nil
	}

	path := filepath.Join(commonDir, "shallow")

	_, cut, err := readBoundary(path, parented)
	if err == nil && cut {
		err = rewriteBoundary(path, parented)
	}

	if err != nil {
		return fmt.Errorf("the fetch can have cut off history of the other checkouts, "+
			"and a call without a depth fetches the full history: %w", err)
	}

	return nil
}

// rewriteBoundary removes each commit of parented from the shallow file
// at path, under the lock file of git.
func rewriteBoundary(path string, parented map[string]struct{}) error {
	lockPath := path + ".lock"

	//nolint:gosec // G302: git gives the shallow file the same mode.
	lockFile, err := os.OpenFile(lockPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return fmt.Errorf("locking the shallow file: %w", err)
	}

	// git in Bash can have changed the file before the lock.
	boundary, cut, err := readBoundary(path, parented)
	if err == nil {
		_, err = lockFile.WriteString(boundary)
	}

	err = errors.Join(err, lockFile.Close())

	switch {
	case err != nil, !cut:
	case boundary == "":
		err = os.Remove(path)
	default:
		// The rename removes the lock file, so another git command can
		// hold a new one afterwards.
		err = os.Rename(lockPath, path)
		if err == nil {
			return nil
		}
	}

	return errors.Join(err, os.Remove(lockPath))
}

// readBoundary returns the text of the shallow file at path without the
// commits of parented, and it reports whether the file holds one of
// those commits. A clone without the file has no boundary.
//
// The caller can replace the file with a symbolic link to a file that
// only the server can read. readBoundary therefore refuses a line that
// is not a commit ID with [ErrBadBoundary], and the error does not hold
// the line.
func readBoundary(path string, parented map[string]struct{}) (string, bool, error) {
	content, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return "", false, nil
	}

	if err != nil {
		return "", false, fmt.Errorf("reading the shallow file: %w", err)
	}

	var (
		boundary strings.Builder
		cut      bool
	)

	for line := range strings.Lines(string(content)) {
		commit := strings.TrimSuffix(line, "\n")
		if !commitIDPattern.MatchString(commit) {
			return "", false, fmt.Errorf("%w: %s", ErrBadBoundary, path)
		}

		_, found := parented[commit]
		if found {
			cut = true

			continue
		}

		boundary.WriteString(commit + "\n")
	}

	return boundary.String(), cut, nil
}

// pruneCheckouts runs git worktree prune in the main checkout root of
// the clone whose common git directory is commonDir.
func (h *handler) pruneCheckouts(ctx context.Context, root, commonDir string) error {
	cleanup, err := acquireLock(ctx, filepath.Join(commonDir, "mcp-git"))
	if err != nil {
		return err
	}
	defer cleanup()

	cfg, err := readRepoConfig(ctx, root)
	if err != nil {
		return err
	}

	_, err = h.runGit(ctx, slices.Concat(guardOptions(), hookOptions(cfg.hooks), []string{
		"-C", root, gitWorktree, "prune",
	})...)

	return err
}

// checkSparseDirs refuses with [ErrDeniedSparsePath] a path of sparse
// that names a file or a submodule of commit. root and commonDir are
// those of [handler.pruneCheckouts].
//
// git sparse-checkout set refuses such a path only when the index of
// the checkout holds it. The index of a new checkout is empty, so git
// accepts the path there and writes other files. In an existing
// checkout, git refuses the path after the checkout moved.
//
// A path that commit does not hold passes, as it does for git.
// checkSparseDirs reads only trees, so it does not download a blob
// into a partial clone.
func (h *handler) checkSparseDirs(ctx context.Context, root, commonDir, commit string, sparse []string) error {
	// git ls-tree without a path lists the whole root.
	if len(sparse) == 0 {
		return nil
	}

	cleanup, err := acquireLock(ctx, filepath.Join(commonDir, "mcp-git"))
	if err != nil {
		return err
	}
	defer cleanup()

	cfg, err := readRepoConfig(ctx, root)
	if err != nil {
		return err
	}

	// In a clone that lacks trees, git ls-tree fetches them from origin,
	// so the config must pass the checks of a fetch.
	err = cfg.check(false)
	if err != nil {
		return err
	}

	listing, message, err := gitOutput(ctx, h.commandEnv(), slices.Concat(
		h.credentialArgs(), guardOptions(), hookOptions(cfg.hooks),
		[]string{"--literal-pathspecs", "-C", root, "ls-tree", "-z", commit, "--"}, sparse,
	)...)
	if err != nil {
		return fmt.Errorf("reading the tree of %s in %s: %w: %s", commit, root, err, truncateOutput(message))
	}

	// Each entry is "<mode> <type> <object>\t<path>". For a path that
	// ends with a slash, git lists the entries inside the directory,
	// and none of them equals the path.
	for entry := range strings.SplitSeq(listing, "\x00") {
		meta, path, found := strings.Cut(entry, "\t")
		if found && slices.Contains(sparse, path) && !strings.Contains(meta, " tree ") {
			return fmt.Errorf("%w: %q is not a directory in commit %s", ErrDeniedSparsePath, path, commit)
		}
	}

	return nil
}

// addCheckout adds the checkout at target to the shared clone, at
// commit. The worktree add runs through [handler.runWorktree] without
// a checkout of files, and [handler.populateCheckout] then writes the
// files.
//
// When a step after the worktree add fails, addCheckout removes the
// checkout, and the error says so. The checkout would otherwise keep
// an empty index, and [handler.moveCheckout] refuses such a checkout
// as one that holds changes.
func (h *handler) addCheckout(ctx context.Context, input CloneInput, commonDir, target, commit string) error {
	_, _, err := h.runWorktree(ctx, worktreeOp{
		repo:    input.Dest,
		path:    target,
		timeout: input.TimeoutSeconds,
		args: func(target string) []string {
			return buildWorktreeAddArgs(target, WorktreeAddInput{Start: commit, noCheckout: true})
		},
	})
	if err != nil {
		return fmt.Errorf("adding the checkout %s: %w: %w", target, ErrWorktreeAdd, err)
	}

	err = h.populateCheckout(ctx, input, commonDir, target)
	if err == nil {
		return nil
	}

	removeErr := h.removeCheckout(ctx, input.Dest, target)
	if removeErr != nil {
		return fmt.Errorf("filling the checkout %s: %w\n\n"+
			"git_clone could not remove the checkout, so remove it with git_worktree_remove and force: %w",
			target, err, removeErr)
	}

	return fmt.Errorf("filling the checkout %s: %w\n\ngit_clone removed the checkout", target, err)
}

// populateCheckout sets the sparse settings of the new checkout at
// target, and then it writes the files of its commit.
//
// git worktree add copies the sparse settings of the main checkout to
// a new worktree. A call that does not name a sparse input therefore
// turns the sparse checkout off, so that the checkout holds every file.
func (h *handler) populateCheckout(ctx context.Context, input CloneInput, commonDir, target string) error {
	cleanup, err := acquireLock(ctx, filepath.Join(commonDir, "mcp-git"))
	if err != nil {
		return err
	}
	defer cleanup()

	opts, err := h.checkoutOptions(ctx, target)
	if err != nil {
		return err
	}

	sparse := []string{"sparse-checkout", "disable"}
	if wantsSparse(input) {
		sparse = sparseSetArgs(input)
	}

	_, err = h.runGit(ctx, slices.Concat(opts, sparse)...)
	if err != nil {
		return fmt.Errorf("setting the sparse checkout: %w", err)
	}

	_, err = h.runGit(ctx, slices.Concat(opts, []string{"reset", "-q", "--hard", noRecurseSubmodules})...)
	if err != nil {
		return fmt.Errorf("writing the files: %w", err)
	}

	return nil
}

// moveCheckout moves the existing checkout at target to commit, on a
// detached HEAD. It refuses a directory that [checkCheckout] rejects
// with [ErrNotCheckout], and a checkout whose tracked files hold
// changes with [ErrDirtyCheckout]. When the call names a sparse input,
// moveCheckout then sets the sparse checkout. Otherwise the checkout
// keeps its sparse settings. When that step fails, the checkout
// remains at commit, and the error says so.
//
// git status does not look inside a submodule for changes, because git
// then runs there with the git config of the submodule. git checkout
// runs quietly for the same reason.
func (h *handler) moveCheckout(ctx context.Context, input CloneInput, commonDir, target, commit string) error {
	cleanup, err := acquireLock(ctx, filepath.Join(commonDir, "mcp-git"))
	if err != nil {
		return err
	}
	defer cleanup()

	err = checkCheckout(ctx, commonDir, target)
	if err != nil {
		return err
	}

	opts, err := h.checkoutOptions(ctx, target)
	if err != nil {
		return fmt.Errorf("checking the checkout %s: %w", target, err)
	}

	// Only stdout lists the changes. git writes warnings to stderr.
	status, message, err := gitOutput(ctx, h.commandEnv(), slices.Concat(opts, []string{
		"status", "--porcelain", "--untracked-files=no", "--ignore-submodules=dirty",
	})...)
	if err != nil {
		return fmt.Errorf("reading the status of the checkout %s: %w: %s", target, err, truncateOutput(message))
	}

	if status != "" {
		return fmt.Errorf("%w: %s: discard them, or omit checkout to get a new checkout",
			ErrDirtyCheckout, target)
	}

	_, err = h.runGit(ctx, slices.Concat(opts, []string{
		"checkout", "-q", noRecurseSubmodules, "--detach", commit,
	})...)
	if err != nil {
		return fmt.Errorf("checking out %s in the checkout %s: %w", commit, target, err)
	}

	if !wantsSparse(input) {
		return nil
	}

	_, err = h.runGit(ctx, slices.Concat(opts, sparseSetArgs(input))...)
	if err != nil {
		return fmt.Errorf("setting the sparse checkout of %s, which is now at %s: %w", target, commit, err)
	}

	return nil
}

// checkCheckout returns an error that wraps [ErrNotCheckout] unless
// target is the linked worktree that the shared clone holds at that
// path. commonDir is the common git directory of the clone.
//
// git finds the repository of a directory from the directory up. In a
// plain directory under the main checkout, git therefore acts on the
// main checkout. A copy of a checkout holds the .git file of the
// original, so git acts there on the HEAD and the index of the
// original. checkCheckout asks git for the git directory of target. It
// must be a worktree directory of commonDir whose gitdir file names
// the .git file of target.
func checkCheckout(ctx context.Context, commonDir, target string) error {
	info, err := os.Lstat(target)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrNotCheckout, err)
	}

	if !info.IsDir() {
		return fmt.Errorf("%w: %s is not a directory", ErrNotCheckout, target)
	}

	gitDir, err := readRepoPath(ctx, target, "--absolute-git-dir")
	if err != nil {
		return fmt.Errorf("%w: %s: %w", ErrNotCheckout, target, err)
	}

	if !sameDir(filepath.Dir(gitDir), filepath.Join(commonDir, "worktrees")) {
		return fmt.Errorf("%w: %s uses the git directory %s", ErrNotCheckout, target, gitDir)
	}

	content, err := os.ReadFile(filepath.Join(gitDir, "gitdir"))
	if err != nil {
		return fmt.Errorf("%w: %s: %w", ErrNotCheckout, target, err)
	}

	// git writes a relative path when worktree.useRelativePaths is
	// set.
	link := strings.TrimSuffix(string(content), "\n")
	if !filepath.IsAbs(link) {
		link = filepath.Join(gitDir, link)
	}

	// The stat only compares the file that link names with another.
	linked, linkErr := os.Stat(link) //nolint:gosec // G703: no read or write uses the path.
	own, ownErr := os.Stat(filepath.Join(target, ".git"))

	if linkErr != nil || ownErr != nil || !os.SameFile(linked, own) {
		return fmt.Errorf("%w: the git directory %s belongs to %s, not to %s",
			ErrNotCheckout, gitDir, filepath.Dir(link), target)
	}

	return nil
}

// checkoutOptions returns the options that come before the subcommand
// of each git command that runs in the checkout at the absolute path
// target. It reads the git config there, and it refuses a config that
// [repoConfig.checkWorktree] refuses.
//
// The caller of git_clone can write the config.worktree file of its
// checkout. core.worktree in that file names another working tree, and
// git then writes the files of the remote there. --work-tree wins over
// core.worktree. The options of [handler.credentialArgs] authenticate
// the fetch of the blobs that a partial clone lacks.
func (h *handler) checkoutOptions(ctx context.Context, target string) ([]string, error) {
	cfg, err := readRepoConfig(ctx, target)
	if err != nil {
		return nil, err
	}

	err = cfg.checkWorktree()
	if err != nil {
		return nil, err
	}

	return slices.Concat(h.credentialArgs(), guardOptions(), hookOptions(cfg.hooks), []string{
		"--work-tree=" + target, "-C", target,
	}), nil
}

// removeCheckout removes the checkout at target, which git_clone added
// to the clone at repo and could not fill. It runs on a deadline of its
// own, because the call might have used its whole budget.
//
// git does not run a command in the checkout for a forced removal.
// [handler.runWorktree] therefore reads the config in repo alone, and
// a config of the checkout that git_clone refuses does not block the
// removal.
func (h *handler) removeCheckout(ctx context.Context, repo, target string) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupTimeout)
	defer cancel()

	_, _, err := h.runWorktree(ctx, worktreeOp{
		repo:    repo,
		path:    target,
		timeout: int(cleanupTimeout / time.Second),
		args: func(target string) []string {
			return buildWorktreeRemoveArgs(target, WorktreeRemoveInput{Force: true})
		},
	})

	return err
}

// wantsSparse reports whether input names a sparse checkout.
func wantsSparse(input CloneInput) bool {
	return input.Sparse || len(input.SparsePaths) > 0
}

// sparseSetArgs returns the arguments of the git command that sets the
// sparse paths of input. Without paths, the checkout holds only the
// files at the root of the repository.
func sparseSetArgs(input CloneInput) []string {
	return append([]string{"sparse-checkout", "set"}, input.SparsePaths...)
}
