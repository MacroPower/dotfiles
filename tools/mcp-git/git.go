package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	// gitWorktree is the git subcommand that manages linked worktrees.
	gitWorktree = "worktree"

	// noRecurseSubmodules is the git option that keeps a command out of
	// the submodules of a repository.
	noRecurseSubmodules = "--no-recurse-submodules"

	// defaultRemote is the remote used when a caller omits one.
	defaultRemote = "origin"

	// maxOutputBytes bounds how much git output a tool result
	// echoes back.
	maxOutputBytes = 16 << 10

	// cleanupTimeout bounds a best-effort cleanup command that runs
	// after the main git invocation may already have consumed its
	// budget.
	cleanupTimeout = 30 * time.Second

	// terminateGrace bounds how long git has to remove its lock files
	// after the SIGTERM of [terminate].
	terminateGrace = 5 * time.Second

	// lockPollInterval is how long [flock] sleeps between two tries to
	// take a lock that another call holds.
	lockPollInterval = 50 * time.Millisecond

	// hookSwitchEnv names the environment variable that holds the
	// value false. The --config-env option of git reads the value of
	// a config key from an environment variable, and it accepts a key
	// that holds '='. [hookOptions] uses the option to set
	// hook.<name>.enabled for a hook with any name.
	hookSwitchEnv = "MCP_GIT_HOOK_ENABLED"

	// messageLocale is the entry of the environment that makes git
	// print its messages in English. git translates its messages into
	// the language of the locale. LC_ALL wins over every other locale
	// variable, and LANGUAGE has no effect in the C locale.
	messageLocale = "LC_ALL=C"

	// noRepoMessage starts each message that git prints in the C
	// locale when it finds no repository from a directory. It also
	// starts the message for a directory that the --git-dir option
	// names and that git does not accept as a git directory.
	noRepoMessage = "fatal: not a git repository"

	// noWorkTreeMessage is the message that git rev-parse
	// --show-toplevel prints in the C locale when it finds no working
	// tree. git finds none in a bare repository and in a directory
	// inside a git directory. git prints a warning before the message
	// when the config of the repository sets both core.bare and
	// core.worktree.
	noWorkTreeMessage = "fatal: this operation must be run in a work tree"

	// badConfigMessage starts the message that git prints in the C
	// locale when it cannot parse a line of a config file. The message
	// continues with the number of the line and the path of the file.
	badConfigMessage = "fatal: bad config line "

	// badNumberMessage starts the message that git prints in the C
	// locale when it cannot parse the number of a config value. The
	// message continues with the value, the key, and the path of the
	// file that holds the value.
	badNumberMessage = "fatal: bad numeric config value "

	// badVariableMessage starts the message that git prints in the C
	// locale when it reads a config value that it cannot use, such as
	// a key without a value. The message continues with the key, the
	// quoted path of the file that holds the value, and the number of
	// the line. git prints a line that starts with "error: missing
	// value" or "error: invalid value" before it.
	badVariableMessage = "fatal: bad config variable "

	// badBooleanMessage starts the message that git prints in the C
	// locale when it cannot parse the boolean of a config value. The
	// message continues with the value and the key, and it does not name
	// the file that holds the value.
	badBooleanMessage = "fatal: bad boolean config value "

	// unknownExtensionMessage starts the message that git prints in
	// the C locale when the config file of a git directory names an
	// extension that git does not know. The message continues with
	// "found:" or "s found:" and the names of the extensions. git reads
	// the extensions only from the config file of the git directory.
	unknownExtensionMessage = "fatal: unknown repository extension"
)

var (
	// ErrDeniedDest is returned when a path is outside all
	// allowed directories.
	ErrDeniedDest = errors.New("path not under any allowed directory")

	// ErrTimeout is returned when a git operation exceeds the
	// configured timeout.
	ErrTimeout = errors.New("git operation timed out")

	// ErrLocked is returned when a call exceeds its timeout while it
	// waits for a lock that another call holds.
	ErrLocked = errors.New("another call holds the lock of the repository")

	// ErrMissingRepo is returned when the repo field is empty.
	ErrMissingRepo = errors.New("repo is required")

	// ErrDeniedRepoPrefix is returned when the repo path starts
	// with a dash.
	ErrDeniedRepoPrefix = errors.New("repo must not start with '-'")

	// ErrNotRepo is returned when git finds no repository from a path,
	// and when [checkGitDir] finds a corrupt git directory in a
	// destination.
	ErrNotRepo = errors.New("not a git repository")

	// ErrNoWorkTree is returned when a command that updates the
	// working tree runs in a repository that has none, such as a bare
	// repository.
	ErrNoWorkTree = errors.New("repository has no working tree")

	// ErrPathList is returned when git prints the paths of a repository
	// in a listing that the server cannot read, such as a listing that
	// lacks a path.
	ErrPathList = errors.New("git path listing is malformed")

	// ErrDeniedWorkTree is returned when the working tree of a
	// repository does not hold the git directory of the repository,
	// or when it lies inside a git directory.
	ErrDeniedWorkTree = errors.New("working tree must hold the git directory of the repository")

	// ErrDeniedRemote is returned when a remote name is not a
	// plain name.
	ErrDeniedRemote = errors.New("remote name is invalid")

	// ErrDeniedRefName is returned when a ref is not a plain
	// branch or tag name.
	ErrDeniedRefName = errors.New("ref name is invalid")

	// ErrUnknownRemote is returned when a remote name is not
	// configured in the repository.
	ErrUnknownRemote = errors.New("unknown remote")

	// ErrNoRemoteURL is returned when a remote of the repository has
	// no URL. For a push, the remote also has no push URL.
	ErrNoRemoteURL = errors.New("remote has no URL")

	// remoteNamePattern matches the remote names accepted by
	// [checkRemoteName]. It is deliberately narrower than git's own
	// rules so that no URL form can pass as a remote name.
	remoteNamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

	// refNamePattern matches the plain branch and tag names accepted
	// by [checkRefName]. Excluding ':' and '+' is load-bearing: a
	// refspec like ":main" deletes the remote branch and "+main" is
	// a force push, and neither must be expressible through a ref
	// field.
	refNamePattern = regexp.MustCompile(`^[A-Za-z0-9._][A-Za-z0-9._/-]*$`)

	// repositoryVariables names each variable that [gitEnv] removes
	// from the environment of a git command. Each variable points git
	// at one repository or at a part of one, such as its git
	// directory, its working tree, its index, or its object store.
	// With GIT_DIR set, git -C <dir> acts on the repository that the
	// variable names, not on the repository that git finds from
	// <dir>.
	//
	// git sets some of these variables for each command that it
	// starts, such as a hook, and a server that the command starts
	// inherits them. git rev-parse --local-env-vars prints the
	// variables that git itself removes before it runs a command in
	// another repository. repositoryVariables holds each variable
	// that git 2.56 prints, except GIT_CONFIG_PARAMETERS and
	// GIT_CONFIG_COUNT. Those two variables pass config to every git
	// command, and they name no repository. A test compares
	// repositoryVariables with the list of the git that runs the
	// tests.
	//
	// repositoryVariables also holds GIT_REFERENCE_BACKEND, which git
	// 2.56 does not print. The variable holds the URI of a ref store,
	// such as files:///path/to/repo/.git. git reads HEAD and every ref
	// of a command from that store. With the variable set, a push
	// without a ref pushes the current branch of that store.
	//
	// hook-router removes the same variables when it reads the
	// current branch of a git_push call without a ref, in
	// tools/hook-router/git/git.go. Both processes then read the
	// branch that the call pushes.
	repositoryVariables = []string{
		"GIT_ALTERNATE_OBJECT_DIRECTORIES",
		"GIT_CONFIG",
		"GIT_OBJECT_DIRECTORY",
		"GIT_DIR",
		"GIT_WORK_TREE",
		"GIT_IMPLICIT_WORK_TREE",
		"GIT_GRAFT_FILE",
		"GIT_INDEX_FILE",
		"GIT_NO_REPLACE_OBJECTS",
		"GIT_REPLACE_REF_BASE",
		"GIT_PREFIX",
		"GIT_SHALLOW_FILE",
		"GIT_COMMON_DIR",
		"GIT_REFERENCE_BACKEND",
	}
)

// handler implements the tool handlers for the git MCP server.
type handler struct {
	token         string        // GitHub personal access token for HTTPS auth
	allowDirs     []string      // repository and destination paths must resolve under one of these
	timeout       time.Duration // timeout bounds each tool call; 0 disables.
	allowInsecure bool          // permit http:// and git:// URLs
	allowFileURLs bool          // testing only: permit file:// and local path URLs
}

// remoteOp describes one git subcommand that contacts a remote.
type remoteOp struct {
	repo   string   // local repository path, checked against allowDirs
	remote string   // validated remote name
	args   []string // git args after "-C <repo>", e.g. {"fetch", "--", "origin"}

	// buildArgs, when set, returns the git args in place of args. It
	// reads the repository at the absolute path repo, so
	// [handler.runRemote] calls it after the path checks pass.
	buildArgs func(ctx context.Context, repo string) ([]string, error)

	// after, when set, runs after the main command, also when the
	// command fails. commonDir is the common git directory of the
	// repository, and [handler.runRemote] still holds the lock there.
	after func(commonDir string) error

	// skippedHook names a hook event of the subcommand, such as
	// "pre-push", whose hooks the subcommand skips. The caller must
	// run the checks of those hooks itself. When the repository has a
	// hook for the event, the output of a successful command ends
	// with a note that names each hook.
	skippedHook string

	// cleanupArgs, when set, runs best-effort after the main command
	// fails, restoring the repository to its pre-call state, such as
	// {"rebase", "--abort"} after a conflicting rebase pull.
	cleanupArgs []string

	timeout int  // per-call timeout override in seconds
	push    bool // resolve the remote's push URLs, and take the options of a push

	// worktree is set for a subcommand that updates the working tree
	// or writes commits, as pull does. git then runs the filters, the
	// merge drivers, and the signing programs that the git config
	// names, so [handler.runRemote] refuses a repository whose config
	// names one. It also refuses a repository that has no working
	// tree.
	worktree bool
}

// runRemote validates the repository, bounds the call by the
// effective timeout, and locks the repository's git directory. It
// then runs the git command of op, and it returns git's combined
// output.
//
// git runs with the server's privileges, outside the Bash sandbox,
// and the caller can write the git config of the repository. runRemote
// therefore keeps git from running a command that this config names.
// It refuses a remote whose URL [handler.checkURL] denies. It refuses
// a repository whose config sets a key that git options cannot
// override, as [repoConfig.check] describes. [handler.gitOptions] and
// [handler.commandEnv] turn off the hooks and each other command.
//
// runRemote reads the git directories and the working tree of the
// repository with [readRepoPaths]. It refuses a path outside every
// repository with [ErrNotRepo], and readRepoPaths describes the error
// for a repository that git cannot open.
//
// runRemote refuses a remote that the repository does not configure
// with [ErrUnknownRemote], and [remoteURLs] describes the error for a
// remote that git cannot read. runRemote refuses a remote that has no
// URL with [ErrNoRemoteURL], as [remoteLacksURL] decides.
//
// The config also names the working tree, with core.worktree.
// runRemote refuses a working tree that [handler.checkWorkTree]
// denies, and [handler.gitOptions] passes the path that runRemote
// checked to git.
//
// Each check that asks git starts a git process, and each start delays
// the call. runRemote therefore reads every path of the repository
// with one command, as [readRepoPaths] describes. It starts no command
// for a fact that it already holds.
func (h *handler) runRemote(ctx context.Context, op remoteOp) (string, error) {
	if d := h.effectiveTimeout(op.timeout); d > 0 {
		var cancel context.CancelFunc

		ctx, cancel = context.WithTimeout(ctx, d)
		defer cancel()
	}

	abs, err := filepath.Abs(op.repo)
	if err != nil {
		return "", fmt.Errorf("resolving repo path: %w", err)
	}

	// The input path is checked in addition to the resolved common
	// dir below: a gitdir file outside the allowed directories can
	// point at an allowed git directory while the working tree that
	// git -C mutates lies outside every allowed directory.
	destErr := h.checkDest(abs)
	if destErr != nil {
		return "", destErr
	}

	paths, err := readRepoPaths(ctx, abs)
	if err != nil {
		return "", err
	}

	// rev-parse walks upward, so a path under an allowed directory
	// can resolve to a repository above it.
	destErr = h.checkDest(paths.commonDir)
	if destErr != nil {
		return "", destErr
	}

	if paths.workTree == "" && op.worktree {
		return "", fmt.Errorf("%w: %s", ErrNoWorkTree, op.repo)
	}

	// core.worktree in the config of the repository names the working
	// tree. git can therefore write a working tree that lies outside
	// the path of the call.
	if paths.workTree != "" {
		err = h.checkWorkTree(ctx, abs, paths)
		if err != nil {
			return "", fmt.Errorf("working tree of %s: %w", op.repo, err)
		}
	}

	cleanup, err := acquireLock(ctx, filepath.Join(paths.commonDir, "mcp-git"))
	if err != nil {
		return "", err
	}
	defer cleanup()

	urls, err := remoteURLs(ctx, abs, op.remote, op.push)
	if err != nil {
		return "", err
	}

	// git uses the name of a remote without a URL as its URL, and
	// checkURL refuses that name. This check comes first, so that the
	// error does not say that the remote has a URL.
	lacksURL, err := remoteLacksURL(ctx, abs, op.remote, urls[0], op.push)
	if err != nil {
		return "", err
	}

	if lacksURL {
		return "", noRemoteURLError(op.remote, op.push)
	}

	// git reaches a repository on the local file system by starting
	// upload-pack or receive-pack in it. That process does not inherit
	// the options of [handler.gitOptions], so it runs the hooks and the
	// config commands of the other repository. The caller can write
	// both when the repository lies under a path that the sandbox lets
	// it write. git refuses each transport that [handler.protocols]
	// does not name when it connects. This check refuses the URL first,
	// so that the error names the remote and never its URL. git
	// pushes to every push URL, and a fetch uses the first URL.
	checked := urls
	if !op.push {
		checked = urls[:1]
	}

	for _, url := range checked {
		if h.checkURL(url) != nil {
			return "", fmt.Errorf(
				"%w: remote %s has a URL that is not https, ssh, or user@host:path",
				ErrDeniedURL, op.remote,
			)
		}
	}

	args := op.args

	if op.buildArgs != nil {
		args, err = op.buildArgs(ctx, abs)
		if err != nil {
			return "", err
		}
	}

	var note string

	if op.skippedHook != "" {
		note, err = skippedHookNote(ctx, abs, []string{op.skippedHook}, "Run the checks of each hook in Bash.")
		if err != nil {
			return "", err
		}
	}

	// The config is read last, so that the caller has the least time
	// to change it before git reads it.
	cfg, err := readRepoConfig(ctx, abs)
	if err != nil {
		return "", err
	}

	err = cfg.check(op.worktree)
	if err != nil {
		return "", err
	}

	opts := h.gitOptions(op, abs, paths.workTree, cfg.hooks)

	out, err := h.runGit(ctx, slices.Concat(opts, args)...)
	if err != nil && len(op.cleanupArgs) > 0 {
		h.runCleanup(ctx, opts, op.cleanupArgs)
	}

	if op.after != nil {
		afterErr := op.after(paths.commonDir)
		if afterErr != nil {
			err = errors.Join(err, afterErr)
		}
	}

	out = truncateOutput(out)

	if err == nil && note != "" {
		out = strings.TrimSpace(out + "\n\n" + note)
	}

	return out, err
}

// gitOptions returns the options that come before the subcommand in
// each git command that op runs in the repository at the absolute
// path abs. workTree is the working tree that [handler.runRemote]
// checked, or "" for a repository that has none. hooks names each
// hook that the git config defines.
//
// The options of [handler.credentialArgs] name no URL of the remote.
// git pushes to every push URL, and it chooses the credential
// helpers for each URL that it connects to.
func (h *handler) gitOptions(op remoteOp, abs, workTree string, hooks []string) []string {
	args := slices.Concat(h.credentialArgs(), guardOptions(), hookOptions(hooks))

	if op.push {
		args = append(args, pushOptions(op.remote)...)
	}

	// --work-tree wins over core.worktree. git therefore writes the
	// working tree at the path that the server checked, whatever the
	// config holds when git reads it.
	if workTree != "" {
		args = append(args, "--work-tree="+workTree)
	}

	return append(args, "-C", abs)
}

// pushOptions returns the git options that keep a push to remote from
// following keys of the git config. A value on the command line comes
// after every config file, so it wins.
//
// push.recurseSubmodules is no, so git runs no command in a
// submodule. With on-demand or only, git starts a push in each
// submodule, and it does not pass --no-verify on to that push. With
// check, git looks for each submodule commit that the push
// references. It fetches a missing commit from the promisor remote of
// a submodule that is a partial clone. Each of these commands reads
// the git config of the submodule, which [readRepoConfig] does not
// read. That config can name a credential helper, and the fetch runs
// it. The value no also wins over submodule.recurse.
//
// push.pushOption is empty, which clears the list of push options
// that the config files set. git sends each push option to the
// remote, and the server acts on it. A GitLab server can create a
// merge request for merge_request.create, and it can merge that
// request into the branch of merge_request.target.
//
// remote.<name>.mirror is false. When it is true, git pushes every
// local ref with force, and it deletes each ref of the remote that
// the repository lacks.
func pushOptions(remote string) []string {
	return []string{
		"-c", "push.recurseSubmodules=no",
		"-c", "push.pushOption=",
		"-c", "remote." + remote + ".mirror=false",
	}
}

// hookOptions returns the git options that disable each hook that
// hooks names. git 2.54 and later run each hook that the git config
// defines with hook.<name>.command, whatever the hooks directory
// holds. hook.<name>.enabled disables one hook, and a value on the
// command line wins over every config file. The name of a hook can
// hold '=', which -c reads as the end of the key. The value therefore
// comes from the environment variable hookSwitchEnv.
func hookOptions(hooks []string) []string {
	args := make([]string, 0, len(hooks))

	for _, name := range hooks {
		args = append(args, "--config-env=hook."+name+".enabled="+hookSwitchEnv)
	}

	return args
}

// guardOptions returns the git options that turn off each command
// that the git config names under a fixed key. A value on the command
// line wins over every config file, and git passes the values on to
// each git command that it starts in the same repository.
func guardOptions() []string {
	return []string{
		// A hook runs with the server's privileges, outside the Bash
		// sandbox, and the caller can edit the code that a hook runs.
		// That code is the hook file itself under an in-tree
		// core.hooksPath, and each working-tree command that a hook
		// starts. Point hooksPath at a non-directory so that no hook
		// file runs. No tool input enables hooks.
		"-c", "core.hooksPath=" + os.DevNull,

		// core.fsmonitor can name a hook that git runs when it reads
		// the index.
		"-c", "core.fsmonitor=false",

		// core.alternateRefsCommand names a command that lists the
		// refs of an alternate object store during a fetch. The
		// command true lists no ref, so a fetch can download an object
		// that the alternate already holds.
		"-c", "core.alternateRefsCommand=true",

		// A fetch, a merge, and a rebase each start git maintenance,
		// which runs the pre-auto-gc hook and gc.recentObjectsHook.
		"-c", "maintenance.auto=false",
	}
}

// skippedHookNote returns the note that tells the caller about the
// hooks for events that a command skips. The note names the hook file
// of the repository and each enabled hook that git config defines for
// each event, and it ends with advice when advice is not "". It
// returns "" when repo has no such hook.
func skippedHookNote(ctx context.Context, repo string, events []string, advice string) (string, error) {
	var hooks []string

	for _, event := range events {
		path, err := hookFile(ctx, repo, event)
		if err != nil {
			return "", err
		}

		names, err := configHooks(ctx, repo, event)
		if err != nil {
			return "", err
		}

		if path != "" {
			hooks = append(hooks, fmt.Sprintf("- the %s hook file %s", event, path))
		}

		for _, name := range names {
			hooks = append(hooks, fmt.Sprintf("- the %s hook %s in git config (hook.%s.command)", event, name, name))
		}
	}

	if len(hooks) == 0 {
		return "", nil
	}

	note := "This server runs outside the sandbox, so it skips these hooks:\n" + strings.Join(hooks, "\n")
	if advice != "" {
		note += "\n" + advice
	}

	return note, nil
}

// configHooks returns the names of the enabled hooks that git config
// defines for event in the repository at repo. The hooksPath override
// keeps the hook file out of the listing of git hook list. That
// command exits 1 when it finds no hook. Git 2.53 and earlier do not
// read hooks from git config, and they exit with an error status too.
// A listing that exits with an error status therefore holds no hook.
//
// configHooks returns an error for every other failure of git. For
// example, a signal kills git, or the server cannot start git.
// [skippedHookNote] then fails too, because its note must name each
// hook.
func configHooks(ctx context.Context, repo, event string) ([]string, error) {
	out, err := gitValue(ctx,
		"-c", "core.hooksPath="+os.DevNull, "-C", repo, "hook", "list", "-z", event,
	)
	if err != nil {
		// A signal that kills git also gives an [*exec.ExitError],
		// but git did not exit with a status then.
		var exitErr *exec.ExitError

		if errors.As(err, &exitErr) && exitErr.Exited() {
			return nil, nil
		}

		if errors.Is(err, ErrTimeout) {
			return nil, err
		}

		return nil, fmt.Errorf("listing %s hooks: %w", event, err)
	}

	var names []string

	// Each entry names one hook. git puts the reason and a tab before
	// the name of a hook that it does not run, such as "disabled".
	for entry := range strings.SplitSeq(out, "\x00") {
		if entry == "" || strings.Contains(entry, "\t") {
			continue
		}

		names = append(names, entry)
	}

	return names, nil
}

// hookFile returns the path of the hook file that the repository at
// the absolute path repo holds for event, or "" when it holds none.
// Git reads hook files from core.hooksPath when the repository sets
// it, and git ignores a hook file that is not executable.
func hookFile(ctx context.Context, repo, event string) (string, error) {
	path, err := gitValue(ctx, "-C", repo, "rev-parse", "--git-path", "hooks/"+event)
	if err != nil {
		if errors.Is(err, ErrTimeout) {
			return "", err
		}

		return "", fmt.Errorf("resolving %s hook path: %w", event, err)
	}

	// git prints a path inside the repository relative to repo after
	// the OS resolves its symlinks. A join to the unresolved spelling
	// cleans each ".." against the wrong parent when repo is a symlink
	// into the working tree.
	if !filepath.IsAbs(path) {
		dir, err := filepath.EvalSymlinks(repo)
		if err != nil {
			return "", fmt.Errorf("resolving %s hook path: %w", event, err)
		}

		path = filepath.Join(dir, path)
	}

	if !isExecutableFile(path) {
		return "", nil
	}

	return path, nil
}

// isExecutableFile reports whether path names a regular file that
// has an execute permission bit. It follows symlinks.
func isExecutableFile(path string) bool {
	info, err := os.Stat(path)

	return err == nil && info.Mode().IsRegular() && info.Mode().Perm()&0o111 != 0
}

// runCleanup best-effort runs a git command that restores the
// repository after a failed operation. The command takes opts, the
// options of [handler.gitOptions], because the cleanup fires hooks
// and writes the working tree as the failed command does. It runs on
// a fresh deadline because the main command might have consumed the
// caller's budget.
func (h *handler) runCleanup(ctx context.Context, opts, cleanupArgs []string) {
	cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupTimeout)
	defer cancel()

	_, err := h.runGit(cleanupCtx, slices.Concat(opts, cleanupArgs)...)
	if err != nil {
		slog.WarnContext(
			ctx,
			"running cleanup command",
			slog.Any("args", cleanupArgs),
			slog.Any("error", err),
		)
	}
}

// runGit runs git with args in the environment of
// [handler.commandEnv], and returns its combined stdout and stderr.
// It runs each git command that contacts a remote or changes a
// repository. git writes fetch and push summaries to stderr, so both
// streams go to one buffer and neither can reach the process's own
// stdout, which carries the MCP protocol. On failure the captured
// output is folded into the returned error.
//
// When ctx expires, runGit stops git with [terminate], so that git
// removes its lock files.
func (h *handler) runGit(ctx context.Context, args ...string) (string, error) {
	var buf bytes.Buffer

	//nolint:gosec // G204: args are validated by the calling handler.
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Env = h.commandEnv()
	cmd.Stdout = &buf
	cmd.Stderr = &buf
	cmd.Cancel = func() error { return terminate(cmd.Process, terminateGrace) }

	err := cmd.Run()
	out := strings.TrimSpace(buf.String())

	if err != nil {
		tErr := timeoutError(ctx)
		if tErr != nil {
			return out, tErr
		}

		if out == "" {
			return out, fmt.Errorf("running git: %w", err)
		}

		return out, fmt.Errorf("running git: %w: %s", err, truncateOutput(out))
	}

	return out, nil
}

// terminate sends SIGTERM to process, and it kills the process when it
// still runs after grace.
//
// git removes its lock files on SIGTERM but not on SIGKILL. For
// example, git holds shallow.lock during the whole fetch of a shallow
// clone. When a kill leaves that file, every later fetch that takes
// --depth or --unshallow fails.
//
// WaitDelay of [exec.Cmd] also kills a process after a delay. It makes
// a command that succeeded return an error when a child of the command
// keeps the output open for longer than the delay.
func terminate(process *os.Process, grace time.Duration) error {
	// Kill does nothing after the caller waited for the process.
	time.AfterFunc(grace, func() { _ = process.Kill() }) //nolint:errcheck // The process can end first.

	return process.Signal(syscall.SIGTERM) //nolint:wrapcheck // exec.Cmd compares the error with os.ErrProcessDone.
}

// gitValue runs git with args and returns its trimmed stdout.
// Stderr is discarded and never folded into the returned error, so
// callers can parse stdout as a value and error messages cannot leak
// remote URLs.
func gitValue(ctx context.Context, args ...string) (string, error) {
	out, _, err := gitOutput(ctx, gitEnv(), args...)
	if err != nil {
		return "", err
	}

	return strings.TrimSpace(out), nil
}

// gitOutput runs git with args in the environment env, and it returns
// the stdout of git as git wrote it. When git exits with an error,
// gitOutput returns the stdout that git wrote before the error, and it
// also returns the trimmed stderr of git. The message of the returned
// error holds neither text. gitOutput returns no output for a command
// that ran into the timeout.
func gitOutput(ctx context.Context, env []string, args ...string) (string, string, error) {
	//nolint:gosec // G204: args are validated by the calling handler.
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Env = env

	out, err := cmd.Output()
	if err != nil {
		tErr := timeoutError(ctx)
		if tErr != nil {
			return "", "", tErr
		}

		var (
			exitErr *exec.ExitError
			stderr  string
		)

		// Output stores the stderr of the command in the error.
		if errors.As(err, &exitErr) {
			stderr = strings.TrimSpace(string(exitErr.Stderr))
		}

		return string(out), stderr, fmt.Errorf("running git: %w", err)
	}

	return string(out), "", nil
}

// repoOpenError returns the error for a git rev-parse command that
// could not open the repository at path. message is what git printed
// in the C locale, and err is the error of [gitOutput]. When git found
// no repository at path, the error is [ErrNotRepo].
//
// git also fails when it finds a repository that it cannot open, such
// as a repository whose git config holds a line that git cannot parse.
// git exits with status 128 for both failures, and only its message
// tells them apart. repoOpenError therefore reports [ErrNotRepo] only
// for a message that holds noRepoMessage.
//
// For every other failure except a timeout, the error says that git
// could not open the repository. It names path, and it ends with the
// message of git, which gives the cause. For example, the message
// names the config file and the line that git cannot parse. git
// rev-parse does not read the remotes of the git config, so the
// message holds no URL of a remote. When git prints no message, such
// as when git cannot start or a signal kills it, the error ends with
// the error of [exec.Cmd.Output] instead.
func repoOpenError(path, message string, err error) error {
	if errors.Is(err, ErrTimeout) {
		return err
	}

	if strings.Contains(message, noRepoMessage) {
		return fmt.Errorf("%w: %s", ErrNotRepo, path)
	}

	if message == "" {
		return fmt.Errorf("opening the repository at %s: %w", path, err)
	}

	return fmt.Errorf("opening the repository at %s: %w: %s", path, err, truncateOutput(message))
}

// repoPaths holds the paths that git names for one repository. Each
// path is absolute.
type repoPaths struct {
	// gitDir is the git directory, and its path holds no symbolic
	// link. A linked worktree has a git directory of its own, inside
	// the common git directory.
	gitDir string

	// commonDir is the common git directory. For a linked worktree, it
	// is the git directory of the main checkout.
	commonDir string

	// workTree is the working tree that git uses, or "" for a
	// repository that has none, such as a bare repository. It is the
	// value of core.worktree when the config of the repository sets
	// that key.
	workTree string
}

// readRepoPaths returns the paths that git names for the repository
// that it finds from the directory at dir. git walks up from dir, so a
// directory inside a repository resolves to that repository. git finds
// the repository before it prints a path, so readRepoPaths doubles as
// the repository check.
//
// One git rev-parse command prints every path, because each git
// process that the server starts delays the call. git prints one path
// on a line for each option, in the order of the options.
// --path-format=absolute makes the common git directory an absolute
// path, and git prints the same working tree with and without it.
// --show-toplevel comes last, because git stops at that option in a
// repository that has no working tree. git has then printed both git
// directories, and it exits with status 128.
//
// git exits with the same status when it cannot open the repository,
// so only its message names the cause. readRepoPaths therefore reads
// the message, and it runs git with messageLocale. A repository has no
// working tree only when git printed a path and the message holds
// noWorkTreeMessage. [handler.runRemote] skips the check of the
// working tree for a repository that has none. readRepoPaths must
// therefore return an error for every other failure of git, such as a
// signal that kills git.
//
// A directory outside every repository fails with [ErrNotRepo], and
// [repoOpenError] describes the error for every other failure of git.
//
// The name of a directory can hold a newline, and git then prints its
// path on more than one line. The listing then holds more lines than
// paths, and [splitPathListing] finds where each path ends with one
// more command for each path except the last. A listing that holds
// fewer lines than paths fails with [ErrPathList].
func readRepoPaths(ctx context.Context, dir string) (repoPaths, error) {
	out, message, err := gitOutput(ctx, append(gitEnv(), messageLocale),
		"-C", dir, "rev-parse",
		"--absolute-git-dir", "--path-format=absolute", "--git-common-dir", "--show-toplevel",
	)

	// git prints a path only after it opened the repository.
	noWorkTree := err != nil && out != "" && strings.Contains(message, noWorkTreeMessage)

	if err != nil && !noWorkTree {
		return repoPaths{}, repoOpenError(dir, message, err)
	}

	// git prints both git directories, and then the working tree of a
	// repository that has one.
	want := 3
	if noWorkTree {
		want = 2
	}

	// git ends each path with a newline. Without the last newline, the
	// output holds one path on each line when no path holds a newline.
	body, ended := strings.CutSuffix(out, "\n")
	lines := strings.Split(body, "\n")

	if !ended || len(lines) < want {
		return repoPaths{}, fmt.Errorf(
			"%w: git printed %d lines for the %d paths of the repository at %s",
			ErrPathList, strings.Count(out, "\n"), want, dir,
		)
	}

	if len(lines) > want {
		return splitPathListing(ctx, dir, out, noWorkTree)
	}

	paths := repoPaths{gitDir: lines[0], commonDir: lines[1]}

	if !noWorkTree {
		paths.workTree = lines[2]
	}

	return paths, nil
}

// splitPathListing returns the paths of listing, which [readRepoPaths]
// read for the repository at dir. noWorkTree is set when the
// repository has no working tree. A path of listing holds a newline,
// so the lines of listing do not show where each path ends.
// splitPathListing therefore reads each path except the last with a
// git command of its own, as [readRepoPath] does. The output of each
// such command holds only its path. listing must start with those
// paths, each with the newline that git prints after it. The rest of
// listing is the last path and its newline, so splitPathListing starts
// no command for the last path.
//
// splitPathListing fails with [ErrPathList] when the paths do not make
// up listing, such as when the repository changed between the
// commands. Each path that readRepoPaths returns is therefore a part
// of the one listing, whether or not a path holds a newline.
func splitPathListing(ctx context.Context, dir, listing string, noWorkTree bool) (repoPaths, error) {
	// Each option prints one path, in the order of the listing. The
	// option of the last path is left out.
	options := [][]string{{"--absolute-git-dir"}}
	if !noWorkTree {
		options = append(options, []string{"--path-format=absolute", "--git-common-dir"})
	}

	paths := make([]string, 0, len(options)+1)
	rest := listing

	for _, flags := range options {
		path, err := readRepoPath(ctx, dir, flags...)
		if err != nil {
			return repoPaths{}, err
		}

		var found bool

		rest, found = strings.CutPrefix(rest, path+"\n")
		if !found {
			return repoPaths{}, pathListingError(dir)
		}

		paths = append(paths, path)
	}

	last, found := strings.CutSuffix(rest, "\n")
	if !found {
		return repoPaths{}, pathListingError(dir)
	}

	paths = append(paths, last)

	split := repoPaths{gitDir: paths[0], commonDir: paths[1]}
	if !noWorkTree {
		split.workTree = paths[2]
	}

	return split, nil
}

// pathListingError returns the error of [splitPathListing] for a
// listing of the paths of the repository at dir that the paths of
// their own commands do not make up.
func pathListingError(dir string) error {
	return fmt.Errorf(
		"%w: the paths that git printed one at a time for the repository at %s "+
			"do not make up the listing of its paths",
		ErrPathList, dir,
	)
}

// readRepoPath runs git rev-parse with flags in the directory at dir,
// and it returns the one path that git prints. git ends the path with a
// newline, and readRepoPath removes only that newline, so a newline
// inside the path remains. git runs with messageLocale, because
// [repoOpenError] reads the message of git and describes the error.
func readRepoPath(ctx context.Context, dir string, flags ...string) (string, error) {
	args := slices.Concat([]string{"-C", dir, "rev-parse"}, flags)

	out, message, err := gitOutput(ctx, append(gitEnv(), messageLocale), args...)
	if err != nil {
		return "", repoOpenError(dir, message, err)
	}

	return strings.TrimSuffix(out, "\n"), nil
}

// checkWorkTree checks the working tree of the repository at the
// absolute path abs. paths holds the paths that [readRepoPaths]
// returned for abs, and the repository has a working tree. The working
// tree must lie under an allowed directory, and it must hold the git
// directory of the repository. It must also lie outside every git
// directory.
//
// The allowed directories can hold paths that the sandbox of the
// caller cannot write, such as other checkouts and the hooks
// directory of each git directory. core.worktree can name such a
// path, and git then writes the files of the remote there. git runs a
// file that lands in a hooks directory as a hook. A working tree
// holds the git directory when git finds that git directory from the
// working tree. git finds it through a .git directory or a .git file.
// The caller can write a .git file into a git directory whose hooks it
// cannot write. checkWorkTree therefore also refuses a working tree
// inside a git directory, as [enclosingGitDir] finds it.
//
// git found the git directory of paths from the directory at abs. When
// that directory is the working tree, as [sameDir] decides, a second
// git command there repeats the first, so checkWorkTree starts none.
// For every other working tree, checkWorkTree reads only the git
// directory that git finds from the working tree, with
// [readRepoPath], and it compares the two git directories.
//
// git can also fail to open a repository from the working tree. For
// example, git finds a repository whose git config it cannot parse, or
// core.worktree names a directory that does not exist. git then names
// no git directory, so checkWorkTree refuses the working tree, and the
// error ends with the error of readRepoPath.
func (h *handler) checkWorkTree(ctx context.Context, abs string, paths repoPaths) error {
	workTree := paths.workTree

	err := h.checkDest(workTree)
	if err != nil {
		return err
	}

	enclosing := enclosingGitDir(workTree)
	if enclosing == workTree {
		return fmt.Errorf("%w: %s is a git directory", ErrDeniedWorkTree, workTree)
	}

	if enclosing != "" {
		return fmt.Errorf("%w: %s lies inside the git directory %s", ErrDeniedWorkTree, workTree, enclosing)
	}

	if sameDir(abs, workTree) {
		return nil
	}

	found, err := readRepoPath(ctx, workTree, "--absolute-git-dir")
	if errors.Is(err, ErrTimeout) {
		return err
	}

	if errors.Is(err, ErrNotRepo) {
		return fmt.Errorf("%w: git finds no git directory from %s", ErrDeniedWorkTree, workTree)
	}

	if err != nil {
		return fmt.Errorf("%w: %w", ErrDeniedWorkTree, err)
	}

	if found != paths.gitDir {
		return fmt.Errorf("%w: git finds the git directory %s from %s", ErrDeniedWorkTree, found, workTree)
	}

	return nil
}

// sameDir reports whether the paths a and b name one directory. It
// follows symbolic links, so two spellings of one directory count as
// the same. It reports false when the OS cannot read one of the paths,
// such as a path that names nothing.
func sameDir(a, b string) bool {
	infoA, err := os.Stat(a)
	if err != nil {
		return false
	}

	infoB, err := os.Stat(b)
	if err != nil {
		return false
	}

	return infoA.IsDir() && os.SameFile(infoA, infoB)
}

// enclosingGitDir returns the git directory that holds the directory
// at the absolute path dir, or dir when it is a git directory itself.
// It returns "" for a directory outside every git directory.
//
// A directory named .git is a git directory, whatever it holds. The
// git directory of each checkout has that name. A caller that can
// write that git directory can move aside each entry that [isGitDir]
// looks for, and git still follows a .git file there. The name
// comparison ignores case, because the file system of macOS ignores
// case and git keeps the spelling of a path that core.worktree gives.
// A directory with another name is a git directory when [isGitDir]
// reports it.
func enclosingGitDir(dir string) string {
	for {
		if strings.EqualFold(filepath.Base(dir), ".git") || isGitDir(dir) {
			return dir
		}

		parent := filepath.Dir(dir)
		if parent == dir {
			return ""
		}

		dir = parent
	}
}

// isGitDir reports whether the directory at dir holds the entries
// that git looks for in a git directory. These are a HEAD entry, and
// either the objects and refs directories or a commondir file. git
// accepts a symbolic link as HEAD when the link points into refs/,
// even when the ref does not exist. isGitDir therefore accepts a HEAD
// entry of any type, and it does not follow a link there or read the
// entry. It also reports a directory whose HEAD git rejects.
func isGitDir(dir string) bool {
	_, err := os.Lstat(filepath.Join(dir, "HEAD"))
	if err != nil {
		return false
	}

	commonDir, err := os.Stat(filepath.Join(dir, "commondir"))
	if err == nil && commonDir.Mode().IsRegular() {
		return true
	}

	for _, name := range []string{"objects", "refs"} {
		info, err := os.Stat(filepath.Join(dir, name))
		if err != nil || !info.IsDir() {
			return false
		}
	}

	return true
}

// configValue returns the value that the git config of the repository
// at repo holds for key, or "" when the config does not set the key.
// options holds options of git config, such as --type=bool.
func configValue(ctx context.Context, repo, key string, options ...string) (string, error) {
	args := slices.Concat([]string{"-C", repo, "config"}, options, []string{"--get", key})

	out, err := gitValue(ctx, args...)
	if err != nil {
		// git config exits 1 when the config does not set the key.
		var exitErr *exec.ExitError

		if errors.As(err, &exitErr) && exitErr.ExitCode() == 1 {
			return "", nil
		}

		if errors.Is(err, ErrTimeout) {
			return "", err
		}

		return "", fmt.Errorf("reading git config %s: %w", key, err)
	}

	return out, nil
}

// configEntry is a key of the git config and one value that the config
// stores for that key.
type configEntry struct {
	key   string
	value string
}

// configEntries returns an entry for each value that the git config of
// the repository at repo stores for a key that pattern matches. pattern
// is a regular expression of git config --get-regexp. git matches it
// against a key whose section name and variable name are in lowercase.
func configEntries(ctx context.Context, repo, pattern string) ([]configEntry, error) {
	// -z ends each value with a NUL and puts a newline between a key
	// and its value. A key holds no newline, because git allows none
	// in the name of a subsection.
	out, err := gitValue(ctx, "-C", repo, "config", "-z", "--get-regexp", pattern)
	if err != nil {
		// git config exits 1 when the config sets no key that pattern
		// matches.
		var exitErr *exec.ExitError

		if errors.As(err, &exitErr) && exitErr.ExitCode() == 1 {
			return nil, nil
		}

		if errors.Is(err, ErrTimeout) {
			return nil, err
		}

		return nil, fmt.Errorf("reading git config %s: %w", pattern, err)
	}

	var entries []configEntry

	for entry := range strings.SplitSeq(out, "\x00") {
		key, value, found := strings.Cut(entry, "\n")
		if found {
			entries = append(entries, configEntry{key: key, value: value})
		}
	}

	return entries, nil
}

// remoteURLs returns the URLs configured for remote in repo, with
// insteadOf and pushInsteadOf rewrites applied. When push is set it
// returns the push URLs, which can differ from the fetch URLs. git
// pushes to every push URL, and a fetch uses the first URL. The URLs
// must not appear in messages, because a URL can embed credentials.
//
// A repository that does not configure remote fails with
// [ErrUnknownRemote], as [remoteMissing] decides. git can also fail to
// read a remote that the git config defines, such as a remote whose
// remote.<name>.url key has no value. The error then says that
// remoteURLs could not read the remote, and it names remote and repo.
func remoteURLs(ctx context.Context, repo, remote string, push bool) ([]string, error) {
	args := []string{"-C", repo, "remote", "get-url", "--all"}
	if push {
		args = append(args, "--push")
	}

	args = append(args, remote)

	out, err := gitValue(ctx, args...)
	if err != nil {
		if errors.Is(err, ErrTimeout) {
			return nil, err
		}

		if remoteMissing(err) {
			return nil, fmt.Errorf("%w: %s", ErrUnknownRemote, remote)
		}

		return nil, fmt.Errorf("reading the %s remote of %s: %w", remote, repo, err)
	}

	return strings.Split(out, "\n"), nil
}

// remoteMissing reports whether err is the error of a git remote
// get-url command that found no remote of the name in the repository.
// git 2.30 and later exit with status 2 then, and the manual of git
// remote keeps that status for a remote that git cannot find. git
// exits with another status for every other failure, such as a git
// config that it cannot parse.
func remoteMissing(err error) bool {
	var exitErr *exec.ExitError

	return errors.As(err, &exitErr) && exitErr.ExitCode() == 2
}

// remoteLacksURL reports whether remote has no URL in the repository
// at repo. url is the first URL that [remoteURLs] returns for the
// remote. When push is set, url is a push URL, and remoteLacksURL
// reports whether the remote has no URL and no push URL.
//
// The git config defines a remote without a URL when it stores no URL
// in remote.<name>.url and sets another key of the remote.
// remote.<name>.pushurl and remote.<name>.fetch are such keys. git
// uses the name of a remote without a URL as its URL, so git remote
// get-url prints the name and exits with status 0. git pushes to the
// push URLs of a remote, and to its URLs when it has no push URL. A
// remote that has a push URL and no URL therefore still takes a push.
//
// The git config can also store the name of the remote as its URL.
// remoteLacksURL therefore reads remote.<name>.url when url is the
// name of the remote, and for a push it also reads
// remote.<name>.pushurl. [configValue] returns the last value that the
// config stores for a key. An empty value clears the URLs that the
// config stores before it, in git 2.46 and later. The config therefore
// stores no URL under a key when configValue returns "".
//
// git applies the url.<base>.insteadOf rewrites to the name as well,
// and for a push the url.<base>.pushInsteadOf rewrites. When a rewrite
// changes the name, git reads another URL for the remote than its
// name, and it connects to that URL. remoteLacksURL then returns
// false.
//
// A file under .git/remotes or .git/branches can also store the name
// of the remote as its URL. git reads the same URL for that remote as
// for a remote without a URL, and remoteLacksURL returns true for
// both remotes.
func remoteLacksURL(ctx context.Context, repo, remote, url string, push bool) (bool, error) {
	if url != remote {
		return false, nil
	}

	keys := []string{"remote." + remote + ".url"}
	if push {
		keys = append(keys, "remote."+remote+".pushurl")
	}

	for _, key := range keys {
		stored, err := configValue(ctx, repo, key)
		if err != nil {
			return false, err
		}

		if stored != "" {
			return false, nil
		}
	}

	return true, nil
}

// noRemoteURLError returns the [ErrNoRemoteURL] error for remote. The
// error names the key of the git config that stores no URL. For a
// push, it also names the key that stores no push URL.
func noRemoteURLError(remote string, push bool) error {
	detail := "the git config stores no URL in remote." + remote + ".url"
	if push {
		detail += " and no push URL in remote." + remote + ".pushurl"
	}

	return fmt.Errorf("%w: %s: %s", ErrNoRemoteURL, remote, detail)
}

// checkRemoteInputs validates the fields shared by the remote
// operation tools: the repository path, the remote name, and an
// optional branch or tag name.
func checkRemoteInputs(repo, remote, ref string) error {
	err := checkRepoInput(repo)
	if err != nil {
		return err
	}

	err = checkRemoteName(remote)
	if err != nil {
		return err
	}

	if ref != "" {
		return checkRefName(ref)
	}

	return nil
}

// checkRepoInput validates the repo field of a tool that works on an
// existing local repository.
func checkRepoInput(repo string) error {
	if repo == "" {
		return ErrMissingRepo
	}

	if strings.HasPrefix(repo, "-") {
		return ErrDeniedRepoPrefix
	}

	return nil
}

// checkRemoteName verifies that remote is a plain remote name, never
// a URL or an option.
func checkRemoteName(remote string) error {
	if !remoteNamePattern.MatchString(remote) {
		return fmt.Errorf("%w: %q", ErrDeniedRemote, remote)
	}

	return nil
}

// checkRefName verifies that ref is a plain branch or tag name,
// never a refspec (no ':' or '+', so remote deletes and force pushes
// are unreachable) and never a form git reserves.
func checkRefName(ref string) error {
	if !refNamePattern.MatchString(ref) {
		return fmt.Errorf("%w: %q", ErrDeniedRefName, ref)
	}

	if strings.Contains(ref, "..") ||
		strings.HasSuffix(ref, ".lock") ||
		strings.HasSuffix(ref, "/") ||
		strings.HasSuffix(ref, ".") {
		return fmt.Errorf("%w: %q", ErrDeniedRefName, ref)
	}

	return nil
}

// remoteOrDefault returns remote, or [defaultRemote] when it is
// empty.
func remoteOrDefault(remote string) string {
	if remote == "" {
		return defaultRemote
	}

	return remote
}

// truncateOutput trims s to [maxOutputBytes], keeping the tail
// because git prints the ref-update summary last, and prefixes a
// marker when bytes are dropped.
func truncateOutput(s string) string {
	if len(s) <= maxOutputBytes {
		return s
	}

	return "[output truncated]\n" + s[len(s)-maxOutputBytes:]
}

// remoteResult formats a successful remote operation as a tool
// result, appending git's captured output when there is any.
func remoteResult(action, out string) *mcp.CallToolResult {
	msg := action
	if out != "" {
		msg += "\n\n" + out
	}

	return &mcp.CallToolResult{
		Content: []mcp.Content{&mcp.TextContent{Text: msg}},
	}
}

// effectiveTimeout returns the timeout to apply for a single
// tool call. A non-zero perCallSecs overrides h.timeout;
// otherwise h.timeout is used (and 0 disables the bound).
func (h *handler) effectiveTimeout(perCallSecs int) time.Duration {
	if perCallSecs > 0 {
		return time.Duration(perCallSecs) * time.Second
	}

	return h.timeout
}

// timeoutError returns an [ErrTimeout]-wrapped error when ctx
// has expired, and nil otherwise. Use it inside an existing
// `if err != nil` branch around a git subprocess to convert a
// generic subprocess failure into a recognizable timeout.
func timeoutError(ctx context.Context) error {
	ctxErr := ctx.Err()
	if ctxErr == nil {
		return nil
	}

	return fmt.Errorf("%w: %w", ErrTimeout, ctxErr)
}

// githubCredentialHelper is the git credential helper that answers
// with the token of GH_TOKEN. The helper reads the token from the
// environment of git, so the token does not appear in the arguments
// of every git command.
//
//nolint:gosec // G101: the helper holds no credential, because it reads GH_TOKEN.
const githubCredentialHelper = `!f() { echo username=x-access-token; echo password=$GH_TOKEN; }; f`

// credentialArgs returns git -c flags that give the credential helper
// of the token to each https connection to github.com. It returns nil
// when no token is set.
//
// The flags name no URL of the call. One git command can connect to
// more than one host, as a push to a remote with several push URLs
// does. git clone connects to the url input after it applies the
// url.<base>.insteadOf rewrites of the git config. A conditional
// include of the global config can hold a rewrite for the new clone
// alone. The server cannot apply that rewrite before the clone.
//
// git applies the key credential.https://github.com.helper only to a
// connection to https://github.com, after every rewrite. The empty
// value of that key removes the helpers of the config files for that
// host. Those helpers still answer for every other host.
func (h *handler) credentialArgs() []string {
	if h.token == "" {
		return nil
	}

	return []string{
		"-c", "credential.https://github.com.helper=",
		"-c", "credential.https://github.com.helper=" + githubCredentialHelper,
	}
}

// gitEnv returns the environment for git subprocesses. It preserves
// the inherited environment except the variables of
// repositoryVariables. It forces non-interactive behavior: no
// credential prompt, no editor for merge or rebase messages, and no
// SSH passphrase prompt. It sets GIT_SSH_COMMAND only when the caller
// has not configured one.
//
// Each variable that gitEnv sets also keeps git from running a
// command that the git config names. git reads the editor, the SSH
// command, the program that asks for a password, and the proxy
// command of the git:// transport from the environment first. It
// reads core.editor, sequence.editor, core.sshCommand, core.askPass,
// and core.gitProxy only when the variable is not set. gitEnv
// therefore sets GIT_ASKPASS and GIT_PROXY_COMMAND when the inherited
// environment does not. GIT_ASKPASS takes the value of SSH_ASKPASS,
// which git reads after core.askPass. GIT_PROXY_COMMAND is empty,
// which runs no proxy.
//
// gitEnv removes each variable of repositoryVariables. Each git
// command of the server names its repository in its arguments. The
// name is the directory after -C, the git directory after --git-dir,
// or the destination of a clone. Without the variables, git acts on
// that repository, whatever repository the environment of the server
// names.
//
// GIT_CONFIG is one of the variables. With that variable set, a git
// config command without a file option reads and writes only the file
// that the variable names. Every other git command ignores the
// variable. The server reads the config of a repository with git
// config, as [readRepoConfig] and [configValue] do. It then runs git
// commands that read the config files of the repository. Without the
// variable, git config reads the same files.
func gitEnv() []string {
	// git reads a variable with an empty value as a set variable. With
	// an empty GIT_DIR, git finds no repository, and with an empty
	// GIT_CONFIG, git config fails. gitEnv therefore removes each
	// variable, and it does not give the variable an empty value.
	env := slices.DeleteFunc(os.Environ(), func(entry string) bool {
		name, _, _ := strings.Cut(entry, "=")

		return slices.Contains(repositoryVariables, name)
	})

	env = append(env,
		"GIT_TERMINAL_PROMPT=0",
		"GIT_EDITOR=true",
		"GIT_SEQUENCE_EDITOR=true",
	)

	if os.Getenv("GIT_SSH_COMMAND") == "" {
		env = append(env, "GIT_SSH_COMMAND=ssh -o BatchMode=yes")
	}

	if _, ok := os.LookupEnv("GIT_ASKPASS"); !ok {
		env = append(env, "GIT_ASKPASS="+os.Getenv("SSH_ASKPASS"))
	}

	if _, ok := os.LookupEnv("GIT_PROXY_COMMAND"); !ok {
		env = append(env, "GIT_PROXY_COMMAND=")
	}

	return env
}

// commandEnv returns the environment of a git command that contacts a
// remote or changes a repository. It extends [gitEnv].
// GIT_ALLOW_PROTOCOL makes git refuse each transport that
// [handler.protocols] does not name, whatever the git config allows.
// The variable that hookSwitchEnv names holds the value that
// [hookOptions] gives to hook.<name>.enabled.
func (h *handler) commandEnv() []string {
	return append(gitEnv(),
		"GIT_ALLOW_PROTOCOL="+strings.Join(h.protocols(), ":"),
		hookSwitchEnv+"=false",
	)
}

// protocols returns the names of the git transports that the handler
// lets git use. They are the transports of the URLs that
// [handler.checkURL] accepts. The list never holds ext, the transport
// that runs a command from the URL. git resolves a remote again after
// [handler.runRemote] checks its URLs, and the git config can rewrite
// a URL or name a transport for a remote, so git enforces the list
// itself.
func (h *handler) protocols() []string {
	protocols := []string{"https", "ssh"}

	if h.allowInsecure {
		protocols = append(protocols, "http", "git")
	}

	if h.allowFileURLs {
		protocols = append(protocols, "file")
	}

	return protocols
}

// checkDest verifies that dest is under one of the allowed
// directories. If no directories are configured, all paths
// are accepted. Symlinks along the path are resolved to
// prevent directory escapes.
//
// checkDest compares the absolute path of dest with each allowed
// directory. Each allowed directory must therefore be an absolute
// path, as [resolveAllowDirs] returns it.
func (h *handler) checkDest(dest string) error {
	if len(h.allowDirs) == 0 {
		return nil
	}

	abs, err := filepath.Abs(dest)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrDeniedDest, err)
	}

	abs = resolveExistingPrefix(abs)

	for _, dir := range h.allowDirs {
		rel, relErr := filepath.Rel(dir, abs)
		if relErr != nil {
			continue
		}

		// A path outside dir has a relative path whose first segment
		// is "..". A name that starts with two dots, such as
		// "..owner", is another segment, and it remains under dir.
		if !filepath.IsLocal(rel) {
			continue
		}

		return nil
	}

	return fmt.Errorf(
		"%w: must be under %v",
		ErrDeniedDest, h.allowDirs,
	)
}

// maxLinks is the number of symbolic links that
// [resolveExistingPrefix] follows on one path. [filepath.EvalSymlinks]
// follows the same number.
const maxLinks = 255

// resolveExistingPrefix resolves the symbolic links of an absolute path
// as far as the path exists, and it keeps the rest of the path as
// text. [handler.checkDest] and [resolveAllowDirs] make each path
// absolute before they pass it.
//
// resolveExistingPrefix reads the path one element at a time from its
// start, as the OS does. It reads the target of each symbolic link in
// place of the link, also when that target does not exist. A path
// through the link therefore names the same directory before and
// after someone creates the target. A ".." after a symbolic link leads
// to the parent of the target of the link, whether or not the target
// or a later element exists. A ".." after an element that does not
// exist drops that element. After maxLinks links, such as on a loop of
// links, the function keeps each later link as text.
func resolveExistingPrefix(path string) string {
	sep := string(filepath.Separator)

	// resolved holds the elements that the loop has read, with the
	// target of each link in place of the link. The OS reads a ".."
	// against that path, so filepath.Dir drops the last element as
	// text.
	resolved := sep
	links := 0

	for rest := path; rest != ""; {
		var elem string

		elem, rest, _ = strings.Cut(rest, sep)

		switch elem {
		case "", ".":
			continue
		case "..":
			resolved = filepath.Dir(resolved)

			continue
		}

		next := filepath.Join(resolved, elem)

		// os.Lstat fails for an element that does not exist, and
		// os.Readlink fails for a link that the OS cannot read. Each
		// of those elements remains as text.
		info, err := os.Lstat(next)
		if err != nil || info.Mode()&os.ModeSymlink == 0 || links == maxLinks {
			resolved = next

			continue
		}

		target, err := os.Readlink(next)
		if err != nil || target == "" {
			resolved = next

			continue
		}

		links++

		// The OS reads an absolute target from the root, and a
		// relative target against the directory that holds the link.
		// That directory is still in resolved.
		if filepath.IsAbs(target) {
			resolved = sep
		}

		rest = target + sep + rest
	}

	return resolved
}

// acquireLock takes an exclusive flock on the file at path.lock, and
// it creates that file when the path names none. It returns a function
// that removes the file and releases the lock.
//
// A call that waits for the flock opened the file of the call that
// holds the lock. The holder removes that file when it releases the
// lock. The waiting call then takes the flock of a file that the path
// does not name. That flock excludes no later call, because a later
// call creates a new file at the path and locks the new file.
// acquireLock therefore compares the file that it locked with the file
// at the path, and it opens the path again when they differ.
//
// The wait ends when ctx expires. acquireLock then returns an error
// that wraps [ErrTimeout] and [ErrLocked] and names the lock file, and
// it does not remove that file, which belongs to the holder.
func acquireLock(ctx context.Context, path string) (func(), error) {
	lockPath := path + ".lock"

	for {
		lockFile, err := os.Create(lockPath) //nolint:gosec // G301: lock path is derived from validated input.
		if err != nil {
			return nil, fmt.Errorf("creating lock file: %w", err)
		}

		err = flock(ctx, lockFile)
		if err != nil {
			closeLockFile(lockFile)

			return nil, err
		}

		current, err := namesFile(lockPath, lockFile)
		if err != nil {
			closeLockFile(lockFile)

			return nil, fmt.Errorf("checking lock file: %w", err)
		}

		if current {
			return func() { releaseLock(lockPath, lockFile) }, nil
		}

		closeLockFile(lockFile)
	}
}

// flock takes an exclusive flock on lockFile. A blocking flock does not
// return when ctx expires, so flock tries without blocking every
// [lockPollInterval] until the lock is free or ctx expires.
func flock(ctx context.Context, lockFile *os.File) error {
	for {
		//nolint:gosec // G115: Fd fits in int on all supported platforms.
		err := syscall.Flock(int(lockFile.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return nil
		}

		if !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, syscall.EINTR) {
			return fmt.Errorf("acquiring lock: %w", err)
		}

		select {
		case <-ctx.Done():
			return fmt.Errorf("%w: %w: %s: %w", ErrTimeout, ErrLocked, lockFile.Name(), ctx.Err())
		case <-time.After(lockPollInterval):
		}
	}
}

// releaseLock removes the lock file at lockPath, and then it closes
// lockFile. The close releases the flock. The removal comes first, so
// the caller holds the flock for as long as lockPath names the file. A
// call that waited for the flock then finds that lockPath does not
// name the file that it locked. It opens the path again, as
// [acquireLock] describes. With the other order, a waiting call can
// take the flock and compare the files before the removal. It then
// holds the flock of a file that the path does not name.
func releaseLock(lockPath string, lockFile *os.File) {
	err := os.Remove(lockPath)
	if err != nil {
		slog.Warn("removing lock file", slog.Any("error", err))
	}

	closeLockFile(lockFile)
}

// closeLockFile closes lockFile, and it logs the error of a close that
// fails.
func closeLockFile(lockFile *os.File) {
	err := lockFile.Close()
	if err != nil {
		slog.Warn("closing lock file", slog.Any("error", err))
	}
}

// namesFile reports whether path names the open file f. It reports
// false when path names no file.
func namesFile(path string, f *os.File) (bool, error) {
	opened, err := f.Stat()
	if err != nil {
		return false, fmt.Errorf("reading open file: %w", err)
	}

	named, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}

	if err != nil {
		return false, fmt.Errorf("reading file at path: %w", err)
	}

	return os.SameFile(opened, named), nil
}

// toolError wraps err as an MCP tool-level error result.
func toolError(err error) *mcp.CallToolResult {
	return &mcp.CallToolResult{
		Content: []mcp.Content{&mcp.TextContent{Text: err.Error()}},
		IsError: true,
	}
}
