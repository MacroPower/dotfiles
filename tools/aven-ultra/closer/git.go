package closer

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"go.jacobcolvin.com/dotfiles/tools/aven-ultra/proc"
	"go.jacobcolvin.com/dotfiles/tools/aven-ultra/runs"
)

const (
	// lockPoll is how long a landing waits between two runs of a git command
	// that could not take the lock file of an index.
	lockPoll = 500 * time.Millisecond

	// squashRefs is the namespace of the refs that [squashRef] returns.
	squashRefs = "refs/ultraclose/"

	// worktreeArg and addArg are words of several commands of git and aven.
	worktreeArg = "worktree"
	addArg      = "add"

	headRefs   = "refs/heads/"
	remoteRefs = "refs/remotes/"

	// taskPrefix opens the name of the branch on which a task starts.
	taskPrefix = "task/"

	// defaultType is the type of a pull request branch whose commit message
	// names no type of branchTypes.
	defaultType = "feat"

	// maxSlug is the most characters that the slug of a pull request branch
	// holds.
	maxSlug = 50
)

var (
	// lockWait is how long a landing runs a git command again while another
	// git process holds the lock file of an index. Other processes run git
	// in the main checkout during a run, such as the Claude Code session and
	// the agents of other tasks. Each of them holds the lock file of the
	// index for a moment, and git then fails at once. The tests shorten the
	// wait.
	lockWait = 10 * time.Second

	// branchTypes lists the Conventional Commits types that can open the
	// name of a pull request branch, as TYPE/SLUG. On the hosts of this
	// repository, hook-router allows the push of a branch with such a name
	// without a prompt. It allows a draft pull request from such a branch as
	// well. home/claude.nix holds the same types in conventionalBranchTypes.
	branchTypes = []string{
		"build", "chore", "ci", "docs", defaultType, "fix", "perf", "refactor", "revert", "style", "test",
	}

	// indexLock matches what git prints when it cannot take the lock file
	// of an index because the file exists. git names the lock file by its
	// absolute path.
	indexLock = regexp.MustCompile(`Unable to create '([^'\n]*/index\.lock)': File exists\.`)

	// typedSubject matches a Conventional Commits subject.
	typedSubject = regexp.MustCompile(`^\s*(\w+)(?:\([^)]*\))?!?:(.*)`)

	slugWord = regexp.MustCompile(`[a-z0-9]+`)
)

// heldLock returns the lock file of an index that the output of git says
// it could not take, or an empty text.
func heldLock(text string) string {
	found := indexLock.FindStringSubmatch(text)
	if found == nil {
		return ""
	}

	return found[1]
}

// unlocked runs an attempt again while it fails on the lock file of an
// index, for [lockWait] at most. The attempt runs a git command one time,
// and it returns the lock file that the command could not take, or an empty
// text. unlocked returns what the last attempt returned.
func unlocked(attempt func() (string, error)) (string, error) {
	for deadline := time.Now().Add(lockWait); ; time.Sleep(lockPoll) {
		lock, err := attempt()
		if err != nil || lock == "" || !time.Now().Before(deadline) {
			return lock, err
		}
	}
}

// gitUnlocked runs a git command again while another git process holds the
// lock file of an index, as [unlocked] says. It returns the lock file when
// the last run could not take it. The error of a failed command is a
// [*proc.ExitError].
func gitUnlocked(dir string, args ...string) (proc.Output, string, error) {
	var (
		out    proc.Output
		failed error
	)

	lock, err := unlocked(func() (string, error) {
		out, failed = proc.Run(dir, "", "git", args...)
		if failed == nil {
			return "", nil
		}

		return heldLock(out.Stdout + out.Stderr), nil
	})

	return out, lock, errors.Join(err, failed)
}

// git runs a git command in dir and returns its output without the white
// space around it.
func git(dir string, args ...string) (string, error) {
	return proc.Text(dir, "git", args...) //nolint:wrapcheck // the error names the command
}

// passes reports whether a git command in dir succeeds.
func passes(dir string, args ...string) (bool, error) {
	_, ok, err := proc.Try(dir, "git", args...)

	return ok, err //nolint:wrapcheck // the error names the command
}

// uncommitted returns the uncommitted changes of a checkout, as git status
// --porcelain prints them. The text is empty for a clean checkout. Each
// line starts with the two status columns of its file, and the text keeps
// the leading space of its first line.
//
// The text leaves out each untracked path that is a mount point of the
// Linux sandbox of Claude Code, as [sandboxStub] says. git lists such a
// path as untracked, and git clean fails on it. The text also leaves out an
// untracked directory that holds only such paths and ignored files. An
// untracked directory that holds another file keeps the one line that git
// status prints for it.
//
// git quotes a path that holds a double quote, a backslash, a control
// character, or a byte outside ASCII. The sandbox mounts only on plain
// ASCII names, so the function keeps each line of a quoted path.
func uncommitted(dir string) (string, error) {
	const untracked = "?? "

	out, err := proc.Run(dir, "", "git", "status", "--porcelain")
	if err != nil {
		return "", err //nolint:wrapcheck // the error names the command
	}

	text := strings.TrimRight(out.Stdout, "\n")
	lines := strings.Split(text, "\n")

	if !slices.ContainsFunc(lines, func(line string) bool { return strings.HasPrefix(line, untracked) }) {
		return text, nil
	}

	// git folds an untracked directory into one line, so the default
	// listing does not show whether a stub is all that the directory holds.
	// The listing of every untracked file does.
	out, err = proc.Run(dir, "", "git", "status", "--porcelain", "--untracked-files=all")
	if err != nil {
		return "", err //nolint:wrapcheck // the error names the command
	}

	mounts := mountPoints(mountInfo)

	var files []string

	for line := range strings.Lines(out.Stdout) {
		path, ok := strings.CutPrefix(strings.TrimSuffix(line, "\n"), untracked)
		if ok && !sandboxStub(filepath.Join(dir, path), mounts) {
			files = append(files, path)
		}
	}

	return strings.Join(slices.DeleteFunc(lines, func(line string) bool {
		path, ok := strings.CutPrefix(line, untracked)
		if !ok || strings.HasPrefix(path, `"`) || slices.Contains(files, path) {
			return false
		}

		// git quotes a whole path. So a quoted file below an unquoted
		// directory starts with a double quote and then the directory.
		return !strings.HasSuffix(path, "/") || !slices.ContainsFunc(files, func(file string) bool {
			return strings.HasPrefix(strings.TrimPrefix(file, `"`), path)
		})
	}), "\n"), nil
}

// squashRef returns the ref of the main checkout that holds a task branch
// during its squash. A landing fetches the task branch into this ref,
// squashes the ref into the index of the main checkout, and deletes the
// ref after the commit. So a landing that stops between the fetch and the
// commit leaves the ref.
func squashRef(branch string) string {
	return squashRefs + branch
}

// stoppedSquash returns what a squash of an earlier landing left in the
// main checkout. dirty holds the changes of the main checkout, as
// [uncommitted] returns them.
//
// A landing can stop during its squash, such as when the shell that started
// it exits. It then leaves the ref of [squashRef] and the squash staged.
// The next landing to take the lock can be of any task, so the squash can
// be of another task.
//
// The function returns the ref of the squash when the index equals the tree
// of such a ref. It reports whether the work tree also holds another
// change, such as a file that a commit hook wrote before the stop. A
// landing that stops after its commit and before it deletes its ref leaves
// that ref with an index that equals HEAD, and the function then returns no
// ref.
func stoppedSquash(repo, dirty string) (string, bool, error) {
	equals := func(tree string) (bool, error) { return passes(repo, "diff", "--cached", "--quiet", tree) }

	clean, err := equals("HEAD")
	if err != nil || clean {
		return "", false, err
	}

	refs, err := git(repo, "for-each-ref", "--format=%(refname)", squashRefs)
	if err != nil {
		return "", false, err
	}

	for ref := range strings.FieldsSeq(refs) {
		same, err := equals(ref)
		if err != nil {
			return "", false, err
		}

		if !same {
			continue
		}

		// The second status column marks a change of the work tree, and an
		// untracked file has a question mark there.
		more := slices.ContainsFunc(strings.Split(dirty, "\n"), func(line string) bool {
			return len(line) > 1 && line[1] != ' '
		})

		return ref, more, nil
	}

	return "", false, nil
}

// treeChanges returns the paths that differ between two trees, with the
// status letter that git diff-tree gives each. A path that only the new
// tree holds gets A, and a path that only the old tree holds gets D. git
// reports a renamed file as a deletion and an addition.
func treeChanges(dir, before, after string) (map[string]string, error) {
	out, err := git(dir, "diff-tree", "-r", "-z", "--no-renames", "--name-status", before, after)
	if err != nil {
		return nil, err
	}

	changes := map[string]string{}
	fields := strings.Split(out, "\x00")

	for n := 0; n+1 < len(fields); n += 2 {
		changes[fields[n+1]] = fields[n]
	}

	return changes, nil
}

// cloneKey names a work clone and one base branch of it.
type cloneKey struct {
	path string //nolint:unused // a part of the key
	base string //nolint:unused // a part of the key
}

// workTree returns the worktree of a task in the repository whose main
// checkout is main. It lies beside the work clone of the repository.
func (r *run) workTree(main, ref string) string {
	return filepath.Join(r.records.WorkDir(main), "t-"+ref)
}

// baseFetch returns the arguments of the git command that sets the base
// branch of a work clone to that of the main checkout. The command runs in
// the work clone.
func baseFetch(main, base string) []string {
	head := headRefs + base

	return []string{"fetch", "-q", "--no-tags", "--no-write-fetch-head", main, "+" + head + ":" + head}
}

// clone returns the path of the work clone of a repository. It creates the
// clone when that does not exist, and it syncs the clone with the main
// checkout one time per command and base branch.
//
// The tasks of a run work in a bare clone of each repository. A sandboxed
// command cannot write the worktree records of the main checkout of the
// session. It cannot write any file of another repository either. It can
// write the directory of the run records, where the clone lies. So the task
// worktrees, the task branches, and the kept branches live in the clone,
// and every run of the host shares them. The main checkout gives only the
// base branch.
//
// The sync sets the base branch of the clone to that of the main checkout.
// So a task starts from the base branch that the user sees. It also sets
// the URL of the origin remote of the clone to the URL that the main
// checkout stores. So a push from the clone reaches the remote of the
// repository.
func (r *run) clone(main, base string) (string, error) {
	path := filepath.Join(r.records.WorkDir(main), "repo.git")
	key := cloneKey{path: path, base: base}

	if r.synced[key] {
		return path, nil
	}

	// A main checkout that does not exist, or that lacks the base branch,
	// gives the clone nothing to sync. The git commands that read the clone
	// then find what an earlier sync left there.
	found, err := branchExists(main, base)
	if err != nil || !found {
		return path, err
	}

	if !exists(filepath.Join(path, "HEAD")) {
		err = createClone(main, base, path)
		if err != nil {
			return "", err
		}
	}

	err = syncOrigin(main, path)
	if err != nil {
		return "", err
	}

	_, err = git(path, baseFetch(main, base)...)
	if err != nil {
		return "", err
	}

	r.synced[key] = true

	return path, nil
}

// createClone clones the repository of a main checkout to path. git clones
// into a directory of its own, and a rename then puts the clone at its
// path. So a command that stops during the clone does not leave a part of a
// clone at the path.
func createClone(main, base, path string) error {
	parent := filepath.Dir(path)

	err := os.MkdirAll(parent, 0o755)
	if err != nil {
		return fmt.Errorf("creating the directory of the work clone: %w", err)
	}

	tmp := fmt.Sprintf("%s.%d.tmp", path, os.Getpid())

	// The directory exists only when an earlier process with the same ID
	// stopped, and git reports it when the command cannot remove it.
	_ = os.RemoveAll(tmp) //nolint:errcheck // best effort

	_, err = git(parent, "clone", "-q", "--bare", "--no-tags", "--single-branch", "--branch", base, main, tmp)
	if err != nil {
		return err
	}

	err = os.Rename(tmp, path)
	if err == nil {
		return nil
	}

	_ = os.RemoveAll(tmp) //nolint:errcheck // best effort

	if exists(filepath.Join(path, "HEAD")) {
		// Another command created the clone during this one.
		return nil
	}

	return fmt.Errorf("creating the work clone: %w", err)
}

// syncOrigin gives the clone the origin remote of the main checkout.
func syncOrigin(main, clone string) error {
	url, found, err := proc.Try(main, "git", "config", "--get", "remote.origin.url")
	if err != nil {
		return err //nolint:wrapcheck // the error names the command
	}

	if !found {
		_, err = passes(clone, "remote", "remove", "origin")

		return err
	}

	set, err := passes(clone, "remote", "set-url", "origin", strings.TrimSpace(url.Stdout))
	if err == nil && !set {
		_, err = git(clone, "remote", addArg, "origin", strings.TrimSpace(url.Stdout))
	}

	return err
}

// branchExists reports whether a repository has a local branch. A
// repository that does not exist has no branch, such as a work clone that
// no command has created yet.
func branchExists(repo, name string) (bool, error) {
	if !isDir(repo) {
		return false, nil
	}

	return passes(repo, "rev-parse", "-q", "--verify", headRefs+name)
}

// ahead returns how many commits a commit or a branch holds that a base
// branch lacks.
func ahead(repo, base, commit string) (int, error) {
	out, err := git(repo, "rev-list", "--count", base+".."+commit)
	if err != nil {
		return 0, err
	}

	n, err := strconv.Atoi(out)
	if err != nil {
		return 0, fmt.Errorf("reading the count of the commits: %w", err)
	}

	return n, nil
}

// unpushed returns the ID and the subject of each commit that a local
// branch holds and that its upstream branch lacks, with the name of the
// upstream branch. The name is empty for a branch that follows no remote
// branch.
//
// The program contacts no remote, so it reads the remote-tracking ref of
// the upstream branch.
func unpushed(repo, name string) (string, []string, error) {
	out, ok, err := proc.Try(repo, "git", "rev-parse", "-q", "--verify", "--symbolic-full-name", name+"@{upstream}")
	if err != nil {
		return "", nil, err //nolint:wrapcheck // the error names the command
	}

	upstream := strings.TrimSpace(out.Stdout)

	remote, found := strings.CutPrefix(upstream, remoteRefs)
	if !ok || !found {
		return "", nil, nil
	}

	log, err := git(repo, "log", "--format=%h %s", upstream+".."+headRefs+name)
	if err != nil || log == "" {
		return remote, nil, err
	}

	return remote, strings.Split(log, "\n"), nil
}

// listedWorktrees maps the real path of each worktree that git lists for a
// repository to the branch that the worktree has checked out. A worktree
// with a detached HEAD maps to an empty text. The function reports false
// when git fails. git keeps no record of a directory whose worktree it
// removed in part, so the map leaves out that directory.
func listedWorktrees(repo string) (map[string]string, bool, error) {
	out, ok, err := proc.Try(repo, "git", "worktree", "list", "--porcelain")
	if err != nil || !ok {
		return nil, false, err //nolint:wrapcheck // the error names the command
	}

	found, path := map[string]string{}, ""

	for line := range strings.Lines(out.Stdout) {
		key, value, _ := strings.Cut(strings.TrimSuffix(line, "\n"), " ")

		switch key {
		case worktreeArg:
			path = realPath(value)
			found[path] = ""

		case "branch":
			found[path] = strings.TrimPrefix(value, headRefs)
		}
	}

	return found, true, nil
}

// realPath returns the path of a file that might not exist, with the links
// of its existing parents resolved.
func realPath(path string) string {
	resolved, err := runs.Resolve(path)
	if err != nil {
		return path
	}

	return resolved
}

// knownBranches returns the names of the local branches and of the remote
// branches of a repository. The name of a remote branch leaves out the name
// of its remote.
func knownBranches(repo string) ([]string, error) {
	var taken []string

	for _, args := range [][]string{
		{"--format=%(refname:lstrip=2)", headRefs},
		{"--format=%(refname:lstrip=3)", remoteRefs},
	} {
		names, err := git(repo, append([]string{"for-each-ref"}, args...)...)
		if err != nil {
			return nil, err
		}

		taken = append(taken, strings.Fields(names)...)
	}

	return taken, nil
}

// above returns the taken name that a branch name sits below, or an empty
// text. Git keeps no branch below the name of another branch, so a branch
// named feat blocks the branch feat/x.
func above(name string, taken []string) string {
	for n, c := range name {
		if c == '/' && slices.Contains(taken, name[:n]) {
			return name[:n]
		}
	}

	return ""
}

// prBranch returns the name of the branch that carries a change as a pull
// request.
//
// The name is TYPE/SLUG. TYPE is the Conventional Commits type of the
// subject of the commit message when branchTypes holds it, and defaultType
// otherwise. SLUG holds the words of the rest of the subject in lowercase,
// with a hyphen between two words. It holds maxSlug characters at most and
// ends with a whole word.
//
// No taken name equals the name or sits below it. A counter at the end of
// the slug, starting at 2, makes a taken name free. A taken name TYPE
// blocks every name of that type. No counter frees a name then, so the
// function returns the name without a counter, and [above] names the block.
func prBranch(message string, taken []string) string {
	subject := ""

	for line := range strings.Lines(message) {
		if subject = strings.TrimSpace(line); subject != "" {
			break
		}
	}

	kind := defaultType
	if found := typedSubject.FindStringSubmatch(subject); len(found) > 2 && slices.Contains(branchTypes, found[1]) {
		kind, subject = found[1], found[2]
	}

	slug := strings.Join(slugWord.FindAllString(strings.ToLower(subject), -1), "-")
	if slug == "" {
		slug = "change"
	}

	if len(slug) > maxSlug {
		if n := strings.LastIndex(slug[:maxSlug+1], "-"); n > 0 {
			slug = slug[:n]
		} else {
			slug = slug[:maxSlug]
		}
	}

	name := kind + "/" + slug
	if above(name, taken) != "" {
		return name
	}

	for n, stem := 2, name; slices.ContainsFunc(taken, func(other string) bool {
		return other == name || strings.HasPrefix(other, name+"/")
	}); n++ {
		name = fmt.Sprintf("%s-%d", stem, n)
	}

	return name
}

// holds reports whether the base branch holds the change of a branch.
//
// A commit holds the change when a merge of the branch into the commit, in
// memory, has no conflict and changes no file of the commit. A pull request
// can merge with a merge commit, as one squashed commit, or as rebased
// commits, and the test passes for each of them.
//
// The base branch holds the change when its last commit holds it, or when
// one of the commits that the base branch gained after the fork of the
// branch holds it. The function tests those commits on the first parent
// line of the base branch, newest first. A later commit of the base branch
// can change the lines of the change, and the merge into the last commit
// then has a conflict.
func holds(repo, base, name string) (bool, error) {
	fork, err := git(repo, "merge-base", base, name)
	if err != nil {
		return false, err
	}

	log := []string{"log", "--first-parent", "--format=%H %T"}

	commits, err := git(repo, append(log, fork+".."+base)...)
	if err == nil && commits == "" {
		// The base branch has not moved since the fork.
		commits, err = git(repo, append(log, "-1", base)...)
	}

	if err != nil {
		return false, err
	}

	for line := range strings.Lines(commits) {
		commit, tree, _ := strings.Cut(strings.TrimSpace(line), " ")

		out, err := proc.Run(repo, "", "git", "merge-tree", "--write-tree", commit, name)

		var exit *proc.ExitError

		// git exits with 1 for a merge that has a conflict.
		if errors.As(err, &exit) && exit.Status == 1 {
			continue
		}

		if err != nil {
			return false, err //nolint:wrapcheck // the error names the command
		}

		if merged, _, _ := strings.Cut(out.Stdout, "\n"); merged == tree {
			return true, nil
		}
	}

	return false, nil
}
