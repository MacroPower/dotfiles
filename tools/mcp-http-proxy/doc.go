// Mcp-http-proxy is an MCP server that proxies to an upstream Streamable
// HTTP MCP endpoint. It serves its downstream client over stdio, or with
// --listen it serves several downstream clients over Streamable HTTP.
//
// It exists so that hosts which only understand stdio MCP servers (Claude
// Code's mcpActivationGuard, sops-backed wrapper scripts, CA env injection)
// can interact with HTTP-only MCP endpoints. The proxy also provides a single
// place to log JSON-RPC traffic for debugging.
//
// # Flags
//
//   - --url: upstream Streamable HTTP MCP endpoint (required)
//   - --listen ADDR: serve downstream clients over Streamable HTTP on the
//     TCP address ADDR, such as 127.0.0.1:8090, in place of stdio
//   - --idle-timeout DURATION: with --listen, close a downstream session
//     that has no open request for DURATION (default 1h). 0 keeps idle
//     sessions open.
//   - --header K=V: repeatable; values are expanded with [os.ExpandEnv] so
//     secrets can be passed through environment without landing in args
//   - --allow-tool: repeatable; when any are set, only matching tool names
//     survive in tools/list responses
//   - --deny-tool: repeatable; tool names dropped from tools/list responses
//     (takes precedence over --allow-tool)
//   - --log-file: path to JSON log file (append); logs forwarded methods
//   - --oauth-client-id: pre-registered OAuth client ID. Passing the flag
//     turns OAuth on, and the proxy then sends the token from
//     --oauth-token-file as a bearer token. The proxy expands the value with
//     [os.ExpandEnv] and rejects an empty result.
//   - --oauth-client-secret: secret of that client. The proxy expands the
//     value with [os.ExpandEnv] and rejects an empty result.
//   - --oauth-token-file: path of the saved token (required with
//     --oauth-client-id)
//   - --oauth-scope: repeatable scope to request. When you pass any, the
//     proxy requests exactly these scopes in place of the scopes that the
//     upstream advertises. Otherwise it requests the advertised scopes.
//
// An Authorization --header conflicts with --oauth-client-id, because the
// header replaces the OAuth token.
//
// # OAuth
//
// For an upstream that requires OAuth, serve mode signs in from a tool call
// of a client that declares URL elicitation. For any other client, run the
// login subcommand in a terminal. It takes --url and the --oauth-* flags:
//
//	mcp-http-proxy login --url URL --oauth-client-id '$ID' \
//	  --oauth-client-secret '$SECRET' --oauth-token-file FILE
//
// Login prints an authorization URL to stderr and waits for the browser to
// return to a listener on a loopback port. The OAuth client must accept a
// loopback redirect on any port, as a Google Desktop app client does. Login
// asks for a refresh token in two ways. The URL carries access_type=offline
// and prompt=consent, which Google reads. Login also requests the
// offline_access scope when the authorization server advertises it. Login
// then writes the token file and exits.
//
// The token file holds JSON with the client ID, the token endpoint, and the
// token. The proxy writes it with mode 0600, and it creates the directory
// with mode 0700. Each write targets a temporary file that the proxy
// renames over the token file, so several proxies can share one file.
//
// Serve mode, the run without a subcommand, reads the token file and
// refreshes the access token when it expires. It then writes the new token
// to the file. The token file might not hold a usable token, or the upstream
// or the authorization server might reject the token. A tools/call that then
// needs the token starts a sign-in, when the local client that sent it
// declares URL elicitation.
//
// For that sign-in, the proxy listens on a loopback port for the redirect,
// as login does. It fails the call at once with a URLElicitationRequired
// error (-32042) that carries the authorization URL in a URL-mode
// elicitation. The client shows the URL, and the user signs in with a
// browser. The proxy then writes the token file and sends
// notifications/elicitation/complete with the ID of that elicitation. The
// client retries the call, which then carries the new token. The proxy
// waits up to 10 minutes for the redirect. Concurrent calls get the URL of
// the sign-in that runs, and a call after a failed sign-in starts a new one.
// A call that the client canceled does not start a sign-in, and neither does
// the notifications/cancelled that the proxy sends for it.
//
// The browser must reach the loopback port of the proxy. So a proxy in a VM
// relies on the VM forwarding that port to the host that runs the browser,
// as Lima does.
//
// Each other request that needs the token fails with an error that names
// the login subcommand. Such a request is a tools/call from a client that
// does not declare URL elicitation, or any other method, such as
// tools/list. An upstream might also require the token for the initialize
// of the upstream session. That initialize then fails the same way.
//
// Before each request, a running proxy checks whether the token file
// changed, and it switches to the token of a later login. So the login takes
// effect without a restart. The proxy does not write a refresh of its older
// token over the token of that login.
//
// # HTTP Listener
//
// With --listen, the proxy serves the Streamable HTTP transport on every
// path of ADDR, and it runs until it receives SIGINT or SIGTERM. Each
// downstream client that sends initialize starts a session, and the proxy
// opens an upstream session for it. The proxy does not open an upstream
// session for any other request, such as the server/discover request that a
// client on protocol 2026-07-28 sends first. When the proxy cannot reach the
// upstream, the initialize request fails with 502 Bad Gateway.
//
// The proxy also does not open an upstream session for an initialize
// request that the SDK rejects before it handles the body. The SDK rejects
// such a request in each of these cases:
//
//   - Its Host, Accept, Content-Type, or MCP-Protocol-Version header fails
//     the checks of the SDK, or it carries a Last-Event-ID header.
//   - Its MCP-Protocol-Version header names protocol 2026-07-28 or later.
//   - Its body is not JSON-RPC 2.0, or it holds a batch on protocol
//     2025-06-18 or later.
//   - Its body holds an initialize request without an ID or without params
//     that are a JSON object.
//   - A request in its body names a method that the SDK server does not
//     receive.
//   - A request in its body carries an ID for a notification method, lacks
//     an ID for any other method, or lacks the params that its method
//     requires.
//   - A request in its body names a protocol version in _meta, other than
//     a server/discover request whose version matches the
//     MCP-Protocol-Version header.
//
// When an initialize request that passes those checks fails, such as one
// whose params hold a field of the wrong type, the proxy closes the upstream
// session that it opened for it.
//
// The downstream session ends when the client sends DELETE, when the
// session remains idle for --idle-timeout, or when the proxy stops.
// The proxy then closes the upstream session. A session is idle while
// the client has no open request on it. The SSE stream that a client
// holds open with GET counts as an open request, so the session of a
// live client remains open. A client that exits without DELETE drops
// that stream, and its session closes after --idle-timeout. A client
// that sends a request on a closed session gets 404 Not Found and
// must initialize a new session.
//
// The listener keeps sessions, so it speaks the protocol versions before
// 2026-07-28. It answers a request on protocol 2026-07-28 with the legacy
// versions that it supports. A client that follows SEP-2575 then
// initializes on one of them.
//
// The listener does not authenticate clients. Each process that reaches
// ADDR can call the upstream with the proxy's headers and OAuth token. So
// bind ADDR to an address that only trusted clients reach, such as a
// loopback address. The SDK rejects a request to a loopback address whose
// Host header does not name a loopback host. That check blocks DNS
// rebinding from a web page.
//
// # Forwarding scope
//
// Client-initiated requests that are forwarded to the upstream session:
// tools/list, tools/call, resources/list, resources/read,
// resources/templates/list, prompts/list, prompts/get. Subscribe, unsubscribe,
// and completion/complete are forwarded when the upstream advertises the
// matching capability.
//
// The proxy removes the protocol version, client info, and client
// capabilities that the local client puts in the _meta of each request. The
// proxy's upstream session adds its own values, and the other _meta keys,
// such as progressToken, reach the upstream unchanged.
//
// tools/list responses are filtered by the --allow-tool/--deny-tool lists
// before being returned, so tools the operator has classified as unused or
// denied are removed from the client's view (and stop costing context tokens)
// even though the upstream still serves them. tools/call is not filtered: a
// dropped tool simply never appears for the client to call.
//
// # Structured output
//
// On protocol 2026-07-28 and later, the structured content of a tool result
// can be any JSON value. A client on an earlier protocol accepts only a JSON
// object there, and it rejects the whole result otherwise. GitHub's server
// returns an array for its list tools, such as list_releases. So the proxy
// changes these two parts of a response for a local client on a protocol
// before 2026-07-28:
//
//   - It removes structured content that is not a JSON object from a tool
//     result. When no text block of the result holds that value as JSON, the
//     proxy adds one.
//   - It removes each output schema whose root type is not "object" from
//     tools/list.
//
// # Elicitation
//
// The proxy declares form elicitation to the upstream and relays each
// request for user input to the local client. So an upstream such as
// Google's Gmail server can ask for approval of a call instead of refusing
// it. On protocol 2026-07-28 and later, the upstream answers such a
// tools/call with an input_required result. When the local client also
// speaks that protocol, the proxy returns the result unchanged. The local
// client then retries the call with its answers, and the proxy forwards them.
// An older local client cannot read the result, so the proxy sends it an
// elicitation/create request for each input request and retries the call
// upstream itself. A client that starts its session with initialize counts
// as an older client, because initialize negotiates a version before
// 2026-07-28 even when the client asks for a later one.
//
// An upstream on an older protocol sends elicitation/create during the call,
// and the proxy forwards that request to the local client. When the local
// client does not support elicitation, the call fails. With --listen, the
// local client is the downstream client whose session made the call.
//
// # Limitations
//
// Notifications are not forwarded in either direction. The SDK's generic
// middleware hook requires returning a value of an unexported Result type to
// respond to notification methods, which cannot be constructed from
// outside the mcp package. As a result:
//
//   - Local notifications/progress and logging/setLevel fall through to the
//     SDK's default handlers and do not reach upstream.
//   - Server-initiated requests and notifications from upstream other than
//     elicitation/create, such as sampling/createMessage and
//     tools/list_changed, reach only the proxy's client session.
//
// A cancel still reaches the upstream. When the local client cancels a call
// while its upstream request is open, the proxy sends the upstream its own
// notifications/cancelled with the ID of that request. The proxy does not
// send the notification in these two cases, in which the upstream does not
// run the call:
//
//   - The upstream rejected the call with a 401 or 403, and the client
//     canceled it before the proxy had a token for it.
//   - The upstream answered the call with an input_required result, and the
//     client canceled it while the proxy waited for the answer of the client
//     to elicitation/create.
//
// These limits are acceptable for stateless, tool-focused upstreams (such as
// GitHub's readonly MCP endpoint). A richer proxy would either need SDK
// support for exported forwarding primitives or a custom jsonrpc2-layer
// implementation.
package main
