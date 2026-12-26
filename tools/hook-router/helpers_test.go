package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"go.jacobcolvin.com/dotfiles/tools/hook-router/cmdrules"
	"go.jacobcolvin.com/dotfiles/tools/hook-router/state"
)

// testPID is the claude_pid used by handler tests that exercise the
// pending-plan handoff.
const testPID = "12345"

// Reason strings mirrored from the rule bundles in home/claude.nix.
// The cmdrules package owns the matcher-level coverage of these rules;
// the copies here exist so the handler-level integration tests can
// assert against the same decisions production emits.
const (
	cloneDeniedReason        = "Direct git clone of a remote URL is blocked. Use mcp__git__git_clone instead. A clone from a local path runs in Bash."
	fetchDeniedReason        = "Direct git fetch usage is blocked. Use mcp__git__git_fetch instead. That tool refuses a remote on the local file system. Fetch from one in Bash by a literal path that starts with `/`, `./`, `../`, or `file://`, as in `git fetch ../other main`, or by the name of a remote with a local URL, as in `git -C /tmp/clone fetch origin`. Give `-C` or `cd` a literal path."
	pullDeniedReason         = "Direct git pull usage is blocked. Use mcp__git__git_pull instead. That tool refuses a remote on the local file system. Pull from one in Bash by a literal path that starts with `/`, `./`, `../`, or `file://`, as in `git pull ../other main`, or by the name of a remote with a local URL, as in `git -C /tmp/clone pull origin`. Give `-C` or `cd` a literal path."
	pushDeniedReason         = "Direct git push usage is blocked. Use mcp__git__git_push instead. That tool refuses a remote on the local file system. Push to one in Bash by a literal path that starts with `/`, `./`, `../`, or `file://`, as in `git push ../other main`."
	remoteUpdateDeniedReason = "Direct git remote update usage is blocked. Use mcp__git__git_fetch instead. That tool refuses a remote on the local file system. Fetch from one in Bash by a literal path that starts with `/`, `./`, `../`, or `file://`, and name its remote-tracking branches in the refspec, as in `git fetch ../other '+refs/heads/*:refs/remotes/origin/*'`."
	kubectxReason            = "Do not use kubectx or kubens directly. Use mcp__kubectx__list to list contexts and mcp__kubectx__select to switch contexts."
	ghGroupAskReason         = "This gh subcommand can mutate GitHub state. Confirm before running."
	ghFallbackAskReason      = "This gh subcommand is not on the read-only allowlist. Confirm before running; prefer mcp__github__* tools for reads."
	ghAPIDeniedReason        = "`gh api` reaches api.github.com, which is denied. Clone with mcp__git__git_clone to read repository files locally, or use the mcp__github__* tools for issues, PRs, releases, and search."
	ghRepoViewTool           = "mcp__git__git_clone (the README) or mcp__github__search_repositories (repository metadata)"
	ghCIWaitHint             = "To wait for CI in a script, run `gh run watch <run-id> --exit-status --interval 30 >/dev/null` or `gh pr checks <number> --watch --interval 30 >/dev/null`, and read the result from the exit code. Exit code 0 means that CI passed, but `gh pr checks` also exits 0 when a check was canceled. On any other code, read stderr first, because gh also fails on its own errors, such as when a pull request has no checks yet. Without the redirect, both print the full status at each refresh. Get the run ID from mcp__github__actions_list (list_workflow_runs)."
	ghHeadWaitHint           = "To wait for a new head commit in a script, poll `git ls-remote https://github.com/<owner>/<repo> refs/pull/<number>/head`."
)

// canonicalRules mirrors the rules wired into home/claude.nix for the
// git and kubectx bundles, matching the same-named fixture in the
// cmdrules package tests. Update both when home/claude.nix gains or
// drops rules.
func canonicalRules() *cmdrules.Engine {
	return cmdrules.New([]cmdrules.Rule{
		{
			Command:       "git",
			Args:          []string{"clone"},
			OnlyRemoteURL: true,
			Reason:        cloneDeniedReason,
		},
		{
			Command:           "git",
			Args:              []string{"fetch"},
			ExceptLocalPath:   true,
			ExceptLocalRemote: true,
			Reason:            fetchDeniedReason,
		},
		{
			Command:           "git",
			Args:              []string{"pull"},
			ExceptLocalPath:   true,
			ExceptLocalRemote: true,
			Reason:            pullDeniedReason,
		},
		{
			Command:         "git",
			Args:            []string{"push"},
			ExceptLocalPath: true,
			Reason:          pushDeniedReason,
		},
		{
			Command: "git",
			Args:    []string{"remote", "update"},
			Reason:  remoteUpdateDeniedReason,
		},
		{
			Command: "kubectx",
			Reason:  kubectxReason,
		},
		{
			Command: "kubens",
			Reason:  kubectxReason,
		},
	})
}

// ghAskRules mirrors the gh ask-rule bundle in home/claude.nix:
// subcommand-scoped rules first, top-level fallback last. Each group's
// except set is the union of its allowed read-only or local-only leaves
// and its redirected leaves. Matches the same-named fixture in the
// cmdrules package tests.
func ghAskRules() *cmdrules.Engine {
	group := func(name string, except ...string) cmdrules.Rule {
		return cmdrules.Rule{
			Command: "gh",
			Args:    []string{name},
			Except:  except,
			Action:  "ask",
			Reason:  ghGroupAskReason,
		}
	}

	return cmdrules.New([]cmdrules.Rule{
		group("alias", "list"),
		group("attestation", "download", "trusted-root", "verify"),
		group("cache", "list"),
		group("codespace", "list", "logs", "view"),
		group("config", "clear-cache", "get", "list"),
		group("discussion", "list", "view"),
		group("event", "listen"),
		group("extension", "list", "search"),
		group("gist", "list", "view"),
		group("gpg-key", "list"),
		group("issue", "status", "list", "view"),
		group("label", "list"),
		group("org", "list"),
		group("pr", "checkout", "checks", "status", "diff", "list", "view"),
		group("project", "field-list", "item-list", "list", "view"),
		group("release", "download", "verify", "verify-asset", "list", "view"),
		group("repo", "gitignore", "license", "list", "set-default"),
		group("ruleset", "check", "list", "view"),
		group("run", "download", "watch", "view", "list"),
		group("secret", "list"),
		group("ssh-key", "list"),
		group("variable", "get", "list"),
		group("workflow", "view", "list"),
		{
			Command: "gh",
			Except: []string{
				"alias", "attestation", "cache", "codespace", "config",
				"discussion", "event", "extension", "gist", "gpg-key",
				"issue", "label", "org",
				"pr", "project", "release", "repo", "ruleset", "run",
				"secret", "ssh-key", "variable", "workflow",
				"browse", "completion", "licenses", "status",
				"help", "version", "--version",
			},
			Action: "ask",
			Reason: ghFallbackAskReason,
		},
	})
}

// ghRedirectReason mirrors the redirect deny reason produced in
// home/claude.nix for a gh read subcommand with a github MCP equivalent.
func ghRedirectReason(tool string) string {
	return "Read via " + tool + " instead of the gh CLI."
}

// ghHintedRedirectReason mirrors the reason of a gh read subcommand
// that ghRedirectHints in home/claude.nix gives a hint.
func ghHintedRedirectReason(tool, hint string) string {
	return ghRedirectReason(tool) + " " + hint
}

// ghRedirectRules mirrors the gh redirect deny-rule bundle in
// home/claude.nix, including the blanket `gh api` deny that leads it.
// Matches the same-named fixture in the cmdrules package tests.
func ghRedirectRules() *cmdrules.Engine {
	redirect := func(tool string, args ...string) cmdrules.Rule {
		return cmdrules.Rule{
			Command: "gh",
			Args:    args,
			Reason:  ghRedirectReason(tool),
		}
	}

	hinted := func(tool, hint string, args ...string) cmdrules.Rule {
		return cmdrules.Rule{
			Command: "gh",
			Args:    args,
			Reason:  ghHintedRedirectReason(tool, hint),
		}
	}

	return cmdrules.New([]cmdrules.Rule{
		{
			Command: "gh",
			Args:    []string{"api"},
			Reason:  ghAPIDeniedReason,
		},
		redirect(
			"mcp__github__get_discussion (+ mcp__github__get_discussion_comments for the thread)",
			"discussion",
			"view",
		),
		redirect("mcp__github__list_discussions", "discussion", "list"),
		redirect("mcp__github__get_gist", "gist", "view"),
		redirect("mcp__github__list_gists", "gist", "list"),
		redirect("mcp__github__issue_read", "issue", "view"),
		redirect("mcp__github__list_issues", "issue", "list"),
		redirect("mcp__github__list_label", "label", "list"),
		hinted("mcp__github__pull_request_read", ghCIWaitHint+" "+ghHeadWaitHint, "pr", "view"),
		redirect("mcp__github__list_pull_requests", "pr", "list"),
		redirect("mcp__github__projects_get (get_project)", "project", "view"),
		redirect("mcp__github__projects_list (list_projects)", "project", "list"),
		redirect("mcp__github__projects_list (list_project_fields)", "project", "field-list"),
		redirect("mcp__github__projects_list (list_project_items)", "project", "item-list"),
		redirect("mcp__github__get_release_by_tag / mcp__github__get_latest_release", "release", "view"),
		redirect("mcp__github__list_releases", "release", "list"),
		redirect("mcp__github__repository_ruleset_read (get)", "ruleset", "view"),
		redirect("mcp__github__repository_ruleset_read (list)", "ruleset", "list"),
		redirect("mcp__github__repository_ruleset_read (get_rules_for_branch)", "ruleset", "check"),
		hinted(
			"mcp__github__actions_get (get_workflow_run) / mcp__github__get_job_logs for logs",
			ghCIWaitHint,
			"run",
			"view",
		),
		hinted("mcp__github__actions_list (list_workflow_runs)", ghCIWaitHint, "run", "list"),
		redirect("mcp__github__actions_get (get_workflow)", "workflow", "view"),
		redirect("mcp__github__actions_list (list_workflows)", "workflow", "list"),
		redirect("mcp__github__search_code / search_issues / search_pull_requests / search_repositories", "search"),
	})
}

// ghWriteRedirectReason mirrors the redirect deny reason produced in
// home/claude.nix for a gh write subcommand that has a github MCP
// equivalent.
func ghWriteRedirectReason(tool string) string {
	return "Write via " + tool + " instead of the gh CLI."
}

// ghWriteRedirectRules mirrors the deny rules that home/claude.nix
// builds from ghWriteRedirectGroups. Each rule denies a mutating gh
// subcommand whose mutation a github MCP write tool covers, and its
// reason names that tool. Matches the same-named fixture in the
// cmdrules package tests.
func ghWriteRedirectRules() *cmdrules.Engine {
	redirect := func(tool string, args ...string) cmdrules.Rule {
		return cmdrules.Rule{
			Command: "gh",
			Args:    args,
			Reason:  ghWriteRedirectReason(tool),
		}
	}

	return cmdrules.New([]cmdrules.Rule{
		redirect("mcp__github__create_pull_request", "pr", "create"),
		redirect("mcp__github__update_pull_request", "pr", "edit"),
		redirect("mcp__github__update_pull_request (state: closed)", "pr", "close"),
		redirect("mcp__github__update_pull_request (state: open)", "pr", "reopen"),
		redirect("mcp__github__update_pull_request (draft: false)", "pr", "ready"),
		redirect("mcp__github__merge_pull_request", "pr", "merge"),
		redirect(
			"mcp__github__pull_request_review_write (+ add_comment_to_pending_review for inline comments)",
			"pr",
			"review",
		),
		redirect("mcp__github__update_pull_request_branch", "pr", "update-branch"),
		redirect("mcp__github__actions_run_trigger (rerun_workflow_run / rerun_failed_jobs)", "run", "rerun"),
		redirect("mcp__github__actions_run_trigger (cancel_workflow_run)", "run", "cancel"),
		redirect("mcp__github__actions_run_trigger (run_workflow)", "workflow", "run"),
	})
}

// ghRules mirrors the full production gh engine: read and write
// redirect deny rules before ask rules, matching the hook-router
// wrapper's serialization order (all deny rules precede any ask rule).
// ghCloneRedirectRules mirrors the gh clone-redirect deny-rule bundle
// in home/claude.nix: gh subcommands that clone a repository or read
// files out of one over the API, denied and pointed at
// mcp__git__git_clone.
func ghCloneRedirectRules() *cmdrules.Engine {
	redirect := func(tool string, args ...string) cmdrules.Rule {
		return cmdrules.Rule{
			Command: "gh",
			Args:    args,
			Reason:  ghRedirectReason(tool),
		}
	}

	return cmdrules.New([]cmdrules.Rule{
		redirect("mcp__git__git_clone", "gist", "clone"),
		redirect("mcp__git__git_clone", "repo", "clone"),
		redirect("mcp__git__git_clone", "repo", "read-dir"),
		redirect("mcp__git__git_clone", "repo", "read-file"),
		redirect(ghRepoViewTool, "repo", "view"),
	})
}

func ghRules() *cmdrules.Engine {
	rules := append(ghRedirectRules().Rules(), ghWriteRedirectRules().Rules()...)
	rules = append(rules, ghCloneRedirectRules().Rules()...)

	return cmdrules.New(append(rules, ghAskRules().Rules()...))
}

// newTestStore opens a fresh [*state.Store] in a per-test temp dir and
// closes it on cleanup.
func newTestStore(t *testing.T) *state.Store {
	t.Helper()

	dbPath := filepath.Join(t.TempDir(), "test.db")

	store, err := state.Open(t.Context(), dbPath)
	require.NoError(t, err)

	t.Cleanup(func() {
		require.NoError(t, store.Close())
	})

	return store
}

// initTestRepo creates a git repository with one commit and returns
// its path.
func initTestRepo(t *testing.T) string {
	t.Helper()

	dir := t.TempDir()

	for _, args := range [][]string{
		{"git", "init"},
		{"git", "config", "user.email", "test@test.com"},
		{"git", "config", "user.name", "Test"},
	} {
		cmd := exec.CommandContext(t.Context(), args[0], args[1:]...)
		cmd.Dir = dir

		out, err := cmd.CombinedOutput()
		require.NoError(t, err, "command %v: %s", args, out)
	}

	require.NoError(t, os.WriteFile(filepath.Join(dir, "README.md"), []byte("# test\n"), 0o644))

	for _, args := range [][]string{
		{"git", "add", "."},
		{"git", "commit", "-m", "initial"},
	} {
		cmd := exec.CommandContext(t.Context(), args[0], args[1:]...)
		cmd.Dir = dir

		out, err := cmd.CombinedOutput()
		require.NoError(t, err, "command %v: %s", args, out)
	}

	return dir
}

// gitOutput runs one git command in dir and returns what the command
// prints, without the final newline. It fails the test when the
// command fails.
func gitOutput(t *testing.T, dir string, args ...string) string {
	t.Helper()

	cmd := exec.CommandContext(t.Context(), "git", args...)
	cmd.Dir = dir

	out, err := cmd.Output()
	require.NoError(t, err, "git %v", args)

	return strings.TrimSuffix(string(out), "\n")
}
