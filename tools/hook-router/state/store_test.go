package state_test

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.jacobcolvin.com/dotfiles/tools/hook-router/state"
)

// intPtr lets test tables express a non-nil *int inline without
// declaring a temporary.
func intPtr(v int) *int { return &v }

// boolToInt mirrors the 0/1 encoding the store uses for SQLite bool
// columns, so assertions can compare raw rows against input structs.
func boolToInt(b bool) int {
	if b {
		return 1
	}

	return 0
}

// testPID is the canonical Claude-Code-window PID used in tests that
// only exercise a single window's view of pending_plans. Tests that
// validate per-window isolation pass explicit distinct PIDs instead.
const testPID = "12345"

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

func TestStoreSession(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	ctx := t.Context()

	count, planPath, baseSHA, err := store.Session(ctx, "s1")
	require.NoError(t, err)
	assert.Equal(t, 0, count)
	assert.Empty(t, planPath)
	assert.Empty(t, baseSHA)
}

func TestStoreSession_Idempotent(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	ctx := t.Context()

	_, err := store.IncrementExitPlanCount(ctx, "s1")
	require.NoError(t, err)

	// Calling Session again should not reset the counter.
	count, _, _, err := store.Session(ctx, "s1")
	require.NoError(t, err)
	assert.Equal(t, 1, count)
}

func TestStoreIncrementExitPlanCount(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	ctx := t.Context()

	count, err := store.IncrementExitPlanCount(ctx, "s1")
	require.NoError(t, err)
	assert.Equal(t, 1, count)

	count, err = store.IncrementExitPlanCount(ctx, "s1")
	require.NoError(t, err)
	assert.Equal(t, 2, count)

	count, err = store.IncrementExitPlanCount(ctx, "s1")
	require.NoError(t, err)
	assert.Equal(t, 3, count)
}

func TestStoreSetPlanPath(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	ctx := t.Context()

	err := store.SetPlanPath(ctx, "s1", "/path/to/plan.md", "abc123")
	require.NoError(t, err)

	_, planPath, baseSHA, err := store.Session(ctx, "s1")
	require.NoError(t, err)
	assert.Equal(t, "/path/to/plan.md", planPath)
	assert.Equal(t, "abc123", baseSHA)
}

func TestStoreSetPlanPath_Overwrite(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	ctx := t.Context()

	err := store.SetPlanPath(ctx, "s1", "/old.md", "old-sha")
	require.NoError(t, err)

	err = store.SetPlanPath(ctx, "s1", "/new.md", "new-sha")
	require.NoError(t, err)

	_, planPath, baseSHA, err := store.Session(ctx, "s1")
	require.NoError(t, err)
	assert.Equal(t, "/new.md", planPath)
	assert.Equal(t, "new-sha", baseSHA)
}

func TestStoreResetSession(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	ctx := t.Context()

	_, err := store.IncrementExitPlanCount(ctx, "s1")
	require.NoError(t, err)
	require.NoError(t, store.SetPlanPath(ctx, "s1", "/plan.md", "sha1"))

	claimed, err := store.MarkTeammateIdleBlocked(ctx, "s1", "researcher")
	require.NoError(t, err)
	require.True(t, claimed)

	err = store.ResetSession(ctx, "s1")
	require.NoError(t, err)

	count, planPath, baseSHA, err := store.Session(ctx, "s1")
	require.NoError(t, err)
	assert.Equal(t, 0, count)
	assert.Empty(t, planPath)
	assert.Empty(t, baseSHA)

	// A new plan cycle re-arms the TeammateIdle gate.
	claimed, err = store.MarkTeammateIdleBlocked(ctx, "s1", "researcher")
	require.NoError(t, err)
	assert.True(t, claimed, "reset must drop the teammate's idle block")
}

func TestStoreResetSession_DropsMessageLintWaivers(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	ctx := t.Context()

	claimed, err := store.MarkMessageLintWarned(ctx, "s1", "hash-a")
	require.NoError(t, err)
	require.True(t, claimed)

	require.NoError(t, store.ResetSession(ctx, "s1"))

	claimed, err = store.MarkMessageLintWarned(ctx, "s1", "hash-a")
	require.NoError(t, err)
	assert.True(t, claimed, "reset must drop the session's message lint waivers")
}

func TestStoreClearSession(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	ctx := t.Context()

	_, err := store.IncrementExitPlanCount(ctx, "s1")
	require.NoError(t, err)

	claimed, err := store.MarkTeammateIdleBlocked(ctx, "s1", "researcher")
	require.NoError(t, err)
	require.True(t, claimed)

	err = store.ClearSession(ctx, "s1")
	require.NoError(t, err)

	// Session should be fresh after clear.
	count, _, _, err := store.Session(ctx, "s1")
	require.NoError(t, err)
	assert.Equal(t, 0, count)

	// An answered post-impl question clears the session, which re-arms
	// the TeammateIdle gate for the next cycle.
	claimed, err = store.MarkTeammateIdleBlocked(ctx, "s1", "researcher")
	require.NoError(t, err)
	assert.True(t, claimed, "clear must drop the teammate's idle block")
}

func TestStoreClearSession_DropsMessageLintWaivers(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	ctx := t.Context()

	claimed, err := store.MarkMessageLintWarned(ctx, "s1", "hash-a")
	require.NoError(t, err)
	require.True(t, claimed)

	require.NoError(t, store.ClearSession(ctx, "s1"))

	claimed, err = store.MarkMessageLintWarned(ctx, "s1", "hash-a")
	require.NoError(t, err)
	assert.True(t, claimed, "clear must drop the session's message lint waivers")
}

func TestStoreIndependentSessions(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	ctx := t.Context()

	for _, session := range []string{"s1", "s1", "s2"} {
		_, err := store.IncrementExitPlanCount(ctx, session)
		require.NoError(t, err)
	}

	count1, _, _, err := store.Session(ctx, "s1")
	require.NoError(t, err)
	assert.Equal(t, 2, count1)

	count2, _, _, err := store.Session(ctx, "s2")
	require.NoError(t, err)
	assert.Equal(t, 1, count2)
}

// hammerStore opens a fresh Store per iteration and increments the given
// session, the way each of N concurrent hook-router processes opens the
// same file once per invocation.
func hammerStore(ctx context.Context, dbPath, sessionID string, ops int) error {
	for range ops {
		store, err := state.Open(ctx, dbPath)
		if err != nil {
			return fmt.Errorf("opening store: %w", err)
		}

		_, err = store.IncrementExitPlanCount(ctx, sessionID)

		closeErr := store.Close()
		if err != nil {
			return fmt.Errorf("incrementing exit_plan_count: %w", err)
		}

		if closeErr != nil {
			return fmt.Errorf("closing store: %w", closeErr)
		}
	}

	return nil
}

func TestSetPendingPlan_UpsertsAndRefreshes(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	ctx := t.Context()

	overwroteFresh, err := store.SetPendingPlan(ctx, testPID, "/plan.md", "sha1")
	require.NoError(t, err)
	assert.False(t, overwroteFresh, "first write must not report overwrite")

	planPath, baseSHA, found, err := store.ConsumePendingPlan(ctx, testPID, 300)
	require.NoError(t, err)
	require.True(t, found)
	assert.Equal(t, "/plan.md", planPath)
	assert.Equal(t, "sha1", baseSHA)

	_, err = store.SetPendingPlan(ctx, testPID, "/v1.md", "sha-v1")
	require.NoError(t, err)

	overwroteFresh, err = store.SetPendingPlan(ctx, testPID, "/v2.md", "sha-v2")
	require.NoError(t, err)
	assert.True(t, overwroteFresh, "overwriting a fresh row must report overwrite=true")

	planPath, baseSHA, found, err = store.ConsumePendingPlan(ctx, testPID, 300)
	require.NoError(t, err)
	require.True(t, found)
	assert.Equal(t, "/v2.md", planPath)
	assert.Equal(t, "sha-v2", baseSHA)
}

func TestConsumePendingPlan_FoundFreshDeletes(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	ctx := t.Context()

	_, err := store.SetPendingPlan(ctx, testPID, "/plan.md", "sha1")
	require.NoError(t, err)

	planPath, baseSHA, found, err := store.ConsumePendingPlan(ctx, testPID, 300)
	require.NoError(t, err)
	require.True(t, found)
	assert.Equal(t, "/plan.md", planPath)
	assert.Equal(t, "sha1", baseSHA)

	// Second consume must return not-found (row was deleted).
	_, _, found, err = store.ConsumePendingPlan(ctx, testPID, 300)
	require.NoError(t, err)
	assert.False(t, found)
}

func TestConsumePendingPlan_StaleReturnsNotFoundAndStaleRowSurvives(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	ctx := t.Context()

	_, err := store.SetPendingPlan(ctx, testPID, "/plan.md", "sha1")
	require.NoError(t, err)

	// Backdate the row beyond the TTL we'll pass in.
	_, err = store.DB().ExecContext(ctx,
		`UPDATE pending_plans SET updated_at = datetime('now', '-10 seconds') WHERE claude_pid = ?`,
		testPID)
	require.NoError(t, err)

	_, _, found, err := store.ConsumePendingPlan(ctx, testPID, 5)
	require.NoError(t, err)
	assert.False(t, found, "stale row must not be returned through the TTL gate")

	// Stale row survives Consume; MaybePruneStale handles eventual cleanup.
	var count int

	err = store.DB().QueryRowContext(ctx,
		`SELECT COUNT(*) FROM pending_plans WHERE claude_pid = ?`, testPID).Scan(&count)
	require.NoError(t, err)
	assert.Equal(t, 1, count, "stale row must remain for MaybePruneStale to clean up")
}

func TestConsumePendingPlan_AbsentReturnsNotFound(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	ctx := t.Context()

	_, _, found, err := store.ConsumePendingPlan(ctx, testPID, 300)
	require.NoError(t, err)
	assert.False(t, found)
}

func TestDeletePendingPlan(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	ctx := t.Context()

	_, err := store.SetPendingPlan(ctx, testPID, "/plan.md", "sha1")
	require.NoError(t, err)

	require.NoError(t, store.DeletePendingPlan(ctx, testPID))

	_, _, found, err := store.ConsumePendingPlan(ctx, testPID, 300)
	require.NoError(t, err)
	assert.False(t, found)

	// Idempotent: deleting an absent row is a no-op.
	require.NoError(t, store.DeletePendingPlan(ctx, testPID))
}

// TestPruneStale_PrunesBothTables_Beyond24h verifies the cleanup path
// directly, bypassing MaybePruneStale's probabilistic gate. Both
// `sessions` and `pending_plans` rows older than 24 hours must go;
// fresh rows must survive.
func TestPruneStale_PrunesSessionScopedTables_Beyond24h(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	ctx := t.Context()

	// Fresh pending plan -- must survive.
	_, err := store.SetPendingPlan(ctx, "fresh-pid", "/p1.md", "sha1")
	require.NoError(t, err)

	// Stale pending plan (>24h) -- must be pruned.
	_, err = store.SetPendingPlan(ctx, "stale-pid", "/p2.md", "sha2")
	require.NoError(t, err)

	_, err = store.DB().ExecContext(ctx,
		`UPDATE pending_plans SET updated_at = datetime('now', '-25 hours') WHERE claude_pid = ?`,
		"stale-pid")
	require.NoError(t, err)

	// Fresh session -- must survive.
	require.NoError(t, store.SetPlanPath(ctx, "fresh-sess", "/sess1.md", "sha-a"))

	// Stale session (>24h) -- must be pruned.
	require.NoError(t, store.SetPlanPath(ctx, "stale-sess", "/sess2.md", "sha-b"))

	_, err = store.DB().ExecContext(ctx,
		`UPDATE sessions SET updated_at = datetime('now', '-25 hours') WHERE session_id = ?`,
		"stale-sess")
	require.NoError(t, err)

	// Fresh subagent spawn and idle block -- must survive.
	require.NoError(t, store.RecordSubagentStart(ctx, state.SubagentStart{
		SessionID: "fresh-sess", AgentID: "a1", AgentType: "Explore",
	}))

	_, err = store.MarkTeammateIdleBlocked(ctx, "fresh-sess", "researcher")
	require.NoError(t, err)

	// Stale subagent spawn and idle block (>24h) -- must be pruned.
	require.NoError(t, store.RecordSubagentStart(ctx, state.SubagentStart{
		SessionID: "stale-sess", AgentID: "a2", AgentType: "Plan",
	}))

	_, err = store.MarkTeammateIdleBlocked(ctx, "stale-sess", "reviewer")
	require.NoError(t, err)

	// Fresh and stale message lint waivers follow the same window.
	_, err = store.MarkMessageLintWarned(ctx, "fresh-sess", "hash-fresh")
	require.NoError(t, err)

	_, err = store.MarkMessageLintWarned(ctx, "stale-sess", "hash-stale")
	require.NoError(t, err)

	_, err = store.DB().ExecContext(ctx,
		`UPDATE message_lint_waivers SET created_at = datetime('now', '-25 hours') WHERE session_id = ?`,
		"stale-sess")
	require.NoError(t, err)

	_, err = store.DB().ExecContext(ctx,
		`UPDATE subagent_starts SET created_at = datetime('now', '-25 hours') WHERE session_id = ?`,
		"stale-sess")
	require.NoError(t, err)

	_, err = store.DB().ExecContext(ctx,
		`UPDATE teammate_idle_blocks SET created_at = datetime('now', '-25 hours') WHERE session_id = ?`,
		"stale-sess")
	require.NoError(t, err)

	require.NoError(t, store.PruneStale(ctx))

	var pendingCount, sessionCount, subagentCount, idleBlockCount, waiverCount int

	require.NoError(t, store.DB().QueryRowContext(ctx,
		`SELECT COUNT(*) FROM pending_plans`).Scan(&pendingCount))
	assert.Equal(t, 1, pendingCount, "stale pending row must be pruned, fresh must survive")

	require.NoError(t, store.DB().QueryRowContext(ctx,
		`SELECT COUNT(*) FROM sessions`).Scan(&sessionCount))
	assert.Equal(t, 1, sessionCount, "stale session row must be pruned, fresh must survive")

	require.NoError(t, store.DB().QueryRowContext(ctx,
		`SELECT COUNT(*) FROM subagent_starts`).Scan(&subagentCount))
	assert.Equal(t, 1, subagentCount, "stale subagent row must be pruned, fresh must survive")

	require.NoError(t, store.DB().QueryRowContext(ctx,
		`SELECT COUNT(*) FROM teammate_idle_blocks`).Scan(&idleBlockCount))
	assert.Equal(t, 1, idleBlockCount, "stale idle block must be pruned, fresh must survive")

	require.NoError(t, store.DB().QueryRowContext(ctx,
		`SELECT COUNT(*) FROM message_lint_waivers`).Scan(&waiverCount))
	assert.Equal(t, 1, waiverCount, "stale waiver must be pruned, fresh must survive")
}

// TestPruneStale_KeepsOpenedPullRequests checks that the record of a
// pull request outlives every window of [state.Store.PruneStale]. The
// record also outlives the reset and the clearing of the session that
// wrote it.
func TestPruneStale_KeepsOpenedPullRequests(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	ctx := t.Context()

	old := state.PullRequest{Owner: "octo-org", Repo: "widgets", Number: 12}
	fresh := state.PullRequest{Owner: "octo-org", Repo: "widgets", Number: 13}

	require.NoError(t, store.RecordPullRequest(ctx, old, "stale-sess"))
	require.NoError(t, store.RecordPullRequest(ctx, fresh, "fresh-sess"))

	// Older than the 24-hour session window and than the retention of
	// bash_failures.
	_, err := store.DB().ExecContext(ctx,
		`UPDATE opened_pull_requests SET created_at = datetime('now', '-400 days') WHERE number = ?`,
		old.Number)
	require.NoError(t, err)

	require.NoError(t, store.PruneStale(ctx))
	require.NoError(t, store.ResetSession(ctx, "stale-sess"))
	require.NoError(t, store.ClearSession(ctx, "fresh-sess"))

	for _, pr := range []state.PullRequest{old, fresh} {
		found, err := store.HasPullRequest(ctx, pr)
		require.NoError(t, err)
		assert.True(t, found, "pull request %d must keep its record", pr.Number)
	}
}

// TestStore_ConcurrentWriters_DistinctSessions exercises inter-process
// contention on the file lock: each goroutine writes to its own session
// but all share the same database file.
func TestStore_ConcurrentWriters_DistinctSessions(t *testing.T) {
	t.Parallel()

	dbPath := filepath.Join(t.TempDir(), "concurrent.db")

	seed, err := state.Open(t.Context(), dbPath)
	require.NoError(t, err)
	require.NoError(t, seed.Close())

	const (
		writers      = 32
		opsPerWriter = 20
	)

	var wg sync.WaitGroup

	errs := make(chan error, writers)

	for i := range writers {
		wg.Go(func() {
			err := hammerStore(t.Context(), dbPath, fmt.Sprintf("s-%d", i), opsPerWriter)
			if err != nil {
				errs <- err
			}
		})
	}

	wg.Wait()
	close(errs)

	for err := range errs {
		require.NoError(t, err)
	}

	store, err := state.Open(t.Context(), dbPath)
	require.NoError(t, err)

	t.Cleanup(func() {
		require.NoError(t, store.Close())
	})

	for i := range writers {
		count, _, _, err := store.Session(t.Context(), fmt.Sprintf("s-%d", i))
		require.NoError(t, err)
		assert.Equal(t, opsPerWriter, count)
	}
}

// TestStore_ConcurrentWriters_SameSession hammers the UPSERT path: all
// writers target one session_id, so every ExecContext has to acquire the
// write lock and resolve ON CONFLICT.
func TestStore_ConcurrentWriters_SameSession(t *testing.T) {
	t.Parallel()

	dbPath := filepath.Join(t.TempDir(), "same-session.db")

	seed, err := state.Open(t.Context(), dbPath)
	require.NoError(t, err)
	require.NoError(t, seed.Close())

	const (
		writers      = 32
		opsPerWriter = 20
	)

	var wg sync.WaitGroup

	errs := make(chan error, writers)

	for range writers {
		wg.Go(func() {
			err := hammerStore(t.Context(), dbPath, "shared", opsPerWriter)
			if err != nil {
				errs <- err
			}
		})
	}

	wg.Wait()
	close(errs)

	for err := range errs {
		require.NoError(t, err)
	}

	store, err := state.Open(t.Context(), dbPath)
	require.NoError(t, err)

	t.Cleanup(func() {
		require.NoError(t, store.Close())
	})

	count, _, _, err := store.Session(t.Context(), "shared")
	require.NoError(t, err)
	assert.Equal(t, writers*opsPerWriter, count)
}

// TestStore_ShortContextSurfacesBusy guarantees that a regression which
// dropped the DSN pragma (so busy_timeout defaults to 0 on new pool
// connections) still surfaces an error rather than being masked. A side
// connection holds BEGIN IMMEDIATE for longer than the caller's context
// deadline, so the write must either time out on the context or return
// BUSY — either outcome confirms the lock really is contended.
func TestStore_ShortContextSurfacesBusy(t *testing.T) {
	t.Parallel()

	dbPath := filepath.Join(t.TempDir(), "short-ctx.db")

	holder, err := state.Open(t.Context(), dbPath)
	require.NoError(t, err)

	t.Cleanup(func() {
		require.NoError(t, holder.Close())
	})

	writer, err := state.Open(t.Context(), dbPath)
	require.NoError(t, err)

	t.Cleanup(func() {
		require.NoError(t, writer.Close())
	})

	conn, err := holder.DB().Conn(t.Context())
	require.NoError(t, err)

	t.Cleanup(func() {
		require.NoError(t, conn.Close())
	})

	_, err = conn.ExecContext(t.Context(), "BEGIN IMMEDIATE")
	require.NoError(t, err)

	released := make(chan struct{})

	go func() {
		time.Sleep(500 * time.Millisecond)

		_, commitErr := conn.ExecContext(t.Context(), "COMMIT")
		if commitErr != nil {
			t.Logf("COMMIT on holder conn: %v", commitErr)
		}

		close(released)
	}()

	shortCtx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()

	_, err = writer.IncrementExitPlanCount(shortCtx, "x")
	require.Error(t, err, "short context should surface an error when writer is held")

	msg := strings.ToLower(err.Error())
	assert.True(t,
		strings.Contains(msg, "busy") ||
			strings.Contains(msg, "locked") ||
			strings.Contains(msg, "timeout") ||
			strings.Contains(msg, "deadline"),
		"error should mention busy/locked/timeout/deadline, got: %s", err.Error(),
	)

	<-released
}

// TestSetPendingPlan_DifferentPIDsCoexist verifies that two Claude
// Code windows write distinct rows, and each window's consume returns
// its own row.
func TestSetPendingPlan_DifferentPIDsCoexist(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	ctx := t.Context()

	_, err := store.SetPendingPlan(ctx, "A", "/plan-A.md", "sha-A")
	require.NoError(t, err)

	_, err = store.SetPendingPlan(ctx, "B", "/plan-B.md", "sha-B")
	require.NoError(t, err)

	planPath, baseSHA, found, err := store.ConsumePendingPlan(ctx, "A", 300)
	require.NoError(t, err)
	require.True(t, found)
	assert.Equal(t, "/plan-A.md", planPath)
	assert.Equal(t, "sha-A", baseSHA)

	// B's row is untouched after A's consume.
	planPath, baseSHA, found, err = store.ConsumePendingPlan(ctx, "B", 300)
	require.NoError(t, err)
	require.True(t, found)
	assert.Equal(t, "/plan-B.md", planPath)
	assert.Equal(t, "sha-B", baseSHA)
}

// TestConsumePendingPlan_OnlyMatchingPID verifies a window cannot
// consume a peer's handoff. Write A; Consume(B) must return not-found
// and leave A's row in place.
func TestConsumePendingPlan_OnlyMatchingPID(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	ctx := t.Context()

	_, err := store.SetPendingPlan(ctx, "A", "/plan-A.md", "sha-A")
	require.NoError(t, err)

	_, _, found, err := store.ConsumePendingPlan(ctx, "B", 300)
	require.NoError(t, err)
	assert.False(t, found, "consume with non-matching PID must not return a row")

	// A's row is still consumable.
	planPath, _, found, err := store.ConsumePendingPlan(ctx, "A", 300)
	require.NoError(t, err)
	require.True(t, found)
	assert.Equal(t, "/plan-A.md", planPath)
}

// TestDeletePendingPlan_OnlyMatchingPID verifies Delete(B) is a no-op
// when only an A row exists; A's row survives.
func TestDeletePendingPlan_OnlyMatchingPID(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	ctx := t.Context()

	_, err := store.SetPendingPlan(ctx, "A", "/plan-A.md", "sha-A")
	require.NoError(t, err)

	require.NoError(t, store.DeletePendingPlan(ctx, "B"))

	planPath, _, found, err := store.ConsumePendingPlan(ctx, "A", 300)
	require.NoError(t, err)
	require.True(t, found, "Delete with non-matching PID must leave the row")
	assert.Equal(t, "/plan-A.md", planPath)
}

// seedV4 writes the pre-migration schema into dbPath: open via
// Open (so `sessions` lands at the current schema), drop the
// current pending_plans, recreate it with the v4 single-column PK,
// optionally insert seedRow, then roll user_version back to 4.
// Reopening the resulting DB then triggers every queued migration.
// Pass seedRow == nil to skip the insert.
func seedV4(t *testing.T, dbPath string, seedRow *struct{ cwd, planPath, baseSHA string }) {
	t.Helper()

	seed, err := state.Open(t.Context(), dbPath)
	require.NoError(t, err)

	_, err = seed.DB().ExecContext(t.Context(), `DROP TABLE IF EXISTS pending_plans`)
	require.NoError(t, err)

	_, err = seed.DB().ExecContext(t.Context(), `
		CREATE TABLE pending_plans (
		    cwd        TEXT PRIMARY KEY,
		    plan_path  TEXT NOT NULL DEFAULT '',
		    base_sha   TEXT NOT NULL DEFAULT '',
		    updated_at TEXT NOT NULL DEFAULT (datetime('now'))
		)
	`)
	require.NoError(t, err)

	if seedRow != nil {
		_, err = seed.DB().ExecContext(t.Context(),
			`INSERT INTO pending_plans (cwd, plan_path, base_sha) VALUES (?, ?, ?)`,
			seedRow.cwd, seedRow.planPath, seedRow.baseSHA)
		require.NoError(t, err)
	}

	_, err = seed.DB().ExecContext(t.Context(), `PRAGMA user_version = 4`)
	require.NoError(t, err)

	require.NoError(t, seed.Close())
}

// TestEnsureSchema_UpgradesFromV4 seeds a DB at the v4 schema of
// pending_plans (single-column PK on `cwd`), reopens it, and checks
// that the chained migrations land: user_version reaches the current
// state.SchemaVersion, pending_plans is recreated with the PID-only PK, and
// a new claude_pid write succeeds.
func TestEnsureSchema_UpgradesFromV4(t *testing.T) {
	t.Parallel()

	dbPath := filepath.Join(t.TempDir(), "v4.db")

	seedV4(t, dbPath, &struct{ cwd, planPath, baseSHA string }{
		cwd: "/seed-cwd", planPath: "/seed.md", baseSHA: "seed-sha",
	})

	store, err := state.Open(t.Context(), dbPath)
	require.NoError(t, err)

	t.Cleanup(func() {
		require.NoError(t, store.Close())
	})

	var version int

	require.NoError(t, store.DB().QueryRowContext(t.Context(),
		`PRAGMA user_version`).Scan(&version))
	assert.Equal(t, state.SchemaVersion, version, "user_version must reach current state.SchemaVersion after migration")

	// Introspect the new schema: pending_plans must have claude_pid as
	// its sole primary-key column.
	rows, err := store.DB().QueryContext(t.Context(), `PRAGMA table_info(pending_plans)`)
	require.NoError(t, err)

	defer func() {
		assert.NoError(t, rows.Close())
	}()

	pkCols := map[string]int{}

	for rows.Next() {
		var (
			cid       int
			name      string
			ctype     string
			notnull   int
			dfltValue any
			pk        int
		)

		require.NoError(t, rows.Scan(&cid, &name, &ctype, &notnull, &dfltValue, &pk))

		if pk > 0 {
			pkCols[name] = pk
		}
	}

	require.NoError(t, rows.Err())
	assert.Equal(t, map[string]int{"claude_pid": 1}, pkCols,
		"claude_pid must be the sole primary-key column")

	// The seed row from the v4 schema was dropped by the migration; a
	// fresh write with the new PID-only key must succeed.
	_, err = store.SetPendingPlan(t.Context(), "fresh-pid", "/fresh.md", "fresh-sha")
	require.NoError(t, err)

	planPath, baseSHA, found, err := store.ConsumePendingPlan(t.Context(),
		"fresh-pid", 300)
	require.NoError(t, err)
	require.True(t, found)
	assert.Equal(t, "/fresh.md", planPath)
	assert.Equal(t, "fresh-sha", baseSHA)
}

// seedV6 writes the pre-migration schema into dbPath: open via
// Open (so other tables land at the current schema), drop the
// current pending_plans, recreate it with the v6 composite PK on
// (cwd, claude_pid), optionally insert seedRow, then roll user_version
// back to 6. Reopening the resulting DB then triggers the v6→v7 step.
// Pass seedRow == nil to skip the insert.
func seedV6(t *testing.T, dbPath string, seedRow *struct {
	cwd, claudePID, planPath, baseSHA string
},
) {
	t.Helper()

	seed, err := state.Open(t.Context(), dbPath)
	require.NoError(t, err)

	_, err = seed.DB().ExecContext(t.Context(), `DROP TABLE IF EXISTS pending_plans`)
	require.NoError(t, err)

	_, err = seed.DB().ExecContext(t.Context(), `
		CREATE TABLE pending_plans (
		    cwd        TEXT NOT NULL,
		    claude_pid TEXT NOT NULL,
		    plan_path  TEXT NOT NULL DEFAULT '',
		    base_sha   TEXT NOT NULL DEFAULT '',
		    updated_at TEXT NOT NULL DEFAULT (datetime('now')),
		    PRIMARY KEY (cwd, claude_pid)
		)
	`)
	require.NoError(t, err)

	if seedRow != nil {
		_, err = seed.DB().ExecContext(t.Context(),
			`INSERT INTO pending_plans (cwd, claude_pid, plan_path, base_sha) VALUES (?, ?, ?, ?)`,
			seedRow.cwd, seedRow.claudePID, seedRow.planPath, seedRow.baseSHA)
		require.NoError(t, err)
	}

	_, err = seed.DB().ExecContext(t.Context(), `PRAGMA user_version = 6`)
	require.NoError(t, err)

	require.NoError(t, seed.Close())
}

// TestEnsureSchema_UpgradesFromV6 seeds a DB at the v6 schema of
// pending_plans (composite PK on (cwd, claude_pid)), reopens it, and
// checks that the v6→v7 step lands: user_version reaches the current
// state.SchemaVersion, pending_plans is recreated with claude_pid as the sole
// PK, and the stale seed row no longer exists.
func TestEnsureSchema_UpgradesFromV6(t *testing.T) {
	t.Parallel()

	dbPath := filepath.Join(t.TempDir(), "v6.db")

	seedV6(t, dbPath, &struct {
		cwd, claudePID, planPath, baseSHA string
	}{
		cwd: "/seed-cwd", claudePID: "seed-pid", planPath: "/seed.md", baseSHA: "seed-sha",
	})

	store, err := state.Open(t.Context(), dbPath)
	require.NoError(t, err)

	t.Cleanup(func() {
		require.NoError(t, store.Close())
	})

	var version int

	require.NoError(t, store.DB().QueryRowContext(t.Context(),
		`PRAGMA user_version`).Scan(&version))
	assert.Equal(t, state.SchemaVersion, version, "user_version must reach current state.SchemaVersion after migration")

	rows, err := store.DB().QueryContext(t.Context(), `PRAGMA table_info(pending_plans)`)
	require.NoError(t, err)

	defer func() {
		assert.NoError(t, rows.Close())
	}()

	pkCols := map[string]int{}

	for rows.Next() {
		var (
			cid       int
			name      string
			ctype     string
			notnull   int
			dfltValue any
			pk        int
		)

		require.NoError(t, rows.Scan(&cid, &name, &ctype, &notnull, &dfltValue, &pk))

		if pk > 0 {
			pkCols[name] = pk
		}
	}

	require.NoError(t, rows.Err())
	assert.Equal(t, map[string]int{"claude_pid": 1}, pkCols,
		"claude_pid must be the sole primary-key column")

	// The seed row from the v6 schema was dropped by the migration.
	var count int

	require.NoError(t, store.DB().QueryRowContext(t.Context(),
		`SELECT COUNT(*) FROM pending_plans`).Scan(&count))
	assert.Equal(t, 0, count, "v6→v7 DROP must wipe the stale seed row")
}

// TestEnsureSchema_ConcurrentOpensConverge exercises the BEGIN IMMEDIATE
// wrapper around the migration replay. Without the wrapper, a process
// that read an old user_version before acquiring the write lock could
// run the destructive pending_plans DROP after a peer had already
// migrated and written rows, wiping them. Under the wrapper, the
// migrator re-reads user_version inside the transaction and bails out
// if a peer already bumped it.
//
// Shape: seed a v4 DB, race N goroutines opening it concurrently, each
// writing a unique pid row after Open returns. The final state
// must have exactly N rows in pending_plans.
func TestEnsureSchema_ConcurrentOpensConverge(t *testing.T) {
	t.Parallel()

	dbPath := filepath.Join(t.TempDir(), "concurrent-migrate.db")

	seedV4(t, dbPath, nil)

	const goroutines = 12

	var (
		wg   sync.WaitGroup
		errs = make(chan error, goroutines)
	)

	for i := range goroutines {
		wg.Go(func() {
			store, openErr := state.Open(t.Context(), dbPath)
			if openErr != nil {
				errs <- fmt.Errorf("Open: %w", openErr)
				return
			}

			defer func() {
				closeErr := store.Close()
				if closeErr != nil {
					errs <- fmt.Errorf("Close: %w", closeErr)
				}
			}()

			_, setErr := store.SetPendingPlan(t.Context(),
				fmt.Sprintf("pid-%d", i),
				fmt.Sprintf("/plan-%d.md", i),
				fmt.Sprintf("sha-%d", i),
			)
			if setErr != nil {
				errs <- fmt.Errorf("SetPendingPlan: %w", setErr)
				return
			}
		})
	}

	wg.Wait()
	close(errs)

	for err := range errs {
		require.NoError(t, err)
	}

	// Reopen and verify final state.
	store, err := state.Open(t.Context(), dbPath)
	require.NoError(t, err)

	t.Cleanup(func() {
		require.NoError(t, store.Close())
	})

	var version int

	require.NoError(t, store.DB().QueryRowContext(t.Context(),
		`PRAGMA user_version`).Scan(&version))
	assert.Equal(t, state.SchemaVersion, version, "concurrent opens must all settle on the current state.SchemaVersion")

	var count int

	require.NoError(t, store.DB().QueryRowContext(t.Context(),
		`SELECT COUNT(*) FROM pending_plans`).Scan(&count))
	assert.Equal(t, goroutines, count,
		"each goroutine's post-migration write must survive; no peer's DROP must have eaten it")
}

func TestRecordBashFailure(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		failure  state.BashFailure
		wantExit sql.NullInt64
	}{
		"nil exit_code maps to NULL": {
			failure: state.BashFailure{
				SessionID: "s1",
				Cwd:       "/tmp",
				Command:   "false",
			},
			wantExit: sql.NullInt64{Valid: false},
		},
		"interrupted true": {
			failure: state.BashFailure{
				SessionID:   "s1",
				Cwd:         "/tmp",
				Command:     "sleep 999",
				Interrupted: true,
			},
			wantExit: sql.NullInt64{Valid: false},
		},
		"non-nil exit_code zero is recorded, not NULL": {
			failure: state.BashFailure{
				SessionID: "s1",
				Cwd:       "/tmp",
				Command:   "weird",
				ExitCode:  intPtr(0),
			},
			wantExit: sql.NullInt64{Int64: 0, Valid: true},
		},
		"exit_code 127 with output": {
			failure: state.BashFailure{
				SessionID:      "s1",
				TranscriptPath: "/tmp/t.jsonl",
				Cwd:            "/tmp",
				Command:        "nope",
				Output:         "out\nerr",
				ExitCode:       intPtr(127),
			},
			wantExit: sql.NullInt64{Int64: 127, Valid: true},
		},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			store := newTestStore(t)
			ctx := t.Context()

			require.NoError(t, store.RecordBashFailure(ctx, tt.failure))

			var (
				gotSession, gotTranscript, gotCwd string
				gotCommand, gotOutput             string
				gotInterrupted                    int
				gotExit                           sql.NullInt64
			)

			err := store.DB().QueryRowContext(ctx, `
				SELECT session_id, transcript_path, cwd, command, output, interrupted, exit_code
				FROM bash_failures`).Scan(
				&gotSession, &gotTranscript, &gotCwd, &gotCommand,
				&gotOutput, &gotInterrupted, &gotExit,
			)
			require.NoError(t, err)
			assert.Equal(t, tt.failure.SessionID, gotSession)
			assert.Equal(t, tt.failure.TranscriptPath, gotTranscript)
			assert.Equal(t, tt.failure.Cwd, gotCwd)
			assert.Equal(t, tt.failure.Command, gotCommand)
			assert.Equal(t, tt.failure.Output, gotOutput)
			assert.Equal(t, boolToInt(tt.failure.Interrupted), gotInterrupted)
			assert.Equal(t, tt.wantExit, gotExit)
		})
	}
}

// TestRecordBashFailure_AppendOrdering pins the rowid-based id column
// to monotonic insert order. Analysis tooling uses ORDER BY id to
// replay history.
func TestRecordBashFailure_AppendOrdering(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	ctx := t.Context()

	for i := range 5 {
		require.NoError(t, store.RecordBashFailure(ctx, state.BashFailure{
			SessionID: "s1",
			Cwd:       "/tmp",
			Command:   fmt.Sprintf("cmd-%d", i),
			ExitCode:  intPtr(i + 1),
		}))
	}

	rows, err := store.DB().QueryContext(ctx,
		`SELECT id, command FROM bash_failures ORDER BY id`)
	require.NoError(t, err)

	defer func() {
		assert.NoError(t, rows.Close())
	}()

	var (
		lastID   int64
		commands []string
	)

	for rows.Next() {
		var (
			id      int64
			command string
		)

		require.NoError(t, rows.Scan(&id, &command))
		assert.Greater(t, id, lastID, "id must be strictly increasing")

		lastID = id

		commands = append(commands, command)
	}

	require.NoError(t, rows.Err())
	assert.Equal(t, []string{"cmd-0", "cmd-1", "cmd-2", "cmd-3", "cmd-4"}, commands)
}

// TestPruneStale_BashFailures30DayCutoff pins the 30-day cutoff
// [*state.Store.pruneStale] applies to bash_failures: fresh rows and rows
// at 29 days survive, rows at 31 days are deleted.
func TestPruneStale_BashFailures30DayCutoff(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	ctx := t.Context()

	require.NoError(t, store.RecordBashFailure(ctx, state.BashFailure{
		SessionID: "s1", Cwd: "/tmp", Command: "fresh",
	}))
	require.NoError(t, store.RecordBashFailure(ctx, state.BashFailure{
		SessionID: "s1", Cwd: "/tmp", Command: "edge-29d",
	}))
	require.NoError(t, store.RecordBashFailure(ctx, state.BashFailure{
		SessionID: "s1", Cwd: "/tmp", Command: "stale-31d",
	}))

	_, err := store.DB().ExecContext(ctx,
		`UPDATE bash_failures SET created_at = datetime('now', '-29 days') WHERE command = ?`,
		"edge-29d")
	require.NoError(t, err)

	_, err = store.DB().ExecContext(ctx,
		`UPDATE bash_failures SET created_at = datetime('now', '-31 days') WHERE command = ?`,
		"stale-31d")
	require.NoError(t, err)

	require.NoError(t, store.PruneStale(ctx))

	rows, err := store.DB().QueryContext(ctx,
		`SELECT command FROM bash_failures ORDER BY command`)
	require.NoError(t, err)

	defer func() {
		assert.NoError(t, rows.Close())
	}()

	var got []string

	for rows.Next() {
		var c string

		require.NoError(t, rows.Scan(&c))

		got = append(got, c)
	}

	require.NoError(t, rows.Err())
	assert.Equal(t, []string{"edge-29d", "fresh"}, got,
		"rows at 29 days and fresh must survive; 31-day row must be pruned")
}

// seedV7 writes the pre-migration schema into dbPath: open via Open (so
// every table lands at the current schema), then undo the v7→v8 step by
// dropping the two compaction columns and the two tables it added, and
// roll user_version back to 7. Reopening the resulting DB then
// re-triggers that step.
//
// Unlike [seedV6], which recreates a table wholesale, the v8 step is
// additive, so the seed subtracts rather than rewrites.
func seedV7(t *testing.T, dbPath string) {
	t.Helper()

	seed, err := state.Open(t.Context(), dbPath)
	require.NoError(t, err)

	for _, stmt := range []string{
		`ALTER TABLE sessions DROP COLUMN last_compact_trigger`,
		`ALTER TABLE sessions DROP COLUMN last_compact_at`,
		`DROP TABLE IF EXISTS subagent_starts`,
		`DROP TABLE IF EXISTS teammate_idle_blocks`,
		`PRAGMA user_version = 7`,
	} {
		_, err = seed.DB().ExecContext(t.Context(), stmt)
		require.NoError(t, err, stmt)
	}

	require.NoError(t, seed.Close())
}

// TestEnsureSchema_UpgradesFromV7 seeds a DB at the v7 schema (no
// compaction columns, no subagent_starts, no teammate_idle_blocks),
// reopens it, and checks that the v7→v8 step lands: user_version
// reaches the current state.SchemaVersion and every added column and
// table is usable.
func TestEnsureSchema_UpgradesFromV7(t *testing.T) {
	t.Parallel()

	dbPath := filepath.Join(t.TempDir(), "v7.db")

	seedV7(t, dbPath)

	store, err := state.Open(t.Context(), dbPath)
	require.NoError(t, err)

	t.Cleanup(func() {
		require.NoError(t, store.Close())
	})

	var version int

	require.NoError(t, store.DB().QueryRowContext(t.Context(),
		`PRAGMA user_version`).Scan(&version))
	assert.Equal(t, state.SchemaVersion, version, "user_version must reach current state.SchemaVersion after migration")

	require.NoError(t, store.RecordCompaction(t.Context(), "s1", "manual"))
	require.NoError(t, store.RecordSubagentStart(t.Context(), state.SubagentStart{
		SessionID: "s1", AgentID: "a1", AgentType: "Explore",
	}))

	claimed, err := store.MarkTeammateIdleBlocked(t.Context(), "s1", "researcher")
	require.NoError(t, err)
	assert.True(t, claimed)
}

// seedV8 opens a fresh DB (walking every migration so every table
// lands at the current schema), then undoes the v8→v9 step by dropping
// message_lint_waivers and rolling user_version back to 8.
func seedV8(t *testing.T, dbPath string) {
	t.Helper()

	seed, err := state.Open(t.Context(), dbPath)
	require.NoError(t, err)

	for _, stmt := range []string{
		`DROP TABLE IF EXISTS message_lint_waivers`,
		`PRAGMA user_version = 8`,
	} {
		_, err = seed.DB().ExecContext(t.Context(), stmt)
		require.NoError(t, err, stmt)
	}

	require.NoError(t, seed.Close())
}

// TestEnsureSchema_UpgradesFromV8 seeds a DB at the v8 schema (no
// message_lint_waivers), reopens it, and checks that the v8→v9 step
// lands: user_version reaches the current state.SchemaVersion and the
// added table is usable.
func TestEnsureSchema_UpgradesFromV8(t *testing.T) {
	t.Parallel()

	dbPath := filepath.Join(t.TempDir(), "v8.db")

	seedV8(t, dbPath)

	store, err := state.Open(t.Context(), dbPath)
	require.NoError(t, err)

	t.Cleanup(func() {
		require.NoError(t, store.Close())
	})

	var version int

	require.NoError(t, store.DB().QueryRowContext(t.Context(),
		`PRAGMA user_version`).Scan(&version))
	assert.Equal(t, state.SchemaVersion, version, "user_version must reach current state.SchemaVersion after migration")

	claimed, err := store.MarkMessageLintWarned(t.Context(), "s1", "hash-a")
	require.NoError(t, err)
	assert.True(t, claimed)
}

// seedV9 opens a fresh DB, which walks every migration, so every table
// lands at the current schema. It then undoes the step from v9 to v10
// by dropping opened_pull_requests and rolling user_version back to 9.
func seedV9(t *testing.T, dbPath string) {
	t.Helper()

	seed, err := state.Open(t.Context(), dbPath)
	require.NoError(t, err)

	for _, stmt := range []string{
		`DROP TABLE IF EXISTS opened_pull_requests`,
		`PRAGMA user_version = 9`,
	} {
		_, err = seed.DB().ExecContext(t.Context(), stmt)
		require.NoError(t, err, stmt)
	}

	require.NoError(t, seed.Close())
}

// TestEnsureSchema_UpgradesFromV9 seeds a DB at the v9 schema, which
// has no opened_pull_requests, and reopens it. The step from v9 to v10
// must land, so user_version reaches the current state.SchemaVersion
// and the store reads and writes the added table.
func TestEnsureSchema_UpgradesFromV9(t *testing.T) {
	t.Parallel()

	dbPath := filepath.Join(t.TempDir(), "v9.db")

	seedV9(t, dbPath)

	store, err := state.Open(t.Context(), dbPath)
	require.NoError(t, err)

	t.Cleanup(func() {
		require.NoError(t, store.Close())
	})

	var version int

	require.NoError(t, store.DB().QueryRowContext(t.Context(),
		`PRAGMA user_version`).Scan(&version))
	assert.Equal(t, state.SchemaVersion, version, "user_version must reach current state.SchemaVersion after migration")

	pr := state.PullRequest{Owner: "octo-org", Repo: "widgets", Number: 12}

	require.NoError(t, store.RecordPullRequest(t.Context(), pr, "s1"))

	found, err := store.HasPullRequest(t.Context(), pr)
	require.NoError(t, err)
	assert.True(t, found)
}

// TestEnsureSchema_UpgradesFromV10 seeds a DB at the v10 schema, whose
// bash_failures has no output column, and reopens it. The step from v10
// to v11 must land and keep the rows of the table.
func TestEnsureSchema_UpgradesFromV10(t *testing.T) {
	t.Parallel()

	dbPath := filepath.Join(t.TempDir(), "v10.db")

	seed, err := state.Open(t.Context(), dbPath)
	require.NoError(t, err)

	for _, stmt := range []string{
		`ALTER TABLE bash_failures DROP COLUMN output`,
		`INSERT INTO bash_failures (session_id, cwd, command) VALUES ('s1', '/tmp', 'old')`,
		`PRAGMA user_version = 10`,
	} {
		_, err = seed.DB().ExecContext(t.Context(), stmt)
		require.NoError(t, err, stmt)
	}

	require.NoError(t, seed.Close())

	store, err := state.Open(t.Context(), dbPath)
	require.NoError(t, err)

	t.Cleanup(func() {
		require.NoError(t, store.Close())
	})

	var version int

	require.NoError(t, store.DB().QueryRowContext(t.Context(),
		`PRAGMA user_version`).Scan(&version))
	assert.Equal(t, state.SchemaVersion, version, "user_version must reach current state.SchemaVersion after migration")

	require.NoError(t, store.RecordBashFailure(t.Context(), state.BashFailure{
		SessionID: "s1", Cwd: "/tmp", Command: "new", Output: "out",
	}))

	var got string

	require.NoError(t, store.DB().QueryRowContext(t.Context(), `
		SELECT group_concat(command || '=' || output, ',')
		FROM (SELECT command, output FROM bash_failures ORDER BY id)`).Scan(&got))
	assert.Equal(t, "old=,new=out", got)
}

func TestStoreRecordPullRequest(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	ctx := t.Context()

	pr := state.PullRequest{Owner: "MacroPower", Repo: "terrarium", Number: 44}

	found, err := store.HasPullRequest(ctx, pr)
	require.NoError(t, err)
	assert.False(t, found, "an empty store holds no record")

	require.NoError(t, store.RecordPullRequest(ctx, pr, "s1"))
	require.NoError(t, store.RecordPullRequest(ctx, pr, "s2"), "a second record of one pull request is not an error")

	var (
		count   int
		session string
	)

	require.NoError(t, store.DB().QueryRowContext(ctx,
		`SELECT COUNT(*), MIN(session_id) FROM opened_pull_requests`).Scan(&count, &session))
	assert.Equal(t, 1, count, "a second record of one pull request adds no row")
	assert.Equal(t, "s1", session, "the row keeps the session that opened the pull request")

	cases := map[string]struct {
		pr   state.PullRequest
		want bool
	}{
		"the recorded pull request": {
			pr:   pr,
			want: true,
		},
		"owner in another case": {
			pr:   state.PullRequest{Owner: "macropower", Repo: "terrarium", Number: 44},
			want: true,
		},
		"repository in another case": {
			pr:   state.PullRequest{Owner: "MacroPower", Repo: "Terrarium", Number: 44},
			want: true,
		},
		"another number": {
			pr: state.PullRequest{Owner: "MacroPower", Repo: "terrarium", Number: 45},
		},
		"another repository": {
			pr: state.PullRequest{Owner: "MacroPower", Repo: "x", Number: 44},
		},
		"another owner": {
			pr: state.PullRequest{Owner: "octo-org", Repo: "terrarium", Number: 44},
		},
		"owner that the recorded owner starts": {
			pr: state.PullRequest{Owner: "MacroPower2", Repo: "terrarium", Number: 44},
		},
		"owner pattern": {
			pr: state.PullRequest{Owner: "Macro%", Repo: "terrarium", Number: 44},
		},
		"empty owner and repository": {
			pr: state.PullRequest{Number: 44},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			found, err := store.HasPullRequest(ctx, tc.pr)
			require.NoError(t, err)
			assert.Equal(t, tc.want, found)
		})
	}
}

// TestStoreRecordPullRequest_OtherConnection checks that a store which
// another process opens later reads a record, the way a later session
// does.
func TestStoreRecordPullRequest_OtherConnection(t *testing.T) {
	t.Parallel()

	dbPath := filepath.Join(t.TempDir(), "test.db")
	pr := state.PullRequest{Owner: "octo-org", Repo: "widgets", Number: 12}

	writer, err := state.Open(t.Context(), dbPath)
	require.NoError(t, err)
	require.NoError(t, writer.RecordPullRequest(t.Context(), pr, "s1"))
	require.NoError(t, writer.Close())

	reader, err := state.Open(t.Context(), dbPath)
	require.NoError(t, err)

	t.Cleanup(func() {
		require.NoError(t, reader.Close())
	})

	found, err := reader.HasPullRequest(t.Context(), pr)
	require.NoError(t, err)
	assert.True(t, found)
}

// TestStoreRecordPullRequest_NoTable checks that the record methods
// return an error when the store has no opened_pull_requests table.
// [*Store.HasPullRequest] then reports no record.
func TestStoreRecordPullRequest_NoTable(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	ctx := t.Context()
	pr := state.PullRequest{Owner: "octo-org", Repo: "widgets", Number: 12}

	_, err := store.DB().ExecContext(ctx, `DROP TABLE opened_pull_requests`)
	require.NoError(t, err)

	require.ErrorContains(t, store.RecordPullRequest(ctx, pr, "s1"), "recording pull request")

	found, err := store.HasPullRequest(ctx, pr)
	require.ErrorContains(t, err, "querying pull request")
	assert.False(t, found)
}

func TestStoreMarkMessageLintWarned(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	ctx := t.Context()

	claimed, err := store.MarkMessageLintWarned(ctx, "s1", "hash-a")
	require.NoError(t, err)
	assert.True(t, claimed, "the first call claims the deny")

	claimed, err = store.MarkMessageLintWarned(ctx, "s1", "hash-a")
	require.NoError(t, err)
	assert.False(t, claimed, "the second call for the same message must not re-claim")

	claimed, err = store.MarkMessageLintWarned(ctx, "s1", "hash-b")
	require.NoError(t, err)
	assert.True(t, claimed, "a different message in the same session claims its own deny")

	claimed, err = store.MarkMessageLintWarned(ctx, "s2", "hash-a")
	require.NoError(t, err)
	assert.True(t, claimed, "the same message in a different session claims its own deny")
}

func TestStoreRecordSubagentStart(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	ctx := t.Context()

	for _, a := range []state.SubagentStart{
		{SessionID: "s1", AgentID: "a1", AgentType: "Explore"},
		{SessionID: "s1", AgentID: "a2", AgentType: "Plan"},
		{SessionID: "s2", AgentID: "a3", AgentType: "Explore"},
	} {
		require.NoError(t, store.RecordSubagentStart(ctx, a))
	}

	var count int

	require.NoError(t, store.DB().QueryRowContext(ctx,
		`SELECT COUNT(*) FROM subagent_starts WHERE session_id = ?`, "s1").Scan(&count))
	assert.Equal(t, 2, count, "rows are append-only and scoped to their session")

	var agentType, agentID string

	require.NoError(t, store.DB().QueryRowContext(ctx,
		`SELECT agent_type, agent_id FROM subagent_starts WHERE session_id = ? ORDER BY id`,
		"s2").Scan(&agentType, &agentID))
	assert.Equal(t, "Explore", agentType)
	assert.Equal(t, "a3", agentID)
}

func TestStoreMarkTeammateIdleBlocked(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	ctx := t.Context()

	claimed, err := store.MarkTeammateIdleBlocked(ctx, "s1", "researcher")
	require.NoError(t, err)
	assert.True(t, claimed, "the first call claims the block")

	claimed, err = store.MarkTeammateIdleBlocked(ctx, "s1", "researcher")
	require.NoError(t, err)
	assert.False(t, claimed, "the second call for the same teammate must not re-claim")

	claimed, err = store.MarkTeammateIdleBlocked(ctx, "s1", "reviewer")
	require.NoError(t, err)
	assert.True(t, claimed, "a different teammate in the same session claims its own block")

	claimed, err = store.MarkTeammateIdleBlocked(ctx, "s2", "researcher")
	require.NoError(t, err)
	assert.True(t, claimed, "the same teammate name in a different session claims its own block")
}

func TestStoreRecordCompaction(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	ctx := t.Context()

	require.NoError(t, store.RecordCompaction(ctx, "s1", "auto"))

	var trigger, at string

	require.NoError(t, store.DB().QueryRowContext(ctx,
		`SELECT last_compact_trigger, last_compact_at FROM sessions WHERE session_id = ?`,
		"s1").Scan(&trigger, &at))
	assert.Equal(t, "auto", trigger)
	assert.NotEmpty(t, at)

	// The stamp is an UPSERT: a later compaction overwrites it and
	// leaves the plan state beside it alone.
	require.NoError(t, store.SetPlanPath(ctx, "s1", "/plan.md", "sha1"))
	require.NoError(t, store.RecordCompaction(ctx, "s1", "manual"))

	_, planPath, baseSHA, err := store.Session(ctx, "s1")
	require.NoError(t, err)
	assert.Equal(t, "/plan.md", planPath)
	assert.Equal(t, "sha1", baseSHA)

	require.NoError(t, store.DB().QueryRowContext(ctx,
		`SELECT last_compact_trigger FROM sessions WHERE session_id = ?`, "s1").Scan(&trigger))
	assert.Equal(t, "manual", trigger)
}
