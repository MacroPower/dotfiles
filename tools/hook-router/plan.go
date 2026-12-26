package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strings"

	"go.jacobcolvin.com/dotfiles/tools/hook-router/git"
	"go.jacobcolvin.com/dotfiles/tools/hook-router/hook"
	"go.jacobcolvin.com/dotfiles/tools/hook-router/postimpl"
	"go.jacobcolvin.com/dotfiles/tools/hook-router/state"
)

// pendingPlanTTLSeconds bounds how long a claude_pid-keyed pending plan
// handoff is honored after [handleExitPlanModePre] records it.
//
// The sequence:
//
//  1. PreToolUse:ExitPlanMode (count==2) writes the pending row
//  2. User reviews the plan, then clicks "Yes, clear context (...)
//     and bypass permissions"
//  3. Claude Code clears context and creates the new session
//  4. SessionStart fires and consumes the row
//
// Every other answer to the dialog keeps the session, and an event of
// that session then drops the row (see [dropPendingPlan]).
//
// Most of the wall-clock between (1) and (4) is the user reading the
// plan and deciding whether to accept, which can take a while. The TTL
// needs to cover that wait. It also needs to expire stuck rows
// (SessionStart hook crashed, DB was busy, and so on) before an
// unrelated future invocation picks them up.
//
// claude_pid is the OS-process identity of the Claude Code window and
// is preserved across `/clear` (a `/clear` does not fork). The key
// therefore partitions handoffs per window, so a stuck row from a dead
// window cannot leak onto a peer window. The TTL is then only doing
// time-bounding within a window.
const pendingPlanTTLSeconds = 3600

// dropPendingPlan is the fail-open cleanup used at any lifecycle
// boundary where the handoff is no longer needed. It deletes the
// pending_plans row for claudePID if any, and logs at Error on failure
// with the caller-supplied site tag. A no-op when claudePID is empty.
//
// Only a session that starts from the plan dialog inherits the plan. A
// later `/clear` in the same window looks the same to
// [handleSessionStart], so an earlier event must drop the row. Each
// answer to the dialog that keeps the session fires such an event:
//
//   - An accept that keeps the context fires PostToolUse:ExitPlanMode.
//   - A dismissed dialog fires Interrupt.
//   - Feedback on the plan continues the turn, which ends with Stop,
//     StopFailure, or Interrupt.
//
// An accept that clears the context must keep the row until
// SessionStart. These events of the old session can fire before then,
// so they must not drop the row:
//
//   - PreToolUse, PostToolUse, and StopFailure of a background agent,
//     which can call a tool or fail while the dialog is open. For this
//     reason, [handleTurnEnd] ignores the events of subagents.
//   - UserPromptSubmit. When a background agent finishes while the
//     dialog is open, Claude Code submits the task notification to the
//     old session after SessionEnd. Only the prompt of a wrap-up skill
//     drops the row (see [handleUserPromptSubmit]).
func dropPendingPlan(ctx context.Context, store *state.Store, claudePID, site string, logger *slog.Logger) {
	if claudePID == "" {
		return
	}

	err := store.DeletePendingPlan(ctx, claudePID)
	if err != nil {
		logger.ErrorContext(ctx, "failed to delete pending plan",
			slog.String("site", site),
			slog.Any("error", err),
		)
	}
}

// handleTurnEnd drops this window's pending plan when an event reports
// that the turn of the main conversation ended without Stop. It ignores
// the event of a subagent, because the plan dialog can still be open
// (see [dropPendingPlan]).
func handleTurnEnd(
	ctx context.Context,
	input []byte,
	store *state.Store,
	claudePID, event string,
	logger *slog.Logger,
) error {
	h, err := hook.ParseInput(input)
	if err != nil {
		logger.WarnContext(ctx, "failed to parse hook input", slog.Any("error", err))

		return nil
	}

	if h.AgentID != "" {
		return nil
	}

	dropPendingPlan(ctx, store, claudePID, event, logger)

	return nil
}

// planModeBlockReason is the Stop block message used while a session
// is between EnterPlanMode and an ExitPlanMode call that the user
// accepts. The message is a literal string, because the user has not
// accepted a plan that it could name.
//
// The wording deliberately tells Claude what to do (continue, ask, or
// exit plan mode) without disclosing what specifically releases the
// gate. Spelling out the unlock condition tends to make the model
// optimize for that condition rather than for the work it represents.
const planModeBlockReason = "You are in plan mode. Continue working on the plan," +
	" call AskUserQuestion if you need input from the user, or call" +
	" ExitPlanMode when the plan is ready."

// Rules of the denies that [handleExitPlanModePre] writes.
var (
	// planReviewRule denies the first ExitPlanMode call of a plan
	// cycle.
	planReviewRule = ruleMatch{name: "plan-review"}

	// planStoreRule denies an ExitPlanMode call when the state store
	// does not take a write.
	planStoreRule = ruleMatch{name: "plan-store-unavailable"}
)

// handleExitPlanModePre runs on PreToolUse:ExitPlanMode, before the
// user answers the plan dialog. It denies the first call of a plan
// cycle, unless cfg.skipPlanReview is set. On an allowed call, it
// records the plan path and the baseline commit, and it marks the
// session as in plan mode. The mark holds back the post-impl gate until
// [handlePostExitPlanMode] reports that the user accepted the plan, or
// until the user leaves plan mode by hand (see [leftPlanMode]). No hook
// event reports a rejection with feedback, so the mark then remains and
// [handleStop] treats the session as in plan mode.
//
// The handler allows each call of a teammate without a review and
// without a record. Such a call carries the session of the lead, so it
// must not count as the first call of the lead. It submits the plan to
// the lead, and the review is for a plan that the user gets.
//
// An accept that clears the context does not fire PostToolUse, so this
// handler also records the plan for the next session of the window (see
// [handleSessionStart]).
func handleExitPlanModePre(
	ctx context.Context,
	input []byte,
	stdout io.Writer,
	store *state.Store,
	cfg config,
	workDir string,
	logger *slog.Logger,
) error {
	h, err := hook.ParseInput(input)
	if err != nil {
		logger.WarnContext(ctx, "failed to parse hook input", slog.Any("error", err))

		return nil
	}

	if h.SessionID == "" {
		return nil
	}

	if h.AgentID != "" {
		logger.InfoContext(ctx, "allowed ExitPlanMode of a teammate",
			slog.String("session", h.SessionID),
			slog.String("agent_id", h.AgentID),
		)

		return nil
	}

	planPath := ""
	if h.ToolInput != nil {
		if p, ok := h.ToolInput["planFilePath"].(string); ok {
			planPath = p
		}
	}

	// skipPlanReview disables the deny-once gate entirely; the counter
	// exists only to implement it, so the increment is skipped too and
	// count remains 0 (a meaningful signal in the allow log below).
	var count int

	if !cfg.skipPlanReview {
		count, err = store.IncrementExitPlanCount(ctx, h.SessionID)
		if err != nil {
			// Fail-closed: silently swallowing this error would let the first
			// ExitPlanMode call through without ever invoking plan-reviewer.
			logger.ErrorContext(ctx, "failed to increment exit plan count", slog.Any("error", err))

			return writeToolDecision(
				ctx,
				stdout,
				h,
				denied(planStoreRule, "plan-guard store unavailable, please retry"),
				cfg,
				logger,
			)
		}

		if count == 1 {
			logger.InfoContext(ctx, "denied ExitPlanMode (first call)", slog.String("session", h.SessionID))

			return writeToolDecision(ctx, stdout, h, denied(planReviewRule, planReviewReason(planPath)), cfg, logger)
		}
	}

	g := &git.Runner{Dir: workDir}

	baseSHA, err := g.HeadSHA(ctx)
	if err != nil {
		logger.WarnContext(ctx, "failed to get HEAD SHA", slog.Any("error", err))
	}

	// The mark precedes the plan path, because a plan path without the
	// mark arms the post-impl gate. A session that the user started in
	// plan mode never called EnterPlanMode, so this call is the first
	// that sets its mark.
	//
	// Fail-closed: without the mark, a rejected plan arms the gate.
	err = store.SetInPlanMode(ctx, h.SessionID, true)
	if err != nil {
		logger.ErrorContext(ctx, "failed to set in_plan_mode", slog.Any("error", err))

		return writeToolDecision(
			ctx,
			stdout,
			h,
			denied(planStoreRule, "plan-guard store unavailable, please retry"),
			cfg,
			logger,
		)
	}

	err = store.SetPlanPath(ctx, h.SessionID, planPath, baseSHA)
	if err != nil {
		// Fail-closed: if we don't record the plan path, the Stop hook
		// won't know a plan is pending and won't ask for implementation
		// review. The counter is already bumped; the user's retry will
		// reach count == 3 and re-attempt SetPlanPath.
		logger.ErrorContext(ctx, "failed to set plan path", slog.Any("error", err))

		return writeToolDecision(
			ctx,
			stdout,
			h,
			denied(planStoreRule, "plan-guard store unavailable, please retry"),
			cfg,
			logger,
		)
	}

	// Fail-open: pending_plans is the claude_pid-keyed handoff that
	// bridges a `/clear` plan-accept. A failure here only degrades
	// option-1 (clear-context) plan accepts; option-2 still works via
	// the session-keyed path above. Fail-closing would cause spurious
	// denials. Empty claudePID disables the handoff entirely (see
	// config.claudePID).
	if cfg.claudePID != "" {
		overwroteFresh, err := store.SetPendingPlan(ctx, cfg.claudePID, planPath, baseSHA)
		if err != nil {
			logger.ErrorContext(ctx, "failed to set pending plan", slog.Any("error", err))
		} else if overwroteFresh {
			logger.InfoContext(
				ctx,
				"overwrote fresh pending plan; same window re-planned within 60s without consuming previous handoff",
				slog.String("session", h.SessionID),
				slog.String("claude_pid", cfg.claudePID),
				slog.String("plan_path", planPath),
			)
		}
	}

	logger.InfoContext(ctx, "allowed ExitPlanMode, recorded plan path",
		slog.String("session", h.SessionID),
		slog.Int("count", count),
		slog.String("plan_path", planPath),
		slog.String("base_sha", baseSHA),
	)

	return nil
}

// handlePostExitPlanMode runs on PostToolUse:ExitPlanMode, which Claude
// Code fires when the user accepts the plan and keeps the context. It
// takes the session out of plan mode, so the plan path that
// [handleExitPlanModePre] recorded arms the post-impl gate. It also
// drops the pending plan of the window (see [dropPendingPlan]).
//
// It ignores the event of a teammate, which reports that the lead got
// the plan of the teammate.
func handlePostExitPlanMode(
	ctx context.Context,
	input []byte,
	store *state.Store,
	claudePID string,
	logger *slog.Logger,
) error {
	h, err := hook.ParseInput(input)
	if err != nil {
		logger.WarnContext(ctx, "failed to parse hook input", slog.Any("error", err))

		return nil
	}

	if h.AgentID != "" {
		return nil
	}

	dropPendingPlan(ctx, store, claudePID, "PostToolUse:ExitPlanMode", logger)

	if h.SessionID == "" {
		return nil
	}

	// Fail-open: Stop ignores a stale mark, because its input names the
	// permission mode after the accept. TeammateIdle does not block until
	// the next prompt clears the mark (see [handleUserPromptSubmit]).
	err = store.SetInPlanMode(ctx, h.SessionID, false)
	if err != nil {
		logger.ErrorContext(ctx, "failed to clear in_plan_mode", slog.Any("error", err))

		return nil
	}

	logger.InfoContext(ctx, "plan accepted, armed post-impl gate", slog.String("session", h.SessionID))

	return nil
}

// leftPlanMode reports whether h shows that the main conversation is not
// in plan mode. No hook event reports that the user leaves plan mode by
// hand, such as with Shift+Tab, so the mark of [*state.Store.InPlanMode]
// can be stale.
//
// It is false for the event of a subagent or a teammate, because
// PermissionMode is then the mode of that agent. The lead can be in plan
// mode when its teammate is not.
func leftPlanMode(h hook.Input) bool {
	return h.AgentID == "" && h.PermissionMode != "" && h.PermissionMode != "plan"
}

// planReviewReason is the deny reason of the first ExitPlanMode call of
// a plan cycle. It names planPath when the call carries one.
func planReviewReason(planPath string) string {
	reason := "Before exiting plan mode, run the plan-reviewer agent to review the plan"
	if planPath != "" {
		reason += " at " + planPath + ". Pass it the plan file path."
	} else {
		reason += "."
	}

	return reason + " After review is complete and any feedback has been addressed, call ExitPlanMode again."
}

// handlePostAskUserQuestion runs on PostToolUse:AskUserQuestion.
// When the question's option labels identify it as the Stop-gate
// question, it clears the session row, releasing the Stop gate for
// the rest of the plan cycle: the post-impl question fires once per
// cycle, and follow-up edits by the chosen review skills do not
// re-arm it. The next plan that the user accepts re-arms it with a
// fresh plan_path.
// Fail-open throughout: parse errors, missing session, and store
// write errors all return nil; Stop will re-block on the next
// attempt, which is the recovery path.
//
// The signature deliberately omits an [io.Writer]: this handler must
// never produce updatedInput, because workmux's PostToolUse entry
// runs concurrently and only one hook per tool may mutate input.
// Expected tool_input structure (walk defensively with comma-ok):
//
//	{ "questions": [{ "options": [{"label": "..."}, ...] }, ...] }
func handlePostAskUserQuestion(
	ctx context.Context,
	input []byte,
	store *state.Store,
	cfg config,
	logger *slog.Logger,
) error {
	h, err := hook.ParseInput(input)
	if err != nil {
		logger.WarnContext(ctx, "failed to parse hook input", slog.Any("error", err))

		return nil
	}

	if h.SessionID == "" {
		return nil
	}

	// Belt-and-suspenders against a misconfigured matcher that routes a
	// non-AskUserQuestion event here.
	if h.ToolName != "" && h.ToolName != toolAskUserQuestion {
		return nil
	}

	if !hasPostImplLabel(h.ToolInput, cfg.postImpl) {
		return nil
	}

	// Fail-open: on failure Stop re-blocks and re-asks the post-impl
	// question, which is the recovery path.
	err = store.ClearSession(ctx, h.SessionID)
	if err != nil {
		logger.ErrorContext(ctx, "failed to clear session for post-impl AUQ", slog.Any("error", err))

		return nil
	}

	// The post-impl question being answered means the migration handoff
	// for this claude_pid is no longer needed.
	dropPendingPlan(ctx, store, cfg.claudePID, "post-impl AUQ", logger)

	logger.InfoContext(ctx, "cleared session for post-impl AUQ, Stop gate released",
		slog.String("session", h.SessionID),
	)

	return nil
}

// hasPostImplLabel walks tool_input["questions"][].options[].label and
// reports whether any label matches a [*postimpl.Catalog] label. All
// type assertions use comma-ok, so a malformed input counts as "no
// match". An empty catalog matches nothing.
func hasPostImplLabel(toolInput map[string]any, cat *postimpl.Catalog) bool {
	if toolInput == nil {
		return false
	}

	questions, ok := toolInput["questions"].([]any)
	if !ok {
		return false
	}

	for _, q := range questions {
		qMap, ok := q.(map[string]any)
		if !ok {
			continue
		}

		options, ok := qMap["options"].([]any)
		if !ok {
			continue
		}

		for _, opt := range options {
			optMap, ok := opt.(map[string]any)
			if !ok {
				continue
			}

			label, ok := optMap["label"].(string)
			if !ok {
				continue
			}

			if cat.HasLabel(label) {
				return true
			}
		}
	}

	return false
}

func handleEnterPlanMode(
	ctx context.Context,
	input []byte,
	store *state.Store,
	claudePID string,
	logger *slog.Logger,
) error {
	h, err := hook.ParseInput(input)
	if err != nil {
		logger.WarnContext(ctx, "failed to parse hook input", slog.Any("error", err))

		return nil
	}

	if h.SessionID == "" {
		return nil
	}

	// Fail-open: stale counter means at most one extra ExitPlanMode deny,
	// which the user already recovers from via the normal deny-then-allow
	// flow. Fail-closed would prevent the user from entering plan mode.
	err = store.ResetSession(ctx, h.SessionID)
	if err != nil {
		logger.ErrorContext(ctx, "failed to reset session", slog.Any("error", err))
	}

	// Fail-open: if the bit doesn't get set, Stop falls through to the
	// existing post-impl path. The user loses the plan-mode block but
	// still gets the deny-on-EnterPlanMode workflow.
	err = store.SetInPlanMode(ctx, h.SessionID, true)
	if err != nil {
		logger.ErrorContext(ctx, "failed to set in_plan_mode", slog.Any("error", err))
	}

	// EnterPlanMode signals a fresh plan; abandon this window's stale
	// handoff. Fail-open — see SetPendingPlan rationale.
	dropPendingPlan(ctx, store, claudePID, "EnterPlanMode", logger)

	logger.InfoContext(ctx, "reset session for plan mode", slog.String("session", h.SessionID))

	return nil
}

// handleUserPromptSubmit clears the session when the user invokes a
// configured wrap-up skill (e.g. /commit, /merge). After the clear,
// Stop allows through normally because Session() re-INSERTs the row
// with all defaults (in_plan_mode=0, empty plan_path).
//
// A prompt outside plan mode clears a stale plan-mode mark (see
// [leftPlanMode]). [handleTeammateIdle] depends on that write, because
// its input does not carry the mode of the lead.
//
// Fail-open: if the parse fails or the clear errors, the user's
// recovery path is the stop_hook_active escape hatch — Claude Code
// retries the Stop hook with that flag set after the next block, and
// handleStop's existing escape hatch will clear and allow.
func handleUserPromptSubmit(
	ctx context.Context,
	input []byte,
	store *state.Store,
	cfg config,
	logger *slog.Logger,
) error {
	h, err := hook.ParseInput(input)
	if err != nil {
		logger.WarnContext(ctx, "failed to parse hook input", slog.Any("error", err))

		return nil
	}

	if h.SessionID == "" {
		return nil
	}

	if leftPlanMode(h) {
		clearPlanModeMark(ctx, store, h.SessionID, logger)
	}

	skill, ok := matchCommitPrompt(h.Prompt, cfg.commitSkills)
	if !ok {
		return nil
	}

	err = store.ClearSession(ctx, h.SessionID)
	if err != nil {
		// Fail-open: leaves the user behind a still-active gate, but
		// stop_hook_active in handleStop is the documented recovery.
		logger.ErrorContext(ctx, "failed to clear session for wrap-up skill",
			slog.String("session", h.SessionID),
			slog.String("skill", skill),
			slog.Any("error", err),
		)

		return nil
	}

	// Wrap-up skill ends the implementation cycle; drop this window's
	// handoff so it cannot leak onto the next session.
	dropPendingPlan(ctx, store, cfg.claudePID, "wrap-up skill", logger)

	logger.InfoContext(ctx, "cleared session for wrap-up skill",
		slog.String("session", h.SessionID),
		slog.String("skill", skill),
	)

	return nil
}

// clearPlanModeMark takes a session that has the plan-mode mark out of
// plan mode. It logs a store error, because [handleStop] also reads the
// mode of its own input.
func clearPlanModeMark(ctx context.Context, store *state.Store, sessionID string, logger *slog.Logger) {
	inPlanMode, err := store.InPlanMode(ctx, sessionID)
	if err != nil {
		logger.ErrorContext(ctx, "failed to read in_plan_mode", slog.Any("error", err))

		return
	}

	if !inPlanMode {
		return
	}

	err = store.SetInPlanMode(ctx, sessionID, false)
	if err != nil {
		logger.ErrorContext(ctx, "failed to clear in_plan_mode", slog.Any("error", err))

		return
	}

	logger.InfoContext(ctx, "user left plan mode by hand", slog.String("session", sessionID))
}

// matchCommitPrompt reports whether prompt opens with one of the
// configured wrap-up skill invocations (e.g. "/commit", "/merge foo").
// Returns the matched skill name (without the leading slash) on hit.
//
// Matching is anchored on the first whitespace-delimited token of the
// first line, with a required leading slash. Comparison is case
// sensitive — Claude Code slash commands are registered lowercase and
// case-sensitive — so "/Commit" does not match "/commit", and a
// conversational mention like "please /commit this" never matches
// (the first token is "please").
func matchCommitPrompt(prompt string, skills []string) (string, bool) {
	trimmed := strings.TrimSpace(prompt)
	if trimmed == "" {
		return "", false
	}

	if i := strings.IndexByte(trimmed, '\n'); i >= 0 {
		trimmed = trimmed[:i]
	}

	fields := strings.Fields(trimmed)
	if len(fields) == 0 {
		return "", false
	}

	token := fields[0]
	if !strings.HasPrefix(token, "/") {
		return "", false
	}

	name := token[1:]
	if !slices.Contains(skills, name) {
		return "", false
	}

	return name, true
}

// parseCommitSkills decodes the JSON payload passed via --commit-skills
// into a list of skill names. An empty input yields nil (valid: no
// wrap-up skills configured); malformed JSON returns an error so
// wrapper misconfiguration is loud.
func parseCommitSkills(s string) ([]string, error) {
	if s == "" {
		return nil, nil
	}

	var skills []string

	err := json.Unmarshal([]byte(s), &skills)
	if err != nil {
		return nil, fmt.Errorf("decoding commit skills JSON: %w", err)
	}

	return skills, nil
}

func handleStop(
	ctx context.Context,
	input []byte,
	stdout io.Writer,
	store *state.Store,
	cfg config,
	logger *slog.Logger,
) error {
	h, err := hook.ParseInput(input)
	if err != nil {
		logger.WarnContext(ctx, "failed to parse hook input", slog.Any("error", err))

		return nil
	}

	if h.SessionID == "" {
		return nil
	}

	dropPendingPlan(ctx, store, cfg.claudePID, "Stop", logger)

	// Escape hatch: if already retrying after a block, clear and allow.
	// ClearSession is fail-open so the escape hatch works even when the
	// store is unavailable — the user has explicitly overridden the guard.
	if h.StopHookActive {
		logger.InfoContext(ctx, "stop_hook_active, clearing session", slog.String("session", h.SessionID))

		err := store.ClearSession(ctx, h.SessionID)
		if err != nil {
			logger.WarnContext(ctx, "failed to clear session", slog.Any("error", err))
		}

		return nil
	}

	_, planPath, baseSHA, err := store.Session(ctx, h.SessionID)
	if err != nil {
		// Fail-closed: today this silently allows Stop through, bypassing
		// the post-impl review guard. Block instead so the user retries.
		// The stop_hook_active escape hatch above is preserved.
		logger.ErrorContext(ctx, "failed to read session", slog.Any("error", err))

		return writeDecision(stdout, hook.Block("plan-guard store unavailable, please retry"))
	}

	// Fail-closed: same posture as the Session() error above. A stale
	// store should produce a block + retry, not a silent allow.
	inPlanMode, err := store.InPlanMode(ctx, h.SessionID)
	if err != nil {
		logger.ErrorContext(ctx, "failed to read in_plan_mode", slog.Any("error", err))

		return writeDecision(stdout, hook.Block("plan-guard store unavailable, please retry"))
	}

	// The plan-mode block must run before both checks of plan_path.
	// EnterPlanMode sets in_plan_mode=1 with an empty plan_path, which
	// would allow Stop in plan mode. A plan that the user rejected
	// leaves in_plan_mode=1 with a plan_path, which would ask for the
	// review of a plan that nobody implements.
	//
	// After the user leaves plan mode by hand, Claude can implement the
	// plan that the last ExitPlanMode call recorded, so its plan_path
	// decides.
	if inPlanMode && !leftPlanMode(h) {
		logger.InfoContext(ctx, "blocking stop in plan mode", slog.String("session", h.SessionID))

		return writeDecision(stdout, hook.Block(planModeBlockReason))
	}

	// An answered post-impl AskUserQuestion lands here too: the handler
	// clears the session row, so Session() re-INSERTs it with an empty
	// plan_path and Stop allows for the rest of the plan cycle.
	if planPath == "" {
		logger.InfoContext(ctx, "no plan path, allowing through", slog.String("session", h.SessionID))

		return nil
	}

	reason := cfg.postImpl.BuildAskReason(planPath, baseSHA)

	logger.InfoContext(ctx, "blocking stop for post-impl question",
		slog.String("session", h.SessionID),
		slog.String("plan_path", planPath),
		slog.String("base_sha", baseSHA),
	)

	return writeDecision(stdout, hook.Block(reason))
}

// handleSessionStart migrates a claude_pid-keyed pending plan onto the
// new session_id when a session starts from the plan-accept dialog,
// after the user accepts the plan and clears the context. A `/clear`
// that the user types does not migrate a plan, because an earlier event
// of the window dropped the row (see [dropPendingPlan]).
//
// The hook input does not link the new session_id to the pre-clear
// session; see anthropics/claude-code#29094 (closed not_planned). The
// session_id is freshly minted by `/clear`, so it cannot bridge the
// pre- and post-clear processes. PPID, on the other hand, is the
// OS-process identity of the Claude Code window itself, and `/clear`
// does not fork a new window: the same window keeps the same PPID
// through a `/clear`, while two windows carry distinct PPIDs. Joining
// on claude_pid therefore lets each window consume only its own
// handoff. The TTL bounds stuck rows (SessionStart hook crashed, DB
// busy, and so on) so they expire before being mistaken for a fresh
// handoff.
//
// h.Source is intentionally ignored: a `/clear` that the user types
// has the same `source=clear` as the plan-accept-clear path, which may
// also emit `source=startup` depending on Claude Code version.
//
// All store operations are fail-open. A migration failure leaves the
// new session without a plan_path, so Stop allows through. Option-2
// (no clear) is unaffected. An empty claudePID disables the handoff
// entirely (no Claude parent), matching the kubeconfig empty-guard in
// config.
func handleSessionStart(
	ctx context.Context,
	input []byte,
	store *state.Store,
	claudePID string,
	logger *slog.Logger,
) error {
	h, err := hook.ParseInput(input)
	if err != nil {
		logger.WarnContext(ctx, "failed to parse hook input", slog.Any("error", err))

		return nil
	}

	if h.SessionID == "" || claudePID == "" {
		return nil
	}

	planPath, baseSHA, found, err := store.ConsumePendingPlan(ctx, claudePID, pendingPlanTTLSeconds)
	if err != nil {
		logger.ErrorContext(ctx, "failed to consume pending plan", slog.Any("error", err))

		return nil
	}

	if !found {
		return nil
	}

	err = store.SetPlanPath(ctx, h.SessionID, planPath, baseSHA)
	if err != nil {
		logger.ErrorContext(ctx, "failed to migrate plan path to new session", slog.Any("error", err))

		return nil
	}

	logger.InfoContext(ctx, "migrated pending plan to new session",
		slog.String("session", h.SessionID),
		slog.String("source", h.Source),
		slog.String("plan_path", planPath),
	)

	return nil
}
