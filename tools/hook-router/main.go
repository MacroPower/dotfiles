package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"go.jacobcolvin.com/dotfiles/tools/hook-router/archive"
	"go.jacobcolvin.com/dotfiles/tools/hook-router/cmdrules"
	"go.jacobcolvin.com/dotfiles/tools/hook-router/compact"
	"go.jacobcolvin.com/dotfiles/tools/hook-router/events"
	"go.jacobcolvin.com/dotfiles/tools/hook-router/formatter"
	"go.jacobcolvin.com/dotfiles/tools/hook-router/hook"
	"go.jacobcolvin.com/dotfiles/tools/hook-router/kubectx"
	"go.jacobcolvin.com/dotfiles/tools/hook-router/linter"
	"go.jacobcolvin.com/dotfiles/tools/hook-router/logrotate"
	"go.jacobcolvin.com/dotfiles/tools/hook-router/mcprules"
	"go.jacobcolvin.com/dotfiles/tools/hook-router/msglint"
	"go.jacobcolvin.com/dotfiles/tools/hook-router/postimpl"
	"go.jacobcolvin.com/dotfiles/tools/hook-router/searchrewrite"
	"go.jacobcolvin.com/dotfiles/tools/hook-router/sleepguard"
	"go.jacobcolvin.com/dotfiles/tools/hook-router/state"
	"go.jacobcolvin.com/dotfiles/tools/hook-router/writeguard"
)

// config holds runtime settings resolved from the environment and
// from flag-parsed wrapper inputs. [mainErr] wires it from
// [configFromEnv] and [configFlags.parse].
//
// Invariant: once [mainErr] finishes wiring, postImpl, commandRules,
// and formatterRules are non-nil (possibly empty), so handlers can
// call cfg.postImpl.HasLabel(...) / cfg.postImpl.BuildAskReason(...),
// cfg.commandRules.Check(...), and cfg.formatterRules.Empty() /
// cfg.formatterRules.Match(...) without nil-guards. Handler tests
// must construct all three as well (see testCatalog in plan_test.go,
// [cmdrules.New], and [formatter.New]).
//
// linterRules shares the compactor's nil-safe contract below: mainErr
// always wires it to a non-nil (possibly empty) value, but a bare
// config{} test literal may leave it nil, since [linter.Engine.Empty]
// and [linter.Engine.Match] guard a nil receiver. Its findings are the
// one PostToolUse:Write/Edit/MultiEdit result Claude reads, delivered
// as a [blockError].
//
// compactor shares the same nil-safe contract: mainErr always wires it
// to a non-nil (possibly disabled) value, but a bare config{} test
// literal that does not exercise compaction may leave it nil, since
// [compact.Compactor.Empty] and [compact.Compactor.Streams] guard a nil receiver.
// Handlers gate on cfg.compactor.Empty() (nil-safe) before calling any
// other method.
//
// outputArchive shares that nil-safe contract too: mainErr always wires
// it to a non-nil (possibly disabled) value, but a bare config{} test
// literal may leave it nil, since [archive.Archive.Empty],
// [archive.Archive.Dir], and [archive.Archive.Annotate] guard a nil
// receiver. The compaction handler gates on cfg.outputArchive.Empty()
// (nil-safe) before calling Annotate, and the SessionStart sweep reads
// cfg.outputArchive.Dir() (nil-safe) for its root.
//
// [configFlags.parse] gives commandRules the resolver of [remoteURL].
// Engines that a test builds with [cmdrules.New] have no resolver
// unless the test passes one.
//
// mcpRules shares the compactor's nil-safe contract: mainErr always
// wires it to a non-nil (possibly empty) value, but a bare config{}
// test literal may leave it nil, since [mcprules.Ruleset.Match] and
// [mcprules.Ruleset.Empty] guard a nil receiver. mainErr builds it with
// [parseMCPRules], which adds the resolver of [currentBranch] and the
// lookup of [recordedPullRequest]. A ruleset that a test builds another
// way resolves no current branch and finds no recorded pull request.
//
// commitSkills lists the wrap-up skill names (without leading slash)
// whose UserPromptSubmit invocation clears plan-guard state. A nil or
// empty slice disables the failsafe.
//
// autoAllow, when true, makes [handleBash] emit a PreToolUse "allow"
// decision on the fall-through paths (after the deny/ask checks),
// suppressing Claude Code's static Bash analyzer prompt for shell
// expansions. Only safe when a sandbox is enforcing the actual
// containment. [configFlags.parse] keeps it false when the
// DOTFILES_CLAUDE_UNSANDBOXED environment variable is not empty,
// because the claude wrapper of home/claude.nix then turns the sandbox
// off.
//
// unsandboxed is true when DOTFILES_CLAUDE_UNSANDBOXED is not empty.
// The hook inherits the variable from the Claude Code process, and a
// sandboxed command cannot change that environment. Each command of
// such a session runs outside the sandbox. So [handleBash] asks before
// every command that its deny checks pass, except a plain call of a
// monitoring command (see [monitoringOnly]).
//
// claudePID is the Claude Code window PID this hook subprocess was
// forked from. It scopes `pending_plans` to one window so two windows
// do not collide. Empty when PPID <= 1 (no Claude parent, e.g. ad-hoc
// invocation or PID-1 container); in that case the pending-plans
// handoff is silently disabled, matching the kubeconfigPath
// empty-guard.
//
// skipPlanReview, when true, makes [handleExitPlanModePre] skip the
// first-call deny that forces the plan-reviewer agent before exiting
// plan mode. All plan-guard bookkeeping (plan path, baseline SHA,
// in_plan_mode, the pending-plan handoff) still happens, so the Stop
// gate is unaffected.
//
// sleepGuard configures the [handleBash] foreground-sleep deny (see the
// sleepguard package). Its zero value is a disabled guard, so a bare
// config{} test literal is a no-op.
//
// rmGuard, when true, makes [handleBash] deny an rm or rmdir whose
// target Claude Code would stop on a permission prompt (see the
// rmguard package). When false the handler skips the check, so a
// bare config{} test literal is a no-op.
//
// pkillGuard, when true, makes [handleBash] deny a `pkill -f` whose
// pattern matches the shell that runs the command (see the pkillguard
// package). When false the handler skips the check, so a bare config{}
// test literal is a no-op.
//
// messageLint configures the [handleBash] commit-message and
// pull-request lint and the [handleMCP] tool-argument lint (see the
// msglint package). Its zero value is a disabled linter, so a bare
// config{} test literal is a no-op.
//
// openStore opens the SQLite store on demand for the message-lint
// waiver for a Recommended finding, on PreToolUse:Bash and
// PreToolUse:MCP. [eventNeedsStore] keeps the store closed for both
// so the hot path skips the open, and this opener is how
// [lintMessages] reaches it anyway. nil disables the waiver, which
// fails open. mainErr hands the same opener to [parseMCPRules] for the
// lookup of [recordedPullRequest]. [handleBashFailure] opens the store
// through it as well, and nil turns that recording off.
//
// openEvents opens the event database for the row of one decision (see
// [writeToolDecision]), of one finished tool call (see
// [handleToolCall]), or of the run (see [recordRun]). nil turns the
// recording off, so a bare config{} test literal does not create a
// database.
//
// onDecision gets the ID of the row that [writeToolDecision] wrote, so
// that the row of the run can name the decision. nil discards the ID.
//
// agentScope limits [run] to payloads from the main conversation or to
// payloads from a subagent (see [agentScope]). Its zero value handles
// every payload, so a bare config{} test literal is unaffected.
//
// writeGuardDirs, when non-nil, turns on the [handleFileWritePre] guard
// and returns the directories its sandbox write policy resolves against
// for a session in cwd. mainErr sets it to [writeguard.DirsFromEnv]
// under --write-guard. nil disables the guard, so a bare config{} test
// literal is a no-op.
//
// promptGuard, when true, denies each call of an unattended agent that
// needs a permission prompt, because no one answers the prompt (see
// the promptguard package). [writeAsk] turns each ask of a PreToolUse
// handler into that deny. [handlePermissionRequest] answers the
// prompts that Claude Code raises itself and lets a hook answer. When
// false, an unattended agent's call prompts like any other, so a bare
// config{} test literal is a no-op.
type config struct {
	openStore      func(context.Context) (*state.Store, error)
	openEvents     func(context.Context) (*events.DB, error)
	onDecision     func(id int64)
	postImpl       *postimpl.Catalog
	commandRules   *cmdrules.Engine
	formatterRules *formatter.Engine
	linterRules    *linter.Engine
	mcpRules       *mcprules.Ruleset
	compactor      *compact.Compactor
	outputArchive  *archive.Archive
	writeGuardDirs func(cwd string) (writeguard.Dirs, error)
	kubeconfigPath string
	claudePID      string
	agentScope     agentScope
	messageLint    msglint.Config
	commitSkills   []string
	searchRewrite  searchrewrite.Config
	sleepGuard     sleepguard.Config
	autoAllow      bool
	unsandboxed    bool
	rmGuard        bool
	pkillGuard     bool
	skipPlanReview bool
	promptGuard    bool
}

// unsandboxedEnv names the environment variable that marks a Claude
// Code session that runs its commands without the sandbox.
const unsandboxedEnv = "DOTFILES_CLAUDE_UNSANDBOXED"

func configFromEnv() config {
	var cfg config

	if ppid := os.Getppid(); ppid > 1 {
		cfg.claudePID = strconv.Itoa(ppid)
	}

	// The launcher wrapper sets $KUBECONFIG to a colon-list
	// (local.yaml:sidecar), so a stat on it always fails. Selection
	// is resolved from the local file's current-context plus the
	// presence of usable creds; see [kubectx.Selected]. A non-empty
	// return signals "a context is selected" to the bash handler;
	// "" denies kubectl with the actionable select-first message.
	cfg.kubeconfigPath = kubectx.Selected()

	cfg.unsandboxed = os.Getenv(unsandboxedEnv) != ""

	return cfg
}

// eventPostToolUse is the --event value of a PostToolUse hook.
const eventPostToolUse = "PostToolUse"

// eventPostToolUseFailure is the --event value of a PostToolUseFailure
// hook.
const eventPostToolUseFailure = "PostToolUseFailure"

// Tool names that [run] routes on.
const (
	// toolAskUserQuestion is the tool name of the AskUserQuestion tool.
	toolAskUserQuestion = "AskUserQuestion"

	// toolBash is the tool name of the Bash tool.
	toolBash = "Bash"

	// toolExitPlanMode is the tool name of the ExitPlanMode tool.
	toolExitPlanMode = "ExitPlanMode"
)

// errUnknownAgentScope reports an --agent-scope value that names no
// [agentScope].
var errUnknownAgentScope = errors.New("unknown agent scope")

// agentScope selects the payloads [run] handles by their caller. Claude
// Code sets agent_id on every payload a subagent's tool call fires, and
// leaves it empty on the main conversation's payloads.
//
// The scope lets one event carry two hook entries that each handle
// one caller. Claude Code delivers an asyncRewake hook's exit-2 stderr
// to the main conversation, even when a subagent made the tool call.
// home/claude.nix therefore keeps the asyncRewake Write/Edit/MultiEdit
// entry for [scopeMain] and adds a synchronous one for
// [scopeSubagent], whose exit-2 stderr reaches the subagent that made
// the call.
type agentScope string

const (
	// scopeAll handles every payload. It is the zero value.
	scopeAll agentScope = ""

	// scopeMain handles payloads without an agent_id.
	scopeMain agentScope = "main"

	// scopeSubagent handles payloads with an agent_id.
	scopeSubagent agentScope = "subagent"
)

// parseAgentScope returns the [agentScope] that s names. An empty s
// returns [scopeAll].
func parseAgentScope(s string) (agentScope, error) {
	switch scope := agentScope(s); scope {
	case scopeAll, scopeMain, scopeSubagent:
		return scope, nil
	default:
		return "", fmt.Errorf("%w: %q", errUnknownAgentScope, s)
	}
}

// accepts reports whether the scope handles a payload whose agent_id
// is agentID.
func (s agentScope) accepts(agentID string) bool {
	switch s {
	case scopeMain:
		return agentID == ""
	case scopeSubagent:
		return agentID != ""
	default:
		return true
	}
}

func main() {
	start := time.Now()

	logFile := flag.String("log-file", "", "path to JSON log file (append)")
	logMaxBytes := flag.Int64(
		"log-max-bytes",
		logrotate.DefaultMaxBytes,
		"size in bytes at which the --log-file moves to <path>.1 and a new log starts (0 never rotates)",
	)
	logBackups := flag.Int(
		"log-backups",
		logrotate.DefaultBackups,
		"number of rotated --log-file files to keep, with <path>.1 the most recent (0 keeps none)",
	)
	event := flag.String(
		"event",
		"",
		"hook event (PreToolUse, PostToolUse, PostToolUseFailure, PermissionRequest, Stop, StopFailure, Interrupt, SessionStart, SessionEnd, UserPromptSubmit, SubagentStart, TeammateIdle, PreCompact)",
	)
	tool := flag.String(
		"tool",
		"",
		"tool name (Bash, ExitPlanMode, EnterPlanMode, AskUserQuestion, or a routing sentinel: MCP, FileWrite, CreatePullRequest, JobLogs, or ToolCall)",
	)
	dbPath := flag.String("db", "", "path to SQLite state database")
	eventsPath := flag.String(
		"events-db",
		"",
		"path to the SQLite database that gets a row for each deny, ask, and allow decision, for each finished tool call, and for each run of hook-router (\"\" turns the recording off)",
	)
	startUS := flag.Int64(
		"start-us",
		0,
		"time in microseconds since the Unix epoch from which the --events-db row of this run counts its wall time, such as the start of a wrapper script (0 counts from the start of hook-router)",
	)
	postImplSkills := flag.String("post-impl-skills", "", "JSON array of {label, description} entries")
	commitSkills := flag.String(
		"commit-skills",
		"",
		"JSON array of skill names whose invocation clears plan-guard state",
	)
	commandRules := flag.String(
		"command-rules",
		"",
		"JSON array of command deny/ask rules ({command, args, except, exceptBare, onlyRemoteURL, exceptLocalPath, exceptLocalRemote, action, reason})",
	)
	mcpRules := flag.String(
		"mcp-rules",
		"",
		"JSON object of MCP tool allow/ask/deny pattern lists and conditional allow rules ({allow, ask, deny, conditional}); patterns are exact names, bare server names, or trailing-* globs, and each conditional rule ({tool, conditions}) allows a call of one tool whose arguments meet every condition ({field, test, pattern, repoField})",
	)
	formatterRules := flag.String(
		"formatter-rules",
		"",
		"JSON array of file-formatter routing rules ({pathGlob, command, timeout})",
	)
	linterRules := flag.String(
		"linter-rules",
		"",
		"JSON array of file-linter routing rules ({pathGlob, command, timeout}); findings block PostToolUse:Write/Edit/MultiEdit through exit code 2",
	)
	compactionConfig := flag.String(
		"compaction-config",
		"",
		"JSON object configuring the output compaction of PostToolUse:Bash and PostToolUse:JobLogs ({enable, stripAnsi, minRunLength, minBytes, streams})",
	)
	compactionOutputDir := flag.String(
		"compaction-output-dir",
		"",
		"directory to archive the uncompacted content of a compacted Bash stream or job log to (\"\" disables archiving)",
	)
	searchRewriteConfig := flag.String(
		"search-rewrite-config",
		"",
		"JSON object configuring PreToolUse:Bash search rewriting ({grep, find, findExcludes})",
	)
	sleepGuardConfig := flag.String(
		"sleep-guard-config",
		"",
		"JSON object configuring the PreToolUse:Bash foreground-sleep guard ({enable, maxSeconds})",
	)
	messageLintConfig := flag.String(
		"message-lint-config",
		"",
		"JSON object configuring the PreToolUse:Bash commit-message and pull-request lint ({command, timeout}); the message arrives on the command's stdin",
	)
	autoAllow := flag.Bool(
		"auto-allow",
		false,
		"emit PreToolUse \"allow\" on fall-through (use only when a sandbox is enforcing containment; ignored when $DOTFILES_CLAUDE_UNSANDBOXED is not empty)",
	)
	skipPlanReview := flag.Bool(
		"skip-plan-review",
		false,
		"skip the first-call ExitPlanMode deny that forces plan-reviewer (plan-guard bookkeeping still runs)",
	)
	rmGuard := flag.Bool(
		"rm-guard",
		false,
		"deny a PreToolUse:Bash rm or rmdir whose target Claude Code would stop on a permission prompt (variable-leading or statically unresolvable)",
	)
	pkillGuard := flag.Bool(
		"pkill-guard",
		false,
		"deny a PreToolUse:Bash pkill -f whose pattern matches the command line of the shell that runs the command (use only where pkill does not leave out its ancestors, such as the pkill of procps)",
	)
	agentScope := flag.String(
		"agent-scope",
		"",
		"handle only payloads from the main conversation (\"main\", no agent_id) or only payloads from a subagent (\"subagent\", agent_id set); \"\" handles every payload",
	)
	writeGuard := flag.Bool(
		"write-guard",
		false,
		"ask before a Write, Edit, MultiEdit, or NotebookEdit call in plan or bypassPermissions mode writes a path the sandbox denies to commands (use only where Claude Code's sandbox is on)",
	)
	promptGuard := flag.Bool(
		"prompt-guard",
		false,
		"deny each call of an unattended agent that needs a permission prompt, on PreToolUse and on PermissionRequest, because no one answers the prompt",
	)
	checkFlags := flag.Bool(
		"check-flags",
		false,
		"parse the flags that configure the handlers, exit with an error when one of them does not parse, and handle no event",
	)

	flag.Parse()

	if *startUS > 0 {
		start = time.UnixMicro(*startUS)
	}

	err := mainErr(
		*logFile,
		*event,
		*tool,
		*dbPath,
		*eventsPath,
		configFlags{
			postImplSkills:      *postImplSkills,
			commitSkills:        *commitSkills,
			commandRules:        *commandRules,
			mcpRules:            *mcpRules,
			formatterRules:      *formatterRules,
			linterRules:         *linterRules,
			compactionConfig:    *compactionConfig,
			compactionOutputDir: *compactionOutputDir,
			searchRewriteConfig: *searchRewriteConfig,
			sleepGuardConfig:    *sleepGuardConfig,
			messageLintConfig:   *messageLintConfig,
			agentScope:          *agentScope,
			autoAllow:           *autoAllow,
			skipPlanReview:      *skipPlanReview,
			rmGuard:             *rmGuard,
			pkillGuard:          *pkillGuard,
			writeGuard:          *writeGuard,
			promptGuard:         *promptGuard,
		},
		*checkFlags,
		*logMaxBytes,
		*logBackups,
		start,
	)
	if err == nil {
		return
	}

	// The reason prints bare, without the "hook-router: " prefix the
	// exit-1 path uses, because Claude Code hands the blocking event
	// this stderr text verbatim as the feedback the agent reads.
	var blocked *blockError

	if errors.As(err, &blocked) {
		fmt.Fprintln(os.Stderr, blocked.Reason)
		os.Exit(2)
	}

	fmt.Fprintf(os.Stderr, "hook-router: %v\n", err)
	os.Exit(1)
}

// mainErr handles one hook event. It parses the flags that configure
// the handlers, reads the payload of the event from stdin, and hands
// both to [run]. It then records what the run used since start in the
// event database (see [recordRun]).
//
// With checkFlags, it parses those flags and returns the error of the
// first one that does not parse. It then opens neither the log file
// nor a database, and it reads no payload. The check therefore runs in
// the build of the wrapper in home/claude.nix, where none of them
// exists.
func mainErr(
	logFile, event, tool, dbPath, eventsPath string,
	flags configFlags,
	checkFlags bool,
	logMaxBytes int64,
	logBackups int,
	start time.Time,
) error {
	if checkFlags {
		_, err := flags.parse(config{}, nil, slog.New(slog.DiscardHandler))

		return err
	}

	logger, closeLog, err := openLogger(logFile, logMaxBytes, logBackups)
	if err != nil {
		return err
	}
	defer closeLog()

	// PreToolUse:Bash, PreToolUse:MCP, and PostToolUseFailure run with
	// the store closed. The pull request lookup of the MCP rules, the
	// message-lint waiver, and [handleBashFailure] open it through this
	// opener.
	var openStore func(context.Context) (*state.Store, error)

	if dbPath != "" {
		openStore = func(ctx context.Context) (*state.Store, error) {
			return state.Open(ctx, dbPath)
		}
	}

	base := configFromEnv()

	var input []byte

	if eventsPath != "" {
		base.openEvents = func(ctx context.Context) (*events.DB, error) {
			return events.Open(ctx, eventsPath)
		}

		var decisionID *int64

		base.onDecision = func(id int64) { decisionID = &id }

		// The deferred call also records a run that returns an error.
		// The defer of the store runs before it, so the row covers the
		// close of the store.
		defer func() {
			recordRun(base.openEvents, routerRun{
				start:      start,
				event:      event,
				route:      tool,
				input:      input,
				decisionID: decisionID,
			}, logger)
		}()
	}

	cfg, err := flags.parse(base, openStore, logger)
	if err != nil {
		return err
	}

	// Read stdin once so [eventNeedsStore] can peek at the payload's
	// tool_name. The matcher-less ToolCall entry fires hook-router on
	// every tool call (Read/Bash/Grep/...), so opening the store
	// unconditionally would add ~5-15ms per call to handlers that do
	// not read it.
	input, err = io.ReadAll(os.Stdin)
	if err != nil {
		return fmt.Errorf("reading stdin: %w", err)
	}

	// 45s > 30s busy_timeout leaves headroom for JSON encode + git calls
	// even when a single DB call burns the full busy_timeout budget.
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()

	var store *state.Store

	if dbPath != "" && eventNeedsStore(event, tool, input) {
		store, err = state.Open(ctx, dbPath)
		if err != nil {
			return fmt.Errorf("opening store: %w", err)
		}

		defer closeStore(ctx, store, logger)

		pruneStale(ctx, store, logger)
	}

	return run(ctx, bytes.NewReader(input), os.Stdout, event, tool, store, cfg, logger)
}

// closeStore closes store and logs the error of the close, which no
// caller can act on.
func closeStore(ctx context.Context, store *state.Store, logger *slog.Logger) {
	err := store.Close()
	if err != nil {
		logger.WarnContext(ctx, "closing store", slog.Any("error", err))
	}
}

// pruneStale runs [*state.Store.MaybePruneStale] and logs its result.
func pruneStale(ctx context.Context, store *state.Store, logger *slog.Logger) {
	ran, err := store.MaybePruneStale(ctx)

	switch {
	case !ran:
	case err != nil:
		logger.DebugContext(ctx, "prune stale sessions failed", slog.Any("error", err))
	default:
		logger.DebugContext(ctx, "pruned stale sessions")
	}
}

// configFlags holds the values of the flags that configure the
// handlers, as the command line gives them. [configFlags.parse] turns
// them into a [config].
type configFlags struct {
	postImplSkills      string
	commitSkills        string
	commandRules        string
	mcpRules            string
	formatterRules      string
	linterRules         string
	compactionConfig    string
	compactionOutputDir string
	searchRewriteConfig string
	sleepGuardConfig    string
	messageLintConfig   string
	agentScope          string
	autoAllow           bool
	skipPlanReview      bool
	rmGuard             bool
	pkillGuard          bool
	writeGuard          bool
	promptGuard         bool
}

// parse returns base with every field that a flag configures set. Its
// error names the first flag whose value does not parse. [mainErr]
// calls parse for each hook event and for --check-flags, so the check
// rejects the same values that fail an event.
//
// openStore opens the state database for the handlers that run with
// the store closed (see the openStore field of [config]). A nil
// openStore leaves those handlers without a store. logger receives a
// record for each engine that the flags leave empty or disabled.
func (f configFlags) parse(
	base config,
	openStore func(context.Context) (*state.Store, error),
	logger *slog.Logger,
) (config, error) {
	catalog, err := postimpl.Parse(f.postImplSkills)
	if err != nil {
		return config{}, fmt.Errorf("parsing --post-impl-skills: %w", err)
	}

	if catalog.Empty() {
		logger.Warn("post-impl catalog is empty")
	}

	skills, err := parseCommitSkills(f.commitSkills)
	if err != nil {
		return config{}, fmt.Errorf("parsing --commit-skills: %w", err)
	}

	rules, err := cmdrules.Parse(f.commandRules, cmdrules.WithRemoteResolver(remoteURL(logger)))
	if err != nil {
		return config{}, fmt.Errorf("parsing --command-rules: %w", err)
	}

	if rules.Empty() {
		// A host with every rule-contributing bundle disabled is a
		// legitimate config, so log at debug rather than warn (unlike
		// the post-impl catalog above).
		logger.Debug("command rules engine is empty")
	}

	mcp, err := parseMCPRules(f.mcpRules, openStore, logger)
	if err != nil {
		return config{}, err
	}

	if mcp.Empty() {
		// A host with every MCP-contributing bundle disabled is a
		// legitimate config, so log at debug like the command rules.
		logger.Debug("mcp rules ruleset is empty")
	}

	formatters, err := formatter.Parse(f.formatterRules)
	if err != nil {
		return config{}, fmt.Errorf("parsing --formatter-rules: %w", err)
	}

	if formatters.Empty() {
		logger.Debug("formatter rules engine is empty")
	}

	linters, err := linter.Parse(f.linterRules)
	if err != nil {
		return config{}, fmt.Errorf("parsing --linter-rules: %w", err)
	}

	if linters.Empty() {
		logger.Debug("linter rules engine is empty")
	}

	compactor, err := compact.Parse(f.compactionConfig)
	if err != nil {
		return config{}, fmt.Errorf("parsing --compaction-config: %w", err)
	}

	if compactor.Empty() {
		logger.Debug("output compaction is disabled")
	}

	searchRewrite, err := searchrewrite.Parse(f.searchRewriteConfig)
	if err != nil {
		return config{}, fmt.Errorf("parsing --search-rewrite-config: %w", err)
	}

	if !searchRewrite.Grep && !searchRewrite.Find {
		logger.Debug("search rewriting is disabled")
	}

	sleepGuard, err := sleepguard.Parse(f.sleepGuardConfig)
	if err != nil {
		return config{}, fmt.Errorf("parsing --sleep-guard-config: %w", err)
	}

	if !sleepGuard.Enable {
		logger.Debug("foreground sleep guard is disabled")
	}

	messageLint, err := msglint.Parse(f.messageLintConfig)
	if err != nil {
		return config{}, fmt.Errorf("parsing --message-lint-config: %w", err)
	}

	if messageLint.Empty() {
		logger.Debug("message lint is disabled")
	}

	scope, err := parseAgentScope(f.agentScope)
	if err != nil {
		return config{}, fmt.Errorf("parsing --agent-scope: %w", err)
	}

	cfg := base
	cfg.agentScope = scope
	cfg.postImpl = catalog
	cfg.commitSkills = skills
	cfg.commandRules = rules
	cfg.mcpRules = mcp
	cfg.formatterRules = formatters
	cfg.linterRules = linters
	cfg.compactor = compactor
	cfg.outputArchive = archive.New(f.compactionOutputDir)
	cfg.searchRewrite = searchRewrite
	cfg.sleepGuard = sleepGuard
	cfg.messageLint = messageLint
	cfg.autoAllow = f.autoAllow && !cfg.unsandboxed
	cfg.rmGuard = f.rmGuard
	cfg.pkillGuard = f.pkillGuard

	if f.writeGuard {
		cfg.writeGuardDirs = func(cwd string) (writeguard.Dirs, error) {
			return writeguard.DirsFromEnv(os.Getenv, cwd)
		}
	}

	cfg.openStore = openStore
	cfg.skipPlanReview = f.skipPlanReview
	cfg.promptGuard = f.promptGuard

	return cfg, nil
}

// eventNeedsStore reports whether the dispatch for (event, tool) will
// reach a handler that requires the SQLite [*state.Store]. PostToolUse with
// an empty tool peeks at the stdin payload's tool_name to resolve the
// matcher-less fallback. Returns false for events whose only handler
// is a no-op default (e.g. PreToolUse:Bash, PostToolUse:Read) so
// [mainErr] can skip the SQLite open on the hot path. PreToolUse:MCP
// is one of them. A rule that reads the pull request record opens the
// store itself, through the opener that [parseMCPRules] takes.
// PostToolUse:ToolCall writes only to the event database, so it does not
// need the store either. PostToolUseFailure does not need it, because
// [handleBashFailure] opens the store itself. A store that does not open
// then leaves the row of [handleToolCall] in place.
func eventNeedsStore(event, tool string, input []byte) bool {
	switch event {
	case "Stop", "StopFailure", "Interrupt", "SessionStart", "UserPromptSubmit",
		"SubagentStart", "TeammateIdle", "PreCompact":
		return true
	case "PreToolUse":
		return tool == toolExitPlanMode || tool == "EnterPlanMode"
	case eventPostToolUse:
		toolName := tool
		if toolName == "" {
			parsed, err := hook.ParseInput(input)
			if err == nil {
				toolName = parsed.ToolName
			}
		}

		if toolName == "CreatePullRequest" {
			return true
		}

		return toolName == toolAskUserQuestion || toolName == toolExitPlanMode
	}

	return false
}

func run(
	ctx context.Context,
	stdin io.Reader,
	stdout io.Writer,
	event, tool string,
	store *state.Store,
	cfg config,
	logger *slog.Logger,
) error {
	input, err := io.ReadAll(stdin)
	if err != nil {
		return fmt.Errorf("reading stdin: %w", err)
	}

	logger.InfoContext(ctx, "dispatch",
		slog.String("event", event),
		slog.String("tool", tool),
		slog.Int("ppid", os.Getppid()),
	)

	// An unparsable payload falls through, so the handler logs it the
	// way it does without a scope.
	if cfg.agentScope != scopeAll {
		parsed, err := hook.ParseInput(input)
		if err == nil && !cfg.agentScope.accepts(parsed.AgentID) {
			logger.DebugContext(ctx, "payload outside agent scope",
				slog.String("scope", string(cfg.agentScope)),
				slog.String("agent_id", parsed.AgentID),
			)

			return nil
		}
	}

	switch event {
	case "PreToolUse":
		switch tool {
		case toolBash:
			return handleBashCtx(ctx, input, stdout, cfg, logger)
		case "MCP":
			// Routing sentinel from the mcp__.* hook matcher; the
			// real tool name comes from the stdin payload, since
			// Claude Code injects no tool-name env var.
			return handleMCP(ctx, input, stdout, cfg, logger)
		case "FileWrite":
			// Routing sentinel from the Write/Edit/MultiEdit/NotebookEdit
			// hook matcher. The handler reads the real tool name and
			// path from the payload.
			return handleFileWritePre(ctx, input, stdout, cfg, logger)
		case toolExitPlanMode:
			if store == nil {
				return nil
			}

			return handleExitPlanModePre(ctx, input, stdout, store, cfg, ".", logger)

		case "EnterPlanMode":
			if store == nil {
				return nil
			}

			return handleEnterPlanMode(ctx, input, store, cfg.claudePID, logger)

		default:
			return nil
		}

	case eventPostToolUse:
		// The PostToolUse hook entries of home/claude.nix pass no
		// --tool for the tools of Claude Code, and hook-router routes
		// by tool internally. Claude Code does not inject a
		// $CLAUDE_TOOL_NAME env var, so the tool name comes from the
		// stdin payload. The --tool flag overrides that name for
		// ad-hoc invocations, and it carries the CreatePullRequest,
		// JobLogs, and ToolCall routing sentinels.
		toolName := tool
		if toolName == "" {
			parsed, err := hook.ParseInput(input)
			if err == nil {
				toolName = parsed.ToolName
			}
		}

		switch toolName {
		case toolAskUserQuestion:
			if store == nil {
				return nil
			}

			return handlePostAskUserQuestion(ctx, input, store, cfg, logger)

		case toolExitPlanMode:
			if store == nil {
				return nil
			}

			return handlePostExitPlanMode(ctx, input, store, cfg.claudePID, logger)

		case toolBash:
			// Both handlers run, but only handlePostBashCompact writes
			// to stdout, so there is at most one updatedToolOutput
			// decision.
			err := handlePostBashEdits(ctx, input, cfg, logger)
			if err != nil {
				return err
			}

			return handlePostBashCompact(input, stdout, cfg, logger)

		case "Write", "Edit", "MultiEdit":
			return handlePostFileWrite(ctx, input, cfg, logger)

		case "CreatePullRequest":
			// Routing sentinel from the hook matcher that names the
			// create_pull_request tool of the GitHub MCP server. It
			// arrives through --tool alone, because no payload carries
			// it as a tool name.
			if store == nil {
				return nil
			}

			return handlePostCreatePullRequest(ctx, input, store, logger)

		case "JobLogs":
			// Routing sentinel from the hook matcher that names the
			// get_job_logs tool of the GitHub MCP server.
			return handlePostJobLogs(input, stdout, cfg, logger)

		case "ToolCall":
			// Routing sentinel from the matcher-less hook entry that
			// records each call. The entry is async, so Claude Code
			// ignores its output. A call of a tool with a handler in
			// this switch therefore starts a second process for that
			// handler.
			return handleToolCall(ctx, input, events.ResultSuccess, cfg, logger)

		default:
			return nil
		}

	case eventPostToolUseFailure:
		err := handleToolCall(ctx, input, events.ResultFailure, cfg, logger)
		if err != nil {
			return err
		}

		return handleBashFailure(ctx, input, cfg, logger)

	case "PermissionRequest":
		return handlePermissionRequest(ctx, input, stdout, cfg, logger)

	case "Stop":
		if store == nil {
			return nil
		}

		return handleStop(ctx, input, stdout, store, cfg, logger)

	case "StopFailure", "Interrupt":
		if store == nil {
			return nil
		}

		return handleTurnEnd(ctx, input, store, cfg.claudePID, event, logger)

	case "SessionStart":
		kubectx.SweepOrphans(kubectx.SweepParent(), logger)
		archive.Sweep(cfg.outputArchive.Dir(), archive.DefaultTTL, logger)

		if store == nil {
			return nil
		}

		return handleSessionStart(ctx, input, store, cfg.claudePID, logger)

	case "SessionEnd":
		err := kubectx.RemoveSessionDir(logger)
		if err != nil {
			return fmt.Errorf("removing session kubectx dir: %w", err)
		}

		return nil

	case "UserPromptSubmit":
		if store == nil {
			return nil
		}

		return handleUserPromptSubmit(ctx, input, store, cfg, logger)

	case "SubagentStart":
		if store == nil {
			return nil
		}

		return handleSubagentStart(ctx, input, store, logger)

	case "TeammateIdle":
		if store == nil {
			return nil
		}

		return handleTeammateIdle(ctx, input, store, cfg, logger)

	case "PreCompact":
		if store == nil {
			return nil
		}

		return handlePreCompact(ctx, input, store, logger)

	case "":
		// Backward compat: no --event flag, treat as Bash PreToolUse.
		return handleBashCtx(ctx, input, stdout, cfg, logger)

	default:
		// An unrecognized event must not reach a handler. Falling
		// through to handleBash would run the command-rule engine over
		// a payload that carries no command, so a newly wired event
		// whose handler is missing would be judged by Bash rules.
		logger.DebugContext(ctx, "unhandled event", slog.String("event", event))

		return nil
	}
}

// blockError signals that a handler blocked its event through exit code
// 2 rather than a stdout decision document. [main] prints Reason to
// stderr verbatim, which is the feedback the agent reads, and exits 2.
//
// Two events use it. TeammateIdle has no hookSpecificOutput decision
// schema, and its JSON alternative, {"continue": false}, stops the
// teammate outright instead of sending it back to work.
// PostToolUse:Write/Edit/MultiEdit sends linter findings this way too.
// Its main-conversation entry in home/claude.nix runs with asyncRewake,
// which wakes Claude only on exit code 2. Its subagent entry runs
// synchronously, and Claude Code shows the subagent a PostToolUse
// hook's exit-2 stderr.
type blockError struct {
	Reason string
}

func (e *blockError) Error() string {
	return e.Reason
}

// writeDecision encodes a hook decision document to w via
// [hook.Encode]. The single wrap site keeps handler call sites as
// plain tail calls while still attributing encode failures.
func writeDecision(w io.Writer, v any) error {
	err := hook.Encode(w, v)
	if err != nil {
		return fmt.Errorf("writing hook decision: %w", err)
	}

	return nil
}

// openLogger creates a JSON [*slog.Logger] that appends to the named
// file. It returns a discard logger and a no-op closer when path is
// empty.
//
// Before it opens the file, openLogger rotates a file that has reached
// maxBytes and keeps backups rotated files (see the logrotate
// package). The process that rotates the file then writes a record to
// the new file that reports the rotation.
//
// A rotation that fails does not fail openLogger. Claude Code runs the
// tool call when a hook exits 1, so an error here switches off every
// check the router makes. The logger appends to the file that remained
// in place instead, and records the cause there.
func openLogger(path string, maxBytes int64, backups int) (*slog.Logger, func(), error) {
	if path == "" {
		return slog.New(slog.DiscardHandler), func() {}, nil
	}

	err := os.MkdirAll(filepath.Dir(path), 0o755)
	if err != nil {
		return nil, nil, fmt.Errorf("creating log directory: %w", err)
	}

	rotated, rotateErr := logrotate.New(path,
		logrotate.WithMaxBytes(maxBytes),
		logrotate.WithBackups(backups),
	).Rotate()

	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o644)
	if err != nil {
		return nil, nil, fmt.Errorf("opening %s: %w", path, err)
	}

	logger := slog.New(slog.NewJSONHandler(f, nil))

	switch {
	case rotateErr != nil:
		logger.Warn("rotating log file", slog.Any("error", rotateErr))
	case rotated:
		logger.Info("rotated log file")
	}

	return logger, func() {
		err := f.Close()
		if err != nil {
			fmt.Fprintf(os.Stderr, "closing log file: %v\n", err)
		}
	}, nil
}
