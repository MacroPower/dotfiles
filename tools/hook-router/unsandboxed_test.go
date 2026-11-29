package main

import (
	"bytes"
	"log/slog"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.jacobcolvin.com/dotfiles/tools/hook-router/searchrewrite"
)

// unsandboxedConfig builds the config of a hook that runs with
// --auto-allow, the way [mainErr] builds it, with
// DOTFILES_CLAUDE_UNSANDBOXED set to value.
func unsandboxedConfig(t *testing.T, value string) config {
	t.Helper()

	t.Setenv(unsandboxedEnv, value)
	t.Setenv("CLAUDE_KUBECTX_LOCAL", "")
	t.Setenv("CLAUDE_KUBECTX_SIDECAR", "")

	cfg, err := configFlags{autoAllow: true}.parse(configFromEnv(), nil, slog.New(slog.DiscardHandler))
	require.NoError(t, err)

	return cfg
}

func TestUnsandboxedDropsAutoAllow(t *testing.T) { //nolint:paralleltest // t.Setenv
	cfg := unsandboxedConfig(t, "1")

	assert.True(t, cfg.unsandboxed)
	assert.False(t, cfg.autoAllow, "an unsandboxed session must not auto-allow commands")
}

func TestEmptyUnsandboxedKeepsAutoAllow(t *testing.T) { //nolint:paralleltest // t.Setenv
	cfg := unsandboxedConfig(t, "")

	assert.False(t, cfg.unsandboxed)
	assert.True(t, cfg.autoAllow, "an empty DOTFILES_CLAUDE_UNSANDBOXED keeps the sandbox auto-allow")
}

func TestHandleBashUnsandboxed(t *testing.T) { //nolint:paralleltest // t.Setenv
	cfg := unsandboxedConfig(t, "1")
	logger := slog.New(slog.DiscardHandler)

	asks := []string{
		"ls",
		"echo $USER",
		"git -c core.fsmonitor=x status",
		"git status",
		"workmux status; git status",
		"workmux status && git status",
		"workmux status | cat",
		"workmux status &",
		"! workmux status",
		"grep foo bar.txt",
		"workmux status > ~/x",
		"FOO=1 workmux status",
		"workmux send a hi",
		"workmux run a -- ls",
		"workmux add a",
		"workmux ls",
		"workmux capture $(id)",
		"workmux capture `id`",
		"workmux capture 'a'",
		"workmux capture a*",
		"workmux capture ~/a",
		"workmux list --pr",
		"workmux list --json --pr",
		"workmux list --pr=true",
		"workmux",
		"tmux display-message -p '#(id)'",
		"tmux display-message -p hi",
		"tmux run-shell 'touch ~/x'",
		"printenv",
		"printenv HOME",
		"printenv DOTFILES_CLAUDE_UNSANDBOXED > ~/x",
		"printenv DOTFILES_CLAUDE_UNSANDBOXED HOME",
		"# only a comment",
		`echo "unterminated`,
	}

	for _, command := range asks {
		var stdout bytes.Buffer

		require.NoError(t, handleBash(bashInput(t, command, nil), &stdout, cfg, logger))

		require.NotEmpty(t, stdout.Bytes(), "command %q must get a decision", command)

		hso := preToolDecision(t, &stdout)
		assert.Equal(t, "ask", hso["permissionDecision"], "command %q", command)
		assert.Equal(t, unsandboxedReason, hso["permissionDecisionReason"], "command %q", command)
	}

	passes := []string{
		"workmux status",
		"workmux status --all",
		"workmux wait a b --timeout 60",
		"workmux capture a -n 50",
		"workmux list",
		"workmux list --json",
		"tmux display-message -p",
		"tmux display-message -p ok",
		"printenv DOTFILES_CLAUDE_UNSANDBOXED",
		"workmux status; workmux capture a -n 20",
		"workmux status\nworkmux wait a",
	}

	for _, command := range passes {
		var stdout bytes.Buffer

		require.NoError(t, handleBash(bashInput(t, command, nil), &stdout, cfg, logger))
		assert.Empty(t, stdout.String(), "command %q must get no decision", command)
	}
}

func TestHandleBashUnsandboxedKeepsDenies(t *testing.T) {
	t.Parallel()

	logger := slog.New(slog.DiscardHandler)
	cfg := config{
		commandRules: canonicalRules(),
		unsandboxed:  true,
	}

	var stdout bytes.Buffer

	require.NoError(t, handleBash(bashInput(t, "git push", nil), &stdout, cfg, logger))

	hso := preToolDecision(t, &stdout)
	assert.Equal(t, "deny", hso["permissionDecision"])
	assert.Equal(t, pushDeniedReason, hso["permissionDecisionReason"])
}

func TestHandleBashUnsandboxedAsksForKubectl(t *testing.T) {
	t.Parallel()

	logger := slog.New(slog.DiscardHandler)
	cfg := config{
		commandRules:   canonicalRules(),
		kubeconfigPath: "/tmp/claude-kubectx.12345/kubeconfig",
		autoAllow:      true,
		unsandboxed:    true,
	}

	var stdout bytes.Buffer

	require.NoError(t, handleBash(bashInput(t, "kubectl get pods", nil), &stdout, cfg, logger))

	hso := preToolDecision(t, &stdout)
	assert.Equal(t, "ask", hso["permissionDecision"])
	assert.Equal(t, unsandboxedReason, hso["permissionDecisionReason"])
}

func TestHandleBashUnsandboxedSkipsSearchRewrite(t *testing.T) {
	t.Parallel()

	logger := slog.New(slog.DiscardHandler)
	cfg := config{
		commandRules:  canonicalRules(),
		searchRewrite: searchrewrite.Config{Grep: true, Find: true},
		unsandboxed:   true,
	}

	var stdout bytes.Buffer

	require.NoError(t, handleBash(bashInput(t, "grep foo bar.txt", nil), &stdout, cfg, logger))

	hso := preToolDecision(t, &stdout)
	assert.Equal(t, "ask", hso["permissionDecision"])
	assert.Nil(t, hso["updatedInput"], "an unsandboxed session must not rewrite the command")
}
