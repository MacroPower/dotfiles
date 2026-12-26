package main

import (
	"log/slog"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.jacobcolvin.com/dotfiles/tools/hook-router/hook"
	"go.jacobcolvin.com/dotfiles/tools/hook-router/state"
)

// seedPlan gives session s1 the plan_path that arms the post-impl
// gate, standing in for the ExitPlanMode approval that writes it in
// production.
func seedPlan(t *testing.T, store *state.Store) {
	t.Helper()

	require.NoError(t, store.SetPlanPath(t.Context(), "s1", "/plans/p.md", "abc123"))
}

func TestHandleTeammateIdle_AllowsThrough(t *testing.T) {
	t.Parallel()

	cases := map[string]struct {
		input []byte
		// unacceptedPlan records a plan that the user has not accepted.
		unacceptedPlan bool
	}{
		"empty session": {
			input: makeHookJSON(t, hook.Input{TeammateName: "researcher"}),
		},
		"no plan path": {
			input: makeHookJSON(t, hook.Input{SessionID: "s1", TeammateName: "researcher"}),
		},
		"plan that the user has not accepted": {
			input:          makeHookJSON(t, hook.Input{SessionID: "s1", TeammateName: "researcher"}),
			unacceptedPlan: true,
		},
		// The mode of the input is the mode of the teammate, which can
		// leave plan mode before the lead does.
		"teammate outside plan mode while the lead is in plan mode": {
			input: makeHookJSON(t, hook.Input{
				SessionID: "s1", TeammateName: "researcher", AgentID: "a1", PermissionMode: "default",
			}),
			unacceptedPlan: true,
		},
		"malformed JSON": {
			input: []byte(`{"session_id":`),
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			store := newTestStore(t)
			logger := slog.New(slog.DiscardHandler)

			if tc.unacceptedPlan {
				seedPlan(t, store)
				require.NoError(t, store.SetInPlanMode(t.Context(), "s1", true))
			}

			require.NoError(t, handleTeammateIdle(t.Context(), tc.input, store, cfg, logger))
		})
	}
}

// TestHandleTeammateIdle_BlocksAfterUserLeavesPlanMode covers a user who
// leaves plan mode by hand and then sends a prompt to the lead.
func TestHandleTeammateIdle_BlocksAfterUserLeavesPlanMode(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	logger := slog.New(slog.DiscardHandler)
	ctx := t.Context()

	seedPlan(t, store)
	require.NoError(t, store.SetInPlanMode(ctx, "s1", true))

	prompt := makeHookJSON(t, hook.Input{SessionID: "s1", PermissionMode: "acceptEdits", Prompt: "implement it"})
	require.NoError(t, handleUserPromptSubmit(ctx, prompt, store, cfg, logger))

	idle := makeHookJSON(t, hook.Input{SessionID: "s1", TeammateName: "researcher", AgentID: "a1"})

	var blocked *blockError

	require.ErrorAs(t, handleTeammateIdle(ctx, idle, store, cfg, logger), &blocked)
	assert.Contains(t, blocked.Reason, "/plans/p.md")
}

func TestHandleTeammateIdle_BlocksOncePerTeammate(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	logger := slog.New(slog.DiscardHandler)

	seedPlan(t, store)

	input := makeHookJSON(t, hook.Input{SessionID: "s1", TeammateName: "researcher"})

	err := handleTeammateIdle(t.Context(), input, store, cfg, logger)

	var blocked *blockError

	require.ErrorAs(t, err, &blocked)
	assert.Contains(t, blocked.Reason, "/review-implementation")
	assert.Contains(t, blocked.Reason, "/plans/p.md")

	// The second attempt is the bound: TeammateIdle has no
	// stop_hook_active, so an unbounded gate would loop the teammate.
	require.NoError(t, handleTeammateIdle(t.Context(), input, store, cfg, logger))
}

func TestHandleTeammateIdle_GatesEachTeammateSeparately(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	logger := slog.New(slog.DiscardHandler)

	seedPlan(t, store)

	var blocked *blockError

	first := makeHookJSON(t, hook.Input{SessionID: "s1", TeammateName: "researcher"})
	require.ErrorAs(t, handleTeammateIdle(t.Context(), first, store, cfg, logger), &blocked)

	// A second teammate in the same session gets its own block; keying
	// the mark on session_id alone would wave this one through.
	second := makeHookJSON(t, hook.Input{SessionID: "s1", TeammateName: "reviewer"})
	require.ErrorAs(t, handleTeammateIdle(t.Context(), second, store, cfg, logger), &blocked)
}

func TestHandleTeammateIdle_ClearSessionRearmsGate(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	logger := slog.New(slog.DiscardHandler)

	seedPlan(t, store)

	input := makeHookJSON(t, hook.Input{SessionID: "s1", TeammateName: "researcher"})

	var blocked *blockError

	require.ErrorAs(t, handleTeammateIdle(t.Context(), input, store, cfg, logger), &blocked)
	require.NoError(t, store.ClearSession(t.Context(), "s1"))

	// The next plan cycle re-arms the gate for the same teammate.
	seedPlan(t, store)
	require.ErrorAs(t, handleTeammateIdle(t.Context(), input, store, cfg, logger), &blocked)
}

func TestHandleTeammateIdle_StoreErrorAllowsThrough(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	logger := slog.New(slog.DiscardHandler)

	seedPlan(t, store)
	require.NoError(t, store.Close())

	input := makeHookJSON(t, hook.Input{SessionID: "s1", TeammateName: "researcher"})

	// Fail-open, unlike handleStop: a teammate has no stop_hook_active
	// escape hatch, so a store outage must not wedge it.
	require.NoError(t, handleTeammateIdle(t.Context(), input, store, cfg, logger))
}
