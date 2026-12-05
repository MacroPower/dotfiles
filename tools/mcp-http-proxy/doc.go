// Mcp-http-proxy is a stdio MCP server that proxies to an upstream Streamable
// HTTP MCP endpoint.
//
// It exists so that hosts which only understand stdio MCP servers (Claude
// Code's mcpActivationGuard, sops-backed wrapper scripts, CA env injection)
// can interact with HTTP-only MCP endpoints. The proxy also provides a single
// place to log JSON-RPC traffic for debugging.
//
// # Flags
//
//   - --url: upstream Streamable HTTP MCP endpoint (required)
//   - --header K=V: repeatable; values are expanded with os.ExpandEnv so
//     secrets can be passed through environment without landing in args
//   - --allow-tool: repeatable; when any are set, only matching tool names
//     survive in tools/list responses
//   - --deny-tool: repeatable; tool names dropped from tools/list responses
//     (takes precedence over --allow-tool)
//   - --log-file: path to JSON log file (append); logs forwarded methods
//   - --oauth-client-id: pre-registered OAuth client ID. Passing the flag
//     turns OAuth on, and the proxy then sends the token from
//     --oauth-token-file as a bearer token. The proxy expands the value with
//     os.ExpandEnv and rejects an empty result.
//   - --oauth-client-secret: secret of that client. The proxy expands the
//     value with os.ExpandEnv and rejects an empty result.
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
// For an upstream that requires OAuth, run the login subcommand once in a
// terminal. It takes --url and the --oauth-* flags:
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
// with mode 0700. Each write goes to a temporary file that the proxy renames
// over the token file, so several proxies can share one file.
//
// Serve mode, the run without a subcommand, reads the token file and
// refreshes the access token when it expires. It then writes the new token
// to the file. It never signs in, because it runs without a terminal. A
// request that needs the token then fails with an error that names the
// login subcommand. The request fails this way when the file does not hold a
// usable token, or when the upstream or the authorization server rejects the
// token.
//
// Before each request, a running proxy checks whether the token file
// changed, and it switches to the token of a later login. So the login takes
// effect without a restart. The proxy does not write a refresh of its older
// token over the token of that login.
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
// upstream itself. An upstream on an older protocol sends elicitation/create
// during the call, and the proxy forwards that request to the local client.
// When the local client does not support elicitation, the call fails.
//
// # Limitations
//
// Notifications are not forwarded in either direction. The SDK's generic
// middleware hook requires returning a value of an unexported Result type to
// respond to notification methods, which cannot be constructed from
// outside the mcp package. As a result:
//
//   - Local notifications/cancelled, notifications/progress, logging/setLevel
//     fall through to the SDK's default handlers and do not reach upstream.
//   - Server-initiated requests and notifications from upstream other than
//     elicitation/create, such as sampling/createMessage and
//     tools/list_changed, reach only the proxy's client session.
//
// This is acceptable for stateless, tool-focused upstreams (e.g. GitHub's
// readonly MCP endpoint). A richer proxy would either need SDK support for
// exported forwarding primitives or a custom jsonrpc2-layer implementation.
package main
