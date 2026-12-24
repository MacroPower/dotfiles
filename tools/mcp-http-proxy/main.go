package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"mime"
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
	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	version        = "0.1.0"
	connectTimeout = 30 * time.Second

	// serverName is the name of the proxy in its flag set and in the
	// implementation info that it reports to MCP clients.
	serverName = "mcp-http-proxy"

	// methodInitialize is the MCP method that starts a session on a protocol
	// version before 2026-07-28.
	methodInitialize = "initialize"

	// methodCallTool is the MCP method that calls a tool.
	methodCallTool = "tools/call"

	// jsonMediaType is the media type of a body that holds one JSON value.
	jsonMediaType = "application/json"
)

var (
	errBadHeader   = errors.New("header must be K=V")
	errParamsType  = errors.New("request params have an unexpected type")
	errSessionType = errors.New("request session has an unexpected type")
	errNotCall     = errors.New("request does not hold a JSON-RPC call")

	// sessionMetaKeys are the _meta keys that an SDK client session adds to each
	// request after it negotiates protocol 2026-07-28 or later (SEP-2575). They
	// describe the local client's session, not the proxy's upstream session.
	sessionMetaKeys = []string{
		mcp.MetaKeyProtocolVersion,
		mcp.MetaKeyClientInfo,
		mcp.MetaKeyClientCapabilities,
	}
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
	err := mainErr()
	if err != nil {
		fmt.Fprintf(os.Stderr, "%v\n", err)
		os.Exit(1)
	}
}

// mainErr runs the command that [os.Args] names until it ends or a signal
// stops it.
func mainErr() error {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()

	if len(os.Args) > 1 && os.Args[1] == "login" {
		return login(ctx, os.Args[2:], loginOptions{stderr: os.Stderr})
	}

	return run(ctx, os.Args[1:], runOptions{stdio: &mcp.StdioTransport{}})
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
	fs := flag.NewFlagSet(serverName, flag.ContinueOnError)
	url := fs.String("url", "", "upstream Streamable HTTP MCP endpoint")
	listen := fs.String("listen", "",
		"serve downstream clients over Streamable HTTP on this address, such as 127.0.0.1:8090, in place of stdio")
	idleTimeout := fs.Duration("idle-timeout", defaultIdleTimeout,
		"with --listen, close a downstream session that has no open request for this long (0 keeps idle sessions open)")
	logFile := fs.String("log-file", "", "path to JSON log file (append)")

	var headers, allowTools, denyTools multiFlag

	fs.Var(&headers, "header", "HTTP header K=V (repeatable; values are expanded with os.ExpandEnv)")
	fs.Var(
		&allowTools,
		"allow-tool",
		"upstream tool name to forward (repeatable; if any are set, only matching tools pass tools/list)",
	)
	fs.Var(
		&denyTools,
		"deny-tool",
		"upstream tool name to drop from tools/list (repeatable; takes precedence over --allow-tool)",
	)

	var of oauthFlags

	of.register(fs)

	err := fs.Parse(args)
	if err != nil {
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

	defer closeSession(logger, "upstream", cs)

	err = srv.Run(ctx, opts.stdio)
	if err != nil {
		return fmt.Errorf("running stdio server: %w", err)
	}

	return nil
}

// upstream opens sessions with the upstream endpoint. Each downstream
// session gets an upstream session of its own. So an elicitation that the
// upstream sends during a call reaches the downstream session that made the
// call.
type upstream struct {
	// httpClient sends every request to the upstream. Its Transport must not
	// be nil.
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
		&mcp.Implementation{Name: serverName, Version: version},
		&mcp.ClientOptions{
			Capabilities:       &mcp.ClientCapabilities{},
			ElicitationHandler: elicitationRelay(&localServer),
			MultiRoundTrip:     &mcp.MultiRoundTripOptions{Disabled: true},
		},
	)

	client.AddSendingMiddleware(authFailureMiddleware)

	httpClient := *u.httpClient
	httpClient.Transport = &authFailureTransport{
		base: &jsonBodyTransport{base: u.httpClient.Transport},
	}

	transport := &mcp.StreamableClientTransport{
		Endpoint:     u.url,
		HTTPClient:   &httpClient,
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

// parseHeaders parses "K=V" items, applying [os.ExpandEnv] to each value.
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

	return t.base.RoundTrip(req) //nolint:wrapcheck // A RoundTripper returns the error of its base as is.
}

// jsonBodyTransport wraps an [http.RoundTripper] and gives each
// application/json response a [*jsonBody].
type jsonBodyTransport struct {
	base http.RoundTripper
}

// RoundTrip implements [http.RoundTripper].
func (t *jsonBodyTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := t.base.RoundTrip(req)
	if err != nil {
		return nil, err //nolint:wrapcheck // A RoundTripper returns the error of its base as is.
	}

	mediaType, _, err := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if err != nil || mediaType != jsonMediaType {
		return resp, nil //nolint:nilerr // The SDK handles a response without a valid media type.
	}

	resp.Body = &jsonBody{base: resp.Body, req: req}

	return resp, nil
}

// jsonBody is the body of an application/json response to req. When the
// upstream body of a response to a call ends early, jsonBody holds a JSON-RPC
// error response to that call instead.
//
// The SDK's transport closes the upstream session when it cannot read the
// body of a JSON response. The request carries the context of the call, so a
// cancel of the call ends that read. Without this type, the cancel then
// breaks every later call of the session. An error response fails only the
// call.
//
// The first Read reads the whole upstream body. The round trip does not read
// it, because the SDK closes some bodies unread, such as the body of the
// response to a notification. An upstream can hold such a body open.
type jsonBody struct {
	base io.ReadCloser
	req  *http.Request
	// data holds the bytes that Read returns. It is nil before the first
	// Read.
	data io.Reader
}

// Read implements [io.Reader].
func (b *jsonBody) Read(p []byte) (int, error) {
	if b.data == nil {
		data, err := io.ReadAll(b.base)
		if err != nil {
			data, err = callErrorResponse(b.req, fmt.Errorf("reading the JSON response: %w", err))
		}

		if err != nil {
			return 0, err
		}

		b.data = bytes.NewReader(data)
	}

	return b.data.Read(p) //nolint:wrapcheck // A reader returns io.EOF as is.
}

// Close implements [io.Closer].
func (b *jsonBody) Close() error {
	return b.base.Close() //nolint:wrapcheck // The body returns the error of its base as is.
}

// callErrorResponse returns a JSON-RPC response that fails the call in the
// body of req with cause. When req does not hold a call, it returns an error
// that wraps cause.
func callErrorResponse(req *http.Request, cause error) ([]byte, error) {
	call, err := requestCall(req)
	if err != nil {
		return nil, errors.Join(cause, err)
	}

	data, err := jsonrpc.EncodeMessage(&jsonrpc.Response{
		ID:    call.ID,
		Error: &jsonrpc.Error{Code: jsonrpc.CodeInternalError, Message: cause.Error()},
	})
	if err != nil {
		return nil, errors.Join(cause, err)
	}

	return data, nil
}

// requestCall returns the JSON-RPC call in the body of req. It reads a copy
// of the body, so it also works after the transport sent req. It returns
// [errNotCall] when the body holds a notification or a response, or when req
// has no copy of its body.
func requestCall(req *http.Request) (*jsonrpc.Request, error) {
	if req.GetBody == nil {
		return nil, errNotCall
	}

	body, err := req.GetBody()
	if err != nil {
		return nil, fmt.Errorf("copying the request body: %w", err)
	}

	data, err := io.ReadAll(body)

	err = errors.Join(err, body.Close())
	if err != nil {
		return nil, fmt.Errorf("reading the request body: %w", err)
	}

	msg, err := jsonrpc.DecodeMessage(data)
	if err != nil {
		return nil, fmt.Errorf("decoding the request body: %w", err)
	}

	call, ok := msg.(*jsonrpc.Request)
	if !ok || !call.IsCall() {
		return nil, errNotCall
	}

	return call, nil
}

// newProxyServer builds an [*mcp.Server] whose handlers forward incoming MCP
// calls to cs. Upstream capabilities are copied onto the local server so the
// downstream client sees the same feature set. When sessionID is set, the
// server gives that ID to its downstream session.
func newProxyServer(
	cs *mcp.ClientSession,
	init *mcp.InitializeResult,
	logger *slog.Logger,
	filter *toolFilter,
	sessionID string,
) *mcp.Server {
	opts := &mcp.ServerOptions{}
	if sessionID != "" {
		opts.GetSessionID = func() string { return sessionID }
	}

	if init != nil {
		opts.Capabilities = init.Capabilities
	}

	if opts.Capabilities != nil && opts.Capabilities.Completions != nil {
		opts.CompletionHandler = func(ctx context.Context, req *mcp.CompleteRequest) (*mcp.CompleteResult, error) {
			start := time.Now()
			res, err := cs.Complete(ctx, withoutSessionMeta(req.Params))
			logForward(ctx, logger, "completion/complete", start, err)

			return res, err //nolint:wrapcheck // See [forwardCall].
		}
	}

	if opts.Capabilities != nil && opts.Capabilities.Resources != nil && opts.Capabilities.Resources.Subscribe {
		opts.SubscribeHandler = func(ctx context.Context, req *mcp.SubscribeRequest) error {
			start := time.Now()
			err := cs.Subscribe(ctx, withoutSessionMeta(req.Params))
			logForward(ctx, logger, "resources/subscribe", start, err)

			return err //nolint:wrapcheck // See [forwardCall].
		}
		opts.UnsubscribeHandler = func(ctx context.Context, req *mcp.UnsubscribeRequest) error {
			start := time.Now()
			err := cs.Unsubscribe(ctx, withoutSessionMeta(req.Params))
			logForward(ctx, logger, "resources/unsubscribe", start, err)

			return err //nolint:wrapcheck // See [forwardCall].
		}
	}

	srv := mcp.NewServer(
		&mcp.Implementation{Name: serverName, Version: version},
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

// active reports whether the filter would remove any tool. When false, the
// filter keeps every tool of a tools/list response.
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
func filterTools(ctx context.Context, tools []*mcp.Tool, f *toolFilter, logger *slog.Logger) []*mcp.Tool {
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
		logger.InfoContext(ctx, "filtered tools",
			slog.Int("dropped_count", len(dropped)),
			slog.Any("dropped", dropped),
		)
	}

	return kept
}

// forwardingMiddleware replaces the server's default receiving handler for
// the MCP methods we proxy. Other methods (ping, initialize, notifications)
// fall through to next so the SDK's default handling runs. An initialize
// request first passes through [capInitializeVersion]. Each forwarded
// request drops the per-request session keys from its _meta (see
// [withoutSessionMeta]) and keeps every other _meta key.
func forwardingMiddleware(cs *mcp.ClientSession, logger *slog.Logger, filter *toolFilter) mcp.Middleware {
	listTools := func(ctx context.Context, p *mcp.ListToolsParams) (*mcp.ListToolsResult, error) {
		list, err := cs.ListTools(ctx, p)
		if err != nil || !filter.active() {
			return list, err //nolint:wrapcheck // See [forwardCall].
		}

		// Filter each page independently; pagination via NextCursor
		// is preserved, so later pages are filtered as they arrive.
		list.Tools = filterTools(ctx, list.Tools, filter, logger)

		return list, nil
	}

	return func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			switch method {
			case "tools/list":
				res, err := forwardCall(ctx, logger, method, req, listTools)
				if list, ok := res.(*mcp.ListToolsResult); ok && err == nil && !acceptsAnyOutput(req) {
					return withObjectOutputSchemas(list), nil
				}

				return res, err

			case methodCallTool:
				start := time.Now()
				res, err := callTool(ctx, cs, req)
				logForward(ctx, logger, method, start, err)

				return res, err

			case "resources/list":
				return forwardCall(ctx, logger, method, req, cs.ListResources)

			case "resources/read":
				return forwardCall(ctx, logger, method, req, cs.ReadResource)

			case "resources/templates/list":
				return forwardCall(ctx, logger, method, req, cs.ListResourceTemplates)

			case "prompts/list":
				return forwardCall(ctx, logger, method, req, cs.ListPrompts)

			case "prompts/get":
				return forwardCall(ctx, logger, method, req, cs.GetPrompt)

			case methodInitialize:
				capInitializeVersion(req)

				return next(ctx, method, req)

			default:
				return next(ctx, method, req)
			}
		}
	}
}

// forwardCall sends the params of req, without the session keys of their
// _meta, to the upstream through call, and logs the call. It returns an
// error when req does not carry params of the type that call takes.
//
// forwardCall returns the error of call as is, so that a JSON-RPC error
// of the upstream reaches the local client with its code and data.
func forwardCall[T any, P interface {
	*T
	mcp.Params
}, R mcp.Result](
	ctx context.Context,
	logger *slog.Logger,
	method string,
	req mcp.Request,
	call func(context.Context, P) (R, error),
) (mcp.Result, error) {
	start := time.Now()

	p, ok := req.GetParams().(P)
	if !ok {
		err := fmt.Errorf("%w: %s carries %T", errParamsType, method, req.GetParams())
		logForward(ctx, logger, method, start, err)

		return nil, err
	}

	res, err := call(ctx, withoutSessionMeta(p))
	logForward(ctx, logger, method, start, err)

	return res, err
}

// callTool forwards the tools/call request req to the upstream session cs.
// CallToolParamsRaw (incoming) carries Arguments as [json.RawMessage];
// CallToolParams (outbound) takes any. Assigning the RawMessage to any
// preserves the exact wire bytes through re-marshal, since
// [json.RawMessage.MarshalJSON] returns itself. InputResponses and
// RequestState carry the local client's answer to an earlier
// input_required result. The local session in ctx lets a sign-in during
// the call send the authorization URL to the local client. The
// URLElicitationRequired error that carries the URL must reach the local
// client unwrapped, so that it keeps its code and data.
func callTool(ctx context.Context, cs *mcp.ClientSession, req mcp.Request) (mcp.Result, error) {
	raw, ok := req.GetParams().(*mcp.CallToolParamsRaw)
	if !ok {
		return nil, fmt.Errorf("%w: %s carries %T", errParamsType, methodCallTool, req.GetParams())
	}

	ss, ok := req.GetSession().(*mcp.ServerSession)
	if !ok {
		return nil, fmt.Errorf("%w: %T", errSessionType, req.GetSession())
	}

	out, err := callToolRelayed(withDownstream(ctx, ss), cs, ss, &mcp.CallToolParams{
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

	if err != nil || acceptsAnyOutput(req) {
		return out, err
	}

	return withObjectOutput(out)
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
		return nil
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
// and error (if any). Each forward path calls it after the call returns,
// with the time at which the call started.
func logForward(ctx context.Context, logger *slog.Logger, method string, start time.Time, err error) {
	attrs := []slog.Attr{
		slog.String("method", method),
		slog.Int64("duration_ms", time.Since(start).Milliseconds()),
	}
	if err != nil {
		attrs = append(attrs, slog.String("error", err.Error()))
	}

	logger.LogAttrs(ctx, slog.LevelInfo, "forward", attrs...)
}

// openLogger opens a JSON log file, or returns a discarding logger when path
// is empty. The second return value closes the file; callers should defer it.
func openLogger(path string) (*slog.Logger, func(), error) {
	if path == "" {
		return slog.New(slog.DiscardHandler), func() {}, nil
	}

	err := os.MkdirAll(filepath.Dir(path), 0o755)
	if err != nil {
		return nil, nil, fmt.Errorf("creating log dir: %w", err)
	}

	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o644)
	if err != nil {
		return nil, nil, fmt.Errorf("opening %s: %w", path, err)
	}

	closeFile := func() {
		closeErr := f.Close()
		if closeErr != nil {
			fmt.Fprintf(os.Stderr, "mcp-http-proxy: closing log file: %v\n", closeErr)
		}
	}

	return slog.New(slog.NewJSONHandler(f, nil)), closeFile, nil
}
