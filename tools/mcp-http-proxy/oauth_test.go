package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/oauth2"
)

const (
	testClientID     = "test-client-id"
	testClientSecret = "test-client-secret"
)

// fakeOAuthServer is one httptest server that serves the protected resource
// metadata, the authorization server metadata, /authorize, /token, and an MCP
// endpoint at /mcp. Like Google's Gmail endpoint, /mcp answers initialize and
// tools/list without a token and asks for one only on tools/call.
type fakeOAuthServer struct {
	ts *httptest.Server
	// expiresIn is the expires_in of every issued access token.
	expiresIn int

	mu        sync.Mutex
	authorize []url.Values
	tokenReqs []url.Values
	codes     map[string]string // code to refresh token
	access    map[string]bool   // access tokens that /mcp accepts
	refresh   map[string]bool   // refresh tokens that /token accepts
	refreshed map[string]bool   // access tokens issued by a refresh
	next      int
	deny      string // when set, /authorize redirects with this error
	// asScopes, when set, is the scopes_supported of the authorization
	// server metadata.
	asScopes []string
	// onRefresh, when set, runs once on the next valid refresh_token grant,
	// before /token answers it. It runs with mu held.
	onRefresh func()
	// guardCancels makes /mcp ask for a token on notifications/cancelled
	// too, as an upstream that wants a token for every message does.
	guardCancels bool
	// cancels counts the notifications/cancelled that /mcp got.
	cancels int
}

func newFakeOAuthServer(t *testing.T, expiresIn int) *fakeOAuthServer {
	t.Helper()

	f := &fakeOAuthServer{
		expiresIn: expiresIn,
		codes:     map[string]string{},
		access:    map[string]bool{},
		refresh:   map[string]bool{},
		refreshed: map[string]bool{},
	}

	upstream := mcp.NewServer(&mcp.Implementation{Name: "upstream", Version: "v0.0.1"}, nil)
	upstream.AddTool(&mcp.Tool{
		Name:        "echo",
		InputSchema: json.RawMessage(`{"type":"object"}`),
	}, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "ok"}}}, nil
	})

	mcpHandler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return upstream }, nil)

	mux := http.NewServeMux()
	mux.HandleFunc("/.well-known/oauth-protected-resource/mcp", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{
			"resource":              f.ts.URL + "/mcp",
			"authorization_servers": []string{f.ts.URL},
			"scopes_supported":      []string{"discovered.a", "discovered.b"},
		})
	})
	mux.HandleFunc("/.well-known/oauth-authorization-server", func(w http.ResponseWriter, _ *http.Request) {
		meta := map[string]any{
			"issuer":                                         f.ts.URL,
			"authorization_endpoint":                         f.ts.URL + "/authorize",
			"token_endpoint":                                 f.ts.URL + "/token",
			"code_challenge_methods_supported":               []string{"S256"},
			"token_endpoint_auth_methods_supported":          []string{"client_secret_post"},
			"authorization_response_iss_parameter_supported": true,
		}
		f.mu.Lock()

		if f.asScopes != nil {
			meta["scopes_supported"] = f.asScopes
		}

		f.mu.Unlock()
		writeJSON(w, http.StatusOK, meta)
	})
	mux.HandleFunc("/authorize", f.serveAuthorize)
	mux.HandleFunc("/token", f.serveToken)
	mux.HandleFunc("/mcp", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			body, readErr := io.ReadAll(r.Body)
			assert.NoError(t, readErr)

			r.Body = io.NopCloser(bytes.NewReader(body))
			tok := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
			if f.needsToken(body) && !f.accepts(tok) {
				w.Header().Set("WWW-Authenticate",
					fmt.Sprintf(`Bearer resource_metadata=%q`, f.ts.URL+"/.well-known/oauth-protected-resource/mcp"))
				w.WriteHeader(http.StatusUnauthorized)

				return
			}
		}

		mcpHandler.ServeHTTP(w, r)
	})

	f.ts = httptest.NewServer(mux)
	t.Cleanup(f.ts.Close)

	return f
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)

	// The status line is already sent, so nothing can report a failed write.
	_ = json.NewEncoder(w).Encode(v) //nolint:errcheck,errchkjson // See above.
}

// needsToken reports whether /mcp asks for a token on the message in body.
// It counts each notifications/cancelled in cancels.
func (f *fakeOAuthServer) needsToken(body []byte) bool {
	if bytes.Contains(body, []byte(`"method":"notifications/cancelled"`)) {
		f.mu.Lock()
		defer f.mu.Unlock()

		f.cancels++

		return f.guardCancels
	}

	return bytes.Contains(body, []byte(`"method":"tools/call"`))
}

// cancelCount returns the number of notifications/cancelled that /mcp got.
func (f *fakeOAuthServer) cancelCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()

	return f.cancels
}

func (f *fakeOAuthServer) accepts(tok string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()

	return f.access[tok]
}

func (f *fakeOAuthServer) serveAuthorize(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()

	f.mu.Lock()

	f.authorize = append(f.authorize, q)
	f.next++
	code := fmt.Sprintf("code-%d", f.next)
	f.codes[code] = fmt.Sprintf("refresh-%d", f.next)
	deny := f.deny
	f.mu.Unlock()

	redirect, err := url.Parse(q.Get("redirect_uri"))
	if err != nil || q.Get("client_id") != testClientID || q.Get("code_challenge") == "" {
		http.Error(w, "bad authorization request", http.StatusBadRequest)

		return
	}

	rq := redirect.Query()
	if deny != "" {
		rq.Set("error", deny)
		rq.Set("error_description", "the user said no")
	} else {
		rq.Set("code", code)
		rq.Set("state", q.Get("state"))
		rq.Set("iss", f.ts.URL)
	}

	redirect.RawQuery = rq.Encode()
	http.Redirect(w, r, redirect.String(), http.StatusFound)
}

func (f *fakeOAuthServer) serveToken(w http.ResponseWriter, r *http.Request) {
	err := r.ParseForm()
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)

		return
	}

	form := r.PostForm

	f.mu.Lock()
	defer f.mu.Unlock()

	f.tokenReqs = append(f.tokenReqs, form)

	if form.Get("client_id") != testClientID || form.Get("client_secret") != testClientSecret {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid_client"})

		return
	}

	f.next++
	accessToken := fmt.Sprintf("access-%d", f.next)
	resp := map[string]any{
		"access_token": accessToken,
		"token_type":   "Bearer",
		"expires_in":   f.expiresIn,
	}

	switch form.Get("grant_type") {
	case "authorization_code":
		rt, ok := f.codes[form.Get("code")]
		if !ok || form.Get("code_verifier") == "" {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_grant"})

			return
		}

		delete(f.codes, form.Get("code"))

		f.refresh[rt] = true
		resp["refresh_token"] = rt

	case "refresh_token":
		// Like Google, a refresh response does not carry a refresh token.
		if !f.refresh[form.Get("refresh_token")] {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_grant"})

			return
		}

		f.refreshed[accessToken] = true
		if hook := f.onRefresh; hook != nil {
			f.onRefresh = nil

			hook()
		}

	default:
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "unsupported_grant_type"})

		return
	}

	f.access[accessToken] = true

	writeJSON(w, http.StatusOK, resp)
}

// revokeRefreshTokens makes /token refuse every refresh token issued so far.
func (f *fakeOAuthServer) revokeRefreshTokens() {
	f.mu.Lock()
	defer f.mu.Unlock()

	clear(f.refresh)
}

func (f *fakeOAuthServer) authorizeQueries() []url.Values {
	f.mu.Lock()
	defer f.mu.Unlock()

	return append([]url.Values(nil), f.authorize...)
}

func (f *fakeOAuthServer) authorizeCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()

	return len(f.authorize)
}

func (f *fakeOAuthServer) refreshGrants() int {
	f.mu.Lock()
	defer f.mu.Unlock()

	n := 0
	for _, form := range f.tokenReqs {
		if form.Get("grant_type") == "refresh_token" {
			n++
		}
	}

	return n
}

func (f *fakeOAuthServer) isRefreshedToken(tok string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()

	return f.refreshed[tok]
}

// refreshedWith reports whether /token got a refresh_token grant with rt.
func (f *fakeOAuthServer) refreshedWith(rt string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()

	for _, form := range f.tokenReqs {
		if form.Get("grant_type") == "refresh_token" && form.Get("refresh_token") == rt {
			return true
		}
	}

	return false
}

// revokeAccessTokens makes /mcp refuse every access token issued so far.
func (f *fakeOAuthServer) revokeAccessTokens() {
	f.mu.Lock()
	defer f.mu.Unlock()

	clear(f.access)
}

// acceptAccessToken makes /mcp accept tok.
func (f *fakeOAuthServer) acceptAccessToken(tok string) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.access[tok] = true
}

func (f *fakeOAuthServer) mcpURL() string { return f.ts.URL + "/mcp" }

// oauthArgs returns the OAuth flags of a test run.
func oauthArgs(tokenFile string, extra ...string) []string {
	args := []string{
		"--oauth-client-id", testClientID,
		"--oauth-client-secret", testClientSecret,
		"--oauth-token-file", tokenFile,
	}

	return append(args, extra...)
}

// followURL is a login hook that follows the authorization URL the way a
// browser does, through the redirect back to the login listener.
func followURL(ctx context.Context, u string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, http.NoBody)
	if err != nil {
		return fmt.Errorf("building request: %w", err)
	}

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return fmt.Errorf("following authorization URL: %w", err)
	}

	// The status does not matter here. The login listener hands the
	// result of the redirect to login, which reports it.
	err = resp.Body.Close()
	if err != nil {
		return fmt.Errorf("closing the redirect response: %w", err)
	}

	return nil
}

func runLogin(t *testing.T, f *fakeOAuthServer, tokenFile string, extra ...string) (string, error) {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	var stderr bytes.Buffer

	err := login(ctx, append([]string{"--url", f.mcpURL()}, oauthArgs(tokenFile, extra...)...),
		loginOptions{stderr: &stderr, open: followURL})

	return stderr.String(), err
}

// startProxy runs the proxy with args and connects a local client to it.
func startProxy(t *testing.T, args []string) *mcp.ClientSession {
	t.Helper()

	localCli, localSrv := mcp.NewInMemoryTransports()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})

	go func() {
		defer close(done)

		runUntilDone(ctx, args, runOptions{stdio: localSrv})
	}()

	connectCtx, cancelConnect := context.WithTimeout(ctx, 10*time.Second)
	defer cancelConnect()

	client := mcp.NewClient(&mcp.Implementation{Name: "local-test-client", Version: "v0.0.1"}, nil)
	cs, err := client.Connect(connectCtx, localCli, nil)
	require.NoError(t, err)
	t.Cleanup(func() {
		assert.NoError(t, cs.Close())

		cancel()
		<-done
	})

	return cs
}

func callEcho(t *testing.T, cs *mcp.ClientSession) error {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "echo", Arguments: map[string]any{}})
	if err != nil {
		return fmt.Errorf("calling echo: %w", err)
	}

	require.Len(t, res.Content, 1)

	text, ok := res.Content[0].(*mcp.TextContent)
	require.True(t, ok)
	assert.Equal(t, "ok", text.Text)

	return nil
}

func readSavedToken(t *testing.T, path string) *savedToken {
	t.Helper()

	data, err := os.ReadFile(path)
	require.NoError(t, err)

	var st savedToken

	require.NoError(t, json.Unmarshal(data, &st))
	require.NotNil(t, st.Token)

	return &st
}

// TestLogin verifies that login sends the offline-access parameters and
// exactly the --oauth-scope values, then writes the token file with mode
// 0600.
func TestLogin(t *testing.T) {
	t.Parallel()

	f := newFakeOAuthServer(t, 3600)
	dir := filepath.Join(t.TempDir(), "state")
	tokenFile := filepath.Join(dir, "token.json")

	stderr, err := runLogin(t, f, tokenFile, "--oauth-scope", "scope.one", "--oauth-scope", "scope.two")
	require.NoError(t, err)
	assert.Contains(t, stderr, f.ts.URL+"/authorize?")
	assert.Contains(t, stderr, tokenFile)

	queries := f.authorizeQueries()
	require.Len(t, queries, 1)

	q := queries[0]
	assert.Equal(t, "offline", q.Get("access_type"))
	assert.Equal(t, "consent", q.Get("prompt"))
	// The SDK merges the requested scopes into a set, so their order varies.
	assert.ElementsMatch(t, []string{"scope.one", "scope.two"}, strings.Fields(q.Get("scope")))
	assert.Equal(t, f.mcpURL(), q.Get("resource"))

	st := readSavedToken(t, tokenFile)
	assert.Equal(t, testClientID, st.ClientID)
	assert.Equal(t, f.ts.URL+"/token", st.TokenURL)
	assert.Equal(t, "refresh-1", st.Token.RefreshToken)
	assert.NotEmpty(t, st.Token.AccessToken)

	info, err := os.Stat(tokenFile)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())

	dirInfo, err := os.Stat(dir)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o700), dirInfo.Mode().Perm())

	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	assert.Len(t, entries, 1, "the temporary file must not stay behind")
}

// TestLoginRequestsDiscoveredScopes verifies that login without --oauth-scope
// requests the scopes that the protected resource metadata advertises.
func TestLoginRequestsDiscoveredScopes(t *testing.T) {
	t.Parallel()

	f := newFakeOAuthServer(t, 3600)
	_, err := runLogin(t, f, filepath.Join(t.TempDir(), "token.json"))
	require.NoError(t, err)

	queries := f.authorizeQueries()
	require.Len(t, queries, 1)
	assert.ElementsMatch(t, []string{"discovered.a", "discovered.b"}, strings.Fields(queries[0].Get("scope")))
}

// TestLoginRequestsOfflineAccess verifies that login adds the offline_access
// scope when the authorization server advertises it, both to the discovered
// scopes and to the --oauth-scope values.
func TestLoginRequestsOfflineAccess(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		args []string
		want []string
	}{
		"discovered scopes": {
			want: []string{"discovered.a", "discovered.b", "offline_access"},
		},
		"flag scopes": {
			args: []string{"--oauth-scope", "scope.one"},
			want: []string{"scope.one", "offline_access"},
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := newFakeOAuthServer(t, 3600)
			f.mu.Lock()

			f.asScopes = []string{"offline_access"}
			f.mu.Unlock()

			_, err := runLogin(t, f, filepath.Join(t.TempDir(), "token.json"), tc.args...)
			require.NoError(t, err)

			queries := f.authorizeQueries()
			require.Len(t, queries, 1)
			assert.ElementsMatch(t, tc.want, strings.Fields(queries[0].Get("scope")))
		})
	}
}

// TestLoginDenied verifies that login stops with the authorization server's
// error when the user refuses consent.
func TestLoginDenied(t *testing.T) {
	t.Parallel()

	f := newFakeOAuthServer(t, 3600)
	f.deny = "access_denied"
	tokenFile := filepath.Join(t.TempDir(), "token.json")

	_, err := runLogin(t, f, tokenFile)
	require.ErrorIs(t, err, errAuthorizeDenied)
	assert.Contains(t, err.Error(), "access_denied")
	assert.Contains(t, err.Error(), "the user said no")
	assert.NoFileExists(t, tokenFile)
}

// TestServeUsesSavedToken verifies that serve mode answers tools/call with
// the token that login saved, without a new sign-in.
func TestServeUsesSavedToken(t *testing.T) {
	t.Parallel()

	f := newFakeOAuthServer(t, 3600)
	tokenFile := filepath.Join(t.TempDir(), "token.json")
	_, err := runLogin(t, f, tokenFile)
	require.NoError(t, err)

	cs := startProxy(t, append([]string{"--url", f.mcpURL()}, oauthArgs(tokenFile)...))
	require.NoError(t, callEcho(t, cs))
	assert.Equal(t, 1, f.authorizeCount(), "serve mode must not start a sign-in")
	assert.Zero(t, f.refreshGrants())
}

// TestServeRefreshesExpiredToken verifies that serve mode refreshes an
// expired access token and writes the new one to the token file.
func TestServeRefreshesExpiredToken(t *testing.T) {
	t.Parallel()

	// golang.org/x/oauth2 treats a token that expires within 10 seconds as
	// expired, so every token of this server needs a refresh.
	f := newFakeOAuthServer(t, 1)
	tokenFile := filepath.Join(t.TempDir(), "token.json")
	_, err := runLogin(t, f, tokenFile)
	require.NoError(t, err)

	before := f.refreshGrants()

	cs := startProxy(t, append([]string{"--url", f.mcpURL()}, oauthArgs(tokenFile)...))
	require.NoError(t, callEcho(t, cs))
	assert.Greater(t, f.refreshGrants(), before, "tools/call should refresh the token")
	assert.Equal(t, 1, f.authorizeCount())

	st := readSavedToken(t, tokenFile)
	assert.True(
		t,
		f.isRefreshedToken(st.Token.AccessToken),
		"token file should hold a refreshed access token, got %q",
		st.Token.AccessToken,
	)
	assert.Equal(t, "refresh-1", st.Token.RefreshToken, "a refresh response without a refresh token keeps the old one")
}

// TestServeWithoutToken covers serve mode without a token file and a local
// client that does not declare elicitation. A tools/call then fails fast
// with the hint to run login, and it does not start a sign-in.
func TestServeWithoutToken(t *testing.T) {
	t.Parallel()

	f := newFakeOAuthServer(t, 3600)
	tokenFile := filepath.Join(t.TempDir(), "token.json")
	cs := startProxy(t, append([]string{"--url", f.mcpURL()}, oauthArgs(tokenFile)...))

	start := time.Now()
	err := callEcho(t, cs)
	require.Error(t, err)
	assert.Less(t, time.Since(start), 5*time.Second)
	assert.Contains(t, err.Error(), "mcp-http-proxy login")
	assert.Contains(t, err.Error(), tokenFile)
	assert.Zero(t, f.authorizeCount())
}

// TestServeReadsTokenAfterLogin verifies that a running proxy uses the token
// that a later login writes, without a restart.
func TestServeReadsTokenAfterLogin(t *testing.T) {
	t.Parallel()

	f := newFakeOAuthServer(t, 3600)
	tokenFile := filepath.Join(t.TempDir(), "token.json")
	cs := startProxy(t, append([]string{"--url", f.mcpURL()}, oauthArgs(tokenFile)...))

	require.Error(t, callEcho(t, cs))

	_, err := runLogin(t, f, tokenFile)
	require.NoError(t, err)

	require.NoError(t, callEcho(t, cs))
	assert.Equal(t, 1, f.authorizeCount(), "only login may start a sign-in")
}

// TestServeReadsTokenAfterRefreshRejected verifies that serve mode reports
// the hint to run login when the token endpoint refuses the refresh token,
// and uses the token of a new login without a restart.
func TestServeReadsTokenAfterRefreshRejected(t *testing.T) {
	t.Parallel()

	f := newFakeOAuthServer(t, 1)
	tokenFile := filepath.Join(t.TempDir(), "token.json")
	_, err := runLogin(t, f, tokenFile)
	require.NoError(t, err)

	cs := startProxy(t, append([]string{"--url", f.mcpURL()}, oauthArgs(tokenFile)...))
	require.NoError(t, callEcho(t, cs))

	f.revokeRefreshTokens()

	err = callEcho(t, cs)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "mcp-http-proxy login")

	n := f.refreshGrants()
	err = callEcho(t, cs)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "mcp-http-proxy login")
	assert.Equal(t, n, f.refreshGrants(), "a refused refresh token must not be sent again")

	_, err = runLogin(t, f, tokenFile)
	require.NoError(t, err)
	require.NoError(t, callEcho(t, cs))
	assert.Equal(t, 2, f.authorizeCount())
}

// TestServeKeepsTokenOfLaterLogin verifies that a running proxy switches to
// the grant of a later login and does not write a refresh of its old grant
// over it.
func TestServeKeepsTokenOfLaterLogin(t *testing.T) {
	t.Parallel()

	// Every access token expires at once, so each tools/call refreshes the
	// token. The fake server keeps old refresh tokens valid, as Google does.
	f := newFakeOAuthServer(t, 1)
	tokenFile := filepath.Join(t.TempDir(), "token.json")
	_, err := runLogin(t, f, tokenFile)
	require.NoError(t, err)

	cs := startProxy(t, append([]string{"--url", f.mcpURL()}, oauthArgs(tokenFile)...))
	require.NoError(t, callEcho(t, cs))

	_, err = runLogin(t, f, tokenFile, "--oauth-scope", "more")
	require.NoError(t, err)

	second := readSavedToken(t, tokenFile).Token.RefreshToken
	require.NotEqual(t, "refresh-1", second)

	require.NoError(t, callEcho(t, cs))

	st := readSavedToken(t, tokenFile)
	assert.Equal(t, second, st.Token.RefreshToken, "the proxy must keep the grant of the later login")
	assert.True(t, f.refreshedWith(second), "the proxy should refresh the grant of the later login")
	assert.True(t, f.isRefreshedToken(st.Token.AccessToken))
}

// TestServeKeepsLoginWrittenDuringRefresh verifies that a proxy whose
// refresh is in flight when a `login` writes a new grant uses that grant and
// does not write its refreshed token over it.
func TestServeKeepsLoginWrittenDuringRefresh(t *testing.T) {
	t.Parallel()

	f := newFakeOAuthServer(t, 1)
	tokenFile := filepath.Join(t.TempDir(), "token.json")
	_, err := runLogin(t, f, tokenFile)
	require.NoError(t, err)

	authStyle := readSavedToken(t, tokenFile).AuthStyle

	cs := startProxy(t, append([]string{"--url", f.mcpURL()}, oauthArgs(tokenFile)...))

	// The hook stands in for a login that renames its token file while the
	// token endpoint answers the proxy's refresh.
	f.mu.Lock()

	f.onRefresh = func() {
		f.access["login-access"] = true
		f.refresh["login-refresh"] = true
		_, err := (&tokenStore{path: tokenFile}).save(&savedToken{
			ClientID:  testClientID,
			TokenURL:  f.ts.URL + "/token",
			AuthStyle: authStyle,
			Token: &oauth2.Token{
				AccessToken:  "login-access",
				RefreshToken: "login-refresh",
				TokenType:    "Bearer",
				Expiry:       time.Now().Add(time.Hour),
			},
		})
		if err != nil {
			t.Errorf("saving the token of the login: %v", err)
		}
	}
	f.mu.Unlock()

	require.NoError(t, callEcho(t, cs))
	f.mu.Lock()

	fired := f.onRefresh == nil
	f.mu.Unlock()
	require.True(t, fired, "tools/call should refresh the token")

	st := readSavedToken(t, tokenFile)
	assert.Equal(t, "login-refresh", st.Token.RefreshToken, "the proxy must keep the grant of the login")
	assert.Equal(t, "login-access", st.Token.AccessToken, "the proxy must not write its refresh over the login")
}

// TestServeReadsTokenAfterUpstreamRejects verifies that a running proxy uses
// the token of a new login after the upstream refuses its unexpired token.
func TestServeReadsTokenAfterUpstreamRejects(t *testing.T) {
	t.Parallel()

	f := newFakeOAuthServer(t, 3600)
	tokenFile := filepath.Join(t.TempDir(), "token.json")
	_, err := runLogin(t, f, tokenFile)
	require.NoError(t, err)

	cs := startProxy(t, append([]string{"--url", f.mcpURL()}, oauthArgs(tokenFile)...))
	require.NoError(t, callEcho(t, cs))

	f.revokeAccessTokens()

	err = callEcho(t, cs)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "mcp-http-proxy login")

	_, err = runLogin(t, f, tokenFile)
	require.NoError(t, err)
	require.NoError(t, callEcho(t, cs))
	assert.Equal(t, 2, f.authorizeCount(), "only login may start a sign-in")
}

// TestServeTokenWithoutRefreshTokenExpires covers a token without a refresh
// token that expires while the proxy runs. The proxy then sends each request
// without a header, so tools/list still works and tools/call names login. A
// later login then takes effect without a restart.
func TestServeTokenWithoutRefreshTokenExpires(t *testing.T) {
	t.Parallel()

	f := newFakeOAuthServer(t, 3600)
	f.acceptAccessToken("manual")

	tokenFile := filepath.Join(t.TempDir(), "token.json")
	// golang.org/x/oauth2 treats a token that expires within 10 seconds as
	// expired, so this token remains valid for 3 seconds.
	expiry := time.Now().Add(13 * time.Second)
	_, err := (&tokenStore{path: tokenFile}).save(&savedToken{
		ClientID: testClientID,
		TokenURL: f.ts.URL + "/token",
		Token:    &oauth2.Token{AccessToken: "manual", TokenType: "Bearer", Expiry: expiry},
	})
	require.NoError(t, err)

	cs := startProxy(t, append([]string{"--url", f.mcpURL()}, oauthArgs(tokenFile)...))
	require.NoError(t, callEcho(t, cs))

	time.Sleep(time.Until(expiry.Add(-9 * time.Second)))

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	_, err = cs.ListTools(ctx, &mcp.ListToolsParams{})
	require.NoError(t, err)

	err = callEcho(t, cs)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "mcp-http-proxy login")

	_, err = runLogin(t, f, tokenFile)
	require.NoError(t, err)
	require.NoError(t, callEcho(t, cs))
	assert.Equal(t, 1, f.authorizeCount(), "only login may start a sign-in")
}

// TestServeIgnoresTokenOfOtherClient verifies that serve mode does not send
// a token that the file holds for another client ID.
func TestServeIgnoresTokenOfOtherClient(t *testing.T) {
	t.Parallel()

	f := newFakeOAuthServer(t, 3600)
	tokenFile := filepath.Join(t.TempDir(), "token.json")
	_, err := runLogin(t, f, tokenFile)
	require.NoError(t, err)

	st := readSavedToken(t, tokenFile)
	st.ClientID = "another-client"
	_, err = (&tokenStore{path: tokenFile}).save(st)
	require.NoError(t, err)

	cs := startProxy(t, append([]string{"--url", f.mcpURL()}, oauthArgs(tokenFile)...))
	err = callEcho(t, cs)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "mcp-http-proxy login")
}

// TestOAuthFlagErrors verifies that run and login reject bad OAuth flags
// before any request reaches --url.
func TestOAuthFlagErrors(t *testing.T) {
	t.Parallel()

	_, set := os.LookupEnv("MCP_HTTP_PROXY_TEST_UNSET")
	require.False(t, set, "MCP_HTTP_PROXY_TEST_UNSET must be unset")

	var requests atomic.Int32

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	t.Cleanup(ts.Close)

	tokenFile := filepath.Join(t.TempDir(), "token.json")
	tests := map[string]struct {
		args      []string
		serveOnly bool
		err       error
		flag      string
	}{
		"authorization header conflicts": {
			args: []string{
				"--oauth-client-id", "x", "--oauth-client-secret", "y", "--oauth-token-file", tokenFile,
				"--header", "Authorization=Bearer x",
			},
			serveOnly: true,
			err:       errAuthHeader,
			flag:      "Authorization",
		},
		"unset secret variable": {
			args: []string{
				"--oauth-client-id",
				"x",
				"--oauth-client-secret",
				"$MCP_HTTP_PROXY_TEST_UNSET",
				"--oauth-token-file",
				tokenFile,
			},
			err:  errFlagEmpty,
			flag: "--oauth-client-secret",
		},
		"empty client id": {
			args: []string{"--oauth-client-id", "", "--oauth-client-secret", "y", "--oauth-token-file", tokenFile},
			err:  errFlagEmpty,
			flag: "--oauth-client-id",
		},
		"missing token file": {
			args: []string{"--oauth-client-id", "x", "--oauth-client-secret", "y"},
			err:  errFlagRequired,
			flag: "--oauth-token-file",
		},
		"oauth flag without client id": {
			args: []string{"--oauth-client-secret", "y", "--oauth-token-file", tokenFile},
			err:  errFlagNeedsOAuth,
			flag: "--oauth-client-secret",
		},
	}

	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			args := append([]string{"--url", ts.URL}, tc.args...)
			_, localSrv := mcp.NewInMemoryTransports()
			err := run(t.Context(), args, runOptions{stdio: localSrv})
			require.ErrorIs(t, err, tc.err)
			assert.Contains(t, err.Error(), tc.flag)

			if !tc.serveOnly {
				err = login(t.Context(), args, loginOptions{stderr: io.Discard})
				require.ErrorIs(t, err, tc.err)
				assert.Contains(t, err.Error(), tc.flag)
			}
		})
	}

	t.Cleanup(func() { assert.Zero(t, requests.Load(), "no request may reach --url") })
}

// TestLoginRequiresClientID verifies that login without OAuth flags names
// --oauth-client-id.
func TestLoginRequiresClientID(t *testing.T) {
	t.Parallel()

	err := login(t.Context(), []string{"--url", "http://127.0.0.1:1/mcp"}, loginOptions{stderr: io.Discard})
	require.ErrorIs(t, err, errFlagRequired)
	assert.Contains(t, err.Error(), "--oauth-client-id")
}

// signInClient is a local client that declares URL elicitation. It records
// each elicitation/create request and each
// notifications/elicitation/complete that the proxy sends it.
type signInClient struct {
	mu        sync.Mutex
	elicits   int
	completed []string
}

func (c *signInClient) elicit(context.Context, *mcp.ElicitRequest) (*mcp.ElicitResult, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.elicits++

	return &mcp.ElicitResult{Action: "cancel"}, nil
}

func (c *signInClient) complete(_ context.Context, req *mcp.ElicitationCompleteNotificationRequest) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.completed = append(c.completed, req.Params.ElicitationID)
}

func (c *signInClient) elicitations() int {
	c.mu.Lock()
	defer c.mu.Unlock()

	return c.elicits
}

func (c *signInClient) completions() []string {
	c.mu.Lock()
	defer c.mu.Unlock()

	return append([]string(nil), c.completed...)
}

// options returns the options of a local client that declares URL
// elicitation and records through c.
func (c *signInClient) options() *mcp.ClientOptions {
	return &mcp.ClientOptions{
		Capabilities: &mcp.ClientCapabilities{
			Elicitation: &mcp.ElicitationCapabilities{
				Form: &mcp.FormElicitationCapabilities{},
				URL:  &mcp.URLElicitationCapabilities{},
			},
		},
		ElicitationHandler:         c.elicit,
		ElicitationCompleteHandler: c.complete,
	}
}

// startProxyWithClient runs the proxy with args and connects a local client
// with opts on protocol.
func startProxyWithClient(t *testing.T, args []string, opts *mcp.ClientOptions, protocol string) *mcp.ClientSession {
	t.Helper()

	localCli, localSrv := mcp.NewInMemoryTransports()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})

	go func() {
		defer close(done)

		runUntilDone(ctx, args, runOptions{stdio: localSrv})
	}()

	connectCtx, cancelConnect := context.WithTimeout(ctx, 10*time.Second)
	defer cancelConnect()

	client := mcp.NewClient(&mcp.Implementation{Name: "local-test-client", Version: "v0.0.1"}, opts)
	cs, err := client.Connect(connectCtx, localCli, &mcp.ClientSessionOptions{ProtocolVersion: protocol})
	require.NoError(t, err)
	require.Equal(t, protocol, cs.InitializeResult().ProtocolVersion)
	t.Cleanup(func() {
		assert.NoError(t, cs.Close())

		cancel()
		<-done
	})

	return cs
}

// connectSignInClient runs the proxy against f and connects c to it on
// protocol.
func connectSignInClient(
	t *testing.T,
	f *fakeOAuthServer,
	tokenFile string,
	c *signInClient,
	protocol string,
) *mcp.ClientSession {
	t.Helper()

	args := append([]string{"--url", f.mcpURL()}, oauthArgs(tokenFile)...)

	return startProxyWithClient(t, args, c.options(), protocol)
}

// signInRequired asserts that err is a URLElicitationRequired error with one
// URL-mode elicitation, and returns that elicitation.
func signInRequired(t *testing.T, err error) *mcp.ElicitParams {
	t.Helper()

	var rpcErr *jsonrpc.Error

	require.ErrorAs(t, err, &rpcErr)
	require.Equal(t, int64(mcp.CodeURLElicitationRequired), rpcErr.Code, "error: %v", err)

	var data struct {
		Elicitations []*mcp.ElicitParams `json:"elicitations"`
	}

	require.NoError(t, json.Unmarshal(rpcErr.Data, &data))
	require.Len(t, data.Elicitations, 1)

	p := data.Elicitations[0]
	assert.Equal(t, "url", p.Mode)
	assert.NotEmpty(t, p.ElicitationID)
	assert.NotEmpty(t, p.URL)

	return p
}

// followSignIn follows the authorization URL of p the way a browser does.
func followSignIn(t *testing.T, p *mcp.ElicitParams) {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	require.NoError(t, followURL(ctx, p.URL))
}

// TestServeSignsInThroughURLElicitation covers a tools/call without a token
// from a local client that declares URL elicitation, on the first protocol
// with URL elicitation and on the first protocol with multi round-trip
// requests. The proxy fails the call with a URLElicitationRequired error
// that carries the authorization URL. After the browser returns, the proxy
// saves the token and sends notifications/elicitation/complete, and a retry
// of the call succeeds.
func TestServeSignsInThroughURLElicitation(t *testing.T) {
	t.Parallel()

	for _, protocol := range []string{"2025-11-25", multiRoundTripProtocol} {
		t.Run(protocol, func(t *testing.T) {
			t.Parallel()

			f := newFakeOAuthServer(t, 3600)
			tokenFile := filepath.Join(t.TempDir(), "token.json")
			c := &signInClient{}
			cs := connectSignInClient(t, f, tokenFile, c, protocol)

			p := signInRequired(t, callEcho(t, cs))
			assert.Contains(t, p.Message, f.ts.Listener.Addr().String())

			u, err := url.Parse(p.URL)
			require.NoError(t, err)
			assert.Equal(t, f.ts.URL+"/authorize", u.Scheme+"://"+u.Host+u.Path)
			assert.Equal(t, "offline", u.Query().Get("access_type"))
			assert.Equal(t, "consent", u.Query().Get("prompt"))
			assert.True(t, strings.HasPrefix(u.Query().Get("redirect_uri"), "http://127.0.0.1:"))
			assert.Zero(t, f.authorizeCount(), "the proxy must not follow the URL itself")

			followSignIn(t, p)
			require.Eventually(t, func() bool { return len(c.completions()) == 1 }, 5*time.Second, 10*time.Millisecond)
			assert.Equal(t, []string{p.ElicitationID}, c.completions())

			st := readSavedToken(t, tokenFile)
			assert.Equal(t, testClientID, st.ClientID)
			assert.Equal(t, "refresh-1", st.Token.RefreshToken)

			info, err := os.Stat(tokenFile)
			require.NoError(t, err)
			assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())

			require.NoError(t, callEcho(t, cs))
			require.NoError(t, callEcho(t, cs))
			assert.Equal(t, 1, f.authorizeCount(), "the saved token must serve the later calls")
			assert.Zero(t, c.elicitations())
		})
	}
}

// TestServeSignsInOnceForConcurrentCalls verifies that concurrent tools/call
// requests without a token share one sign-in. Each call gets the same
// authorization URL, and each retry succeeds after one sign-in.
func TestServeSignsInOnceForConcurrentCalls(t *testing.T) {
	t.Parallel()

	f := newFakeOAuthServer(t, 3600)
	tokenFile := filepath.Join(t.TempDir(), "token.json")
	c := &signInClient{}
	cs := connectSignInClient(t, f, tokenFile, c, "2025-11-25")

	errs := make(chan error, 3)

	var wg sync.WaitGroup

	for range 3 {
		wg.Go(func() { errs <- callEcho(t, cs) })
	}

	wg.Wait()
	close(errs)

	var ids []string

	for err := range errs {
		p := signInRequired(t, err)
		ids = append(ids, p.ElicitationID)

		if len(ids) == 1 {
			followSignIn(t, p)
		}
	}

	assert.Equal(t, []string{ids[0], ids[0], ids[0]}, ids)
	require.Eventually(t, func() bool { return len(c.completions()) == 1 }, 5*time.Second, 10*time.Millisecond)

	errs = make(chan error, 3)
	for range 3 {
		wg.Go(func() { errs <- callEcho(t, cs) })
	}

	wg.Wait()
	close(errs)

	for err := range errs {
		require.NoError(t, err)
	}

	assert.Equal(t, 1, f.authorizeCount())
}

// TestServeCallsDuringSignIn verifies that a sign-in that waits for the user
// does not hold up the session. A call that the client cancels, a
// tools/list, and another tools/call all return at once, and the session
// serves the retry after the sign-in.
func TestServeCallsDuringSignIn(t *testing.T) {
	t.Parallel()

	f := newFakeOAuthServer(t, 3600)
	tokenFile := filepath.Join(t.TempDir(), "token.json")
	c := &signInClient{}
	cs := connectSignInClient(t, f, tokenFile, c, "2025-11-25")

	p := signInRequired(t, callEcho(t, cs))

	// The sign-in already runs, so a cancel of a later call lands on the
	// upstream request and not on a wait for the user.
	short, cancel := context.WithTimeout(t.Context(), time.Millisecond)
	defer cancel()

	_, err := cs.CallTool(short, &mcp.CallToolParams{Name: "echo", Arguments: map[string]any{}})
	require.Error(t, err)

	ctx, cancelList := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancelList()

	_, err = cs.ListTools(ctx, nil)
	require.NoError(t, err)

	again := signInRequired(t, callEcho(t, cs))
	assert.Equal(t, p.ElicitationID, again.ElicitationID)

	followSignIn(t, p)
	require.Eventually(t, func() bool { return len(c.completions()) == 1 }, 5*time.Second, 10*time.Millisecond)
	require.NoError(t, callEcho(t, cs))

	_, err = cs.ListTools(ctx, nil)
	require.NoError(t, err)
	assert.Equal(t, 1, f.authorizeCount())
}

// TestServeCancelDuringAuthorize verifies that a tools/call that ends while
// the handler authorizes it leaves the upstream session open for the next
// call. The proxy does not send the notifications/cancelled of that call,
// because a 401 for it would authorize the abandoned call again and delay the
// close of the session.
func TestServeCancelDuringAuthorize(t *testing.T) {
	t.Parallel()

	f := newFakeOAuthServer(t, 3600)
	f.guardCancels = true
	h := newTestServeHandler(t, filepath.Join(t.TempDir(), "token.json"))
	ss := urlElicitingSession(t)

	// The sign-in never publishes its URL, so Authorize waits for the cancel.
	h.pending = &pendingSignIn{
		ready:    make(chan struct{}),
		done:     make(chan struct{}),
		sessions: map[*mcp.ServerSession]struct{}{},
	}
	p := h.pending

	cs, closeSession := connectTestUpstream(t, f, h, http.DefaultTransport)

	ctx, cancel := context.WithCancel(withDownstream(t.Context(), ss))
	defer cancel()

	errc := make(chan error, 1)

	go func() {
		_, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "echo", Arguments: map[string]any{}})
		errc <- err
	}()

	require.Eventually(t, func() bool {
		h.mu.Lock()
		defer h.mu.Unlock()

		_, joined := p.sessions[ss]

		return joined
	}, 5*time.Second, time.Millisecond)
	cancel()

	select {
	case err := <-errc:
		require.ErrorIs(t, err, context.Canceled)
	case <-time.After(5 * time.Second):
		require.FailNow(t, "the call did not return after the cancel")
	}

	_, err := cs.ListTools(t.Context(), nil)
	require.NoError(t, err)

	// The SDK sends the notification from a goroutine, and the close waits
	// for it.
	require.NoError(t, closeSession())
	assert.Zero(t, f.cancelCount())
}

// connectTestUpstream opens an upstream session with f that h authorizes and
// that sends its requests through base. The session closes at the end of the
// test, or earlier when the test calls the function that connectTestUpstream
// returns.
func connectTestUpstream(
	t *testing.T,
	f *fakeOAuthServer,
	h *serveHandler,
	base http.RoundTripper,
) (*mcp.ClientSession, func() error) {
	t.Helper()

	u := &upstream{
		url:        f.mcpURL(),
		httpClient: &http.Client{Transport: base},
		oauth:      h,
		logger:     slog.New(slog.DiscardHandler),
		filter:     newToolFilter(nil, nil),
	}
	cs, _, err := u.connect(t.Context(), "")
	require.NoError(t, err)

	closeSession := sync.OnceValue(cs.Close)
	t.Cleanup(func() { assert.NoError(t, closeSession()) })

	return cs, closeSession
}

// stalledCallTransport holds each tools/call until its context ends, as an
// upstream that does not answer the call does. It sends every other request
// through base.
type stalledCallTransport struct {
	base http.RoundTripper
	// stalled gets a value when a tools/call arrives.
	stalled chan struct{}
}

func (s *stalledCallTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	call, err := requestCall(req)
	if err != nil || call.Method != methodCallTool {
		return s.base.RoundTrip(req) //nolint:wrapcheck // A RoundTripper returns the error of its base as is.
	}

	s.stalled <- struct{}{}

	<-req.Context().Done()

	return nil, errors.Join(req.Context().Err(), req.Body.Close())
}

// TestServeCancelBeforeResponse verifies that the notifications/cancelled of
// a tools/call does not start a sign-in when the upstream answers it with a
// 401. The session then still serves the next call.
func TestServeCancelBeforeResponse(t *testing.T) {
	t.Parallel()

	f := newFakeOAuthServer(t, 3600)
	f.guardCancels = true
	h := newTestServeHandler(t, filepath.Join(t.TempDir(), "token.json"))
	transport := &stalledCallTransport{base: http.DefaultTransport, stalled: make(chan struct{}, 1)}
	cs, closeSession := connectTestUpstream(t, f, h, transport)

	ctx, cancel := context.WithCancel(withDownstream(t.Context(), urlElicitingSession(t)))
	defer cancel()

	go func() {
		<-transport.stalled
		cancel()
	}()

	_, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "echo", Arguments: map[string]any{}})
	require.ErrorIs(t, err, context.Canceled)

	// The SDK sends the notification from a goroutine, and it drops a
	// notification that the goroutine sends after the close starts.
	require.Eventually(t, func() bool { return f.cancelCount() == 1 }, 5*time.Second, time.Millisecond)

	_, err = cs.ListTools(t.Context(), nil)
	require.NoError(t, err)

	// The close waits until the handler has answered the 401 of the
	// notification.
	require.NoError(t, closeSession())

	h.mu.Lock()
	defer h.mu.Unlock()

	assert.Nil(t, h.pending, "no sign-in must start")
}

// TestCallbackAnswersBeforeResult verifies that the browser gets the whole
// response of the redirect listener when the sign-in closes the listener as
// soon as it has the result.
func TestCallbackAnswersBeforeResult(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		query      string
		wantBody   string
		wantStatus int
	}{
		"code": {
			query:      "?code=c&state=s",
			wantStatus: http.StatusOK,
			wantBody:   "Signed in. You can close this tab.\n",
		},
		"error": {
			query:      "?error=access_denied",
			wantStatus: http.StatusBadRequest,
			wantBody:   "Sign-in failed: access_denied. You can close this tab.\n",
		},
	}

	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
			require.NoError(t, err)

			results := make(chan callbackResult, 1)
			closed := make(chan struct{})
			handler := callbackHandler(results)
			stop := startCallback(&http.Server{
				// The handler returns after the close, so the server
				// itself never flushes the response.
				Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					handler.ServeHTTP(w, r)
					<-closed
				}),
				ReadHeaderTimeout: 10 * time.Second,
			}, ln)

			go func() {
				defer close(closed)

				<-results
				assert.NoError(t, stop())
			}()

			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()

			target := "http://" + ln.Addr().String() + "/" + tc.query
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, http.NoBody)
			require.NoError(t, err)

			resp, err := http.DefaultClient.Do(req)
			require.NoError(t, err)

			body, err := io.ReadAll(resp.Body)
			require.NoError(t, err)
			require.NoError(t, resp.Body.Close())
			assert.Equal(t, tc.wantStatus, resp.StatusCode)
			assert.Equal(t, tc.wantBody, string(body))

			<-closed
		})
	}
}

// TestServeSignInDenied covers a sign-in that the authorization server
// refuses. The proxy does not save a token or send
// notifications/elicitation/complete, and the next call starts a new
// sign-in.
func TestServeSignInDenied(t *testing.T) {
	t.Parallel()

	f := newFakeOAuthServer(t, 3600)
	f.deny = "access_denied"
	tokenFile := filepath.Join(t.TempDir(), "token.json")
	c := &signInClient{}
	cs := connectSignInClient(t, f, tokenFile, c, "2025-11-25")

	p := signInRequired(t, callEcho(t, cs))
	followSignIn(t, p)

	// A call that comes before the failed sign-in ends gets its URL again.
	require.Eventually(t, func() bool {
		return signInRequired(t, callEcho(t, cs)).ElicitationID != p.ElicitationID
	}, 5*time.Second, 10*time.Millisecond)
	assert.Empty(t, c.completions())
	assert.NoFileExists(t, tokenFile)
}

// TestServeWithoutURLElicitation verifies that a local client that declares
// only form elicitation gets the hint to run login.
func TestServeWithoutURLElicitation(t *testing.T) {
	t.Parallel()

	f := newFakeOAuthServer(t, 3600)
	tokenFile := filepath.Join(t.TempDir(), "token.json")

	var elicits atomic.Int32

	cs := startProxyWithClient(t, append([]string{"--url", f.mcpURL()}, oauthArgs(tokenFile)...), &mcp.ClientOptions{
		ElicitationHandler: func(context.Context, *mcp.ElicitRequest) (*mcp.ElicitResult, error) {
			elicits.Add(1)

			return &mcp.ElicitResult{Action: "accept"}, nil
		},
	}, "2025-11-25")

	err := callEcho(t, cs)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "mcp-http-proxy login")
	assert.Zero(t, elicits.Load())
	assert.Zero(t, f.authorizeCount())
}

// TestListenSignsInThroughURLElicitation verifies that with --listen, a
// tools/call without a token gets the authorization URL, and that a retry
// succeeds after the sign-in.
func TestListenSignsInThroughURLElicitation(t *testing.T) {
	t.Parallel()

	f := newFakeOAuthServer(t, 3600)
	tokenFile := filepath.Join(t.TempDir(), "token.json")
	p := startListening(t, f.mcpURL(), oauthArgs(tokenFile)...)
	c := &signInClient{}
	cs := connectHTTP(t, p.url, c.options())

	e := signInRequired(t, callEcho(t, cs))
	followSignIn(t, e)
	require.Eventually(t, func() bool {
		_, err := os.Stat(tokenFile)
		return err == nil
	}, 5*time.Second, 10*time.Millisecond)

	require.NoError(t, callEcho(t, cs))
	assert.Equal(t, 1, f.authorizeCount())
	assert.Equal(t, "refresh-1", readSavedToken(t, tokenFile).Token.RefreshToken)
}

// urlElicitingSession returns a local session whose client declares URL
// elicitation.
func urlElicitingSession(t *testing.T) *mcp.ServerSession {
	t.Helper()

	srvT, cliT := mcp.NewInMemoryTransports()
	srv := mcp.NewServer(&mcp.Implementation{Name: "local", Version: "v0.0.1"}, nil)
	ss, err := srv.Connect(t.Context(), srvT, nil)
	require.NoError(t, err)

	c := &signInClient{}
	client := mcp.NewClient(&mcp.Implementation{Name: "local-test-client", Version: "v0.0.1"}, c.options())
	cs, err := client.Connect(t.Context(), cliT, nil)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, cs.Close()) })
	require.True(t, elicitsURL(ss))

	return ss
}

// newTestServeHandler returns the OAuth handler of serve mode for tokenFile.
func newTestServeHandler(t *testing.T, tokenFile string) *serveHandler {
	t.Helper()

	h, err := newServeHandler(&oauthConfig{
		clientID:     testClientID,
		clientSecret: testClientSecret,
		tokenFile:    tokenFile,
	}, slog.New(slog.DiscardHandler))
	require.NoError(t, err)

	return h
}

// Bodies of a request to the upstream.
const (
	callBody   = `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"echo"}}`
	cancelBody = `{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":1}}`
)

// unauthorizedRequest returns a request to f with body that carried the
// Authorization header auth, and the 401 that f answered it with.
func unauthorizedRequest(
	ctx context.Context,
	t *testing.T,
	f *fakeOAuthServer,
	body, auth string,
) (*http.Request, *http.Response) {
	t.Helper()

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, f.mcpURL(), strings.NewReader(body))
	require.NoError(t, err)

	if auth != "" {
		req.Header.Set("Authorization", auth)
	}

	resp := &http.Response{
		StatusCode: http.StatusUnauthorized,
		Header: http.Header{"Www-Authenticate": {
			fmt.Sprintf(`Bearer resource_metadata=%q`, f.ts.URL+"/.well-known/oauth-protected-resource/mcp"),
		}},
		Body:    io.NopCloser(strings.NewReader("")),
		Request: req,
	}

	return req, resp
}

// authorizeRequest runs h.Authorize for a 401 of a request to f with body
// that carried the Authorization header auth, on behalf of the local session
// ss.
func authorizeRequest(
	ctx context.Context,
	t *testing.T,
	h *serveHandler,
	f *fakeOAuthServer,
	ss *mcp.ServerSession,
	body, auth string,
) error {
	t.Helper()

	req, resp := unauthorizedRequest(ctx, t, f, body, auth) //nolint:bodyclose // Authorize closes the body.

	return h.Authorize(withDownstream(ctx, ss), req, resp)
}

// TestServeRetriesWithTokenOfFile verifies that a 401 of a request that
// carried another token than the token file holds, or no token, makes the
// transport retry the request with the token of the file. No sign-in
// starts.
func TestServeRetriesWithTokenOfFile(t *testing.T) {
	t.Parallel()

	f := newFakeOAuthServer(t, 3600)
	tokenFile := filepath.Join(t.TempDir(), "token.json")
	_, err := runLogin(t, f, tokenFile)
	require.NoError(t, err)

	h := newTestServeHandler(t, tokenFile)
	ss := urlElicitingSession(t)

	for _, auth := range []string{"", "Bearer stale"} {
		require.NoError(t, authorizeRequest(t.Context(), t, h, f, ss, callBody, auth), "authorization %q", auth)
	}

	assert.Nil(t, h.pending, "no sign-in must start")
	assert.Equal(t, 1, f.authorizeCount())

	// The file's own token got the 401, so the call needs a sign-in.
	tok := readSavedToken(t, tokenFile).Token.AccessToken

	var signIn *signInRequiredError

	require.ErrorAs(t, authorizeRequest(t.Context(), t, h, f, ss, callBody, "Bearer "+tok), &signIn)

	p := h.pending

	followSignIn(t, signIn.params)

	select {
	case <-p.done:
		require.NoError(t, p.err)
	case <-time.After(5 * time.Second):
		require.FailNow(t, "the sign-in did not end")
	}
}

// TestServeCancelBeforeSignInURL verifies that a call that the local client
// cancels before the authorization URL is known returns at once with the
// cancel.
func TestServeCancelBeforeSignInURL(t *testing.T) {
	t.Parallel()

	f := newFakeOAuthServer(t, 3600)
	h := newTestServeHandler(t, filepath.Join(t.TempDir(), "token.json"))
	ss := urlElicitingSession(t)

	// The sign-in never publishes its URL.
	p := &pendingSignIn{
		ready:    make(chan struct{}),
		done:     make(chan struct{}),
		sessions: map[*mcp.ServerSession]struct{}{},
	}
	h.pending = p

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	errc := make(chan error, 1)

	req, resp := unauthorizedRequest(ctx, t, f, callBody, "") //nolint:bodyclose // Authorize closes the body.

	go func() { errc <- h.Authorize(withDownstream(ctx, ss), req, resp) }()

	require.Eventually(t, func() bool {
		h.mu.Lock()
		defer h.mu.Unlock()

		_, joined := p.sessions[ss]

		return joined
	}, 5*time.Second, time.Millisecond)
	cancel()

	select {
	case err := <-errc:
		require.ErrorIs(t, err, context.Canceled)
	case <-time.After(5 * time.Second):
		require.FailNow(t, "Authorize did not return after the cancel")
	}
}

// TestServeAuthorizeWithoutWaiter verifies that a 401 of a message that no
// local client waits for neither starts a sign-in nor joins the one that
// runs.
func TestServeAuthorizeWithoutWaiter(t *testing.T) {
	t.Parallel()

	f := newFakeOAuthServer(t, 3600)
	ss := urlElicitingSession(t)

	tests := map[string]struct {
		body     string
		canceled bool
		err      error
	}{
		"notification":  {body: cancelBody, err: errNoUsableToken},
		"canceled call": {body: callBody, canceled: true, err: context.Canceled},
	}

	for name, tc := range tests {
		for _, running := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, sign-in running %t", name, running), func(t *testing.T) {
				t.Parallel()

				h := newTestServeHandler(t, filepath.Join(t.TempDir(), "token.json"))

				var pending *pendingSignIn

				if running {
					pending = &pendingSignIn{
						ready:    make(chan struct{}),
						done:     make(chan struct{}),
						sessions: map[*mcp.ServerSession]struct{}{},
					}
				}

				h.pending = pending

				ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
				defer cancel()

				if tc.canceled {
					cancel()
				}

				require.ErrorIs(t, authorizeRequest(ctx, t, h, f, ss, tc.body, ""), tc.err)

				h.mu.Lock()
				defer h.mu.Unlock()

				assert.Same(t, pending, h.pending)

				if running {
					assert.Empty(t, pending.sessions)
				}
			})
		}
	}
}

// TestServeSignInEndsBeforeURL verifies that a call that joins a sign-in
// that already ended never gets the URL of that sign-in. After a sign-in
// without an error, the transport retries the call. After a failed
// sign-in, the call fails with the error of the sign-in.
func TestServeSignInEndsBeforeURL(t *testing.T) {
	t.Parallel()

	f := newFakeOAuthServer(t, 3600)
	ss := urlElicitingSession(t)
	errSignIn := errors.New("sign-in refused")
	published := make(chan struct{})
	close(published)

	tests := map[string]struct {
		ready  chan struct{}
		elicit *mcp.ElicitParams
		err    error
	}{
		"without a URL": {ready: make(chan struct{})},
		"after the URL": {
			ready:  published,
			elicit: &mcp.ElicitParams{Mode: "url", URL: "http://127.0.0.1:1/", ElicitationID: "stale"},
		},
		"failed without a URL": {ready: make(chan struct{}), err: errSignIn},
		"failed after the URL": {
			ready:  published,
			elicit: &mcp.ElicitParams{Mode: "url", URL: "http://127.0.0.1:1/", ElicitationID: "stale"},
			err:    errSignIn,
		},
	}

	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			h := newTestServeHandler(t, filepath.Join(t.TempDir(), "token.json"))
			done := make(chan struct{})
			close(done)

			h.pending = &pendingSignIn{
				ready:    tc.ready,
				elicit:   tc.elicit,
				done:     done,
				err:      tc.err,
				sessions: map[*mcp.ServerSession]struct{}{},
			}

			err := authorizeRequest(t.Context(), t, h, f, ss, callBody, "")
			if tc.err == nil {
				require.NoError(t, err)

				return
			}

			require.ErrorIs(t, err, errSignIn)

			var signIn *signInRequiredError

			assert.NotErrorAs(t, err, &signIn)
		})
	}
}
