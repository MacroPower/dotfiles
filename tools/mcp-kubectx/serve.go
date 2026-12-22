package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"go.jacobcolvin.com/dotfiles/tools/mcp-kubectx/execplugin"
	"go.jacobcolvin.com/dotfiles/tools/mcp-kubectx/kubeconfig"
	"go.jacobcolvin.com/dotfiles/tools/mcp-kubectx/statedir"
	"go.jacobcolvin.com/dotfiles/tools/mcp-kubectx/statefile"
)

// Sentinel errors for serve-side context selection.
var (
	ErrMissingContext  = errors.New("context name is required")
	ErrContextNotFound = errors.New("context not found")
	ErrParseHostResult = errors.New("parse host select result")
)

// handler holds configuration parsed from command-line flags and
// the per-process state owned by serve. It is constructed only on
// the serve code path; the host * subcommands never touch it.
//
// currentSA is loaded by the UDS handler goroutine in
// [*handler.handleSocketConn] and stored by [*handler.selectCtx]
// after a successful host select. It carries the descriptor needed
// to mint a token via [runHostToken]. Atomic rather than
// mutex-guarded so the socket goroutine never contends with
// selectCtx's existing critical sections.
//
// socketPath / socketListener / socketWG track the per-`serve` UDS
// lifecycle. socketListener is held only between [main.runServe]
// and the cleanup ordering in [*handler.sessionDir]; socketWG is
// drained by [*handler.socketShutdown]. socketSlots caps the number
// of slot paths [socket.Acquire] probes at startup; each slot maps
// to one literal entry in Claude Code's sandbox allowUnixSockets
// allowlist.
//
// instanceID is the per-`serve` random identifier tagged on every
// provisioned SA and binding via [serviceaccount.InstanceIDLabel].
// hostID is the persistent per-user-per-host identifier. `host
// select` derives its [identity.Digest], and the digest is the value
// of [serviceaccount.HostIDLabel]. [main.runServe] sets both before
// [socket.Acquire] runs, so the per-slot sidecar and the resource
// labels remain aligned. sweepWG tracks the
// background `host sweep` goroutine launched at startup so shutdown
// can wait for it to return.
type handler struct {
	socketListener net.Listener
	envLookup      func(string) string
	runHost        runHostFunc
	currentSA      atomic.Pointer[currentSA]
	outputPath     string
	socketPath     string
	lastOutputPath string
	instanceID     string
	hostID         string
	cleanupFuncs   []func(context.Context)
	socketWG       sync.WaitGroup
	sweepWG        sync.WaitGroup
	pid            int
	socketSlots    int
	mu             sync.Mutex
}

// registerCleanup appends a function to run during session teardown.
// Each call to the service-account tool registers its own cleanup.
func (h *handler) registerCleanup(fn func(context.Context)) {
	h.mu.Lock()
	defer h.mu.Unlock()

	h.cleanupFuncs = append(h.cleanupFuncs, fn)
}

// restoreCleanups swaps the live cleanup list back to a previously
// snapshotted slice. Used by the failure paths in [handler.selectCtx]
// to preserve the prior SA's release closure when a new provision
// fails midway, so it still runs at shutdown.
func (h *handler) restoreCleanups(prev []func(context.Context)) {
	h.mu.Lock()

	h.cleanupFuncs = prev
	h.mu.Unlock()
}

// sidecarSymlinkPath returns the per-Claude-session symlink path
// the Claude Code hook-router consults to find the active external
// kubeconfig.
//
// Preferred lookup: $CLAUDE_KUBECTX_SIDECAR. The Claude Code
// launcher wrapper sets it to "$CLAUDE_KUBECTX_DIR/kubeconfig" --
// the second entry in the merged $KUBECONFIG colon-list. Reading
// the explicit var short-circuits the containment check below,
// which cannot inspect a colon-separated $KUBECONFIG: a list never
// equals a single contained path.
//
// Fallback lookup: $KUBECONFIG, when it is a single path sitting
// inside $CLAUDE_KUBECTX_DIR. Serves an out-of-wrapper serve that
// sets a single-path $KUBECONFIG. The $CLAUDE_KUBECTX_DIR
// containment check guards against a stray $KUBECONFIG pointing at
// the user's real kubeconfig: without it, publishSidecar would
// overwrite that file with a symlink. The trailing path separator
// on the prefix rejects sibling-directory confusion (e.g.
// CLAUDE_KUBECTX_DIR=/run/claude-kubectx.1 with
// $KUBECONFIG=/run/claude-kubectx.12/kubeconfig).
//
// Fallback: <TMPDIR>/claude-kubectx/<PPID>/kubeconfig. Serves dev /
// ad-hoc serve invocations that set no wrapper env. Returns "" when
// neither path applies (PPID <= 1 and no wrapper env). hook-router
// falls back to its "no kubeconfig" denial when the symlink does
// not exist.
func sidecarSymlinkPath() string {
	if p := os.Getenv("CLAUDE_KUBECTX_SIDECAR"); p != "" {
		return p
	}

	if p := os.Getenv("KUBECONFIG"); p != "" && insideClaudeKubectxDir(p) {
		return p
	}

	ppid := os.Getppid()
	if ppid <= 1 {
		return ""
	}

	return filepath.Join(
		os.TempDir(), "claude-kubectx",
		strconv.Itoa(ppid), "kubeconfig",
	)
}

// sessionDir returns a cleanup closure for the per-`serve` session.
// Construction is infallible. The caller must call the returned
// closure once on shutdown.
//
// Shutdown ordering:
//  1. [*handler.socketShutdown] closes the UDS listener and waits
//     for in-flight connection handlers via h.socketWG. Required
//     so no handler is mid-`runHost` when later steps unlink files.
//     The listener close unlinks the per-slot sidecar at
//     [socket.SidecarPath] and then the socket inode at
//     h.socketPath, as [socket.Listen] describes.
//  2. Unlink the scoped kubeconfig at h.lastOutputPath. serve
//     wrote the file on its own machine, by default in
//     [statedir.RunDir], so the removal does not need a host-side
//     shell-out.
//  3. Unlink the hook-router sidecar symlink. It lives in a
//     directory of the machine that runs this serve, which never
//     crosses the Lima boundary.
//  4. Drain the background sweep goroutine via h.sweepWG with a
//     30-second timeout. The timeout keeps a hung `host sweep`
//     subprocess from blocking shutdown. The 30-second timeout
//     inside runResourceCleanup bounds only the release calls of
//     step 5.
//  5. Drain registered K8s resource cleanups with a 30-second
//     [context.Background] timeout.
//
// The listener close unlinks the sidecar while the listener still
// holds the slot, and its unlink of the socket inode then frees the
// slot. Step 1 then waits for the handlers. So a new serve might
// bind the slot and write its own sidecar during a token mint. The
// closure never unlinks the socket inode or the sidecar after the
// listener close frees the slot. An unlink after step 1 removes the
// files of that new serve.
//
// The unlinks run before both drains because they are local and
// take microseconds, and neither drain reads the files. Claude Code
// sends SIGKILL about 500 ms after the SIGINT that starts this
// closure, and a `host release` that talks to the cluster can take
// longer. A SIGKILL during step 4 or step 5 then leaves only the
// unreleased SAs behind. The orphan sweep of a later serve with
// the same host-id deletes them.
func (h *handler) sessionDir() func() {
	// runResourceCleanup intentionally derives from context.Background.
	// A SIGINT or a SIGTERM cancels the signal-rooted ctx of serve,
	// before this closure runs or while it runs. A release that took
	// that ctx then aborts its in-flight Delete* calls and re-leaks
	// the SA.
	runResourceCleanup := func() { //nolint:contextcheck // see comment above
		h.mu.Lock()

		fns := h.cleanupFuncs
		h.mu.Unlock()

		if len(fns) == 0 {
			return
		}

		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()

		for _, fn := range fns {
			fn(ctx)
		}
	}

	return func() {
		h.socketShutdown()

		h.mu.Lock()

		outPath := h.lastOutputPath
		h.mu.Unlock()

		bestEffortRemove("kubeconfig", outPath)
		// Sidecar is symlink-only: parent dir is intentionally
		// left in place because a peer serve under the same
		// Claude PPID might still depend on it. hook-router
		// removes the wrapper's $CLAUDE_KUBECTX_DIR at
		// SessionEnd. The fallback dir of [sidecarSymlinkPath]
		// lies in the TMPDIR of the machine that runs this
		// serve. No hook removes that dir, so it remains until
		// that machine cleans its TMPDIR.
		bestEffortRemove("sidecar symlink", sidecarSymlinkPath())

		h.drainSweep()

		runResourceCleanup()
	}
}

// sweepDrainTimeout caps how long [*handler.drainSweep] will wait
// for the background sweep goroutine at shutdown. Package-level
// so tests can shorten it; production code never mutates it.
//
//nolint:grouper // tunable timeout, kept separate from the sentinel-error var block
var sweepDrainTimeout = 30 * time.Second

// drainSweep waits for the background `host sweep` goroutine to
// finish with a bounded timeout. Without the timeout a hung sweep
// subprocess would block process exit indefinitely. Logs a warn
// on timeout so operators can spot a stuck sweep.
func (h *handler) drainSweep() {
	doneCh := make(chan struct{})

	go func() {
		defer close(doneCh)

		h.sweepWG.Wait()
	}()

	select {
	case <-doneCh:
	case <-time.After(sweepDrainTimeout):
		slog.Warn("sweep drain timed out at shutdown")
	}
}

// bestEffortRemove unlinks path, logging a warn on real errors and
// silently swallowing IsNotExist. Empty path is a no-op so callers
// can pass conditionally-set paths without an outer guard.
func bestEffortRemove(what, path string) {
	if path == "" {
		return
	}

	err := os.Remove(path)
	if err == nil || os.IsNotExist(err) {
		return
	}

	slog.Warn("cleanup",
		slog.String("kind", what),
		slog.String("path", path),
		slog.Any("error", err),
	)
}

// ListInput is the MCP input schema for the list tool.
type ListInput struct{}

// list relays the external contexts from `host list` (read from the
// admin kubeconfig) merged with the in-sandbox contexts defined in
// the local sources, tagged `(local)`. The local set is the union of
// local.yaml and, on the guest image, the guest's ~/.kube/config (see
// [localView]); a name defined in both is listed once. The single
// `(current)` marker is derived from local.yaml's current-context --
// the merged-view source of truth -- not from the admin kubeconfig's
// own current-context, which is meaningless in the merged view that
// `host list` cannot see.
func (h *handler) list(
	ctx context.Context,
	_ *mcp.CallToolRequest,
	_ ListInput,
) (*mcp.CallToolResult, any, error) {
	stdout, err := h.runHost(ctx, "list", nil)
	if err != nil {
		return toolError(err), nil, nil
	}

	current, localNames := localView()

	return toolResult(mergeListOutput(string(stdout), localNames, current)), nil, nil
}

// SelectInput is the MCP input schema for the select tool.
type SelectInput struct {
	Context string `json:"context" jsonschema:"Context name to select"`
}

// selectCtx shells out to `host select`, writes the scoped
// kubeconfig of the resulting ServiceAccount with
// [writeScopedKubeconfig], and registers a release closure for the
// ServiceAccount. Drain ordering:
//   - Snapshot the previous cleanup list, and clear the live one.
//   - Run host select unlocked.
//   - On failure, [handler.restoreCleanups] swaps prev back, so it
//     still runs at shutdown.
//   - When the write of the kubeconfig fails, release the new
//     ServiceAccount and swap prev back.
//   - On success, append a new release closure and drain prev with
//     a 30-second [context.Background] timeout.
//
// The mutex is held only across snapshot/swap and registration,
// never across the network call.
func (h *handler) selectCtx(
	ctx context.Context,
	_ *mcp.CallToolRequest,
	input SelectInput,
) (*mcp.CallToolResult, any, error) {
	if input.Context == "" {
		return toolError(ErrMissingContext), nil, nil
	}

	// Route by union membership first: a name defined in local.yaml OR
	// the guest's ~/.kube/config takes the local path -- no host
	// shell-out, no SA. Its cluster/user/creds resolve from whichever
	// of those two merge entries defines it (local.yaml first-file-wins
	// on a collision). Only a name absent from both falls through to
	// the external SA-mint path below. The union check is load-bearing:
	// a guest cluster's apiserver is unreachable from the macOS host,
	// so minting an SA against it would fail -- it must route local.
	if _, isLocal := localContextNames()[input.Context]; isLocal {
		// The drain inside selectLocalCtx derives from
		// context.Background by design, breaking the request-ctx
		// chain on purpose; see the selectLocalCtx doc.
		return h.selectLocalCtx(input.Context) //nolint:contextcheck // see comment
	}

	h.mu.Lock()

	prev := h.cleanupFuncs
	h.cleanupFuncs = nil
	h.mu.Unlock()

	prevSA := h.currentSA.Load()

	// rollback restores the snapshot taken above. Called by every
	// failure path between here and the success commit so kubectl
	// on the prior context keeps minting tokens for the prior SA.
	rollback := func() {
		h.restoreCleanups(prev)
		h.currentSA.Store(prevSA)
	}

	args := h.selectArgs(input.Context)

	stdout, err := h.runHost(ctx, "select", args)
	if err != nil {
		rollback()

		return toolError(err), nil, nil
	}

	var result HostSelectResult

	err = json.Unmarshal(stdout, &result)
	if err != nil {
		rollback()

		return toolError(fmt.Errorf("%w: %w", ErrParseHostResult, err)), nil, nil
	}

	releaseFn := h.releaseClosure(result)

	outPath := h.kubeconfigPath()

	err = writeScopedKubeconfig(outPath, result, h.socketPath)
	if err != nil {
		// No kubeconfig names the new ServiceAccount, so nothing
		// can use it. The release derives from context.Background,
		// as [drainCleanups] describes.
		drainCleanups([]func(context.Context){releaseFn}) //nolint:contextcheck // see comment
		rollback()

		return toolError(err), nil, nil
	}

	h.registerCleanup(releaseFn)

	h.mu.Lock()

	h.lastOutputPath = outPath
	h.mu.Unlock()

	// Storing the new descriptor before draining the prior cleanups
	// is deliberate: kubectl on the new context can mint tokens for
	// the new SA while the prior SA's Delete* calls are still in
	// flight, hiding rotation latency from the user. The atomic
	// pointer guarantees the socket goroutine sees a coherent
	// old-or-new SA, never garbage.
	h.currentSA.Store(&currentSA{
		Context:   result.Context,
		SAName:    result.SAName,
		Namespace: result.Namespace,
	})

	// The symlink and the shutdown cleanup point at the same file.
	h.publishSidecar(outPath)

	// The external creds live in the sidecar (second merged entry),
	// but current-context resolves first-file-wins from the local
	// file, so the selection only takes effect once written there.
	// Non-fatal: the SA already exists; a kubectl-side
	// `use-context` is the fallback.
	cerr := setLocalCurrentContext(result.Context)
	if cerr != nil {
		slog.WarnContext(ctx, "set local current-context",
			slog.String("context", result.Context),
			slog.Any("error", cerr),
		)
	}

	drainCleanups(prev) //nolint:contextcheck // intentionally derives from context.Background; see drainCleanups doc

	return toolResult(fmt.Sprintf(
		"Created ServiceAccount for context %q bound to %s.\nKubeconfig written to %s",
		result.Context, result.Binding, outPath,
	)), nil, nil
}

// drainCleanups runs the snapshotted prior cleanup closures (the SA
// release callbacks registered by an earlier select) with a bounded
// timeout, then returns. The timeout context derives from
// [context.Background], not the request ctx: the MCP SDK cancels the
// request ctx as soon as the tool call returns, which would abort
// the in-flight Delete* calls and re-leak the prior SA. A nil or
// empty slice is a no-op.
func drainCleanups(prev []func(context.Context)) {
	if len(prev) == 0 {
		return
	}

	drainCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	for _, fn := range prev {
		fn(drainCtx) //nolint:contextcheck // see doc comment
	}
}

// selectLocalCtx activates an in-sandbox context from the local
// sources: it sets current-context in local.yaml and idles the UDS
// token path. No `host select` shell-out and no ServiceAccount -- the
// context carries its own inline cluster-admin creds, which kubectl
// reads directly from whichever merge entry defines it: local.yaml
// for an in-sandbox tool's cluster, or the guest's ~/.kube/config
// (the middle merge entry) for a guest-local cluster. Only
// current-context is written, and only to local.yaml.
//
// Ordering is pinned so a partial failure never tears state:
//   - snapshot the prior cleanups but do NOT clear them yet;
//   - write current-context; on write error bail without touching
//     currentSA or the live cleanup list, so the prior selection
//     (its SA and release closure) remains intact;
//   - only on success clear currentSA (store nil) so the socket
//     goroutine stops minting tokens, register no new closure, and
//     drain the prior closures to release any prior external SA.
func (h *handler) selectLocalCtx(name string) (*mcp.CallToolResult, any, error) {
	h.mu.Lock()

	prev := h.cleanupFuncs
	h.mu.Unlock()

	err := setLocalCurrentContext(name)
	if err != nil {
		// Prior selection untouched: currentSA and cleanupFuncs are
		// exactly as they were, so the previous context keeps working.
		return toolError(err), nil, nil
	}

	h.mu.Lock()

	h.cleanupFuncs = nil
	h.mu.Unlock()

	// Local creds are inline; the UDS token path must remain idle so a
	// stray exec-plugin call does not mint against a stale SA.
	h.currentSA.Store(nil)

	drainCleanups(prev)

	return toolResult(fmt.Sprintf(
		"Selected local context %q (cluster-admin, in-sandbox creds). "+
			"No ServiceAccount minted; this context shadows any external context of the same name.",
		name,
	)), nil, nil
}

// selectArgs builds the argv passed to `host select`. The argv
// names the context and the owner of the ServiceAccount, which is
// h.hostID and h.instanceID. `host select` takes everything else,
// such as the role and the apiserver allowlist, from the host
// config. The SAs and bindings that `host select` creates carry
// h.instanceID as [serviceaccount.InstanceIDLabel] and the
// [identity.Digest] of h.hostID as [serviceaccount.HostIDLabel].
func (h *handler) selectArgs(contextName string) []string {
	return []string{
		contextName,
		"--sa-instance-id", h.instanceID,
		"--sa-host-id", h.hostID,
	}
}

// ownerArgs returns the flags that name the owner of a
// ServiceAccount to `host token` and `host release`.
func (h *handler) ownerArgs() []string {
	return []string{"--host-id", h.hostID, "--instance-id", h.instanceID}
}

// kubeconfigPath returns the path of the scoped kubeconfig of this
// serve: the --output path when set, and otherwise
// [statedir.KubeconfigPath] for the pid and the env of serve. serve
// resolves the path on its own machine.
func (h *handler) kubeconfigPath() string {
	if h.outputPath != "" {
		return h.outputPath
	}

	return statedir.KubeconfigPath(h.pid, h.isGuest())
}

// writeScopedKubeconfig writes the scoped kubeconfig of result to
// path with [statefile.WriteSecure]. The kubeconfig holds the
// cluster entry of result and one context of that cluster. Its user
// is the ServiceAccount of result, and its user.exec block runs
// `mcp-kubectx exec-plugin` against the socket at socketPath. The
// file carries no token.
func writeScopedKubeconfig(path string, result HostSelectResult, socketPath string) error {
	out := kubeconfig.Config{
		APIVersion:     "v1",
		Kind:           "Config",
		CurrentContext: result.Context,
		Clusters:       []kubeconfig.NamedCluster{result.Cluster},
		Contexts: []kubeconfig.NamedContext{{
			Name: result.Context,
			Context: kubeconfig.Context{
				Cluster:   result.Cluster.Name,
				User:      result.SAName,
				Namespace: result.Namespace,
			},
		}},
		Users: []kubeconfig.NamedUser{{
			Name: result.SAName,
			User: map[string]any{"exec": execplugin.New(socketPath)},
		}},
	}

	data, err := out.Marshal()
	if err != nil {
		return err //nolint:wrapcheck // Marshal already wraps kubeconfig.ErrWrite
	}

	err = statefile.WriteSecure(path, data)
	if err != nil {
		return fmt.Errorf("%w: %w", kubeconfig.ErrWrite, err)
	}

	return nil
}

// publishSidecar refreshes the per-Claude-session symlink at
// [sidecarSymlinkPath] to point at target, the scoped kubeconfig
// that [writeScopedKubeconfig] wrote. The Claude Code hook-router
// resolves kubectl invocations through this symlink. Failure is
// non-fatal: hook-router falls back to its "no kubeconfig" denial,
// which is the same behavior callers see today before this fix.
func (h *handler) publishSidecar(target string) {
	sidecar := sidecarSymlinkPath()
	if sidecar == "" {
		return
	}

	err := statefile.SymlinkAtomic(sidecar, target)
	if err != nil {
		slog.Warn("write hook-router sidecar symlink",
			slog.String("path", sidecar),
			slog.Any("error", err),
		)

		return
	}

	slog.Info("published hook-router sidecar",
		slog.String("path", sidecar),
		slog.String("target", target),
	)
}

// releaseClosure builds the cleanup callback that shells out to
// `host release` for an SA created by a successful `host select`.
// Release is best-effort, so no failure leaves the callback. `host
// release` logs a failed delete as a warning and exits 0, and
// [runHostCommand] adds that warning to the log of serve. The
// callback logs the error of a `host release` that does not start
// or that exits non-zero.
func (h *handler) releaseClosure(result HostSelectResult) func(context.Context) {
	return func(ctx context.Context) {
		args := []string{
			"--context", result.Context,
			"--sa", result.SAName,
			"--namespace", result.Namespace,
		}
		args = append(args, h.ownerArgs()...)

		_, err := h.runHost(ctx, "release", args)
		if err != nil {
			slog.WarnContext(ctx, "host release",
				slog.String("sa", result.SAName),
				slog.String("namespace", result.Namespace),
				slog.Any("error", err),
			)
		}
	}
}

func toolResult(msg string) *mcp.CallToolResult {
	return &mcp.CallToolResult{
		Content: []mcp.Content{&mcp.TextContent{Text: msg}},
	}
}

func toolError(err error) *mcp.CallToolResult {
	return &mcp.CallToolResult{
		Content: []mcp.Content{&mcp.TextContent{Text: err.Error()}},
		IsError: true,
	}
}
