package kubectx

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"gopkg.in/yaml.v3"
)

// dirPrefix is the basename prefix that [RemoveSessionDir]
// and [SweepOrphans] use to identify per-session Claude kubectx
// directories. The Claude Code launcher wrapper names each directory
// claude-kubectx.<pid>. [SweepParent] describes where the wrapper
// creates the directory.
const dirPrefix = "claude-kubectx."

// kubeconfigContexts is the minimal kubeconfig subset the bash gate
// needs: the active current-context plus the set of locally-defined
// context names. Cluster/user/auth material is intentionally not
// modeled -- the gate only decides whether a context is selectable,
// never reads creds.
type kubeconfigContexts struct {
	CurrentContext string `yaml:"current-context"`
	Contexts       []struct {
		Name string `yaml:"name"`
	} `yaml:"contexts"`
}

// loadKubeconfigContexts reads and parses the named kubeconfig into
// a [kubeconfigContexts].
func loadKubeconfigContexts(path string) (*kubeconfigContexts, error) {
	data, err := os.ReadFile(path) //nolint:gosec // G703: the path comes from the environment of the session.
	if err != nil {
		return nil, fmt.Errorf("read kubeconfig: %w", err)
	}

	var cfg kubeconfigContexts

	err = yaml.Unmarshal(data, &cfg)
	if err != nil {
		return nil, fmt.Errorf("parse kubeconfig: %w", err)
	}

	return &cfg, nil
}

// Selected returns the local merged kubeconfig path when a
// context is effectively selected for kubectl, or "" when nothing
// usable is selected. The bash gate denies kubectl on "".
//
// $CLAUDE_KUBECTX_LOCAL is the first entry in the wrapper's merged
// $KUBECONFIG and holds the authoritative current-context. A
// context counts as selected only when current-context is non-empty
// AND one of:
//   - it names a context in the union of local.yaml and, on the guest
//     image, the guest's ~/.kube/config (in-sandbox cluster-admin
//     creds, inline in whichever of those two files defines it), or
//   - the external sidecar symlink exists at $CLAUDE_KUBECTX_SIDECAR,
//     meaning mcp-kubectx published usable view-scoped creds.
//
// The compound check rejects a `kubectl config use-context
// <external>` for a context that was never MCP-selected: it sets
// current-context but leaves no sidecar, so the gate still emits the
// actionable "select a context first" deny instead of letting
// kubectl fail with a raw auth error. The bare stub (empty
// current-context) likewise denies.
//
// current-context is read from local.yaml only, preserving the
// "select first" authority even when the named context is defined in
// the guest config.
func Selected() string {
	local := os.Getenv("CLAUDE_KUBECTX_LOCAL")
	if local == "" {
		return ""
	}

	cfg, err := loadKubeconfigContexts(local)
	if err != nil || cfg.CurrentContext == "" {
		return ""
	}

	if contextInUnion(cfg, cfg.CurrentContext) {
		return local
	}

	sidecar := os.Getenv("CLAUDE_KUBECTX_SIDECAR")
	if sidecar == "" {
		return ""
	}

	_, err = os.Lstat(sidecar) //nolint:gosec // G703: the path comes from the environment of the session.
	if err != nil {
		return ""
	}

	return local
}

// contextInUnion reports whether name is defined in the local
// kubeconfig contexts or, when $CLAUDE_KUBECTX_GUEST_CONFIG is set, in
// the guest's ~/.kube/config. The guest config is loaded tolerantly:
// an unset var or a missing/unreadable file contributes no contexts,
// so off-guest the check is exactly the local-only membership test.
//
// The var is read from the hook-router's own process env, descended
// from the wrapped claude process that exported it -- the same
// provenance as $CLAUDE_KUBECTX_LOCAL / $CLAUDE_KUBECTX_SIDECAR -- so
// it is present whenever the gate evaluates a guest-local selection.
//
// This is the gate-side twin of mcp-kubectx's localContextNames union.
// The two live in separate binaries with no shared package, so the
// local+guest membership rule is maintained in both; keep them in sync.
func contextInUnion(local *kubeconfigContexts, name string) bool {
	defines := func(cfg *kubeconfigContexts) bool {
		for _, c := range cfg.Contexts {
			if c.Name == name {
				return true
			}
		}

		return false
	}

	if defines(local) {
		return true
	}

	guest := os.Getenv("CLAUDE_KUBECTX_GUEST_CONFIG")
	if guest == "" {
		return false
	}

	cfg, err := loadKubeconfigContexts(guest)
	if err != nil {
		return false
	}

	return defines(cfg)
}

// RemoveSessionDir removes the per-session kubectx directory rooted
// at $CLAUDE_KUBECTX_DIR. The directory is created by the Claude
// Code launcher wrapper, populated by mcp-kubectx's
// [publishSidecar], and unused after the session exits.
//
// Cleanup is best-effort: a missing dir, a permissions failure, or
// a malformed env var all log at warn and return nil. The hook is
// fired by Claude Code as its session terminates, so a non-zero
// exit would only produce noise the user cannot act on.
//
// Containment guard: the env value must end in $dirPrefix<pid>
// or [RemoveSessionDir] refuses to recurse. Without that check a
// rogue env value (e.g. CLAUDE_KUBECTX_DIR=/home/user) would let
// the hook nuke the user's home dir on session end.
func RemoveSessionDir(logger *slog.Logger) error {
	dir := os.Getenv("CLAUDE_KUBECTX_DIR")
	if dir == "" {
		return nil
	}

	if !isSessionDir(dir) {
		logger.Warn("refusing to remove unrecognized CLAUDE_KUBECTX_DIR",
			slog.String("dir", dir),
		)

		return nil
	}

	err := os.RemoveAll(dir) //nolint:gosec // G703: isSessionDir checked the path from the environment.
	if err != nil {
		logger.Warn("remove session kubectx dir",
			slog.String("dir", dir),
			slog.Any("error", err),
		)

		return nil
	}

	logger.Info("removed session kubectx dir", slog.String("dir", dir))

	return nil
}

// dirPID extracts the PID encoded in a per-session kubectx
// directory's basename, reporting ok only when name has the exact
// $dirPrefix<pid> pattern the launcher wrapper produces: the
// prefix followed by a canonical positive decimal PID. Non-canonical
// suffixes (a leading sign, leading zeros, non-digits, or a
// non-positive value) are rejected so neither the SessionEnd
// containment guard nor the SessionStart sweep acts on a path that
// only superficially resembles a session dir.
func dirPID(name string) (int, bool) {
	if !strings.HasPrefix(name, dirPrefix) {
		return 0, false
	}

	suffix := name[len(dirPrefix):]

	pid, err := strconv.Atoi(suffix)
	if err != nil || pid <= 0 || strconv.Itoa(pid) != suffix {
		return 0, false
	}

	return pid, true
}

// isSessionDir reports whether path has the
// $dirPrefix<pid> basename pattern produced by the launcher
// wrapper. Pinning the pattern on both the basename and a canonical
// PID suffix prevents removal of an arbitrary path injected through
// the env var.
func isSessionDir(path string) bool {
	_, ok := dirPID(filepath.Base(path))

	return ok
}

// SweepOrphans removes orphaned per-session kubectx directories
// in parent whose PID suffix is no longer alive. hook-router runs it
// on SessionStart (best-effort) so a crashed session that skipped its
// SessionEnd hook gets cleaned up the next time Claude starts.
//
// The sweep skips each directory whose PID a live process holds. When
// a new session gets the PID of a crashed session, the launcher
// wrapper removes the leftover directory before it creates its own.
//
// hook-router passes [SweepParent] as parent. The sweep compares each
// PID with the processes of this host, so parent must hold the
// directories of this host only. A directory that another machine
// created over NFS names a PID of that machine.
func SweepOrphans(parent string, logger *slog.Logger) {
	entries, err := os.ReadDir(parent)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			logger.Debug("sweep kubectx dirs: read parent",
				slog.String("parent", parent),
				slog.Any("error", err),
			)
		}

		return
	}

	for _, e := range entries {
		name := e.Name()

		pid, ok := dirPID(name)
		if !ok {
			continue
		}

		if pidAlive(pid) {
			continue
		}

		full := filepath.Join(parent, name)

		err = os.RemoveAll(full)
		if err != nil {
			logger.Warn("sweep kubectx dirs: remove",
				slog.String("dir", full),
				slog.Any("error", err),
			)

			continue
		}

		logger.Info("swept orphaned kubectx dir", slog.String("dir", full))
	}
}

// pidAlive reports whether pid names a live process. Uses signal 0,
// which performs the existence + permission check without delivering
// a signal: kill(pid, 0) returns ESRCH for a dead pid and EPERM for
// a live pid owned by another uid. Only ESRCH is treated as dead so
// the sweep does not delete a still-active session's dir when run
// under a different uid (defensive; in practice both sessions run as
// the same user).
func pidAlive(pid int) bool {
	err := syscall.Kill(pid, 0)
	if err == nil {
		return true
	}

	return !errors.Is(err, syscall.ESRCH)
}

// SweepParent returns the directory in which the launcher wrapper
// creates the per-session kubectx dirs. The wrapper exports the dir of
// its session as $CLAUDE_KUBECTX_DIR, so the parent of that value is
// the sweep root. On a Linux host, the wrapper creates the dir in
// $XDG_RUNTIME_DIR, or in /tmp without that variable. On a Darwin
// host, home/claude.nix names a fixed parent outside /tmp, because
// macOS deletes old files under /tmp while their session still runs.
//
// The parent of $CLAUDE_KUBECTX_DIR keeps the sweep where the wrapper
// wrote on each platform, even when hook-router's own
// $XDG_RUNTIME_DIR differs from the wrapper's. Without
// $CLAUDE_KUBECTX_DIR, as in a session that did not start through the
// wrapper, SweepParent applies the Linux rule on every platform.
func SweepParent() string {
	if dir := os.Getenv("CLAUDE_KUBECTX_DIR"); dir != "" {
		return filepath.Dir(dir)
	}

	if d := os.Getenv("XDG_RUNTIME_DIR"); d != "" {
		return d
	}

	return "/tmp"
}
