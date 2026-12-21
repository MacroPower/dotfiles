package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	version        = "0.1.0"
	connectTimeout = 30 * time.Second
)

// multiFlag collects a repeatable string flag (--header, --allow-tool,
// --deny-tool).
type multiFlag []string

func (m *multiFlag) String() string { return strings.Join(*m, ",") }

func (m *multiFlag) Set(v string) error {
	*m = append(*m, v)
	return nil
}

func main() {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	var err error
	if len(os.Args) > 1 && os.Args[1] == "login" {
		err = login(ctx, os.Args[2:], loginOptions{stderr: os.Stderr})
	} else {
		err = run(ctx, os.Args[1:], runOptions{stdio: &mcp.StdioTransport{}})
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "%v\n", err)
		os.Exit(1)
	}
}

// runOptions holds the parts of [run] that tests replace.
type runOptions struct {
	// stdio carries the downstream session when --listen is not set. Tests
	// pass an in-memory transport.
	stdio mcp.Transport
	// onListen, when set, receives the address that --listen bound, so a
	// test that listens on port 0 can learn the port.
	onListen func(net.Addr)
}

// run parses args and runs the proxy until ctx ends. Without --listen, it
// also returns when the stdio transport closes.
func run(ctx context.Context, args []string, opts runOptions) error {
	fs := flag.NewFlagSet("mcp-http-proxy", flag.ContinueOnError)
	url := fs.String("url", "", "upstream Streamable HTTP MCP endpoint")
	listen := fs.String("listen", "",
		"serve downstream clients over Streamable HTTP on this address, such as 127.0.0.1:8090, in place of stdio")
	idleTimeout := fs.Duration("idle-timeout", defaultIdleTimeout,
		"with --listen, close a downstream session that has no open request for this long (0 keeps idle sessions open)")
	logFile := fs.String("log-file", "", "path to JSON log file (append)")

	var headers, allowTools, denyTools multiFlag
	fs.Var(&headers, "header", "HTTP header K=V (repeatable; values are expanded with os.ExpandEnv)")
	fs.Var(&allowTools, "allow-tool", "upstream tool name to forward (repeatable; if any are set, only matching tools pass tools/list)")
	fs.Var(&denyTools, "deny-tool", "upstream tool name to drop from tools/list (repeatable; takes precedence over --allow-tool)")
	var of oauthFlags
	of.register(fs)

	if err := fs.Parse(args); err != nil {
		return fmt.Errorf("parsing flags: %w", err)
	}

	if *url == "" {
		return errors.New("--url is required")
	}

	parsedHeaders, err := parseHeaders(headers)
	if err != nil {
		return fmt.Errorf("parsing headers: %w", err)
	}

	oc, oauthOn, err := of.resolve(fs)
	if err != nil {
		return err
	}
	// headerTransport writes its headers after the SDK sets the bearer
	// token, so an Authorization header replaces the OAuth token.
	if _, ok := parsedHeaders["Authorization"]; ok && oauthOn {
		return errAuthHeader
	}

	logger, closeLog, err := openLogger(*logFile)
	if err != nil {
		return err
	}
	defer closeLog()

	var oauthHandler auth.OAuthHandler
	if oauthOn {
		h, err := newServeHandler(oc, logger)
		if err != nil {
			return err
		}

		oauthHandler = h
	}

	u := &upstream{
		url: *url,
		httpClient: &http.Client{
			Transport: &headerTransport{base: http.DefaultTransport, headers: parsedHeaders},
		},
		oauth:  oauthHandler,
		logger: logger,
		filter: newToolFilter(allowTools, denyTools),
	}

	if *listen != "" {
		ln, err := (&net.ListenConfig{}).Listen(ctx, "tcp", *listen)
		if err != nil {
			return fmt.Errorf("listening: %w", err)
		}
		if opts.onListen != nil {
			opts.onListen(ln.Addr())
		}
		return serveHTTP(ctx, ln, u, *idleTimeout)
	}

	cs, srv, err := u.connect(ctx, "")
	if err != nil {
		return err
	}
	defer func() { _ = cs.Close() }()

	if err := srv.Run(ctx, opts.stdio); err != nil {
		return fmt.Errorf("running stdio server: %w", err)
	}
	return nil
}

// upstream opens sessions with the upstream endpoint. Each downstream
// session gets an upstream session of its own. So an elicitation that the
// upstream sends during a call reaches the downstream session that made the
// call.
type upstream struct {
	httpClient *http.Client
	oauth      auth.OAuthHandler
	logger     *slog.Logger
	filter     *toolFilter
	url        string
}

// connect opens a session with the upstream and returns it with a proxy
// server that forwards to it. The caller connects one downstream session to
// the server, and closes the upstream session when that downstream session
// ends. When sessionID is set, the server gives that ID to the downstream
// session.
func (u *upstream) connect(ctx context.Context, sessionID string) (*mcp.ClientSession, *mcp.Server, error) {
	// The upstream client declares form elicitation, so an upstream such as
	// Google's Gmail server asks for approval instead of refusing the call.
	// Its multi round-trip handling remains off, so that callToolRelayed
	// sees each input_required result and decides who answers it.
	var localServer atomic.Pointer[mcp.Server]
	client := mcp.NewClient(
		&mcp.Implementation{Name: "mcp-http-proxy", Version: version},
		&mcp.ClientOptions{
			Capabilities:       &mcp.ClientCapabilities{},
			ElicitationHandler: elicitationRelay(&localServer),
			MultiRoundTrip:     &mcp.MultiRoundTripOptions{Disabled: true},
		},
	)

	transport := &mcp.StreamableClientTransport{
		Endpoint:     u.url,
		HTTPClient:   u.httpClient,
		OAuthHandler: u.oauth,
	}

	connectCtx, cancelConnect := context.WithTimeout(ctx, connectTimeout)
	cs, err := client.Connect(connectCtx, transport, nil)
	cancelConnect()
	if err != nil {
		return nil, nil, fmt.Errorf("connecting upstream: %w", err)
	}

	srv := newProxyServer(cs, cs.InitializeResult(), u.logger, u.filter, sessionID)
	localServer.Store(srv)
	return cs, srv, nil
}

// parseHeaders parses "K=V" items, applying os.ExpandEnv to each value.
func parseHeaders(raw []string) (http.Header, error) {
	h := http.Header{}
	for _, item := range raw {
		k, v, ok := strings.Cut(item, "=")
		if !ok {
			return nil, fmt.Errorf("%w: %q", errBadHeader, item)
		}
		k = strings.TrimSpace(k)
		if k == "" {
			return nil, fmt.Errorf("%w: %q", errBadHeader, item)
		}
		h.Add(k, os.ExpandEnv(v))
	}
	return h, nil
}

var errBadHeader = errors.New("header must be K=V")

// headerTransport wraps an [http.RoundTripper], adding fixed headers to every
// request. Used to thread auth tokens through to the upstream endpoint.
type headerTransport struct {
	base    http.RoundTripper
	headers http.Header
}

func (t *headerTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	// Set (not Add) so user-supplied headers reliably override any baseline
	// values the SDK's transport may have written.
	for k, vs := range t.headers {
		req.Header[k] = append([]string(nil), vs...)
	}
	return t.base.RoundTrip(req)
}

// newProxyServer builds an [*mcp.Server] whose handlers forward incoming MCP
// calls to cs. Upstream capabilities are copied onto the local server so the
// downstream client sees the same feature set. When sessionID is set, the
// server gives that ID to its downstream session.
func newProxyServer(cs *mcp.ClientSession, init *mcp.InitializeResult, logger *slog.Logger, filter *toolFilter, sessionID string) *mcp.Server {
	opts := &mcp.ServerOptions{}
	if sessionID != "" {
		opts.GetSessionID = func() string { return sessionID }
	}
	if init != nil {
		opts.Capabilities = init.Capabilities
	}

	if opts.Capabilities != nil && opts.Capabilities.Completions != nil {
		opts.CompletionHandler = func(ctx context.Context, req *mcp.CompleteRequest) (res *mcp.CompleteResult, err error) {
			defer logForward(logger, "completion/complete", time.Now(), &err)
			return cs.Complete(ctx, withoutSessionMeta(req.Params))
		}
	}

	if opts.Capabilities != nil && opts.Capabilities.Resources != nil && opts.Capabilities.Resources.Subscribe {
		opts.SubscribeHandler = func(ctx context.Context, req *mcp.SubscribeRequest) (err error) {
			defer logForward(logger, "resources/subscribe", time.Now(), &err)
			return cs.Subscribe(ctx, withoutSessionMeta(req.Params))
		}
		opts.UnsubscribeHandler = func(ctx context.Context, req *mcp.UnsubscribeRequest) (err error) {
			defer logForward(logger, "resources/unsubscribe", time.Now(), &err)
			return cs.Unsubscribe(ctx, withoutSessionMeta(req.Params))
		}
	}

	srv := mcp.NewServer(
		&mcp.Implementation{Name: "mcp-http-proxy", Version: version},
		opts,
	)
	srv.AddReceivingMiddleware(forwardingMiddleware(cs, logger, filter))
	return srv
}

// toolFilter decides which upstream tool names survive in a tools/list
// response. A tool passes when it is allowed (the allowlist is empty, or
// contains the name) and not denied; deny takes precedence over allow. The
// proxy drops filtered tool definitions before they reach the client, so
// denied or unused upstream tools never cost context tokens even though the
// upstream still serves them.
type toolFilter struct {
	allow map[string]struct{}
	deny  map[string]struct{}
}

// newToolFilter builds a [*toolFilter] from allow and deny tool-name lists.
func newToolFilter(allow, deny []string) *toolFilter {
	f := &toolFilter{
		allow: make(map[string]struct{}, len(allow)),
		deny:  make(map[string]struct{}, len(deny)),
	}
	for _, name := range allow {
		f.allow[name] = struct{}{}
	}
	for _, name := range deny {
		f.deny[name] = struct{}{}
	}
	return f
}

// active reports whether the filter would remove any tool. When false, a
// tools/list response is forwarded unmodified.
func (f *toolFilter) active() bool {
	return len(f.allow) > 0 || len(f.deny) > 0
}

// permits reports whether a tool with the given name should be forwarded.
func (f *toolFilter) permits(name string) bool {
	if _, denied := f.deny[name]; denied {
		return false
	}
	if len(f.allow) == 0 {
		return true
	}
	_, allowed := f.allow[name]
	return allowed
}

// filterTools returns the tools the filter permits, preserving order. Dropped
// names are logged so the reclaimed tokens are observable in the proxy log.
func filterTools(tools []*mcp.Tool, f *toolFilter, logger *slog.Logger) []*mcp.Tool {
	kept := make([]*mcp.Tool, 0, len(tools))
	var dropped []string
	for _, t := range tools {
		if f.permits(t.Name) {
			kept = append(kept, t)
			continue
		}
		dropped = append(dropped, t.Name)
	}
	if len(dropped) > 0 {
		logger.Info("filtered tools", "dropped_count", len(dropped), "dropped", dropped)
	}
	return kept
}

// forwardingMiddleware replaces the server's default receiving handler for
// the MCP methods we proxy. Unknown methods (ping, initialize, notifications)
// fall through to next so the SDK's default handling runs. Each forwarded
// request drops the per-request session keys from its _meta (see
// [withoutSessionMeta]) and keeps every other _meta key.
func forwardingMiddleware(cs *mcp.ClientSession, logger *slog.Logger, filter *toolFilter) mcp.Middleware {
	return func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (res mcp.Result, err error) {
			switch method {
			case "tools/list":
				defer logForward(logger, method, time.Now(), &err)
				var list *mcp.ListToolsResult
				list, err = cs.ListTools(ctx, withoutSessionMeta(req.GetParams().(*mcp.ListToolsParams)))
				if err != nil || !filter.active() {
					return list, err
				}
				// Filter each page independently; pagination via NextCursor
				// is preserved, so later pages are filtered as they arrive.
				list.Tools = filterTools(list.Tools, filter, logger)
				return list, nil
			case "tools/call":
				defer logForward(logger, method, time.Now(), &err)
				// CallToolParamsRaw (incoming) carries Arguments as json.RawMessage;
				// CallToolParams (outbound) takes any. Assigning the RawMessage to
				// any preserves the exact wire bytes through re-marshal, since
				// json.RawMessage.MarshalJSON returns itself.
				// InputResponses and RequestState carry the local client's
				// answer to an earlier input_required result.
				// The local session in ctx lets a sign-in during the call
				// send the authorization URL to the local client. The
				// URLElicitationRequired error that carries the URL must
				// reach the local client unwrapped, so that it keeps its
				// code and data.
				raw := req.GetParams().(*mcp.CallToolParamsRaw)
				ss := req.GetSession().(*mcp.ServerSession)

				var out *mcp.CallToolResult

				out, err = callToolRelayed(withDownstream(ctx, ss), cs, ss, &mcp.CallToolParams{
					Meta:           sessionMetaRemoved(raw.Meta),
					Name:           raw.Name,
					Arguments:      raw.Arguments,
					InputResponses: raw.InputResponses,
					RequestState:   raw.RequestState,
				})

				var need *signInRequiredError
				if errors.As(err, &need) {
					return nil, need.rpcError()
				}

				return out, err

			case "resources/list":
				defer logForward(logger, method, time.Now(), &err)
				return cs.ListResources(ctx, withoutSessionMeta(req.GetParams().(*mcp.ListResourcesParams)))
			case "resources/read":
				defer logForward(logger, method, time.Now(), &err)
				return cs.ReadResource(ctx, withoutSessionMeta(req.GetParams().(*mcp.ReadResourceParams)))
			case "resources/templates/list":
				defer logForward(logger, method, time.Now(), &err)
				return cs.ListResourceTemplates(ctx, withoutSessionMeta(req.GetParams().(*mcp.ListResourceTemplatesParams)))
			case "prompts/list":
				defer logForward(logger, method, time.Now(), &err)
				return cs.ListPrompts(ctx, withoutSessionMeta(req.GetParams().(*mcp.ListPromptsParams)))
			case "prompts/get":
				defer logForward(logger, method, time.Now(), &err)
				return cs.GetPrompt(ctx, withoutSessionMeta(req.GetParams().(*mcp.GetPromptParams)))
			default:
				return next(ctx, method, req)
			}
		}
	}
}

// sessionMetaKeys are the _meta keys that an SDK client session adds to each
// request after it negotiates protocol 2026-07-28 or later (SEP-2575). They
// describe the local client's session, not the proxy's upstream session.
var sessionMetaKeys = []string{
	mcp.MetaKeyProtocolVersion,
	mcp.MetaKeyClientInfo,
	mcp.MetaKeyClientCapabilities,
}

// withoutSessionMeta returns a copy of p whose _meta does not hold
// [sessionMetaKeys]. The upstream session then adds its own protocol
// version, client info, and capabilities. Forwarding the local client's
// values instead would make a stateful upstream reject every request,
// because a stateful Streamable HTTP server refuses a request whose _meta
// carries a protocol version.
func withoutSessionMeta[T any, P interface {
	*T
	mcp.Params
}](p P) P {
	if p == nil {
		return p
	}
	c := *p
	cp := P(&c)
	cp.SetMeta(sessionMetaRemoved(cp.GetMeta()))
	return cp
}

// sessionMetaRemoved returns a copy of meta without [sessionMetaKeys], or
// nil when no other key remains.
func sessionMetaRemoved(meta map[string]any) map[string]any {
	out := make(map[string]any, len(meta))
	for k, v := range meta {
		if !slices.Contains(sessionMetaKeys, k) {
			out[k] = v
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// logForward emits one JSON line per proxied call with its method, duration,
// and error (if any). Intended for `defer logForward(...)` at the top of each
// forward path.
func logForward(logger *slog.Logger, method string, start time.Time, errp *error) {
	attrs := []any{
		"method", method,
		"duration_ms", time.Since(start).Milliseconds(),
	}
	if errp != nil && *errp != nil {
		attrs = append(attrs, "error", (*errp).Error())
	}
	logger.Info("forward", attrs...)
}

// openLogger opens a JSON log file, or returns a discarding logger when path
// is empty. The second return value closes the file; callers should defer it.
func openLogger(path string) (*slog.Logger, func(), error) {
	if path == "" {
		return slog.New(slog.DiscardHandler), func() {}, nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, nil, fmt.Errorf("creating log dir: %w", err)
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o644)
	if err != nil {
		return nil, nil, fmt.Errorf("opening %s: %w", path, err)
	}
	return slog.New(slog.NewJSONHandler(f, nil)), func() { _ = f.Close() }, nil
}
