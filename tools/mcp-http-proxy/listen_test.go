package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// listeningProxy runs the proxy with --listen on a free loopback port.
type listeningProxy struct {
	cancel context.CancelFunc
	done   chan struct{}
	err    error
	url    string
}

// startListening runs the proxy against upstreamURL with --listen and the
// flags in extra. It returns after the proxy binds its port. The proxy stops
// when the test ends or when the caller calls stop.
func startListening(t *testing.T, upstreamURL string, extra ...string) *listeningProxy {
	t.Helper()

	ctx, cancel := context.WithCancel(t.Context())
	p := &listeningProxy{cancel: cancel, done: make(chan struct{})}

	addrs := make(chan net.Addr, 1)
	go func() {
		defer close(p.done)

		args := append([]string{"--url", upstreamURL, "--listen", "127.0.0.1:0"}, extra...)
		p.err = run(ctx, args, runOptions{onListen: func(a net.Addr) { addrs <- a }})
	}()

	t.Cleanup(p.stop)

	select {
	case a := <-addrs:
		p.url = "http://" + a.String() + "/mcp"
	case <-p.done:
		t.Fatalf("proxy exited before it listened: %v", p.err)
	case <-time.After(10 * time.Second):
		t.Fatal("proxy did not listen")
	}

	return p
}

// stop cancels the proxy and waits until run returns.
func (p *listeningProxy) stop() {
	p.cancel()
	<-p.done
}

// connectHTTP connects a downstream client with the given options and
// sending middleware to the proxy at url over Streamable HTTP.
func connectHTTP(
	t *testing.T,
	url string,
	opts *mcp.ClientOptions,
	middleware ...mcp.Middleware,
) *mcp.ClientSession {
	t.Helper()

	return connectHTTPClient(t, url, opts, nil, middleware...)
}

// connectHTTPClient connects a downstream client as [connectHTTP] does, and
// sends its requests with httpClient.
func connectHTTPClient(
	t *testing.T,
	url string,
	opts *mcp.ClientOptions,
	httpClient *http.Client,
	middleware ...mcp.Middleware,
) *mcp.ClientSession {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	t.Cleanup(cancel)

	client := mcp.NewClient(&mcp.Implementation{Name: "local", Version: "v0.0.1"}, opts)
	client.AddSendingMiddleware(middleware...)

	cs, err := client.Connect(ctx, &mcp.StreamableClientTransport{Endpoint: url, HTTPClient: httpClient}, nil)
	require.NoError(t, err)
	// The DELETE of the close fails when the proxy or the client already
	// dropped the connection, and some tests drop it on purpose.
	t.Cleanup(func() { _ = cs.Close() }) //nolint:errcheck // See above.

	return cs
}

// countSessions returns how many initialized sessions srv holds. Before the
// SDK client sends initialize, it sends server/discover, and the SDK server
// opens a session for that request too. The server closes that session after
// it sends the response, so the session can still be open when the client
// finishes its connect. countSessions leaves that session out.
func countSessions(srv *mcp.Server) int {
	n := 0

	for ss := range srv.Sessions() {
		if ss.InitializeParams() != nil {
			n++
		}
	}

	return n
}

// countInitializes returns a counter of the initialize requests that srv
// receives. The proxy finishes its connect only after srv answers that
// request, so the counter includes each upstream session that the proxy
// opened. An InitializedHandler can miss a session, because the SDK server
// drops the initialized notification when the session closes first.
func countInitializes(srv *mcp.Server) *atomic.Int32 {
	var inits atomic.Int32

	srv.AddReceivingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			if method == "initialize" {
				inits.Add(1)
			}

			return next(ctx, method, req)
		}
	})

	return &inits
}

// TestListenServesSessions checks that --listen serves several downstream
// clients over Streamable HTTP, and that each downstream session gets an
// upstream session of its own. It also checks that the proxy closes the
// upstream session when its downstream session ends or the proxy stops.
func TestListenServesSessions(t *testing.T) {
	t.Parallel()

	upstream := mcp.NewServer(&mcp.Implementation{Name: "upstream", Version: "v0.0.1"}, nil)
	upstream.AddTool(&mcp.Tool{
		Name:        "echo",
		InputSchema: json.RawMessage(`{"type":"object","properties":{"msg":{"type":"string"}}}`),
	}, func(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		var args struct {
			Msg string `json:"msg"`
		}

		err := json.Unmarshal(req.Params.Arguments, &args)
		if err != nil {
			return nil, fmt.Errorf("decoding arguments: %w", err)
		}

		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "echo:" + args.Msg}}}, nil
	})

	ts := httptest.NewServer(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return upstream }, nil))
	t.Cleanup(ts.Close)

	p := startListening(t, ts.URL)
	first := connectHTTP(t, p.url, nil)
	second := connectHTTP(t, p.url, nil)

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	t.Cleanup(cancel)

	for name, cs := range map[string]*mcp.ClientSession{"first": first, "second": second} {
		res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "echo", Arguments: map[string]any{"msg": name}})
		require.NoError(t, err)
		require.Len(t, res.Content, 1)

		text, ok := res.Content[0].(*mcp.TextContent)
		require.True(t, ok)
		assert.Equal(t, "echo:"+name, text.Text)
	}

	assert.Equal(t, 2, countSessions(upstream), "each downstream session should have its own upstream session")

	require.NoError(t, first.Close())
	assert.Eventually(t, func() bool { return countSessions(upstream) == 1 },
		5*time.Second, 10*time.Millisecond, "closing a downstream session should close its upstream session")

	p.stop()
	require.NoError(t, p.err)
	assert.Eventually(t, func() bool { return countSessions(upstream) == 0 },
		5*time.Second, 10*time.Millisecond, "stopping the proxy should close every upstream session")
}

// TestListenRoutesElicitation checks that the proxy relays each elicitation
// to the downstream session whose call caused it, when two sessions call
// at the same time.
func TestListenRoutesElicitation(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		// upstreamURL starts the upstream and returns its URL.
		upstreamURL func(t *testing.T) string
		// want returns the text of the result that a client gets when its
		// elicitation handler answers action.
		want func(action string) string
		// json reports whether want returns JSON.
		json bool
	}{
		"upstream answers input_required": {
			upstreamURL: func(t *testing.T) string {
				t.Helper()

				return newApprovalUpstream(t).ts.URL
			},
			want: func(action string) string {
				if action == "accept" {
					return `{"action":"accept","content":{"ok":true}}`
				}

				return `{"action":"decline"}`
			},
			json: true,
		},
		"upstream sends elicitation/create": {
			upstreamURL: func(t *testing.T) string {
				t.Helper()

				srv := mcp.NewServer(&mcp.Implementation{Name: "upstream", Version: "v0.0.1"},
					&mcp.ServerOptions{SupportedProtocolVersions: []string{"2025-11-25"}})
				srv.AddTool(&mcp.Tool{
					Name:        "approve",
					InputSchema: json.RawMessage(`{"type":"object"}`),
				}, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
					res, err := req.Session.Elicit(ctx, &mcp.ElicitParams{
						Message:         "Allow this call?",
						RequestedSchema: approvalSchema,
					})
					if err != nil {
						return nil, fmt.Errorf("eliciting approval: %w", err)
					}

					return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: res.Action}}}, nil
				})

				ts := httptest.NewServer(mcp.NewStreamableHTTPHandler(
					func(*http.Request) *mcp.Server { return srv }, nil,
				))
				t.Cleanup(ts.Close)

				return ts.URL
			},
			want: func(action string) string { return action },
		},
	}

	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			p := startListening(t, tc.upstreamURL(t))

			// Each client blocks in its elicitation handler until the proxy
			// asked both clients, so both calls are in flight when the
			// proxy relays the elicitations. A proxy that asks one client
			// twice stops the wait at the deadline of bothAsked.
			bothAsked, cancelAsked := context.WithTimeout(t.Context(), 5*time.Second)
			t.Cleanup(cancelAsked)

			var asked sync.WaitGroup

			asked.Add(2)

			answer := func(action string, count *int, mu *sync.Mutex) func(context.Context, *mcp.ElicitRequest) (*mcp.ElicitResult, error) {
				return func(context.Context, *mcp.ElicitRequest) (*mcp.ElicitResult, error) {
					mu.Lock()

					*count++
					first := *count == 1
					mu.Unlock()

					if first {
						asked.Done()
					}

					waitCtx(bothAsked, &asked)

					res := &mcp.ElicitResult{Action: action}
					if action == "accept" {
						res.Content = map[string]any{"ok": true}
					}

					return res, nil
				}
			}

			var mu sync.Mutex

			counts := map[string]*int{"accept": new(int), "decline": new(int)}

			sessions := map[string]*mcp.ClientSession{}
			for action, count := range counts {
				sessions[action] = connectHTTP(t, p.url, &mcp.ClientOptions{
					ElicitationHandler: answer(action, count, &mu),
				})
			}

			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			t.Cleanup(cancel)

			var wg sync.WaitGroup

			results := map[string]string{}

			errs := map[string]error{}
			for action, cs := range sessions {
				wg.Go(func() {
					res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "approve", Arguments: map[string]any{}})

					mu.Lock()
					defer mu.Unlock()

					if err != nil {
						errs[action] = err
						return
					}

					if len(res.Content) == 1 {
						if text, ok := res.Content[0].(*mcp.TextContent); ok {
							results[action] = text.Text
						}
					}
				})
			}

			wg.Wait()

			require.Empty(t, errs)

			for action := range sessions {
				assert.Equal(t, 1, *counts[action], "client %q should be asked once", action)

				if tc.json {
					assert.JSONEq(t, tc.want(action), results[action])
				} else {
					assert.Equal(t, tc.want(action), results[action])
				}
			}
		})
	}
}

// TestListenRelaysElicitationAfterDowngrade checks that the proxy sends
// elicitation/create to a client that asked for protocol 2026-07-28 in
// initialize and got an earlier version.
func TestListenRelaysElicitationAfterDowngrade(t *testing.T) {
	t.Parallel()

	up := newApprovalUpstream(t)
	p := startListening(t, up.ts.URL)

	cs := connectHTTP(t, p.url, &mcp.ClientOptions{
		ElicitationHandler: func(context.Context, *mcp.ElicitRequest) (*mcp.ElicitResult, error) {
			return &mcp.ElicitResult{Action: "accept", Content: map[string]any{"ok": true}}, nil
		},
		// The SDK client answers an input_required result on every protocol
		// version, but an older client cannot read one.
		MultiRoundTrip: &mcp.MultiRoundTripOptions{Disabled: true},
	}, askForLatest)
	require.Equal(t, "2025-11-25", cs.InitializeResult().ProtocolVersion)

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	t.Cleanup(cancel)

	res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "approve", Arguments: map[string]any{}})
	require.NoError(t, err)
	assert.False(t, res.NeedsInput())
	assert.Equal(t, textBlocks(`{"action":"accept","content":{"ok":true}}`), res.Content)
	assert.Equal(t, int32(2), up.calls.Load())
}

// waitCtx waits for wg or for ctx to end.
func waitCtx(ctx context.Context, wg *sync.WaitGroup) {
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()

	select {
	case <-done:
	case <-ctx.Done():
	}
}

// TestListenUpstreamDown checks that a downstream client that connects
// while the upstream is unreachable gets a Bad Gateway response.
func TestListenUpstreamDown(t *testing.T) {
	t.Parallel()

	ts := httptest.NewServer(http.NotFoundHandler())
	url := ts.URL
	ts.Close()

	p := startListening(t, url)

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	t.Cleanup(cancel)

	client := mcp.NewClient(&mcp.Implementation{Name: "local", Version: "v0.0.1"}, nil)
	_, err := client.Connect(ctx, &mcp.StreamableClientTransport{Endpoint: p.url}, nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), http.StatusText(http.StatusBadGateway))
}

// crashingDialer dials TCP connections until crash, which closes every
// connection and fails each later dial. It stands in for a client process
// that exits without DELETE.
type crashingDialer struct {
	conns   []net.Conn
	mu      sync.Mutex
	crashed bool
}

func (d *crashingDialer) dial(ctx context.Context, network, addr string) (net.Conn, error) {
	d.mu.Lock()
	defer d.mu.Unlock()

	if d.crashed {
		return nil, errors.New("client crashed")
	}

	conn, err := (&net.Dialer{}).DialContext(ctx, network, addr)
	if err != nil {
		return nil, fmt.Errorf("dialing %s: %w", addr, err)
	}

	d.conns = append(d.conns, conn)

	return conn, nil
}

func (d *crashingDialer) crash() {
	d.mu.Lock()
	defer d.mu.Unlock()

	d.crashed = true
	for _, conn := range d.conns {
		// The transport might have closed the connection already, and the
		// close of such a connection fails.
		_ = conn.Close() //nolint:errcheck // See above.
	}
}

// TestListenClosesIdleSessions checks that the proxy closes a downstream
// session and its upstream session after the session has no open request
// for --idle-timeout. A live client holds the SSE stream of its session
// open, so the proxy keeps that session open.
func TestListenClosesIdleSessions(t *testing.T) {
	t.Parallel()

	const idleTimeout = 200 * time.Millisecond

	upstream := mcp.NewServer(&mcp.Implementation{Name: "upstream", Version: "v0.0.1"}, nil)
	ts := httptest.NewServer(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return upstream }, nil))
	t.Cleanup(ts.Close)

	p := startListening(t, ts.URL, "--idle-timeout", idleTimeout.String())
	live := connectHTTP(t, p.url, nil)
	dialer := &crashingDialer{}
	connectHTTPClient(t, p.url, nil, &http.Client{Transport: &http.Transport{DialContext: dialer.dial}})
	require.Equal(t, 2, countSessions(upstream))

	dialer.crash()
	assert.Eventually(t, func() bool { return countSessions(upstream) == 1 },
		5*time.Second, 10*time.Millisecond, "the proxy should close the upstream session of a crashed client")

	time.Sleep(3 * idleTimeout)

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	t.Cleanup(cancel)
	require.NoError(t, live.Ping(ctx, nil), "the session of a live client should stay open")
	assert.Equal(t, 1, countSessions(upstream))
}

// TestListenOpensUpstreamOnlyForInitialize checks that the proxy opens an
// upstream session only for a request that starts a downstream session.
// A client on protocol 2026-07-28 sends server/discover before it
// initializes, and a request that the SDK rejects does not start a
// session.
//
//nolint:paralleltest,tparallel // Each subtest counts the upstream sessions that its request opens.
func TestListenOpensUpstreamOnlyForInitialize(t *testing.T) {
	t.Parallel()

	upstream := mcp.NewServer(&mcp.Implementation{Name: "upstream", Version: "v0.0.1"}, nil)
	sdk := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return upstream }, nil)

	var mu sync.Mutex

	inits := 0
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			body, err := io.ReadAll(r.Body)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)

				return
			}

			r.Body = io.NopCloser(bytes.NewReader(body))
			if strings.Contains(string(body), `"method":"initialize"`) {
				mu.Lock()

				inits++
				mu.Unlock()
			}
		}

		sdk.ServeHTTP(w, r)
	}))
	t.Cleanup(ts.Close)

	countInits := func() int {
		mu.Lock()
		defer mu.Unlock()

		return inits
	}

	p := startListening(t, ts.URL)
	connectHTTP(t, p.url, nil)
	assert.Equal(t, 1, countInits(), "one downstream connect should open one upstream session")

	// The name of each case says why the SDK rejects its request. A case
	// without a body sends a valid initialize request.
	tests := map[string]struct {
		header http.Header
		host   string
		body   string
		want   int
	}{
		"content type is not JSON": {
			header: http.Header{"Content-Type": {"text/plain"}},
			want:   http.StatusUnsupportedMediaType,
		},
		"accept lacks an SSE stream": {
			header: http.Header{"Accept": {"application/json"}},
			want:   http.StatusBadRequest,
		},
		"protocol version is unsupported": {
			header: http.Header{"Mcp-Protocol-Version": {"1999-01-01"}},
			want:   http.StatusBadRequest,
		},
		"host is not loopback": {
			host: "evil.example.com",
			want: http.StatusForbidden,
		},
		"params is a string": {
			body: `{"jsonrpc":"2.0","id":1,"method":"initialize","params":"x"}`,
			want: http.StatusOK,
		},
		"params is null": {
			body: `{"jsonrpc":"2.0","id":1,"method":"initialize","params":null}`,
			want: http.StatusOK,
		},
		"params is missing": {
			body: `{"jsonrpc":"2.0","id":1,"method":"initialize"}`,
			want: http.StatusBadRequest,
		},
		"id is missing": {
			body: `{"jsonrpc":"2.0","method":"initialize","params":{}}`,
			want: http.StatusBadRequest,
		},
		"version tag is missing": {
			body: `{"id":1,"method":"initialize","params":{}}`,
			want: http.StatusBadRequest,
		},
		"batch holds a malformed message": {
			body: `[{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}},{"id":2}]`,
			want: http.StatusBadRequest,
		},
		"batch on protocol 2025-06-18": {
			header: http.Header{"Mcp-Protocol-Version": {"2025-06-18"}},
			body:   `[{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}]`,
			want:   http.StatusBadRequest,
		},
		"protocol version is 2026-07-28": {
			header: http.Header{"Mcp-Protocol-Version": {"2026-07-28"}},
			want:   http.StatusBadRequest,
		},
		"_meta names a protocol version": {
			body: `{"jsonrpc":"2.0","id":1,"method":"initialize","params":` +
				`{"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28"},` +
				`"protocolVersion":"2025-03-26","capabilities":{},"clientInfo":{"name":"raw","version":"v0.0.1"}}}`,
			want: http.StatusBadRequest,
		},
		"Last-Event-ID header": {
			header: http.Header{"Last-Event-Id": {"x"}},
			want:   http.StatusBadRequest,
		},
		"batch holds an unknown method": {
			body: "[" + initializeBody + `,{"jsonrpc":"2.0","id":2,"method":"bogus/x"}]`,
			want: http.StatusBadRequest,
		},
		"batch holds an initialize notification": {
			body: "[" + initializeBody + `,{"jsonrpc":"2.0","method":"initialize","params":{}}]`,
			want: http.StatusBadRequest,
		},
		"batch holds a call without params": {
			body: "[" + initializeBody + `,{"jsonrpc":"2.0","id":2,"method":"tools/call"}]`,
			want: http.StatusBadRequest,
		},
		"batch holds a discover whose _meta version lacks the header": {
			body: "[" + initializeBody + `,{"jsonrpc":"2.0","id":2,"method":"server/discover","params":` +
				`{"_meta":{"io.modelcontextprotocol/protocolVersion":"2025-03-26"}}}]`,
			want: http.StatusBadRequest,
		},
		"batch holds a discover whose _meta version differs from the header": {
			header: http.Header{"Mcp-Protocol-Version": {"2025-03-26"}},
			body: "[" + initializeBody + `,{"jsonrpc":"2.0","id":2,"method":"server/discover","params":` +
				`{"_meta":{"io.modelcontextprotocol/protocolVersion":"2024-11-05"}}}]`,
			want: http.StatusBadRequest,
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			t.Cleanup(cancel)

			before := countInits()
			body := tc.body
			if body == "" {
				body = initializeBody
			}

			resp := postRaw(ctx, t, p.url, tc.host, tc.header, body)
			drainResponse(t, resp)
			assert.Equal(t, tc.want, resp.StatusCode)
			assert.Equal(t, before, countInits(), "a rejected request should not open an upstream session")
		})
	}

	// The SDK starts a session for each of these bodies, so the proxy
	// should open an upstream session for it.
	accepted := map[string]struct {
		header http.Header
		body   string
	}{
		"batch with trailing data": {body: "[" + initializeBody + "] x"},
		"_META in other case": {
			body: `{"jsonrpc":"2.0","id":1,"method":"initialize","params":` +
				`{"_META":{"io.modelcontextprotocol/protocolVersion":"2026-07-28"},` +
				`"protocolVersion":"2025-03-26","capabilities":{},"clientInfo":{"name":"raw","version":"v0.0.1"}}}`,
		},
		"batch holds a discover whose _meta version matches the header": {
			header: http.Header{"Mcp-Protocol-Version": {"2025-03-26"}},
			body: "[" + initializeBody + `,{"jsonrpc":"2.0","id":2,"method":"server/discover","params":` +
				`{"_meta":{"io.modelcontextprotocol/protocolVersion":"2025-03-26"}}}]`,
		},
	}
	for name, tc := range accepted {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			t.Cleanup(cancel)

			before := countInits()
			resp := postRaw(ctx, t, p.url, "", tc.header, tc.body)
			drainResponse(t, resp)
			assert.Equal(t, http.StatusOK, resp.StatusCode)
			assert.NotEmpty(t, resp.Header.Get("Mcp-Session-Id"))
			assert.Equal(t, before+1, countInits(), "an accepted initialize should open one upstream session")
		})
	}
}

// initializeBody is a valid initialize request.
const initializeBody = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":` +
	`{"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"raw","version":"v0.0.1"}}}`

// postInitialize sends an initialize request to the proxy at url with the
// Host host, when host is set, and the headers in header. Each header in
// header replaces the default of the same name.
func postInitialize(ctx context.Context, t *testing.T, url, host string, header http.Header) *http.Response {
	t.Helper()

	return postRaw(ctx, t, url, host, header, initializeBody)
}

// postRaw sends body to the proxy at url with the Host host, when host is
// set, and the headers in header. Each header in header replaces the
// default of the same name.
func postRaw(ctx context.Context, t *testing.T, url, host string, header http.Header, body string) *http.Response {
	t.Helper()

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, strings.NewReader(body))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	maps.Copy(req.Header, header)

	if host != "" {
		req.Host = host
	}

	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)

	return resp
}

// TestListenClosesFailedInitialize checks that the proxy closes the
// upstream session that it opened for an initialize request, when that
// request fails and does not start a downstream session. The params of the
// request are a JSON object, so the proxy opens an upstream session for it,
// but the SDK fails to decode them.
func TestListenClosesFailedInitialize(t *testing.T) {
	t.Parallel()

	upstream := mcp.NewServer(&mcp.Implementation{Name: "upstream", Version: "v0.0.1"}, nil)
	inits := countInitializes(upstream)
	ts := httptest.NewServer(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return upstream }, nil))
	t.Cleanup(ts.Close)
	// An upstream session that the proxy leaks holds its SSE stream open,
	// and ts.Close waits for that stream. Closing the connections first
	// makes such a leak fail the test instead of hanging it.
	t.Cleanup(ts.CloseClientConnections)

	p := startListening(t, ts.URL)

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	t.Cleanup(cancel)

	resp := postRaw(ctx, t, p.url, "", nil, //nolint:bodyclose // drainResponse closes the body.
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":5}}`)
	drainResponse(t, resp)

	require.EqualValues(t, 1, inits.Load(), "the proxy should open one upstream session for the request")
	assert.Eventually(t, func() bool { return countSessions(upstream) == 0 },
		5*time.Second, 10*time.Millisecond, "the proxy should close the upstream session of a failed initialize")
}

// TestListenClosesSessionAfterInitialize checks that the idle timer of a
// session starts when its initialize request returns. A client that sends
// initialize and then no other request loses its session.
func TestListenClosesSessionAfterInitialize(t *testing.T) {
	t.Parallel()

	upstream := mcp.NewServer(&mcp.Implementation{Name: "upstream", Version: "v0.0.1"}, nil)
	inits := countInitializes(upstream)
	ts := httptest.NewServer(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return upstream }, nil))
	t.Cleanup(ts.Close)

	p := startListening(t, ts.URL, "--idle-timeout", "200ms")

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	t.Cleanup(cancel)

	resp := postInitialize(ctx, t, p.url, "", nil)
	drainResponse(t, resp)
	require.Equal(t, http.StatusOK, resp.StatusCode)
	require.NotEmpty(t, resp.Header.Get(sessionIDHeader))
	// On a busy machine, the idle timer can close the session before this
	// line runs. So the test counts the sessions that the proxy opened, not
	// the sessions that are open.
	require.EqualValues(t, 1, inits.Load(), "the proxy should open one upstream session")

	assert.Eventually(t, func() bool { return countSessions(upstream) == 0 },
		5*time.Second, 10*time.Millisecond, "the proxy should close a session that sends nothing after initialize")
}

// drainResponse reads the rest of the body of resp and closes it.
func drainResponse(t *testing.T, resp *http.Response) {
	t.Helper()

	_, err := io.Copy(io.Discard, resp.Body)
	assert.NoError(t, err)
	assert.NoError(t, resp.Body.Close())
}
