package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/oauthex"
	"golang.org/x/oauth2"
)

// serveRedirectURL is the redirect URL of the serve-mode handler. Serve mode
// never completes a sign-in, but [auth.NewAuthorizationCodeHandler] requires
// a redirect URL.
const serveRedirectURL = "http://127.0.0.1/"

// oauthHTTPTimeout bounds each request to the protected resource metadata,
// the authorization server, and the token endpoint. The SDK's transport holds
// a lock while it refreshes a token. Without the bound, a token endpoint that
// never answers stalls every later request to the upstream.
const oauthHTTPTimeout = 30 * time.Second

// loginTimeout bounds how long `login` waits for the browser to return to the
// callback listener.
const loginTimeout = 10 * time.Minute

var (
	errFlagRequired   = errors.New("missing required flag")
	errFlagEmpty      = errors.New("flag is empty after environment expansion")
	errFlagNeedsOAuth = errors.New("flag requires --oauth-client-id")
	errAuthHeader     = errors.New(
		"--header Authorization conflicts with --oauth-client-id, because the header replaces the OAuth token",
	)
	errNoUsableToken    = errors.New("no usable OAuth token")
	errAuthorizeDenied  = errors.New("authorization server refused the sign-in")
	errTokenFileMissing = errors.New("sign-in did not write the token file")
)

// oauthFlags registers the OAuth flags that serve mode and `login` share.
type oauthFlags struct {
	clientID     string
	clientSecret string
	tokenFile    string
	scopes       multiFlag
}

// register adds the OAuth flags to fs.
func (f *oauthFlags) register(fs *flag.FlagSet) {
	fs.StringVar(
		&f.clientID,
		"oauth-client-id",
		"",
		"pre-registered OAuth client ID; turns OAuth on (expanded with os.ExpandEnv)",
	)
	fs.StringVar(&f.clientSecret, "oauth-client-secret", "", "OAuth client secret (expanded with os.ExpandEnv)")
	fs.StringVar(
		&f.tokenFile,
		"oauth-token-file",
		"",
		"path of the saved OAuth token (required with --oauth-client-id)",
	)
	fs.Var(
		&f.scopes,
		"oauth-scope",
		"OAuth scope to request (repeatable; replaces the scopes that the server advertises)",
	)
}

// oauthConfig is the resolved OAuth configuration of one run.
type oauthConfig struct {
	clientID     string
	clientSecret string
	tokenFile    string
	scopes       []string
}

// resolve checks the parsed flags of fs and expands the client ID and secret.
// The second result is false when args lack --oauth-client-id, which turns
// OAuth off.
func (f *oauthFlags) resolve(fs *flag.FlagSet) (*oauthConfig, bool, error) {
	set := map[string]bool{}
	fs.Visit(func(fl *flag.Flag) { set[fl.Name] = true })

	if !set["oauth-client-id"] {
		for _, name := range []string{"oauth-client-secret", "oauth-token-file", "oauth-scope"} {
			if set[name] {
				return nil, false, fmt.Errorf("%w: --%s", errFlagNeedsOAuth, name)
			}
		}

		return nil, false, nil
	}

	cfg := &oauthConfig{
		clientID:     os.ExpandEnv(f.clientID),
		clientSecret: os.ExpandEnv(f.clientSecret),
		tokenFile:    f.tokenFile,
		scopes:       f.scopes,
	}
	if cfg.clientID == "" {
		return nil, true, fmt.Errorf("%w: --oauth-client-id", errFlagEmpty)
	}
	if cfg.clientSecret == "" {
		return nil, true, fmt.Errorf("%w: --oauth-client-secret", errFlagEmpty)
	}
	if cfg.tokenFile == "" {
		return nil, true, fmt.Errorf("%w: --oauth-token-file", errFlagRequired)
	}

	return cfg, true, nil
}

// handlerConfig returns the parts of an [auth.AuthorizationCodeHandlerConfig]
// that serve mode and `login` share. client carries every request to the
// protected resource metadata, the authorization server, and the token
// endpoint, so --header values never reach them.
func (c *oauthConfig) handlerConfig(store *tokenStore, client *http.Client) *auth.AuthorizationCodeHandlerConfig {
	cfg := &auth.AuthorizationCodeHandlerConfig{
		PreregisteredClient: &oauthex.ClientCredentials{
			ClientID:         c.clientID,
			ClientSecretAuth: &oauthex.ClientSecretAuth{ClientSecret: c.clientSecret},
		},
		Client: client,
		// Many authorization servers issue a refresh token only for the
		// offline_access scope. The SDK requests it when the server
		// advertises it.
		RequestRefreshToken: true,
		NewTokenSource: func(ctx context.Context, cfg *oauth2.Config, tok *oauth2.Token) (oauth2.TokenSource, error) {
			return store.saving(cfg, cfg.TokenSource(ctx, tok)), nil
		},
	}
	if len(c.scopes) > 0 {
		scopes := append([]string(nil), c.scopes...)
		cfg.ScopeFilter = func([]string) []string { return append([]string(nil), scopes...) }
	}
	return cfg
}

// newServeHandler builds the OAuth handler of serve mode. Serve mode reads
// the token from the token file and refreshes it, but never signs in,
// because the proxy runs without a terminal. When the upstream asks for a
// sign-in, the request fails with an error that names the `login` command.
func newServeHandler(c *oauthConfig) (*auth.AuthorizationCodeHandler, error) {
	client := &http.Client{Timeout: oauthHTTPTimeout}
	store := &tokenStore{path: c.tokenFile}
	cfg := c.handlerConfig(store, client)
	cfg.RedirectURL = serveRedirectURL
	cfg.AuthorizationCodeFetcher = func(context.Context, *auth.AuthorizationArgs) (*auth.AuthorizationResult, error) {
		return nil, fmt.Errorf(
			"%w in %s, so run \"mcp-http-proxy login\" with the same --url and --oauth-* flags in a terminal",
			errNoUsableToken,
			c.tokenFile,
		)
	}
	cfg.InitialTokenSource = &fileTokenSource{
		store:        store,
		clientID:     c.clientID,
		clientSecret: c.clientSecret,
		client:       client,
	}
	h, err := auth.NewAuthorizationCodeHandler(cfg)
	if err != nil {
		return nil, fmt.Errorf("creating OAuth handler: %w", err)
	}
	return h, nil
}

// savedToken is the JSON content of the token file.
type savedToken struct {
	// Token is the access token and the refresh token.
	Token *oauth2.Token `json:"token"`
	// ClientID is the OAuth client that the token belongs to. A proxy with
	// another --oauth-client-id ignores the file.
	ClientID string `json:"client_id"`
	// TokenURL is the token endpoint that refreshes the token. The proxy
	// stores it because a refresh at startup comes before any discovery.
	TokenURL string `json:"token_url"`
	// AuthStyle is how the client authenticates to the token endpoint.
	AuthStyle oauth2.AuthStyle `json:"auth_style"`
}

// tokenStore reads and writes the token file.
type tokenStore struct {
	path string
}

// load reads the token file. The second result describes the file that load
// read. It is non-nil whenever the read succeeded, even when the content does
// not decode.
func (s *tokenStore) load() (*savedToken, os.FileInfo, error) {
	f, err := os.Open(s.path)
	if err != nil {
		return nil, nil, fmt.Errorf("reading token file: %w", err)
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return nil, nil, fmt.Errorf("reading token file: %w", err)
	}
	data, err := io.ReadAll(f)
	if err != nil {
		return nil, nil, fmt.Errorf("reading token file: %w", err)
	}
	var st savedToken
	if err := json.Unmarshal(data, &st); err != nil {
		return nil, info, fmt.Errorf("decoding token file %s: %w", s.path, err)
	}
	return &st, info, nil
}

// save writes st to a temporary file next to the token file and renames it
// over the token file. Several proxies can refresh the same token at the same
// time, and the rename keeps every reader on a whole file. The result
// describes the file that save wrote.
func (s *tokenStore) save(st *savedToken) (os.FileInfo, error) {
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("encoding token: %w", err)
	}
	dir := filepath.Dir(s.path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("creating token dir: %w", err)
	}
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(s.path)+".*")
	if err != nil {
		return nil, fmt.Errorf("creating token file: %w", err)
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return nil, fmt.Errorf("setting token file mode: %w", err)
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return nil, fmt.Errorf("writing token file: %w", err)
	}
	// The rename keeps the inode, the size, and the modification time, so
	// this result also describes the token file after the rename.
	info, err := tmp.Stat()
	if err != nil {
		_ = tmp.Close()
		return nil, fmt.Errorf("writing token file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return nil, fmt.Errorf("writing token file: %w", err)
	}
	if err := os.Rename(tmp.Name(), s.path); err != nil {
		return nil, fmt.Errorf("replacing token file: %w", err)
	}
	return info, nil
}

// saving wraps base in a token source that writes the token file each time
// base returns an access token other than the last one written.
func (s *tokenStore) saving(cfg *oauth2.Config, base oauth2.TokenSource) *savingTokenSource {
	return &savingTokenSource{
		store: s,
		base:  base,
		saved: savedToken{
			ClientID:  cfg.ClientID,
			TokenURL:  cfg.Endpoint.TokenURL,
			AuthStyle: cfg.Endpoint.AuthStyle,
		},
	}
}

// savingTokenSource is the [oauth2.TokenSource] of `login`. It writes each
// new token to the token file.
type savingTokenSource struct {
	store *tokenStore
	base  oauth2.TokenSource
	// last is the access token that the file holds. mu guards it.
	last string
	// saved holds the fields of the token file other than the token.
	saved savedToken
	mu    sync.Mutex
}

// Token returns the token of the wrapped source and writes it to the token
// file when its access token changed.
func (s *savingTokenSource) Token() (*oauth2.Token, error) {
	tok, err := s.base.Token()
	if err != nil {
		return nil, fmt.Errorf("getting OAuth token: %w", err)
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if tok.AccessToken == s.last {
		return tok, nil
	}
	st := s.saved
	st.Token = tok
	if _, err := s.store.save(&st); err != nil {
		return nil, err
	}
	s.last = tok.AccessToken
	return tok, nil
}

// fileTokenSource is the serve-mode [oauth2.TokenSource]. Before each token
// it checks whether the token file changed since its last read or write.
// When the file holds a newer token of this client, such as the token of a
// later `login`, the source switches to it. A running proxy then uses that
// token on its next request, without a restart. The source refreshes an
// expired token and writes the new one to the file, but it does not write
// over a newer grant that another `login` wrote meanwhile.
//
// When it has no usable token, Token returns an error that wraps an
// [*oauth2.RetrieveError] with the code invalid_grant. The SDK's transport
// then sends the request without an Authorization header. The upstream's 401
// reaches the handler's sign-in path, which fails with the hint to run
// `login`.
type fileTokenSource struct {
	store  *tokenStore
	client *http.Client
	// src refreshes tok, or is nil when the source has no usable token.
	src oauth2.TokenSource
	// tok is the last token that src returned or that the file held.
	tok *oauth2.Token
	// seen describes the token file at the last read or write of this
	// source, or is nil.
	seen         os.FileInfo
	clientID     string
	clientSecret string
	// written is the access token that the file held at the last read or
	// write of this source.
	written string
	// rejected is the last refresh token that the token endpoint refused.
	rejected string
	// saved holds the fields of the token file other than the token.
	saved savedToken
	// mu guards every field above.
	mu sync.Mutex
}

// Token returns a valid token. It refreshes an expired token, and it reads
// the file again when the file changed, when the source does not hold a
// usable token, or when the refresh token stops working.
func (s *fileTokenSource) Token() (*oauth2.Token, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.src != nil {
		s.sync()
	}
	if s.src != nil && s.tok.RefreshToken == "" && !s.tok.Valid() {
		// The access token expired, and the source cannot refresh it.
		s.src = nil
	}
	if s.src == nil {
		s.reload()
		if s.src == nil {
			return nil, s.noToken()
		}
	}

	tok, err := s.next()
	if err == nil || !isInvalidGrant(err) {
		return tok, err
	}
	s.rejected = s.tok.RefreshToken
	s.src = nil
	s.reload()
	if s.src == nil {
		return nil, fmt.Errorf("refreshing OAuth token: %w", err)
	}
	return s.next()
}

// next returns the token of src and writes it to the file when src
// refreshed it. When the file holds a newer token by then, next uses that
// token and leaves the file as it is.
func (s *fileTokenSource) next() (*oauth2.Token, error) {
	for attempt := 0; ; attempt++ {
		tok, err := s.src.Token()
		if err != nil {
			return nil, fmt.Errorf("getting OAuth token: %w", err)
		}
		s.tok = tok
		if tok.AccessToken == s.written {
			return tok, nil
		}
		// A `login` might have written a newer grant during the refresh.
		if attempt == 0 && s.sync() {
			continue
		}
		st := s.saved
		st.Token = tok
		info, err := s.store.save(&st)
		if err != nil {
			return nil, err
		}
		s.seen = info
		s.written = tok.AccessToken
		return tok, nil
	}
}

// sync reads the token file when it changed since the last read or write of
// this source, and switches to its token when the token is newer than tok.
// It reports whether it switched.
func (s *fileTokenSource) sync() bool {
	info, err := os.Stat(s.store.path)
	if err != nil {
		s.seen = nil
		return false
	}
	if s.seen != nil && os.SameFile(s.seen, info) && s.seen.Size() == info.Size() &&
		s.seen.ModTime().Equal(info.ModTime()) {
		return false
	}
	st, info, err := s.store.load()
	s.seen = info
	if err != nil || !s.newer(st) {
		return false
	}

	s.use(st)
	return true
}

// reload reads the token file and switches to its token when the token is
// usable. A missing or unreadable file, or a token that the source cannot
// use, leaves src nil.
func (s *fileTokenSource) reload() {
	st, info, err := s.store.load()
	s.seen = info
	if err != nil || !s.usable(st) {
		return
	}

	s.use(st)
}

// usable reports whether st holds a token of this client that is valid or
// that the source can refresh.
func (s *fileTokenSource) usable(st *savedToken) bool {
	if st.ClientID != s.clientID || st.TokenURL == "" || st.Token == nil {
		return false
	}
	tok := st.Token
	return tok.Valid() || (tok.RefreshToken != "" && tok.RefreshToken != s.rejected)
}

// newer reports whether st holds a token that the source should switch to:
// a usable token with another refresh token than tok, or a valid token with
// another access token than tok.
func (s *fileTokenSource) newer(st *savedToken) bool {
	if !s.usable(st) {
		return false
	}
	tok := st.Token
	if s.tok == nil {
		return true
	}
	if tok.RefreshToken != "" && tok.RefreshToken != s.tok.RefreshToken && tok.RefreshToken != s.rejected {
		return true
	}
	return tok.AccessToken != s.tok.AccessToken && tok.Valid()
}

// use switches the source to the token of st.
func (s *fileTokenSource) use(st *savedToken) {
	cfg := &oauth2.Config{
		ClientID:     s.clientID,
		ClientSecret: s.clientSecret,
		Endpoint:     oauth2.Endpoint{TokenURL: st.TokenURL, AuthStyle: st.AuthStyle},
	}
	// golang.org/x/oauth2 keeps this context for every later refresh, so it
	// must outlive any one request.
	ctx := context.WithValue(context.Background(), oauth2.HTTPClient, s.client)
	s.src = cfg.TokenSource(ctx, st.Token)
	s.tok = st.Token
	s.written = st.Token.AccessToken
	s.saved = savedToken{ClientID: s.clientID, TokenURL: st.TokenURL, AuthStyle: st.AuthStyle}
}

// noToken returns the error for a missing token. It wraps an invalid_grant
// [*oauth2.RetrieveError], which makes the SDK send the request without an
// Authorization header.
func (s *fileTokenSource) noToken() error {
	return fmt.Errorf("%w in %s: %w", errNoUsableToken, s.store.path, &oauth2.RetrieveError{ErrorCode: "invalid_grant"})
}

// isInvalidGrant reports whether err carries the invalid_grant code of RFC
// 6749 section 5.2.
func isInvalidGrant(err error) bool {
	var re *oauth2.RetrieveError
	return errors.As(err, &re) && re.ErrorCode == "invalid_grant"
}

// loginOptions holds the dependencies of [login] that a test replaces.
type loginOptions struct {
	// stderr receives the authorization URL and the result.
	stderr io.Writer
	// open, when non-nil, is called with the authorization URL after login
	// prints it. A test follows the URL here in place of a person.
	open func(ctx context.Context, url string) error
}

// login runs the `login` subcommand. It signs in to the authorization server
// of --url in a browser and writes the token file that serve mode reads.
func login(ctx context.Context, args []string, opts loginOptions) error {
	fs := flag.NewFlagSet("mcp-http-proxy login", flag.ContinueOnError)
	fs.SetOutput(opts.stderr)
	rawURL := fs.String("url", "", "upstream Streamable HTTP MCP endpoint")
	var of oauthFlags
	of.register(fs)
	if err := fs.Parse(args); err != nil {
		return fmt.Errorf("parsing flags: %w", err)
	}
	if *rawURL == "" {
		return errors.New("--url is required")
	}
	oc, enabled, err := of.resolve(fs)
	if err != nil {
		return err
	}
	if !enabled {
		return fmt.Errorf("%w: --oauth-client-id", errFlagRequired)
	}

	ln, err := (&net.ListenConfig{}).Listen(ctx, "tcp", "127.0.0.1:0")
	if err != nil {
		return fmt.Errorf("listening for the OAuth redirect: %w", err)
	}
	results := make(chan callbackResult, 1)
	srv := &http.Server{
		Handler:           callbackHandler(results),
		ReadHeaderTimeout: 10 * time.Second,
	}

	go func() { _ = srv.Serve(ln) }()
	defer func() { _ = srv.Close() }()

	store := &tokenStore{path: oc.tokenFile}
	cfg := oc.handlerConfig(store, &http.Client{Timeout: oauthHTTPTimeout})
	cfg.RedirectURL = fmt.Sprintf("http://%s/", ln.Addr().String())
	cfg.AuthorizationCodeFetcher = func(ctx context.Context, args *auth.AuthorizationArgs) (*auth.AuthorizationResult, error) {
		authURL, err := offlineAuthURL(args.URL)
		if err != nil {
			return nil, err
		}
		_, _ = fmt.Fprintf(opts.stderr, "Open this URL in a browser to sign in:\n\n%s\n\n", authURL)
		if opts.open != nil {
			if err := opts.open(ctx, authURL); err != nil {
				return nil, fmt.Errorf("opening authorization URL: %w", err)
			}
		}

		select {
		case res := <-results:
			return res.result, res.err
		case <-ctx.Done():
			return nil, fmt.Errorf("waiting for the OAuth redirect: %w", ctx.Err())
		}
	}
	h, err := auth.NewAuthorizationCodeHandler(cfg)
	if err != nil {
		return fmt.Errorf("creating OAuth handler: %w", err)
	}

	ctx, cancel := context.WithTimeout(ctx, loginTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, *rawURL, http.NoBody)
	if err != nil {
		return fmt.Errorf("building request for %s: %w", *rawURL, err)
	}
	// A synthetic 401 without a challenge makes the handler discover the
	// protected resource metadata from the path of --url. Authorize closes
	// the body, so it must not be nil.
	resp := &http.Response{
		StatusCode: http.StatusUnauthorized,
		Header:     http.Header{},
		Body:       http.NoBody,
		Request:    req,
	}
	if err := h.Authorize(ctx, req, resp); err != nil {
		return fmt.Errorf("signing in: %w", err)
	}
	if _, err := os.Stat(oc.tokenFile); err != nil {
		return fmt.Errorf("%w: %w", errTokenFileMissing, err)
	}
	_, _ = fmt.Fprintf(opts.stderr, "Saved the OAuth token to %s\n", oc.tokenFile)
	return nil
}

// offlineAuthURL adds access_type=offline and prompt=consent to an
// authorization URL. Google issues a refresh token only for offline access,
// and prompt=consent makes it issue a new refresh token on a repeat sign-in.
func offlineAuthURL(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return "", fmt.Errorf("parsing authorization URL: %w", err)
	}
	q := u.Query()
	q.Set("access_type", "offline")
	q.Set("prompt", "consent")
	u.RawQuery = q.Encode()
	return u.String(), nil
}

// callbackResult is what the redirect listener received.
type callbackResult struct {
	result *auth.AuthorizationResult
	err    error
}

// callbackHandler serves the redirect of the authorization server. It sends
// the first response that carries a code or an error to results.
func callbackHandler(results chan<- callbackResult) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		q := r.URL.Query()
		var res callbackResult
		switch {
		case q.Get("error") != "":
			res.err = fmt.Errorf("%w: %s: %s", errAuthorizeDenied, q.Get("error"), q.Get("error_description"))
			http.Error(w, "Sign-in failed: "+q.Get("error")+". You can close this tab.", http.StatusBadRequest)

		case q.Get("code") != "":
			res.result = &auth.AuthorizationResult{
				Code:  q.Get("code"),
				State: q.Get("state"),
				Iss:   q.Get("iss"),
			}
			_, _ = io.WriteString(w, "Signed in. You can close this tab.\n")

		default:
			http.Error(w, "The redirect does not carry a code.", http.StatusBadRequest)
			return
		}

		select {
		case results <- res:
		default:
		}
	})
}
