package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	// readHeaderTimeout bounds how long a downstream client takes to send
	// the headers of a request.
	readHeaderTimeout = 10 * time.Second
	// shutdownTimeout bounds how long serveHTTP waits for open requests
	// after ctx ends.
	shutdownTimeout = 5 * time.Second
	// defaultIdleTimeout is the default of --idle-timeout.
	defaultIdleTimeout = time.Hour
	// sessionIDHeader carries the ID of a downstream session.
	sessionIDHeader = "Mcp-Session-Id"
)

// proxyServerKey is the context key under which [sessionHandler] passes the
// server for a request to the SDK handler.
type proxyServerKey struct{}

// downstreamSession is one downstream session and the upstream session that
// serves it.
type downstreamSession struct {
	cs *mcp.ClientSession
	// ss is nil until the initialize request that starts the session
	// returns.
	ss *mcp.ServerSession
	// idle closes ss when it fires. It runs only while active is 0, and it
	// is nil until it first runs.
	idle *time.Timer
	// active counts the open requests of the session, including a GET that
	// holds the SSE stream of the session.
	active int
	// ended reports whether ss has closed.
	ended bool
}

// sessionHandler serves downstream MCP sessions over Streamable HTTP. A POST
// without an Mcp-Session-Id header that carries an initialize request
// starts a downstream session. For each such POST, the handler opens an
// upstream session and builds a proxy server for the pair. The SDK handler
// serves every later request of the session, and the handler closes the
// upstream session when the downstream session ends.
type sessionHandler struct {
	upstream *upstream
	sdk      *mcp.StreamableHTTPHandler
	// stub serves each POST without a session ID that does not start a
	// session, such as server/discover. Such a request then does not open
	// an upstream session.
	stub *mcp.Server
	// sessions maps the ID of each open downstream session to its state.
	sessions map[string]*downstreamSession
	wg       sync.WaitGroup
	// idleTimeout is how long a session remains open without an open
	// request. Zero keeps idle sessions open.
	idleTimeout time.Duration
	// mu guards sessions, closed, and the fields of each session.
	mu     sync.Mutex
	closed bool
}

func newSessionHandler(u *upstream, idleTimeout time.Duration) *sessionHandler {
	h := &sessionHandler{
		upstream:    u,
		stub:        mcp.NewServer(&mcp.Implementation{Name: serverName, Version: version}, nil),
		sessions:    make(map[string]*downstreamSession),
		idleTimeout: idleTimeout,
	}
	// The SDK asks for a server on every request, but it connects one only
	// for a POST without a session ID. Only such a POST carries a server in
	// its context. For the other requests, a nil server makes the SDK check
	// the protocol version against its own list.
	//
	// The SDK has its own idle timeout, but that timeout counts only POST
	// requests. A client that holds the SSE stream open and does not send a
	// request for an hour is still alive, so the handler tracks idle sessions itself.
	h.sdk = mcp.NewStreamableHTTPHandler(func(r *http.Request) *mcp.Server {
		srv, ok := r.Context().Value(proxyServerKey{}).(*mcp.Server)
		if !ok {
			return nil
		}

		return srv
	}, nil)

	return h
}

func (h *sessionHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if id := r.Header.Get(sessionIDHeader); id != "" {
		done := h.begin(id)
		defer done()

		h.sdk.ServeHTTP(w, r)

		return
	}

	if r.Method != http.MethodPost {
		h.sdk.ServeHTTP(w, r)

		return
	}

	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, mcp.DefaultMaxRequestBodyBytes))
	if err != nil {
		var mbe *http.MaxBytesError

		if errors.As(err, &mbe) {
			http.Error(w, fmt.Sprintf("request body exceeds %d bytes", mbe.Limit), http.StatusRequestEntityTooLarge)

			return
		}

		http.Error(w, "reading request body: "+err.Error(), http.StatusBadRequest)

		return
	}

	r.Body = io.NopCloser(bytes.NewReader(body))

	if !startsSession(r, body) {
		h.sdk.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), proxyServerKey{}, h.stub)))

		return
	}

	h.open(w, r)
}

// open opens an upstream session and serves the initialize request in r
// with a proxy server that forwards to it.
func (h *sessionHandler) open(w http.ResponseWriter, r *http.Request) {
	// The handler picks the session ID, so that it can count the requests
	// that the client sends before the initialize request returns.
	id := rand.Text()
	cs, srv, err := h.upstream.connect(r.Context(), id)
	if err != nil {
		h.upstream.logger.ErrorContext(r.Context(), "opening session", slog.String("error", err.Error()))
		http.Error(w, err.Error(), http.StatusBadGateway)

		return
	}

	s := &downstreamSession{cs: cs, active: 1}

	h.mu.Lock()

	if h.closed {
		h.mu.Unlock()

		closeSession(h.upstream.logger, "upstream", cs)

		http.Error(w, "proxy is stopping", http.StatusServiceUnavailable)

		return
	}

	h.sessions[id] = s
	h.mu.Unlock()

	h.sdk.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), proxyServerKey{}, srv)))
	h.track(context.WithoutCancel(r.Context()), id, s, srv)
}

// track closes the upstream session of s when the downstream session of srv
// ends. The SDK closes that session at once when the request that started
// it does not initialize it, so srv might not hold any session. track logs
// with ctx, which outlives the request that opened the session.
func (h *sessionHandler) track(ctx context.Context, id string, s *downstreamSession, srv *mcp.Server) {
	var ss *mcp.ServerSession

	for x := range srv.Sessions() {
		ss = x
	}

	h.mu.Lock()

	if ss == nil || h.closed {
		delete(h.sessions, id)
		h.mu.Unlock()

		closeSession(h.upstream.logger, "upstream", s.cs)

		if ss != nil {
			closeSession(h.upstream.logger, "downstream", ss)
		}

		return
	}

	s.ss = ss
	s.active--
	h.arm(id, s)
	h.wg.Add(1)
	h.mu.Unlock()

	h.upstream.logger.InfoContext(ctx, "session opened", slog.String("session_id", id))

	go func() {
		defer h.wg.Done()

		waitErr := ss.Wait()

		closeSession(h.upstream.logger, "upstream", s.cs)

		h.mu.Lock()

		s.ended = true
		if s.idle != nil {
			s.idle.Stop()
		}

		delete(h.sessions, id)
		h.mu.Unlock()

		attrs := []slog.Attr{slog.String("session_id", id)}
		if waitErr != nil {
			attrs = append(attrs, slog.Any("error", waitErr))
		}

		h.upstream.logger.LogAttrs(ctx, slog.LevelInfo, "session closed", attrs...)
	}()
}

// begin marks a request of the session id as open and stops the idle timer
// of the session. The caller calls the returned function when the request
// ends.
func (h *sessionHandler) begin(id string) func() {
	h.mu.Lock()
	defer h.mu.Unlock()

	s := h.sessions[id]
	if s == nil {
		return func() {}
	}

	s.active++
	if s.idle != nil {
		s.idle.Stop()
	}

	return func() {
		h.mu.Lock()
		defer h.mu.Unlock()

		s.active--
		h.arm(id, s)
	}
}

// arm starts the idle timer of s when s has no open request. The caller
// holds h.mu.
func (h *sessionHandler) arm(id string, s *downstreamSession) {
	if h.idleTimeout <= 0 || s.ss == nil || s.ended || s.active > 0 {
		return
	}

	if s.idle != nil {
		s.idle.Reset(h.idleTimeout)

		return
	}

	ss := s.ss
	s.idle = time.AfterFunc(h.idleTimeout, func() {
		h.upstream.logger.Info("closing idle session", slog.String("session_id", id))

		closeSession(h.upstream.logger, "downstream", ss)
	})
}

// close ends every open session and waits until each upstream session
// closes. A session that starts later closes as soon as it opens. close
// closes the upstream session first, so a call that waits on the upstream
// returns, and the downstream session can then finish its graceful close.
func (h *sessionHandler) close() {
	h.mu.Lock()

	h.closed = true
	sessions := maps.Clone(h.sessions)

	pairs := make(map[*mcp.ClientSession]*mcp.ServerSession, len(sessions))
	for _, s := range sessions {
		pairs[s.cs] = s.ss
	}

	h.mu.Unlock()

	for cs, ss := range pairs {
		closeSession(h.upstream.logger, "upstream", cs)

		if ss != nil {
			closeSession(h.upstream.logger, "downstream", ss)
		}
	}

	h.wg.Wait()
}

// closeSession closes the session c and logs the error of the close at
// warn level. side names the session as "upstream" or "downstream".
func closeSession(logger *slog.Logger, side string, c io.Closer) {
	err := c.Close()
	if err != nil {
		logger.Warn("closing session",
			slog.String("side", side),
			slog.Any("error", err),
		)
	}
}

// startsSession reports whether r starts a downstream session. Such a
// request passes each check that the SDK makes before it starts a session.
// Its body holds a well-formed initialize request, alone or in a batch. A
// request that fails these checks reaches the stub server, and the SDK
// writes its own error. So the request does not open an upstream session.
func startsSession(r *http.Request, body []byte) bool {
	if !passesSDKChecks(r) {
		return false
	}

	msgs, isBatch, err := readBatch(body)
	if err != nil {
		return false
	}

	// The SDK refuses a batch on protocol 2025-06-18 and later. A request
	// without the protocol version header uses 2025-03-26.
	version := r.Header.Get("Mcp-Protocol-Version")
	if isBatch && version >= batchlessProtocol {
		return false
	}

	// The stateful SDK handler refuses every call on protocol 2026-07-28
	// and later except server/discover.
	if version >= multiRoundTripProtocol {
		return false
	}

	// The SDK refuses the whole body when any request in it fails a check.
	for _, msg := range msgs {
		if req, ok := msg.(*jsonrpc.Request); ok && !passesRequestChecks(req, version) {
			return false
		}
	}

	return slices.ContainsFunc(msgs, isInitialize)
}

// batchlessProtocol is the first protocol version that does not allow a
// JSON-RPC batch.
const batchlessProtocol = "2025-06-18"

// readBatch decodes body as the SDK does. The body holds one JSON-RPC
// message or a non-empty array of them. readBatch fails when any message
// fails to decode, and the SDK then refuses the whole request. The bool
// reports whether body holds an array. Like the SDK, readBatch ignores the
// data after the array, but it does not apply the SDK's limit on nesting
// depth to the array itself.
func readBatch(body []byte) ([]jsonrpc.Message, bool, error) {
	var raws []json.RawMessage

	if json.NewDecoder(bytes.NewReader(body)).Decode(&raws) != nil {
		msg, err := jsonrpc.DecodeMessage(body)
		if err != nil {
			return nil, false, fmt.Errorf("decoding message: %w", err)
		}

		return []jsonrpc.Message{msg}, false, nil
	}

	if len(raws) == 0 {
		return nil, true, errors.New("empty batch")
	}

	msgs := make([]jsonrpc.Message, 0, len(raws))
	for _, raw := range raws {
		msg, err := jsonrpc.DecodeMessage(raw)
		if err != nil {
			return nil, true, fmt.Errorf("decoding batch message: %w", err)
		}

		msgs = append(msgs, msg)
	}

	return msgs, true, nil
}

// isInitialize reports whether msg is a well-formed initialize request.
// Such a request has an ID, and its params are a JSON object. The SDK fails
// every other initialize request, such as one whose params are missing,
// null, or a string. The SDK can still fail a well-formed request when it
// decodes the params, such as for a field of the wrong type.
func isInitialize(msg jsonrpc.Message) bool {
	req, ok := msg.(*jsonrpc.Request)
	if !ok || req.Method != "initialize" || !req.IsCall() {
		return false
	}

	var params map[string]json.RawMessage

	return json.Unmarshal(req.Params, &params) == nil && params != nil
}

// methodRules holds the rules that the SDK applies to the requests of
// one method that its server receives.
type methodRules struct {
	// notification is true for a method whose requests have no ID.
	notification bool
	// paramsOptional is true for a method whose requests can leave out
	// the params.
	paramsOptional bool
}

// serverMethods maps each method that the SDK server receives to its
// rules. The table mirrors serverMethodInfos in the SDK.
var serverMethods = map[string]methodRules{
	"completion/complete":              {},
	"server/discover":                  {paramsOptional: true},
	"initialize":                       {},
	"ping":                             {paramsOptional: true},
	"prompts/list":                     {paramsOptional: true},
	"prompts/get":                      {},
	"tools/list":                       {paramsOptional: true},
	methodCallTool:                     {},
	"resources/list":                   {paramsOptional: true},
	"resources/templates/list":         {paramsOptional: true},
	"resources/read":                   {},
	"logging/setLevel":                 {},
	"resources/subscribe":              {},
	"subscriptions/listen":             {},
	"resources/unsubscribe":            {},
	"notifications/cancelled":          {notification: true, paramsOptional: true},
	"notifications/initialized":        {notification: true, paramsOptional: true},
	"notifications/roots/list_changed": {notification: true, paramsOptional: true},
	"notifications/progress":           {notification: true},
}

// passesRequestChecks reports whether req passes the checks that the SDK
// makes on each request of a POST before it handles the body. The SDK
// refuses a request whose method its server does not receive. It also
// refuses a call to a notification method, a notification to a call method,
// and a request without the params that its method requires. The stateful
// SDK handler also refuses every request whose _meta names a protocol
// version, except a server/discover request whose version matches the
// header version.
func passesRequestChecks(req *jsonrpc.Request, header string) bool {
	rules, ok := serverMethods[req.Method]
	if !ok || rules.notification == req.IsCall() || (!rules.paramsOptional && len(req.Params) == 0) {
		return false
	}

	meta := metaProtocol(req)

	return meta == "" || (req.Method == "server/discover" && meta == header)
}

// metaProtocol returns the protocol version that the _meta of the params of
// req names, or "" when it names none.
func metaProtocol(req *jsonrpc.Request) string {
	// Maps match keys by case, as the SDK's decoder does. A struct field
	// in encoding/json also matches "_META".
	var params, meta map[string]json.RawMessage

	if json.Unmarshal(req.Params, &params) != nil || json.Unmarshal(params["_meta"], &meta) != nil {
		return ""
	}

	var version string

	if json.Unmarshal(meta[mcp.MetaKeyProtocolVersion], &version) != nil {
		return ""
	}

	return version
}

// passesSDKChecks reports whether r passes the checks that the SDK handler
// makes on the headers of a POST before it starts a session. The checks
// mirror the SDK handler with default options and a server with the
// default protocol versions.
func passesSDKChecks(r *http.Request) bool {
	// The SDK refuses a POST that carries a Last-Event-ID header.
	if len(r.Header.Values("Last-Event-ID")) > 0 {
		return false
	}

	// The SDK refuses a Host other than a loopback host on a loopback
	// listener, which protects the listener from DNS rebinding.
	if local, ok := r.Context().Value(http.LocalAddrContextKey).(net.Addr); ok && local != nil {
		if isLoopback(local.String()) && !isLoopback(r.Host) {
			return false
		}
	}

	// The SDK refuses a protocol version header that names an unknown
	// version before 2026-07-28.
	if v := r.Header.Get("Mcp-Protocol-Version"); v != "" &&
		!slices.Contains(mcp.SupportedProtocolVersions(), v) && v < multiRoundTripProtocol {
		return false
	}

	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mediaType != "application/json" {
		return false
	}

	// The SDK requires an Accept header that takes both JSON and an SSE
	// stream.
	var jsonOK, streamOK bool

	for _, value := range r.Header.Values("Accept") {
		for token := range strings.SplitSeq(value, ",") {
			base, _, _ := strings.Cut(token, ";")
			switch strings.ToLower(strings.TrimSpace(base)) {
			case "application/json", "application/*":
				jsonOK = true
			case "text/event-stream", "text/*":
				streamOK = true
			case "*/*":
				jsonOK, streamOK = true, true
			}
		}
	}

	return jsonOK && streamOK
}

// isLoopback reports whether addr, a host with or without a port, names
// localhost or a loopback IP address.
func isLoopback(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		host = strings.Trim(addr, "[]")
	}

	if host == "localhost" {
		return true
	}

	ip, err := netip.ParseAddr(host)

	return err == nil && ip.IsLoopback()
}

// serveHTTP serves downstream sessions over Streamable HTTP on ln until ctx
// ends. It then closes every session and stops the HTTP server.
func serveHTTP(ctx context.Context, ln net.Listener, u *upstream, idleTimeout time.Duration) error {
	h := newSessionHandler(u, idleTimeout)
	srv := &http.Server{Handler: h, ReadHeaderTimeout: readHeaderTimeout}

	u.logger.InfoContext(ctx, "listening", slog.String("addr", ln.Addr().String()))

	errc := make(chan error, 1)
	go func() { errc <- srv.Serve(ln) }()

	var err error

	select {
	case serveErr := <-errc:
		if !errors.Is(serveErr, http.ErrServerClosed) {
			err = fmt.Errorf("serving HTTP: %w", serveErr)
		}

	case <-ctx.Done():
	}

	h.close()

	shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), shutdownTimeout)
	defer cancel()

	shutdownErr := srv.Shutdown(shutdownCtx)
	if shutdownErr != nil {
		closeErr := srv.Close()
		if closeErr != nil {
			u.logger.WarnContext(ctx, "closing HTTP server", slog.Any("error", closeErr))
		}
	}

	return err
}
