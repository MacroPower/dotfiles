package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.jacobcolvin.com/dotfiles/tools/hook-router/archive"
	"go.jacobcolvin.com/dotfiles/tools/hook-router/cmdrules"
	"go.jacobcolvin.com/dotfiles/tools/hook-router/compact"
	"go.jacobcolvin.com/dotfiles/tools/hook-router/msglint"
	"go.jacobcolvin.com/dotfiles/tools/hook-router/pkillguard"
	"go.jacobcolvin.com/dotfiles/tools/hook-router/rmguard"
	"go.jacobcolvin.com/dotfiles/tools/hook-router/searchrewrite"
	"go.jacobcolvin.com/dotfiles/tools/hook-router/sleepguard"
	"go.jacobcolvin.com/dotfiles/tools/hook-router/state"
)

// bashInput builds a PreToolUse:Bash payload with the given
// tool_input.command plus any extra tool_input fields
// (run_in_background, description, timeout, ...).
func bashInput(t *testing.T, command string, extra map[string]any) []byte {
	t.Helper()

	return toolInput(t, "", command, extra)
}

// toolInput builds a PreToolUse payload like [bashInput] and sets
// tool_name when toolName is not empty.
func toolInput(t *testing.T, toolName, command string, extra map[string]any) []byte {
	t.Helper()

	ti := map[string]any{"command": command}
	maps.Copy(ti, extra)

	payload := map[string]any{"tool_input": ti}
	if toolName != "" {
		payload["tool_name"] = toolName
	}

	b, err := json.Marshal(payload)
	require.NoError(t, err)

	return b
}

// preToolDecision unmarshals stdout as a PreToolUse decision document
// and returns its hookSpecificOutput object.
func preToolDecision(t *testing.T, stdout *bytes.Buffer) map[string]any {
	t.Helper()

	var result map[string]any

	require.NoError(t, json.Unmarshal(stdout.Bytes(), &result))

	hso, ok := result["hookSpecificOutput"].(map[string]any)
	require.True(t, ok)

	return hso
}

// TestHandleBashAutoAllow exercises the --auto-allow paths in
// [handleBash].
func TestHandleBashAutoAllow(t *testing.T) {
	t.Parallel()

	logger := slog.New(slog.DiscardHandler)

	t.Run("autoAllow=false, simple command: stdout empty", func(t *testing.T) {
		t.Parallel()

		// Without auto-allow, the fall-through emits nothing and the
		// command proceeds through Claude Code's normal permission flow.
		cfg := config{
			commandRules: canonicalRules(),
		}

		var stdout bytes.Buffer

		err := handleBash(bashInput(t, "echo $USER", nil), &stdout, cfg, logger)
		require.NoError(t, err)
		assert.Empty(t, stdout.Bytes())
	})

	t.Run("autoAllow=true, simple command: emits auto-allow JSON", func(t *testing.T) {
		t.Parallel()

		cfg := config{
			commandRules: canonicalRules(),
			autoAllow:    true,
		}

		var stdout bytes.Buffer

		err := handleBash(bashInput(t, "echo $USER", nil), &stdout, cfg, logger)
		require.NoError(t, err)

		var result map[string]any

		require.NoError(t, json.Unmarshal(stdout.Bytes(), &result))

		hso, ok := result["hookSpecificOutput"].(map[string]any)
		require.True(t, ok)
		assert.Equal(t, "PreToolUse", hso["hookEventName"])
		assert.Equal(t, "allow", hso["permissionDecision"])
		assert.Equal(t, "sandbox auto-allow", hso["permissionDecisionReason"])
	})

	t.Run("autoAllow=true, deny match: deny precedence holds", func(t *testing.T) {
		t.Parallel()

		// Sanity-check that auto-allow does not weaken existing denies.
		cfg := config{
			commandRules: canonicalRules(),
			autoAllow:    true,
		}

		var stdout bytes.Buffer

		err := handleBash(bashInput(t, "git push", nil), &stdout, cfg, logger)
		require.NoError(t, err)

		var result map[string]any

		require.NoError(t, json.Unmarshal(stdout.Bytes(), &result))

		hso, ok := result["hookSpecificOutput"].(map[string]any)
		require.True(t, ok)
		assert.Equal(t, "deny", hso["permissionDecision"])
		assert.Equal(t, pushDeniedReason, hso["permissionDecisionReason"])
	})

	t.Run("autoAllow=true, git fetch: deny redirects to the MCP tool", func(t *testing.T) {
		t.Parallel()

		cfg := config{
			commandRules: canonicalRules(),
			autoAllow:    true,
		}

		var stdout bytes.Buffer

		err := handleBash(bashInput(t, "git fetch --tags origin", nil), &stdout, cfg, logger)
		require.NoError(t, err)

		var result map[string]any

		require.NoError(t, json.Unmarshal(stdout.Bytes(), &result))

		hso, ok := result["hookSpecificOutput"].(map[string]any)
		require.True(t, ok)
		assert.Equal(t, "deny", hso["permissionDecision"])
		assert.Equal(t, fetchDeniedReason, hso["permissionDecisionReason"])
	})

	t.Run("autoAllow=true, git clone of a remote URL: deny redirects to the MCP tool", func(t *testing.T) {
		t.Parallel()

		cfg := config{
			commandRules: canonicalRules(),
			autoAllow:    true,
		}

		var stdout bytes.Buffer

		err := handleBash(
			bashInput(t, "git clone --depth 1 https://example.com/repo.git /tmp/dst", nil),
			&stdout,
			cfg,
			logger,
		)
		require.NoError(t, err)

		var result map[string]any

		require.NoError(t, json.Unmarshal(stdout.Bytes(), &result))

		hso, ok := result["hookSpecificOutput"].(map[string]any)
		require.True(t, ok)
		assert.Equal(t, "deny", hso["permissionDecision"])
		assert.Equal(t, cloneDeniedReason, hso["permissionDecisionReason"])
	})

	// mcp-git refuses a repository on the local file system, so the
	// deny rules of the git bundle leave these commands to Bash.
	local := map[string]struct {
		command string
	}{
		"git clone between local directories": {
			command: `git init -q --bare "$S/bare.git" && git clone -q "$S/bare.git" "$S/work"`,
		},
		"git clone between relative names": {
			command: "git clone -q bare.git a",
		},
		"git fetch from a local path": {
			command: "git init -q work && git -C work fetch ../bare.git main",
		},
		"git pull from a local path": {
			command: "git pull -q /tmp/scratch/bare.git main",
		},
		"git push to a local path": {
			command: `git -C "$S/work" push ../bare.git HEAD:refs/heads/main`,
		},
	}

	for name, tc := range local {
		t.Run("autoAllow=true, "+name+": falls through to auto-allow", func(t *testing.T) {
			t.Parallel()

			cfg := config{
				commandRules: canonicalRules(),
				autoAllow:    true,
			}

			var stdout bytes.Buffer

			err := handleBash(bashInput(t, tc.command, nil), &stdout, cfg, logger)
			require.NoError(t, err)

			var result map[string]any

			require.NoError(t, json.Unmarshal(stdout.Bytes(), &result))

			hso, ok := result["hookSpecificOutput"].(map[string]any)
			require.True(t, ok)
			assert.Equal(t, "allow", hso["permissionDecision"])
			assert.Equal(t, "sandbox auto-allow", hso["permissionDecisionReason"])
		})
	}

	t.Run("autoAllow=true, ask match: ask emitted instead of auto-allow", func(t *testing.T) {
		t.Parallel()

		cfg := config{
			commandRules: ghAskRules(),
			autoAllow:    true,
		}

		var stdout bytes.Buffer

		err := handleBash(bashInput(t, "gh pr merge 1", nil), &stdout, cfg, logger)
		require.NoError(t, err)

		var result map[string]any

		require.NoError(t, json.Unmarshal(stdout.Bytes(), &result))

		hso, ok := result["hookSpecificOutput"].(map[string]any)
		require.True(t, ok)
		assert.Equal(t, "PreToolUse", hso["hookEventName"])
		assert.Equal(t, "ask", hso["permissionDecision"])
		assert.Equal(t, ghGroupAskReason, hso["permissionDecisionReason"])
	})

	t.Run("autoAllow=true, git remote set-url: falls through to auto-allow", func(t *testing.T) {
		t.Parallel()

		// git remote only rewrites local config, so no rule gates it.
		cfg := config{
			commandRules: canonicalRules(),
			autoAllow:    true,
		}

		var stdout bytes.Buffer

		err := handleBash(
			bashInput(t, "git remote set-url origin https://example.com/repo.git", nil),
			&stdout,
			cfg,
			logger,
		)
		require.NoError(t, err)

		var result map[string]any

		require.NoError(t, json.Unmarshal(stdout.Bytes(), &result))

		hso, ok := result["hookSpecificOutput"].(map[string]any)
		require.True(t, ok)
		assert.Equal(t, "allow", hso["permissionDecision"])
		assert.Equal(t, "sandbox auto-allow", hso["permissionDecisionReason"])
	})

	// The git bundle carries no stash rule, so each stash form runs in
	// Bash.
	stash := map[string]struct {
		command string
	}{
		"bare git stash": {
			command: "git stash",
		},
		"git stash push": {
			command: `git stash push --include-untracked -m "workmux rebase"`,
		},
		"git stash pop": {
			command: "git stash pop",
		},
	}

	for name, tc := range stash {
		t.Run("autoAllow=true, "+name+": falls through to auto-allow", func(t *testing.T) {
			t.Parallel()

			cfg := config{
				commandRules: canonicalRules(),
				autoAllow:    true,
			}

			var stdout bytes.Buffer

			err := handleBash(bashInput(t, tc.command, nil), &stdout, cfg, logger)
			require.NoError(t, err)

			hso := preToolDecision(t, &stdout)
			assert.Equal(t, "allow", hso["permissionDecision"])
			assert.Equal(t, "sandbox auto-allow", hso["permissionDecisionReason"])
		})
	}

	t.Run("autoAllow=false, ask match: ask emitted", func(t *testing.T) {
		t.Parallel()

		cfg := config{
			commandRules: ghAskRules(),
		}

		var stdout bytes.Buffer

		err := handleBash(bashInput(t, "gh auth token", nil), &stdout, cfg, logger)
		require.NoError(t, err)

		var result map[string]any

		require.NoError(t, json.Unmarshal(stdout.Bytes(), &result))

		hso, ok := result["hookSpecificOutput"].(map[string]any)
		require.True(t, ok)
		assert.Equal(t, "ask", hso["permissionDecision"])
		assert.Equal(t, ghFallbackAskReason, hso["permissionDecisionReason"])
	})

	t.Run("autoAllow=true, ask-exempt command: falls through to auto-allow", func(t *testing.T) {
		t.Parallel()

		cfg := config{
			commandRules: ghRules(),
			autoAllow:    true,
		}

		var stdout bytes.Buffer

		err := handleBash(bashInput(t, "gh pr checks 1", nil), &stdout, cfg, logger)
		require.NoError(t, err)

		var result map[string]any

		require.NoError(t, json.Unmarshal(stdout.Bytes(), &result))

		hso, ok := result["hookSpecificOutput"].(map[string]any)
		require.True(t, ok)
		assert.Equal(t, "allow", hso["permissionDecision"])
		assert.Equal(t, "sandbox auto-allow", hso["permissionDecisionReason"])
	})

	t.Run("autoAllow=true, redirect match: deny emitted instead of auto-allow", func(t *testing.T) {
		t.Parallel()

		cfg := config{
			commandRules: ghRules(),
			autoAllow:    true,
		}

		var stdout bytes.Buffer

		err := handleBash(bashInput(t, "gh pr view 1", nil), &stdout, cfg, logger)
		require.NoError(t, err)

		var result map[string]any

		require.NoError(t, json.Unmarshal(stdout.Bytes(), &result))

		hso, ok := result["hookSpecificOutput"].(map[string]any)
		require.True(t, ok)
		assert.Equal(t, "deny", hso["permissionDecision"])
		assert.Equal(t,
			ghHintedRedirectReason("mcp__github__pull_request_read", ghCIWaitHint+" "+ghHeadWaitHint),
			hso["permissionDecisionReason"])
	})

	t.Run("Monitor, redirect match: deny names the commands that wait in a script", func(t *testing.T) {
		t.Parallel()

		cfg := config{
			commandRules: ghRules(),
			autoAllow:    true,
		}

		var stdout bytes.Buffer

		err := handleBash(
			toolInput(t, "Monitor", "until gh run view 1 --json status; do sleep 30; done", nil),
			&stdout, cfg, logger,
		)
		require.NoError(t, err)

		hso := preToolDecision(t, &stdout)
		assert.Equal(t, "deny", hso["permissionDecision"])
		assert.Contains(
			t,
			hso["permissionDecisionReason"],
			"gh run watch <run-id> --exit-status --interval 30 >/dev/null",
		)
		assert.Contains(t, hso["permissionDecisionReason"], "gh pr checks <number> --watch --interval 30 >/dev/null")
	})

	for _, command := range []string{
		"gh run watch 1 --exit-status --interval 30 >/dev/null",
		"gh pr checks 1 --watch --interval 30 >/dev/null",
		"git ls-remote https://github.com/owner/repo refs/pull/1/head",
	} {
		t.Run("Monitor, command that the redirect reasons name: allowed: "+command, func(t *testing.T) {
			t.Parallel()

			cfg := config{
				commandRules: cmdrules.New(append(canonicalRules().Rules(), ghRules().Rules()...)),
				autoAllow:    true,
			}

			var stdout bytes.Buffer

			err := handleBash(toolInput(t, "Monitor", command, nil), &stdout, cfg, logger)
			require.NoError(t, err)

			hso := preToolDecision(t, &stdout)
			assert.Equal(t, "allow", hso["permissionDecision"])
		})
	}

	t.Run("autoAllow=true, gh api: deny emitted instead of auto-allow", func(t *testing.T) {
		t.Parallel()

		cfg := config{
			commandRules: ghRules(),
			autoAllow:    true,
		}

		var stdout bytes.Buffer

		err := handleBash(bashInput(t, "gh api repos/owner/repo/contents/README.md", nil), &stdout, cfg, logger)
		require.NoError(t, err)

		var result map[string]any

		require.NoError(t, json.Unmarshal(stdout.Bytes(), &result))

		hso, ok := result["hookSpecificOutput"].(map[string]any)
		require.True(t, ok)
		assert.Equal(t, "deny", hso["permissionDecision"])
		assert.Equal(t, ghAPIDeniedReason, hso["permissionDecisionReason"])
	})

	t.Run("autoAllow=true, kubectl with kubeconfig: allow without updatedInput", func(t *testing.T) {
		t.Parallel()

		cfg := config{
			commandRules:   canonicalRules(),
			kubeconfigPath: "/tmp/claude-kubectx.12345/kubeconfig",
			autoAllow:      true,
		}

		var stdout bytes.Buffer

		err := handleBash(bashInput(t, "kubectl get pods", nil), &stdout, cfg, logger)
		require.NoError(t, err)

		var result map[string]any

		require.NoError(t, json.Unmarshal(stdout.Bytes(), &result))

		hso, ok := result["hookSpecificOutput"].(map[string]any)
		require.True(t, ok)
		assert.Equal(t, "PreToolUse", hso["hookEventName"])
		assert.Equal(t, "allow", hso["permissionDecision"])
		assert.Equal(t, "sandbox auto-allow (kubectl)", hso["permissionDecisionReason"])

		_, hasUpdated := hso["updatedInput"]
		assert.False(t, hasUpdated,
			"kubectl handler must not rewrite the command; KUBECONFIG comes from the process env")
	})

	t.Run("autoAllow=false, kubectl with kubeconfig: no output (normal permission flow)", func(t *testing.T) {
		t.Parallel()

		cfg := config{
			commandRules:   canonicalRules(),
			kubeconfigPath: "/tmp/claude-kubectx.12345/kubeconfig",
		}

		var stdout bytes.Buffer

		err := handleBash(bashInput(t, "kubectl get pods", nil), &stdout, cfg, logger)
		require.NoError(t, err)
		assert.Empty(t, stdout.Bytes(),
			"without auto-allow, kubectl handler falls through to the normal permission flow")
	})

	t.Run("autoAllow=true, kubectl no kubeconfig: deny only, no allow merge", func(t *testing.T) {
		t.Parallel()

		cfg := config{
			commandRules: canonicalRules(),
			autoAllow:    true,
		}

		var stdout bytes.Buffer

		err := handleBash(bashInput(t, "kubectl get pods", nil), &stdout, cfg, logger)
		require.NoError(t, err)

		var result map[string]any

		require.NoError(t, json.Unmarshal(stdout.Bytes(), &result))

		hso, ok := result["hookSpecificOutput"].(map[string]any)
		require.True(t, ok)
		assert.Equal(t, "deny", hso["permissionDecision"])
		assert.Contains(t, hso["permissionDecisionReason"], "mcp__kubectx__select")
		assert.Contains(t, hso["permissionDecisionReason"], "No kubeconfig selected")
	})

	t.Run("autoAllow=true, kubectl with kubeconfig override: denies", func(t *testing.T) {
		t.Parallel()

		cfg := config{
			commandRules:   canonicalRules(),
			kubeconfigPath: "/tmp/claude-kubectx.12345/kubeconfig",
			autoAllow:      true,
		}

		var stdout bytes.Buffer

		err := handleBash(bashInput(t, "kubectl --kubeconfig /etc/other get pods", nil), &stdout, cfg, logger)
		require.NoError(t, err)

		var result map[string]any

		require.NoError(t, json.Unmarshal(stdout.Bytes(), &result))

		hso, ok := result["hookSpecificOutput"].(map[string]any)
		require.True(t, ok)
		assert.Equal(t, "deny", hso["permissionDecision"])
		assert.Contains(t, hso["permissionDecisionReason"], "overrides the session kubeconfig")
	})

	t.Run("autoAllow=true, inline KUBECONFIG override: denies", func(t *testing.T) {
		t.Parallel()

		cfg := config{
			commandRules:   canonicalRules(),
			kubeconfigPath: "/tmp/claude-kubectx.12345/kubeconfig",
			autoAllow:      true,
		}

		var stdout bytes.Buffer

		err := handleBash(bashInput(t, "KUBECONFIG=/etc/other kubectl get pods", nil), &stdout, cfg, logger)
		require.NoError(t, err)

		var result map[string]any

		require.NoError(t, json.Unmarshal(stdout.Bytes(), &result))

		hso, ok := result["hookSpecificOutput"].(map[string]any)
		require.True(t, ok)
		assert.Equal(t, "deny", hso["permissionDecision"])
		assert.Contains(t, hso["permissionDecisionReason"], "overrides the session kubeconfig")
	})

	t.Run("autoAllow=true, no kubeconfig, override command: no-kubeconfig deny wins", func(t *testing.T) {
		t.Parallel()

		// With no context selected, the no-kubeconfig deny fires first and
		// the override check is never reached.
		cfg := config{
			commandRules: canonicalRules(),
			autoAllow:    true,
		}

		var stdout bytes.Buffer

		err := handleBash(bashInput(t, "kubectl --kubeconfig /etc/other get pods", nil), &stdout, cfg, logger)
		require.NoError(t, err)

		var result map[string]any

		require.NoError(t, json.Unmarshal(stdout.Bytes(), &result))

		hso, ok := result["hookSpecificOutput"].(map[string]any)
		require.True(t, ok)
		assert.Equal(t, "deny", hso["permissionDecision"])
		assert.Contains(t, hso["permissionDecisionReason"], "No kubeconfig selected")
	})

	t.Run("autoAllow=true, missing command: bypasses auto-allow", func(t *testing.T) {
		t.Parallel()

		// Valid JSON without a tool_input.command takes the early-out
		// path: nothing is written, so the call proceeds through Claude
		// Code's normal permission flow instead of being auto-allowed.
		cfg := config{
			commandRules: canonicalRules(),
			autoAllow:    true,
		}

		var stdout bytes.Buffer

		err := handleBash([]byte(`{"tool_input":{}}`), &stdout, cfg, logger)
		require.NoError(t, err)
		assert.Empty(t, stdout.Bytes())
	})

	t.Run("autoAllow=true, malformed JSON: bypasses auto-allow", func(t *testing.T) {
		t.Parallel()

		// Malformed JSON takes the early-out path instead of branching
		// into auto-allow: nothing is written, so the command proceeds
		// through Claude Code's normal permission flow.
		cfg := config{
			commandRules: canonicalRules(),
			autoAllow:    true,
		}

		var stdout bytes.Buffer

		err := handleBash([]byte("not json"), &stdout, cfg, logger)
		require.NoError(t, err)
		assert.Empty(t, stdout.Bytes(),
			"malformed JSON must hit the early-out, not the auto-allow encoder")
	})
}

// TestHandleBashSearchRewrite covers the search-rewrite branch in
// [handleBash]: read-only rewrites emit allow + updatedInput, non-read-only
// commands are left untouched, and deny rules still win.
func TestHandleBashSearchRewrite(t *testing.T) {
	t.Parallel()

	logger := slog.New(slog.DiscardHandler)

	searchCfg := searchrewrite.Config{
		Grep:         true,
		Find:         true,
		FindExcludes: []string{".git", ".worktrees", ".claude/worktrees"},
	}

	t.Run("read-only find: allow with rewritten updatedInput", func(t *testing.T) {
		t.Parallel()

		cfg := config{
			commandRules:  canonicalRules(),
			searchRewrite: searchCfg,
		}

		var stdout bytes.Buffer

		input := bashInput(t, `find . -name "*.go"`, map[string]any{
			"description": "find go files",
			"timeout":     float64(5000),
		})

		err := handleBash(input, &stdout, cfg, logger)
		require.NoError(t, err)

		var result map[string]any

		require.NoError(t, json.Unmarshal(stdout.Bytes(), &result))

		hso, ok := result["hookSpecificOutput"].(map[string]any)
		require.True(t, ok)
		assert.Equal(t, "allow", hso["permissionDecision"])

		updated, ok := hso["updatedInput"].(map[string]any)
		require.True(t, ok, "missing updatedInput")
		assert.Equal(t,
			`bfs -exclude \( -name .git -o -name .worktrees -o -path '*.claude/worktrees' \) . -name "*.go"`,
			updated["command"],
		)
		// Sibling tool_input fields must carry over: updatedInput replaces
		// the entire input object.
		assert.Equal(t, "find go files", updated["description"])
		assert.InDelta(t, 5000, updated["timeout"], 0)
	})

	t.Run("read-only grep: allow with rewritten updatedInput", func(t *testing.T) {
		t.Parallel()

		cfg := config{
			commandRules:  canonicalRules(),
			searchRewrite: searchCfg,
		}

		var stdout bytes.Buffer

		err := handleBash([]byte(`{"tool_input":{"command":"grep -rn foo ."}}`), &stdout, cfg, logger)
		require.NoError(t, err)

		var result map[string]any

		require.NoError(t, json.Unmarshal(stdout.Bytes(), &result))

		hso, ok := result["hookSpecificOutput"].(map[string]any)
		require.True(t, ok)
		assert.Equal(t, "allow", hso["permissionDecision"])

		updated, ok := hso["updatedInput"].(map[string]any)
		require.True(t, ok, "missing updatedInput")
		assert.Equal(t,
			`rg -n foo . -g '!.git' -g '!.worktrees' -g '!.claude/worktrees' -g '!**/.claude/worktrees'`,
			updated["command"],
		)
	})

	t.Run("non-read-only find -delete: no rewrite emitted", func(t *testing.T) {
		t.Parallel()

		cfg := config{
			commandRules:  canonicalRules(),
			searchRewrite: searchCfg,
		}

		var stdout bytes.Buffer

		err := handleBash([]byte(`{"tool_input":{"command":"find . -delete"}}`), &stdout, cfg, logger)
		require.NoError(t, err)
		assert.Empty(t, stdout.Bytes(),
			"a non-read-only command must fall through unrewritten")
	})

	t.Run("non-read-only redirection: no rewrite emitted", func(t *testing.T) {
		t.Parallel()

		cfg := config{
			commandRules:  canonicalRules(),
			searchRewrite: searchCfg,
		}

		var stdout bytes.Buffer

		err := handleBash([]byte(`{"tool_input":{"command":"grep -rn foo . > out"}}`), &stdout, cfg, logger)
		require.NoError(t, err)
		assert.Empty(t, stdout.Bytes())
	})

	t.Run("Monitor command: no rewrite emitted", func(t *testing.T) {
		t.Parallel()

		cfg := config{
			commandRules:  canonicalRules(),
			searchRewrite: searchCfg,
		}

		var stdout bytes.Buffer

		err := handleBash(toolInput(t, "Monitor", "grep -rn foo .", nil), &stdout, cfg, logger)
		require.NoError(t, err)
		assert.Empty(t, stdout.Bytes(),
			"a Monitor command must run as written")
	})

	t.Run("deny rule beats a rewritable command", func(t *testing.T) {
		t.Parallel()

		// A deny rule on a search command must win over the rewrite: the
		// rewrite runs after commandRules.Check, so deny precedence holds.
		cfg := config{
			commandRules: cmdrules.New([]cmdrules.Rule{
				{Command: "find", Reason: "no find allowed"},
			}),
			searchRewrite: searchCfg,
		}

		var stdout bytes.Buffer

		err := handleBash([]byte(`{"tool_input":{"command":"find . -name x"}}`), &stdout, cfg, logger)
		require.NoError(t, err)

		var result map[string]any

		require.NoError(t, json.Unmarshal(stdout.Bytes(), &result))

		hso, ok := result["hookSpecificOutput"].(map[string]any)
		require.True(t, ok)
		assert.Equal(t, "deny", hso["permissionDecision"])
	})

	t.Run("autoAllow=true + read-only search: allow with updatedInput", func(t *testing.T) {
		t.Parallel()

		// The rewrite runs before the autoAllow fall-through, so a
		// read-only search still gets its rewritten updatedInput rather
		// than a plain auto-allow.
		cfg := config{
			commandRules:  canonicalRules(),
			searchRewrite: searchCfg,
			autoAllow:     true,
		}

		var stdout bytes.Buffer

		err := handleBash([]byte(`{"tool_input":{"command":"find . -name x"}}`), &stdout, cfg, logger)
		require.NoError(t, err)

		var result map[string]any

		require.NoError(t, json.Unmarshal(stdout.Bytes(), &result))

		hso, ok := result["hookSpecificOutput"].(map[string]any)
		require.True(t, ok)
		assert.Equal(t, "allow", hso["permissionDecision"])

		updated, ok := hso["updatedInput"].(map[string]any)
		require.True(t, ok, "read-only search must rewrite even under autoAllow")
		assert.Contains(t, updated["command"], "bfs -exclude")
	})

	t.Run("non-read-only under autoAllow: plain auto-allow, no updatedInput", func(t *testing.T) {
		t.Parallel()

		// A non-read-only command is left unrewritten and falls through to
		// the existing autoAllow branch, so no prompt-behavior regression.
		cfg := config{
			commandRules:  canonicalRules(),
			searchRewrite: searchCfg,
			autoAllow:     true,
		}

		var stdout bytes.Buffer

		err := handleBash([]byte(`{"tool_input":{"command":"find . -delete"}}`), &stdout, cfg, logger)
		require.NoError(t, err)

		var result map[string]any

		require.NoError(t, json.Unmarshal(stdout.Bytes(), &result))

		hso, ok := result["hookSpecificOutput"].(map[string]any)
		require.True(t, ok)
		assert.Equal(t, "allow", hso["permissionDecision"])
		assert.Equal(t, "sandbox auto-allow", hso["permissionDecisionReason"])

		_, hasUpdated := hso["updatedInput"]
		assert.False(t, hasUpdated, "non-read-only command must not carry updatedInput")
	})
}

// TestHandleBashSleepGuard covers the foreground-sleep branch in
// [handleBash]: its placement after cmdrules and before the
// early-returning kubectx branch, the run_in_background exemption, and
// deny precedence over the sandbox auto-allow. Duration and matching
// semantics live in the sleepguard package tests.
func TestHandleBashSleepGuard(t *testing.T) {
	t.Parallel()

	logger := slog.New(slog.DiscardHandler)

	cases := map[string]struct {
		command        string
		toolName       string
		background     bool
		autoAllow      bool
		kubeconfigPath string
		wantDeny       bool
		// wantPrefix is the start of the deny reason when the reason is
		// the sleep guard's own. It is empty when a cmdrules rule
		// denies the command first.
		wantPrefix string
	}{
		"foreground long sleep is denied": {
			command:    "sleep 300",
			wantDeny:   true,
			wantPrefix: "Foreground sleep",
		},
		"run_in_background is exempt": {
			command:    "sleep 300",
			background: true,
		},
		"foreground poll loop is denied": {
			command:    "until test -f /tmp/done; do sleep 30; done",
			wantDeny:   true,
			wantPrefix: "Foreground sleep",
		},
		"tail pipe into grep -m is denied": {
			command:    "timeout 580 tail -n +1 -f log | grep -m1 done",
			autoAllow:  true,
			wantDeny:   true,
			wantPrefix: "Follow pipe denied",
		},
		"Monitor poll loop is exempt": {
			command:  "until test -f /tmp/done; do sleep 30; done",
			toolName: "Monitor",
		},
		"deny beats sandbox auto-allow": {
			command:    "sleep 300",
			autoAllow:  true,
			wantDeny:   true,
			wantPrefix: "Foreground sleep",
		},
		"cmdrules deny wins over the sleep guard": {
			command:  "git push; sleep 300",
			wantDeny: true,
		},
		"guard runs before the early-returning kubectx branch": {
			command:        "sleep 300; kubectl get po",
			kubeconfigPath: "/tmp/kubeconfig",
			wantDeny:       true,
			wantPrefix:     "Foreground sleep",
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			cfg := config{
				commandRules:   canonicalRules(),
				sleepGuard:     sleepguard.Config{Enable: true, MaxSeconds: 10},
				autoAllow:      tc.autoAllow,
				kubeconfigPath: tc.kubeconfigPath,
			}

			extra := map[string]any{}
			if tc.background {
				extra["run_in_background"] = true
			}

			var stdout bytes.Buffer

			err := handleBash(toolInput(t, tc.toolName, tc.command, extra), &stdout, cfg, logger)
			require.NoError(t, err)

			if !tc.wantDeny {
				assert.Empty(t, stdout.Bytes())

				return
			}

			hso := preToolDecision(t, &stdout)
			assert.Equal(t, "deny", hso["permissionDecision"])

			reason, ok := hso["permissionDecisionReason"].(string)
			require.True(t, ok)

			if tc.wantPrefix == "" {
				assert.NotContains(t, reason, "Do not wait by sleeping")

				return
			}

			assert.True(t, strings.HasPrefix(reason, tc.wantPrefix), reason)
		})
	}
}

// TestHandleBashRmGuard covers the rm guard branch in
// [handleBash]: the flag that enables it, its placement after cmdrules
// and before the early-returning kubectx branch, and deny precedence
// over the sandbox auto-allow. Matching semantics live in the rmguard
// package tests.
func TestHandleBashRmGuard(t *testing.T) {
	t.Parallel()

	logger := slog.New(slog.DiscardHandler)

	cases := map[string]struct {
		command        string
		disabled       bool
		background     bool
		autoAllow      bool
		kubeconfigPath string
		wantDeny       bool
		// wantRmReason asserts whether the deny reason is the rm
		// guard's own, as opposed to a first-match cmdrules reason.
		wantRmReason bool
	}{
		"variable-path rm is denied": {
			command:      "rm -rf $S/$d",
			wantDeny:     true,
			wantRmReason: true,
		},
		"disabled guard falls through": {
			command:  "rm -rf $S/$d",
			disabled: true,
		},
		"guarded path falls through": {
			command: `rm -rf "${S:?}/${d:?}"`,
		},
		"inline script is denied": {
			command:      `fd -t d . src/ -x bash -c 'rm -rf $S/$d'`,
			wantDeny:     true,
			wantRmReason: true,
		},
		"run_in_background is not exempt": {
			command:      "rm -rf $S/$d",
			background:   true,
			wantDeny:     true,
			wantRmReason: true,
		},
		"deny beats sandbox auto-allow": {
			command:      "rm -rf $S/$d",
			autoAllow:    true,
			wantDeny:     true,
			wantRmReason: true,
		},
		"cmdrules deny wins over the rm guard": {
			command:  "git push; rm -rf $X/",
			wantDeny: true,
		},
		"guard runs before the early-returning kubectx branch": {
			command:        "rm -rf $X/; kubectl get po",
			kubeconfigPath: "/tmp/kubeconfig",
			wantDeny:       true,
			wantRmReason:   true,
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			cfg := config{
				commandRules:   canonicalRules(),
				rmGuard:        !tc.disabled,
				autoAllow:      tc.autoAllow,
				kubeconfigPath: tc.kubeconfigPath,
			}

			extra := map[string]any{}
			if tc.background {
				extra["run_in_background"] = true
			}

			var stdout bytes.Buffer

			err := handleBash(bashInput(t, tc.command, extra), &stdout, cfg, logger)
			require.NoError(t, err)

			if !tc.wantDeny {
				assert.Empty(t, stdout.Bytes())

				return
			}

			hso := preToolDecision(t, &stdout)
			assert.Equal(t, "deny", hso["permissionDecision"])

			reason, ok := hso["permissionDecisionReason"].(string)
			require.True(t, ok)
			assert.Equal(t, tc.wantRmReason, strings.HasPrefix(reason, rmguard.ReasonPrefix))
		})
	}
}

func TestHandleBashPkillGuard(t *testing.T) {
	t.Parallel()

	logger := slog.New(slog.DiscardHandler)

	cases := map[string]struct {
		command        string
		kubeconfigPath string
		disabled       bool
		background     bool
		autoAllow      bool
		wantDeny       bool
	}{
		"self-matching pattern is denied": {
			command:  "pkill -f scratch/srv; echo after",
			wantDeny: true,
		},
		"disabled guard falls through": {
			command:  "pkill -f scratch/srv; echo after",
			disabled: true,
		},
		"ignored ancestors fall through": {
			command: "pkill -A -f scratch/srv; echo after",
		},
		"run_in_background is not exempt": {
			command:    "pkill -f scratch/srv; ./scratch/srv",
			background: true,
			wantDeny:   true,
		},
		"deny beats sandbox auto-allow": {
			command:   "pkill -f scratch/srv",
			autoAllow: true,
			wantDeny:  true,
		},
		"guard runs before the early-returning kubectx branch": {
			command:        "pkill -f scratch/srv; kubectl get po",
			kubeconfigPath: "/tmp/kubeconfig",
			wantDeny:       true,
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			cfg := config{
				pkillGuard:     !tc.disabled,
				autoAllow:      tc.autoAllow,
				kubeconfigPath: tc.kubeconfigPath,
			}

			extra := map[string]any{}
			if tc.background {
				extra["run_in_background"] = true
			}

			var stdout bytes.Buffer

			err := handleBash(bashInput(t, tc.command, extra), &stdout, cfg, logger)
			require.NoError(t, err)

			if !tc.wantDeny {
				assert.Empty(t, stdout.Bytes())

				return
			}

			hso := preToolDecision(t, &stdout)
			assert.Equal(t, "deny", hso["permissionDecision"])

			reason, ok := hso["permissionDecisionReason"].(string)
			require.True(t, ok)
			assert.True(t, strings.HasPrefix(reason, pkillguard.ReasonPrefix))
		})
	}
}

func TestHandleBashMessageLint(t *testing.T) {
	t.Parallel()

	logger := slog.New(slog.DiscardHandler)

	flagDeliberate := msglint.Config{
		Command: []string{
			"sh",
			"-c",
			`grep -q deliberate && { echo '<stdin>:3:1: Style::ProseReassurance: reassurance'; exit 1; }; exit 0`,
		},
	}
	flagPassive := msglint.Config{
		Command: []string{
			"sh",
			"-c",
			`grep -q passive && { echo '<stdin>:3:1: [Recommended] Style::ProsePassive: passive'; exit 1; }; exit 0`,
		},
	}
	flagThat := msglint.Config{
		Command: []string{
			"sh",
			"-c",
			`grep -q thatthat && { echo '<stdin>:3:1: [Optional] Repetition::RedundantThat: that'; exit 1; }; exit 0`,
		},
	}

	cases := map[string]struct {
		command   string
		lint      msglint.Config
		autoAllow bool
		wantDeny  bool
		// wantLintReason asserts whether the deny reason is the message
		// lint's own, as opposed to a first-match cmdrules reason.
		wantLintReason bool
	}{
		"dirty commit message is denied with the findings": {
			command:        "git commit -m \"$(cat <<'EOF'\nfix: a\n\nThis is deliberate.\nEOF\n)\"",
			lint:           flagDeliberate,
			wantDeny:       true,
			wantLintReason: true,
		},
		"clean commit message passes": {
			command: `git commit -m "fix: retry the job"`,
			lint:    flagDeliberate,
		},
		"command without a message passes": {
			command: `git status`,
			lint:    flagDeliberate,
		},
		"deny beats sandbox auto-allow": {
			command:        `git commit -m "This is deliberate."`,
			lint:           flagDeliberate,
			autoAllow:      true,
			wantDeny:       true,
			wantLintReason: true,
		},
		"cmdrules deny wins over the message lint": {
			command:  `git push; git commit -m "This is deliberate."`,
			lint:     flagDeliberate,
			wantDeny: true,
		},
		"linter crash falls through": {
			command: `git commit -m "This is deliberate."`,
			lint:    msglint.Config{Command: []string{"sh", "-c", `exit 2`}},
		},
		"disabled lint passes everything": {
			command: `git commit -m "This is deliberate."`,
		},
		"Optional finding alone passes": {
			command: `git commit -m "The rule thatthat matched."`,
			lint:    flagThat,
		},
		"Recommended finding without a store falls through": {
			command: `git commit -m "This is passive."`,
			lint:    flagPassive,
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			cfg := config{
				commandRules: canonicalRules(),
				messageLint:  tc.lint,
				autoAllow:    tc.autoAllow,
			}

			var stdout bytes.Buffer

			err := handleBash(bashInput(t, tc.command, nil), &stdout, cfg, logger)
			require.NoError(t, err)

			if !tc.wantDeny {
				if tc.autoAllow {
					hso := preToolDecision(t, &stdout)
					assert.Equal(t, "allow", hso["permissionDecision"])
				} else {
					assert.Empty(t, stdout.Bytes())
				}

				return
			}

			hso := preToolDecision(t, &stdout)
			assert.Equal(t, "deny", hso["permissionDecision"])

			reason, ok := hso["permissionDecisionReason"].(string)
			require.True(t, ok)
			assert.Equal(t, tc.wantLintReason, strings.HasPrefix(reason, "prose-lint:"))

			if tc.wantLintReason {
				assert.Contains(t, reason, "<stdin>:3:1:")
			}
		})
	}
}

// TestHandleBashMessageLintWaiver runs the same Recommended-only commit
// three times against one store: the first run is denied and claims
// the waiver, the identical rerun passes, and a changed message is
// denied again as a new claim.
func TestHandleBashMessageLintWaiver(t *testing.T) {
	t.Parallel()

	logger := slog.New(slog.DiscardHandler)
	dbPath := filepath.Join(t.TempDir(), "state.db")

	cfg := config{
		commandRules: canonicalRules(),
		messageLint: msglint.Config{
			Command: []string{
				"sh",
				"-c",
				`grep -q passive && { echo '<stdin>:3:1: [Recommended] Style::ProsePassive: passive'; exit 1; }; exit 0`,
			},
		},
		openStore: func(ctx context.Context) (*state.Store, error) {
			return state.Open(ctx, dbPath)
		},
	}

	input := func(msg string) []byte {
		t.Helper()

		b, err := json.Marshal(map[string]any{
			"session_id": "s1",
			"tool_input": map[string]any{"command": `git commit -m "` + msg + `"`},
		})
		require.NoError(t, err)

		return b
	}

	var first bytes.Buffer

	require.NoError(t, handleBash(input("This is passive."), &first, cfg, logger))

	hso := preToolDecision(t, &first)
	assert.Equal(t, "deny", hso["permissionDecision"])

	reason, ok := hso["permissionDecisionReason"].(string)
	require.True(t, ok)
	assert.Contains(t, reason, "Recommended: Fix each unless")
	assert.Contains(t, reason, "runs again unchanged")

	var rerun bytes.Buffer

	require.NoError(t, handleBash(input("This is passive."), &rerun, cfg, logger))
	assert.Empty(t, rerun.Bytes(), "the identical rerun must pass")

	var changed bytes.Buffer

	require.NoError(t, handleBash(input("This is passive too."), &changed, cfg, logger))
	assert.Equal(t, "deny", preToolDecision(t, &changed)["permissionDecision"], "a changed message claims a new waiver")

	var broken bytes.Buffer

	cfg.openStore = func(context.Context) (*state.Store, error) {
		return nil, errors.New("disk on fire")
	}

	require.NoError(t, handleBash(input("This is passive again."), &broken, cfg, logger))
	assert.Empty(t, broken.Bytes(), "a store error must fail open")
}

// postBashPayload builds a PostToolUse:Bash JSON payload with the
// given tool_input.command and tool_response keys. Pass response=nil
// to omit tool_response entirely (which exercises the missing-response
// no-op path).
func postBashPayload(t *testing.T, command string, response map[string]any) []byte {
	t.Helper()

	hook := map[string]any{
		"session_id":      "s1",
		"hook_event_name": "PostToolUse",
		"tool_name":       "Bash",
		"transcript_path": "/tmp/t.jsonl",
		"cwd":             "/tmp",
		"tool_input":      map[string]any{"command": command},
	}
	if response != nil {
		hook["tool_response"] = response
	}

	b, err := json.Marshal(hook)
	require.NoError(t, err)

	return b
}

// bashFailurePayload builds the PostToolUseFailure payload that Claude
// Code 2.1.354 sends for a failed Bash command, with extra merged into
// it.
func bashFailurePayload(t *testing.T, command, text string, extra map[string]any) string {
	t.Helper()

	payload := map[string]any{
		"session_id":      "s1",
		"transcript_path": "/tmp/t.jsonl",
		"cwd":             "/tmp",
		"hook_event_name": "PostToolUseFailure",
		"tool_name":       "Bash",
		"tool_input":      map[string]any{"command": command},
		"tool_use_id":     "toolu_1",
		"error":           text,
		"is_interrupt":    false,
		"duration_ms":     12,
	}
	maps.Copy(payload, extra)

	b, err := json.Marshal(payload)
	require.NoError(t, err)

	return string(b)
}

// bashFailureRow holds the columns of bash_failures that
// [handleBashFailure] fills.
type bashFailureRow struct {
	exitCode                                  *int
	session, transcript, cwd, command, output string
	interrupted                               bool
}

// readBashFailures returns the bash_failures rows of the state database
// at path in the order of their writes.
func readBashFailures(t *testing.T, path string) []bashFailureRow {
	t.Helper()

	store, err := state.Open(t.Context(), path)
	require.NoError(t, err)

	defer func() {
		require.NoError(t, store.Close())
	}()

	rows, err := store.DB().QueryContext(t.Context(), `
		SELECT session_id, transcript_path, cwd, command, output, interrupted, exit_code
		FROM bash_failures ORDER BY id`)
	require.NoError(t, err)

	defer func() {
		require.NoError(t, rows.Close())
	}()

	var got []bashFailureRow

	for rows.Next() {
		var r bashFailureRow

		require.NoError(t, rows.Scan(
			&r.session, &r.transcript, &r.cwd, &r.command, &r.output, &r.interrupted, &r.exitCode,
		))

		got = append(got, r)
	}

	require.NoError(t, rows.Err())

	return got
}

// TestRunRecordsBashFailures checks which payloads leave a row in
// bash_failures, and what the row holds.
func TestRunRecordsBashFailures(t *testing.T) {
	t.Parallel()

	code := func(n int) *int { return &n }
	row := func(command, output string, exitCode *int) *bashFailureRow {
		return &bashFailureRow{
			session: "s1", transcript: "/tmp/t.jsonl", cwd: "/tmp",
			command: command, output: output, exitCode: exitCode,
		}
	}

	interrupted := row("sleep 999", "aborted", nil)
	interrupted.interrupted = true

	tcs := map[string]struct {
		event string
		input string
		want  *bashFailureRow
	}{
		"exit code and output": {
			event: "PostToolUseFailure",
			input: bashFailurePayload(t, "echo out; exit 3", "Exit code 3\nout\nerr", nil),
			want:  row("echo out; exit 3", "out\nerr", code(3)),
		},
		"exit code without output": {
			event: "PostToolUseFailure",
			input: bashFailurePayload(t, "false", "Exit code 1", nil),
			want:  row("false", "", code(1)),
		},
		"message without an exit code": {
			event: "PostToolUseFailure",
			input: bashFailurePayload(t, "true", "spawn /bin/bash ENOENT", nil),
			want:  row("true", "spawn /bin/bash ENOENT", nil),
		},
		"exit code after the first line": {
			event: "PostToolUseFailure",
			input: bashFailurePayload(t, "true", "no shell\nExit code 3", nil),
			want:  row("true", "no shell\nExit code 3", nil),
		},
		"first line that only starts like an exit code": {
			event: "PostToolUseFailure",
			input: bashFailurePayload(t, "true", "Exit code 3 of the shell", nil),
			want:  row("true", "Exit code 3 of the shell", nil),
		},
		"exit code out of range": {
			event: "PostToolUseFailure",
			input: bashFailurePayload(t, "true", "Exit code 99999999999999999999\nout", nil),
			want:  row("true", "Exit code 99999999999999999999\nout", nil),
		},
		"interrupt": {
			event: "PostToolUseFailure",
			input: bashFailurePayload(t, "sleep 999", "aborted", map[string]any{"is_interrupt": true}),
			want:  interrupted,
		},
		"no command": {
			event: "PostToolUseFailure",
			input: bashFailurePayload(t, "", "Exit code 1", nil),
		},
		"another tool with a command": {
			event: "PostToolUseFailure",
			input: bashFailurePayload(t, "false", "Exit code 1", map[string]any{"tool_name": "Monitor"}),
		},
		"malformed JSON": {
			event: "PostToolUseFailure",
			input: "not json",
		},
		"success": {
			event: "PostToolUse",
			input: string(postBashPayload(t, "grep x f", map[string]any{
				"stdout": "", "stderr": "", "interrupted": false,
				"returnCodeInterpretation": "No matches found",
			})),
		},
	}

	for name, tc := range tcs {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			path := filepath.Join(t.TempDir(), "state.db")
			cfg := config{openStore: func(ctx context.Context) (*state.Store, error) {
				return state.Open(ctx, path)
			}}

			var stdout bytes.Buffer

			require.NoError(t, run(
				t.Context(), strings.NewReader(tc.input), &stdout,
				tc.event, "", nil, cfg, slog.New(slog.DiscardHandler),
			))
			assert.Empty(t, stdout.String())

			var want []bashFailureRow

			if tc.want != nil {
				want = append(want, *tc.want)
			}

			assert.Equal(t, want, readBashFailures(t, path))
		})
	}
}

// TestRunBashFailureNotRecorded checks that a state database that does
// not open, or that does not take the row, fails neither the hook nor
// the row of the tool call. The log then names the cause.
func TestRunBashFailureNotRecorded(t *testing.T) {
	t.Parallel()

	// A closed store fails each write.
	closed, err := state.Open(t.Context(), filepath.Join(t.TempDir(), "state.db"))
	require.NoError(t, err)
	require.NoError(t, closed.Close())

	tcs := map[string]struct {
		openStore func(context.Context) (*state.Store, error)
		want      string
	}{
		"no state database": {},
		"not openable": {
			openStore: func(context.Context) (*state.Store, error) {
				return nil, errors.New("disk on fire")
			},
			want: "disk on fire",
		},
		"not writable": {
			openStore: func(context.Context) (*state.Store, error) {
				return closed, nil
			},
			want: "database is closed",
		},
	}

	for name, tc := range tcs {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			path := filepath.Join(t.TempDir(), "events.db")
			cfg := config{openStore: tc.openStore, openEvents: eventsOpener(path)}

			var stdout, log bytes.Buffer

			require.NoError(t, run(
				t.Context(), strings.NewReader(bashFailurePayload(t, "false", "Exit code 1", nil)), &stdout,
				"PostToolUseFailure", "", nil, cfg, slog.New(slog.NewJSONHandler(&log, nil)),
			))
			assert.Empty(t, stdout.String())
			assert.Len(t, readToolCalls(t, path), 1)

			if tc.want == "" {
				assert.NotContains(t, log.String(), "not recorded")

				return
			}

			assert.Contains(t, log.String(), "bash failure not recorded")
			assert.Contains(t, log.String(), tc.want)
		})
	}
}

// decodeUpdatedOutput extracts the updatedToolOutput map from a
// PostToolUse compaction response written to buf. ok is false when buf
// is empty (no decision emitted).
func decodeUpdatedOutput(t *testing.T, buf []byte) (map[string]any, bool) {
	t.Helper()

	if len(buf) == 0 {
		return nil, false
	}

	var result map[string]any

	require.NoError(t, json.Unmarshal(buf, &result))

	hso, ok := result["hookSpecificOutput"].(map[string]any)
	require.True(t, ok, "missing hookSpecificOutput")
	assert.Equal(t, "PostToolUse", hso["hookEventName"])

	updated, ok := hso["updatedToolOutput"].(map[string]any)
	require.True(t, ok, "missing updatedToolOutput")

	return updated, true
}

func TestHandlePostBashCompact(t *testing.T) {
	t.Parallel()

	logger := slog.New(slog.DiscardHandler)

	// enabledCompactor clears the size gate (MinBytes 1) so the small
	// test fixtures exercise the transforms rather than the byte gate. The
	// variadic streams pick which tool_response fields are eligible.
	enabledCompactor := func(streams ...string) config {
		return config{compactor: compact.New(compact.Config{
			Enable:       true,
			StripAnsi:    true,
			MinRunLength: 3,
			MinBytes:     1,
			Streams:      streams,
		})}
	}

	// enabledArchiveCompactor is enabledCompactor wired to archive into
	// dir, so a stream that compacts is written out and pointed at rather
	// than lossily collapsed. Each case passes its own t.TempDir() so the
	// files it writes can be inspected in isolation.
	enabledArchiveCompactor := func(dir string, streams ...string) config {
		cfg := enabledCompactor(streams...)
		cfg.outputArchive = archive.New(dir)

		return cfg
	}

	const (
		wideStdout = "a-wide-repeated-stdout-line"
		wideStderr = "a-wide-repeated-stderr-line"
	)

	t.Run("collapses stdout and preserves sibling fields", func(t *testing.T) {
		t.Parallel()

		in := strings.Repeat(wideStdout+"\n", 50)
		input := postBashPayload(t, "noisy", map[string]any{
			"stdout":      in,
			"stderr":      "",
			"interrupted": false,
			"isImage":     false,
			"exit_code":   float64(0),
		})

		var stdout bytes.Buffer

		require.NoError(t, handlePostBashCompact(input, &stdout, enabledCompactor("stdout", "stderr"), logger))

		updated, ok := decodeUpdatedOutput(t, stdout.Bytes())
		require.True(t, ok, "a collapsible stdout must emit updatedToolOutput")

		gotStdout, ok := updated["stdout"].(string)
		require.True(t, ok)
		assert.Less(t, len(gotStdout), len(in), "stdout must be shorter")
		assert.Contains(t, gotStdout, compact.Marker(49))

		// Sibling fields survive the shallow copy.
		assert.Equal(t, false, updated["interrupted"])
		assert.Equal(t, false, updated["isImage"])
		assert.InDelta(t, 0, updated["exit_code"], 0)
	})

	t.Run("disabled compactor emits nothing", func(t *testing.T) {
		t.Parallel()

		input := postBashPayload(t, "noisy", map[string]any{
			"stdout": strings.Repeat(wideStdout+"\n", 50),
		})

		cfg := config{compactor: compact.New(compact.Config{})}

		var stdout bytes.Buffer

		require.NoError(t, handlePostBashCompact(input, &stdout, cfg, logger))
		assert.Empty(t, stdout.Bytes())
	})

	t.Run("nil compactor emits nothing", func(t *testing.T) {
		t.Parallel()

		input := postBashPayload(t, "noisy", map[string]any{
			"stdout": strings.Repeat(wideStdout+"\n", 50),
		})

		var stdout bytes.Buffer

		require.NoError(t, handlePostBashCompact(input, &stdout, config{}, logger))
		assert.Empty(t, stdout.Bytes())
	})

	t.Run("nothing repeats emits nothing", func(t *testing.T) {
		t.Parallel()

		input := postBashPayload(t, "ls", map[string]any{
			"stdout": "line one\nline two\nline three\n",
		})

		var stdout bytes.Buffer

		require.NoError(t, handlePostBashCompact(input, &stdout, enabledCompactor("stdout", "stderr"), logger))
		assert.Empty(t, stdout.Bytes())
	})

	t.Run("below minBytes emits nothing", func(t *testing.T) {
		t.Parallel()

		// Default MinBytes (2048); the repeating fixture is far smaller.
		cfg := config{compactor: compact.New(compact.Config{
			Enable:    true,
			StripAnsi: true,
			Streams:   []string{"stdout", "stderr"},
		})}

		input := postBashPayload(t, "noisy", map[string]any{
			"stdout": strings.Repeat("x\n", 10),
		})

		var stdout bytes.Buffer

		require.NoError(t, handlePostBashCompact(input, &stdout, cfg, logger))
		assert.Empty(t, stdout.Bytes())
	})

	t.Run("missing tool_response is a no-op", func(t *testing.T) {
		t.Parallel()

		input := postBashPayload(t, "noisy", nil)

		var stdout bytes.Buffer

		require.NoError(t, handlePostBashCompact(input, &stdout, enabledCompactor("stdout", "stderr"), logger))
		assert.Empty(t, stdout.Bytes())
	})

	t.Run("malformed JSON warns and emits nothing", func(t *testing.T) {
		t.Parallel()

		var buf bytes.Buffer

		warnLogger := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))

		var stdout bytes.Buffer

		cfg := enabledCompactor("stdout", "stderr")
		require.NoError(t, handlePostBashCompact([]byte("not json"), &stdout, cfg, warnLogger))
		assert.Empty(t, stdout.Bytes())
		assert.Contains(t, strings.ToLower(buf.String()), "parse hook input")
	})

	t.Run("clean stdout preserved verbatim while stderr collapses", func(t *testing.T) {
		t.Parallel()

		cleanStdout := "the one and only stdout line\n"
		dirtyStderr := strings.Repeat(wideStderr+"\n", 50)

		input := postBashPayload(t, "noisy", map[string]any{
			"stdout": cleanStdout,
			"stderr": dirtyStderr,
		})

		var stdout bytes.Buffer

		require.NoError(t, handlePostBashCompact(input, &stdout, enabledCompactor("stdout", "stderr"), logger))

		updated, ok := decodeUpdatedOutput(t, stdout.Bytes())
		require.True(t, ok, "a collapsible stderr must emit updatedToolOutput")

		assert.Equal(t, cleanStdout, updated["stdout"], "untouched stdout must be preserved verbatim")

		gotStderr, ok := updated["stderr"].(string)
		require.True(t, ok)
		assert.Less(t, len(gotStderr), len(dirtyStderr), "stderr must be shorter")
		assert.Contains(t, gotStderr, compact.Marker(49))
	})

	t.Run("clean stderr preserved verbatim while stdout collapses", func(t *testing.T) {
		t.Parallel()

		dirtyStdout := strings.Repeat(wideStdout+"\n", 50)
		cleanStderr := "the one and only stderr line\n"

		input := postBashPayload(t, "noisy", map[string]any{
			"stdout": dirtyStdout,
			"stderr": cleanStderr,
		})

		var stdout bytes.Buffer

		require.NoError(t, handlePostBashCompact(input, &stdout, enabledCompactor("stdout", "stderr"), logger))

		updated, ok := decodeUpdatedOutput(t, stdout.Bytes())
		require.True(t, ok)

		assert.Equal(t, cleanStderr, updated["stderr"], "untouched stderr must be preserved verbatim")

		gotStdout, ok := updated["stdout"].(string)
		require.True(t, ok)
		assert.Less(t, len(gotStdout), len(dirtyStdout))
		assert.Contains(t, gotStdout, compact.Marker(49))
	})

	t.Run("stderr omitted from streams leaves a collapsible stderr alone", func(t *testing.T) {
		t.Parallel()

		input := postBashPayload(t, "noisy", map[string]any{
			"stdout": "the one and only stdout line\n",
			"stderr": strings.Repeat(wideStderr+"\n", 50),
		})

		var stdout bytes.Buffer

		require.NoError(t, handlePostBashCompact(input, &stdout, enabledCompactor("stdout"), logger))
		assert.Empty(t, stdout.Bytes(),
			"with stderr out of streams and clean stdout, no updatedToolOutput is emitted")
	})

	t.Run("archive enabled: stdout gets a pointer and the file holds the raw original", func(t *testing.T) {
		t.Parallel()

		dir := t.TempDir()
		raw := strings.Repeat(wideStdout+"\n", 50)
		input := postBashPayload(t, "noisy", map[string]any{"stdout": raw})

		var stdout bytes.Buffer

		cfg := enabledArchiveCompactor(dir, "stdout", "stderr")
		require.NoError(t, handlePostBashCompact(input, &stdout, cfg, logger))

		updated, ok := decodeUpdatedOutput(t, stdout.Bytes())
		require.True(t, ok, "a compressible+archivable stdout must emit updatedToolOutput")

		gotStdout, ok := updated["stdout"].(string)
		require.True(t, ok)
		assert.Less(t, len(gotStdout), len(raw), "annotated stdout must be shorter than raw")
		assert.Contains(t, gotStdout, "[hook-router: uncompacted stdout saved to ")
		assert.True(t, strings.HasSuffix(gotStdout, fmt.Sprintf("(%d bytes)]", len(raw))),
			"annotated stdout must end with the pointer line reporting the raw byte count")

		// The named file holds the raw original verbatim.
		entries, err := os.ReadDir(dir)
		require.NoError(t, err)
		require.Len(t, entries, 1)

		archived, err := os.ReadFile(filepath.Join(dir, entries[0].Name()))
		require.NoError(t, err)
		assert.Equal(t, raw, string(archived), "the archived file must hold the raw original stream")
	})

	t.Run("archive save failure reverts to the full original, warns, emits no response", func(t *testing.T) {
		t.Parallel()

		// The archive dir lives under a regular file, so MkdirAll fails
		// for every stream. With no stream able to archive, each reverts
		// to its full original and nothing changes, so no updatedToolOutput
		// is emitted -- Claude keeps the unmodified original rather than a
		// lossy compaction with no recovery path.
		base := t.TempDir()
		notDir := filepath.Join(base, "f")
		require.NoError(t, os.WriteFile(notDir, []byte("x"), 0o644))

		raw := strings.Repeat(wideStdout+"\n", 50)
		input := postBashPayload(t, "noisy", map[string]any{"stdout": raw})

		cfg := enabledArchiveCompactor(filepath.Join(notDir, "outputs"), "stdout", "stderr")

		var buf bytes.Buffer

		warnLogger := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))

		var stdout bytes.Buffer

		require.NoError(t, handlePostBashCompact(input, &stdout, cfg, warnLogger))

		assert.Empty(t, stdout.Bytes(), "a pure archive failure reverts every stream, so nothing is emitted")
		assert.Contains(t, strings.ToLower(buf.String()), "compaction output dir", "the save failure must warn")

		// The blocking regular file is untouched: MkdirAll never created
		// an outputs tree under it.
		info, err := os.Stat(notDir)
		require.NoError(t, err)
		assert.False(t, info.IsDir(), "the blocking regular file must remain a regular file")
	})

	t.Run("pointer would not net-shorten: revert to raw, no file", func(t *testing.T) {
		t.Parallel()

		dir := t.TempDir()

		// 5 identical lines compact (saving ~74 bytes) but the pointer
		// marker is longer than the saving, so the gate declines: the
		// stream reverts to raw and writes no file. With no other stream,
		// nothing changes, so no response is emitted.
		raw := strings.Repeat(wideStdout+"\n", 5)
		input := postBashPayload(t, "noisy", map[string]any{"stdout": raw})

		var stdout bytes.Buffer

		require.NoError(t, handlePostBashCompact(input, &stdout, enabledArchiveCompactor(dir, "stdout"), logger))

		assert.Empty(t, stdout.Bytes(), "a gate-miss reverts to raw; with no other change, nothing is emitted")

		entries, err := os.ReadDir(dir)
		require.NoError(t, err)
		assert.Empty(t, entries, "a gate-miss must not write a file")
	})

	t.Run("both streams: stdout pointers while stderr reverts, independent outcomes", func(t *testing.T) {
		t.Parallel()

		dir := t.TempDir()

		// stdout is large -> compacts and archives (pointer). stderr is
		// small -> compacts but its pointer would not net-shorten, so it
		// reverts to its full original. The response still emits because
		// stdout changed.
		rawStdout := strings.Repeat(wideStdout+"\n", 50)
		rawStderr := strings.Repeat(wideStderr+"\n", 5)
		input := postBashPayload(t, "noisy", map[string]any{
			"stdout": rawStdout,
			"stderr": rawStderr,
		})

		var stdout bytes.Buffer

		cfg := enabledArchiveCompactor(dir, "stdout", "stderr")
		require.NoError(t, handlePostBashCompact(input, &stdout, cfg, logger))

		updated, ok := decodeUpdatedOutput(t, stdout.Bytes())
		require.True(t, ok, "a changed stdout must emit updatedToolOutput even when stderr reverts")

		gotStdout, ok := updated["stdout"].(string)
		require.True(t, ok)
		assert.Contains(t, gotStdout, "[hook-router: uncompacted stdout saved to ")

		// The reverted stream keeps its full original, with no pointer.
		gotStderr, ok := updated["stderr"].(string)
		require.True(t, ok)
		assert.Equal(t, rawStderr, gotStderr, "the reverted stderr must keep its full original")
		assert.NotContains(t, gotStderr, "uncompacted", "the reverted stream must carry no pointer")

		// Only stdout's file is written.
		entries, err := os.ReadDir(dir)
		require.NoError(t, err)
		assert.Len(t, entries, 1, "only the archived stream writes a file")

		// Per-stream outcomes never grow the surfaced output.
		assert.LessOrEqual(t, len(gotStdout)+len(gotStderr), len(rawStdout)+len(rawStderr),
			"the combined surfaced output must not exceed the original")
	})

	t.Run("disabled archive: byte-identical lossy compaction, no pointer", func(t *testing.T) {
		t.Parallel()

		raw := strings.Repeat(wideStdout+"\n", 50)
		input := postBashPayload(t, "noisy", map[string]any{"stdout": raw})

		// enabledCompactor leaves outputArchive nil (archiving off).
		var stdout bytes.Buffer

		require.NoError(t, handlePostBashCompact(input, &stdout, enabledCompactor("stdout", "stderr"), logger))

		updated, ok := decodeUpdatedOutput(t, stdout.Bytes())
		require.True(t, ok)

		got, ok := updated["stdout"].(string)
		require.True(t, ok)
		assert.NotContains(t, got, "uncompacted", "a disabled archive must not append a pointer")

		// Byte-identical to the pure compactor transform.
		want, did := compact.New(compact.Config{
			Enable:       true,
			StripAnsi:    true,
			MinRunLength: 3,
			MinBytes:     1,
			Streams:      []string{"stdout"},
		}).Compact(raw)
		require.True(t, did)
		assert.Equal(t, want, got, "disabled-archive output must equal the pure compactor output")
	})
}

// TestHandleBashLocalRemote runs fetches by remote name through
// [handleBash] with the rules that [configFlags.parse] builds, so the
// hook reads each remote with git from real repositories. The session
// starts in a checkout whose origin is on another host.
func TestHandleBashLocalRemote(t *testing.T) {
	t.Parallel()

	logger := slog.New(slog.DiscardHandler)

	rules, err := json.Marshal(canonicalRules().Rules())
	require.NoError(t, err)

	cfg, err := configFlags{commandRules: string(rules)}.parse(config{}, nil, logger)
	require.NoError(t, err)

	runGit := func(dir string, args ...string) {
		cmd := exec.CommandContext(t.Context(), "git", args...)
		cmd.Dir = dir

		out, err := cmd.CombinedOutput()
		require.NoError(t, err, "git %v: %s", args, out)
	}

	session := initTestRepo(t)
	runGit(session, "remote", "add", "origin", "https://github.com/o/r.git")

	scratch := t.TempDir()
	runGit(scratch, "clone", "-q", initTestRepo(t), "cl")

	clone := filepath.Join(scratch, "cl")

	tests := map[string]struct {
		command string
		cwd     string
		want    string
	}{
		"fetch in a clone of a local repository": {
			command: "git fetch origin",
			cwd:     clone,
		},
		"pull after cd to the clone": {
			command: "cd " + clone + " && git pull --ff-only -- origin",
			cwd:     session,
		},
		"fetch with -C": {
			command: "git -C cl fetch origin",
			cwd:     scratch,
		},
		"clone and fetch in one command": {
			command: "cd " + scratch + " && git init -q up && git -C up commit -q --allow-empty -m i && git clone -q up new && git -C new fetch origin",
			cwd:     session,
		},
		"remote on another host": {
			command: "git fetch origin",
			cwd:     session,
			want:    fetchDeniedReason,
		},
		"directory that does not exist": {
			command: "git -C missing pull origin",
			cwd:     scratch,
			want:    pullDeniedReason,
		},
	}

	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			input, err := json.Marshal(map[string]any{
				"cwd":        tc.cwd,
				"tool_input": map[string]any{"command": tc.command},
			})
			require.NoError(t, err)

			var stdout bytes.Buffer

			require.NoError(t, handleBash(input, &stdout, cfg, logger))

			if tc.want == "" {
				assert.Empty(t, stdout.String())

				return
			}

			hso := preToolDecision(t, &stdout)
			assert.Equal(t, "deny", hso["permissionDecision"])
			assert.Equal(t, tc.want, hso["permissionDecisionReason"])
		})
	}
}
