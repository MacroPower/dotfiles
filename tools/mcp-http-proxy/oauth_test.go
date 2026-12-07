package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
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
			body, _ := io.ReadAll(r.Body)
			r.Body = io.NopCloser(bytes.NewReader(body))
			tok := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
			if bytes.Contains(body, []byte(`"method":"tools/call"`)) && !f.accepts(tok) {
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
	_ = json.NewEncoder(w).Encode(v)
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
	if err := r.ParseForm(); err != nil {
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
	_ = resp.Body.Close()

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
		_ = run(ctx, args, runOptions{stdio: localSrv})
	}()

	connectCtx, cancelConnect := context.WithTimeout(ctx, 10*time.Second)
	defer cancelConnect()
	client := mcp.NewClient(&mcp.Implementation{Name: "local-test-client", Version: "v0.0.1"}, nil)
	cs, err := client.Connect(connectCtx, localCli, nil)
	require.NoError(t, err)
	t.Cleanup(func() {
		_ = cs.Close()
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

// TestServeWithoutToken verifies that serve mode without a token file fails
// tools/call fast with the hint to run login, and does not start a sign-in.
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
	// expired, so this token stays valid for 3 seconds.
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
