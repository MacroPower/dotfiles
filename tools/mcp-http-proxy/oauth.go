package main

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/modelcontextprotocol/go-sdk/oauthex"
	"golang.org/x/oauth2"
)

// serveRedirectURL is the redirect URL of the serve-mode handler that cannot
// sign in. That handler never completes a sign-in, but
// [auth.NewAuthorizationCodeHandler] requires a redirect URL.
const serveRedirectURL = "http://127.0.0.1/"

// oauthHTTPTimeout bounds each request to the protected resource metadata,
// the authorization server, and the token endpoint. The SDK's transport holds
// a lock while it refreshes a token. Without the bound, a token endpoint that
// never answers stalls every later request to the upstream.
const oauthHTTPTimeout = 30 * time.Second

// loginTimeout bounds how long `login`, and a sign-in of serve mode, wait for
// the browser to return to the callback listener.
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

// serveHandler is the [auth.OAuthHandler] of serve mode. It reads the token
// from the token file and refreshes it. The upstream might ask for a sign-in
// during a tools/call of a local client that declares URL elicitation and
// that waits for the result. The handler then starts a background sign-in,
// and the call fails with a URLElicitationRequired error that carries the
// authorization URL. The local client shows the URL and retries the call
// after the user signs in. A call that the client canceled fails with the
// error of its context. Every other request that needs a sign-in fails with
// an error that names the `login` command.
type serveHandler struct {
	config *oauthConfig
	client *http.Client
	store  *tokenStore
	logger *slog.Logger
	// tokens is the token source of every request.
	tokens *fileTokenSource
	// fallback is the handler of a request that cannot sign in. It fails
	// with the hint to run `login`.
	fallback *auth.AuthorizationCodeHandler
	// pending is the sign-in that runs, or nil. Concurrent calls without a
	// token share it.
	pending *pendingSignIn
	// mu guards pending and the sessions of each sign-in.
	mu sync.Mutex
}

// pendingSignIn is a sign-in of serve mode that runs in the background.
type pendingSignIn struct {
	// ready closes when the authorization URL is known. elicit then holds
	// the URL-mode elicitation that sends the user to that URL.
	ready  chan struct{}
	elicit *mcp.ElicitParams
	// done closes when the sign-in ends. err then holds its result.
	done chan struct{}
	err  error
	// sessions are the local sessions whose calls got elicit. Each of them
	// gets notifications/elicitation/complete after the sign-in saves the
	// token.
	sessions map[*mcp.ServerSession]struct{}
}

// signInRequiredError reports that a call must wait for the user to sign in
// at the URL of params.
type signInRequiredError struct {
	params *mcp.ElicitParams
}

func (e *signInRequiredError) Error() string {
	return "the upstream requires a sign-in at " + e.params.URL
}

// rpcError returns the URLElicitationRequired error (-32042) that the proxy
// sends to the local client in place of e.
func (e *signInRequiredError) rpcError() error {
	return mcp.URLElicitationRequiredError( //nolint:wrapcheck // The local client reads the code and the data of this error.
		[]*mcp.ElicitParams{e.params},
	)
}

// newServeHandler builds the OAuth handler of serve mode. It logs the end of
// each sign-in to logger.
func newServeHandler(c *oauthConfig, logger *slog.Logger) (*serveHandler, error) {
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
	fallback, err := auth.NewAuthorizationCodeHandler(cfg)
	if err != nil {
		return nil, fmt.Errorf("creating OAuth handler: %w", err)
	}

	return &serveHandler{
		config: c,
		client: client,
		store:  store,
		logger: logger,
		tokens: &fileTokenSource{
			store:        store,
			clientID:     c.clientID,
			clientSecret: c.clientSecret,
			client:       client,
		},
		fallback: fallback,
	}, nil
}

// TokenSource returns the source that reads the token file.
func (h *serveHandler) TokenSource(context.Context) (oauth2.TokenSource, error) {
	return h.tokens, nil
}

// Authorize handles a 401 or 403 of the upstream. The token file might hold
// another token than the one that req carried, such as the token of a
// sign-in that ended after the transport sent req. Authorize then returns
// nil, and the transport retries req with that token.
//
// Otherwise, for a call of a local client that declares URL elicitation,
// Authorize starts a sign-in or joins the one that runs. It returns a
// [*signInRequiredError] as soon as the authorization URL is known, so it
// never waits for the user. When ctx already ended, nobody waits for the
// call, and Authorize returns the error of ctx without a sign-in. Every
// other message fails with the hint to run `login`. Such a message can come
// from the same local client, because the SDK sends the
// notifications/cancelled of a call with the context values of that call.
//
// When ctx comes from [authFailureMiddleware], Authorize stores its error for
// [authFailureTransport] and returns nil.
func (h *serveHandler) Authorize(ctx context.Context, req *http.Request, resp *http.Response) error {
	err := h.authorize(ctx, req, resp)

	f, ok := ctx.Value(authFailureKey{}).(*authFailure)
	if err == nil || !ok {
		return err
	}

	f.err.Store(&err)

	return nil
}

// authorize does the work of [serveHandler.Authorize] and returns its error.
func (h *serveHandler) authorize(ctx context.Context, req *http.Request, resp *http.Response) error {
	ss := downstreamFrom(ctx)
	_, callErr := requestCall(req)

	h.mu.Lock()

	if h.tokenChanged(req) { //nolint:contextcheck // A refresh outlives the request that needs it.
		h.mu.Unlock()
		discardBody(ctx, h.logger, resp)

		return nil
	}

	if ss == nil || !elicitsURL(ss) || callErr != nil {
		h.mu.Unlock()

		return h.fallback.Authorize(ctx, req, resp) //nolint:wrapcheck // The error already names the login command.
	}

	if ctx.Err() != nil {
		h.mu.Unlock()
		discardBody(ctx, h.logger, resp)

		return fmt.Errorf("starting the sign-in: %w", ctx.Err())
	}

	p := h.pending
	if p == nil {
		p = h.startSignIn(req, resp) //nolint:contextcheck // The sign-in outlives the call.
		h.pending = p
	}

	p.sessions[ss] = struct{}{}
	h.mu.Unlock()
	discardBody(ctx, h.logger, resp)

	select {
	case <-p.ready:
	case <-p.done:
	case <-ctx.Done():
		return fmt.Errorf("starting the sign-in: %w", ctx.Err())
	}

	select {
	case <-p.done:
		// The sign-in ended before the call got the URL. Without an error,
		// the token file holds the new token, or the 403 did not ask for a
		// sign-in, so the transport retries req.
		if p.err != nil {
			return fmt.Errorf("signing in: %w", p.err)
		}

		return nil

	default:
		return &signInRequiredError{params: p.elicit}
	}
}

// authFailure carries the error of [serveHandler.Authorize] to
// [authFailureTransport], which fails the retry of the request with it.
//
// The SDK's transport closes the upstream session when Authorize returns an
// error after the context of the request ended. A local client that cancels a
// call during Authorize would then break every later call of its session. An
// error of the retry fails only the request.
//
// The error also fails the notifications/cancelled that the SDK sends for a
// canceled call. The upstream rejected that call, so it has nothing to
// cancel. An upstream that wants a token for the notification answers it with
// a 401, and Authorize would then run again for the abandoned call.
type authFailure struct {
	err atomic.Pointer[error]
}

// authFailureKey is the context key of the [*authFailure] of a request.
type authFailureKey struct{}

// authFailureMiddleware is a sending middleware that gives each request and
// each notification of the upstream session an [*authFailure]. The SDK sends
// the notifications/cancelled of a call with the context of that call, so the
// two share one [*authFailure].
func authFailureMiddleware(next mcp.MethodHandler) mcp.MethodHandler {
	return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
		return next(context.WithValue(ctx, authFailureKey{}, &authFailure{}), method, req)
	}
}

// authFailureTransport fails every request whose [*authFailure] holds an
// error of [serveHandler.Authorize], and sends every other request through
// base.
type authFailureTransport struct {
	base http.RoundTripper
}

// RoundTrip implements [http.RoundTripper].
func (t *authFailureTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	f, ok := req.Context().Value(authFailureKey{}).(*authFailure)
	if !ok {
		return t.base.RoundTrip(req) //nolint:wrapcheck // A RoundTripper returns the error of its base as is.
	}

	authErr := f.err.Load()
	if authErr == nil {
		return t.base.RoundTrip(req) //nolint:wrapcheck // A RoundTripper returns the error of its base as is.
	}

	if req.Body != nil {
		return nil, errors.Join(*authErr, req.Body.Close())
	}

	return nil, *authErr
}

// tokenChanged reports whether the token file holds a usable token other
// than the one that req carried.
func (h *serveHandler) tokenChanged(req *http.Request) bool {
	tok, err := h.tokens.Token()
	return err == nil && req.Header.Get("Authorization") != "Bearer "+tok.AccessToken
}

// startSignIn starts a sign-in for the 401 or 403 resp of req, and returns
// it. The sign-in outlives the call that started it. So it runs on copies of
// req and resp that hold neither the context of the call nor the body of
// resp.
func (h *serveHandler) startSignIn(req *http.Request, resp *http.Response) *pendingSignIn {
	p := &pendingSignIn{
		ready:    make(chan struct{}),
		done:     make(chan struct{}),
		sessions: map[*mcp.ServerSession]struct{}{},
	}

	ctx, cancel := context.WithTimeout(context.Background(), loginTimeout)
	r := req.Clone(ctx)
	r.Body = http.NoBody
	rs := &http.Response{
		StatusCode: resp.StatusCode,
		Header:     resp.Header.Clone(),
		Body:       http.NoBody,
		Request:    r,
	}

	go func() {
		defer cancel()

		h.finish(p, h.signIn(ctx, p, r, rs)) //nolint:contextcheck // The notifications outlive the sign-in.
	}()

	return p
}

// signIn runs the sign-in p for the 401 or 403 resp of req. It publishes the
// authorization URL in p. Then it waits until ctx ends for the browser to
// return to a listener on a loopback port, and it writes the token file.
func (h *serveHandler) signIn(ctx context.Context, p *pendingSignIn, req *http.Request, resp *http.Response) error {
	ln, err := (&net.ListenConfig{}).Listen(ctx, "tcp", "127.0.0.1:0")
	if err != nil {
		return fmt.Errorf("listening for the OAuth redirect: %w", err)
	}

	results := make(chan callbackResult, 1)
	srv := &http.Server{
		Handler:           callbackHandler(results),
		ReadHeaderTimeout: 10 * time.Second,
	}

	stop := startCallback(srv, ln)

	defer func() {
		stopErr := stop()
		if stopErr != nil {
			h.logger.WarnContext(ctx, "stopping the OAuth redirect listener", slog.Any("error", stopErr))
		}
	}()

	cfg := h.config.handlerConfig(h.store, h.client)
	cfg.RedirectURL = fmt.Sprintf("http://%s/", ln.Addr().String())
	cfg.AuthorizationCodeFetcher = func(ctx context.Context, args *auth.AuthorizationArgs) (*auth.AuthorizationResult, error) {
		authURL, err := offlineAuthURL(args.URL)
		if err != nil {
			return nil, err
		}

		p.elicit = &mcp.ElicitParams{
			Mode:          "url",
			Message:       fmt.Sprintf("Sign in to %s to let mcp-http-proxy call its tools.", req.URL.Host),
			URL:           authURL,
			ElicitationID: rand.Text(),
		}
		close(p.ready)

		select {
		case res := <-results:
			return res.result, res.err
		case <-ctx.Done():
			return nil, fmt.Errorf("waiting for the OAuth redirect: %w", ctx.Err())
		}
	}

	signer, err := auth.NewAuthorizationCodeHandler(cfg)
	if err != nil {
		return fmt.Errorf("creating OAuth handler: %w", err)
	}

	err = signer.Authorize(ctx, req, resp)
	if err != nil {
		return err //nolint:wrapcheck // Authorize wraps the error.
	}

	// The token source of signer writes the token file on its first token.
	// It is nil when signer returned for a 403 without a sign-in.
	ts, err := signer.TokenSource(ctx)
	if err != nil || ts == nil {
		return err //nolint:wrapcheck // TokenSource wraps the error.
	}

	_, err = ts.Token()

	return err //nolint:wrapcheck // The saving token source wraps the error.
}

// finish ends the sign-in p with err. After a sign-in that saved a token, it
// sends notifications/elicitation/complete to each local session whose call
// got the authorization URL.
func (h *serveHandler) finish(p *pendingSignIn, err error) {
	h.mu.Lock()

	h.pending = nil
	p.err = err
	close(p.done)

	sessions := slices.Collect(maps.Keys(p.sessions))
	h.mu.Unlock()

	if err != nil {
		h.logger.Error("sign-in failed", slog.String("error", err.Error()))

		return
	}

	if p.elicit == nil {
		return
	}

	h.logger.Info("signed in", slog.String("token_file", h.store.path))

	for _, ss := range sessions {
		ctx, cancel := context.WithTimeout(context.Background(), oauthHTTPTimeout)

		notifyErr := ss.NotifyElicitationComplete(
			ctx,
			&mcp.ElicitationCompleteParams{ElicitationID: p.elicit.ElicitationID},
		)
		if notifyErr != nil {
			h.logger.WarnContext(ctx, "notifying a local session of the sign-in", slog.Any("error", notifyErr))
		}

		cancel()
	}
}

// discardBody reads the rest of the body of resp and closes it, so that the
// transport can reuse the connection. It logs each error at debug level,
// because a failed read or close costs only the connection.
func discardBody(ctx context.Context, logger *slog.Logger, resp *http.Response) {
	_, err := io.Copy(io.Discard, resp.Body)
	if err != nil {
		logger.DebugContext(ctx, "draining response body", slog.Any("error", err))
	}

	err = resp.Body.Close()
	if err != nil {
		logger.DebugContext(ctx, "closing response body", slog.Any("error", err))
	}
}

// startCallback serves srv on ln until the function that it returns
// closes srv. That function waits until the serve ends, and it returns
// the error of the close and the error of the serve other than
// [http.ErrServerClosed].
func startCallback(srv *http.Server, ln net.Listener) func() error {
	errc := make(chan error, 1)

	go func() { errc <- srv.Serve(ln) }()

	return func() error {
		closeErr := srv.Close()

		serveErr := <-errc
		if errors.Is(serveErr, http.ErrServerClosed) {
			serveErr = nil
		}

		return errors.Join(closeErr, serveErr)
	}
}

// elicitsURL reports whether the local session ss declares URL elicitation.
// Such a client handles a URLElicitationRequired error.
func elicitsURL(ss *mcp.ServerSession) bool {
	ip := ss.InitializeParams()

	return ip != nil && ip.Capabilities != nil && ip.Capabilities.Elicitation != nil &&
		ip.Capabilities.Elicitation.URL != nil
}

// downstreamKey is the context key of the local session that made a call.
type downstreamKey struct{}

// withDownstream returns ctx with the local session ss, so that a sign-in
// during the call can send the authorization URL to ss.
func withDownstream(ctx context.Context, ss *mcp.ServerSession) context.Context {
	return context.WithValue(ctx, downstreamKey{}, ss)
}

// downstreamFrom returns the local session that [withDownstream] stored in
// ctx, or nil.
func downstreamFrom(ctx context.Context) *mcp.ServerSession {
	ss, ok := ctx.Value(downstreamKey{}).(*mcp.ServerSession)
	if !ok {
		return nil
	}

	return ss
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

	// load opened the file only to read it, so a failed close loses no data.
	defer f.Close() //nolint:errcheck // See above.

	info, err := f.Stat()
	if err != nil {
		return nil, nil, fmt.Errorf("reading token file: %w", err)
	}

	data, err := io.ReadAll(f)
	if err != nil {
		return nil, nil, fmt.Errorf("reading token file: %w", err)
	}

	var st savedToken

	err = json.Unmarshal(data, &st)
	if err != nil {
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

	err = os.MkdirAll(dir, 0o700)
	if err != nil {
		return nil, fmt.Errorf("creating token dir: %w", err)
	}

	tmp, err := os.CreateTemp(dir, "."+filepath.Base(s.path)+".*")
	if err != nil {
		return nil, fmt.Errorf("creating token file: %w", err)
	}

	// After the rename, the temporary file does not exist, so the remove
	// fails. Before the rename, nothing can act on a failed remove.
	defer os.Remove(tmp.Name()) //nolint:errcheck // See above.

	err = tmp.Chmod(0o600)
	if err != nil {
		return nil, errors.Join(fmt.Errorf("setting token file mode: %w", err), tmp.Close())
	}

	_, err = tmp.Write(data)
	if err != nil {
		return nil, errors.Join(fmt.Errorf("writing token file: %w", err), tmp.Close())
	}

	// The rename keeps the inode, the size, and the modification time, so
	// this result also describes the token file after the rename.
	info, err := tmp.Stat()
	if err != nil {
		return nil, errors.Join(fmt.Errorf("writing token file: %w", err), tmp.Close())
	}

	err = tmp.Close()
	if err != nil {
		return nil, fmt.Errorf("writing token file: %w", err)
	}

	err = os.Rename(tmp.Name(), s.path)
	if err != nil {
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

// savingTokenSource is the [oauth2.TokenSource] of `login` and of a sign-in
// of serve mode. It writes each new token to the token file.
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

	_, err = s.store.save(&st)
	if err != nil {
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
// reaches [serveHandler.Authorize], which signs in or fails with the hint to
// run `login`.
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

	err := fs.Parse(args)
	if err != nil {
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

	stop := startCallback(srv, ln)
	err = loginSignIn(ctx, oc, *rawURL, ln, results, opts)

	return errors.Join(err, stop())
}

// loginSignIn signs in to the authorization server of rawURL for
// [login]. The redirect of the authorization server reaches ln, and its
// handler sends the result to results.
func loginSignIn(
	ctx context.Context,
	oc *oauthConfig,
	rawURL string,
	ln net.Listener,
	results <-chan callbackResult,
	opts loginOptions,
) error {
	store := &tokenStore{path: oc.tokenFile}
	cfg := oc.handlerConfig(store, &http.Client{Timeout: oauthHTTPTimeout})
	cfg.RedirectURL = fmt.Sprintf("http://%s/", ln.Addr().String())
	cfg.AuthorizationCodeFetcher = func(ctx context.Context, args *auth.AuthorizationArgs) (*auth.AuthorizationResult, error) {
		authURL, err := offlineAuthURL(args.URL)
		if err != nil {
			return nil, err
		}

		_, err = fmt.Fprintf(opts.stderr, "Open this URL in a browser to sign in:\n\n%s\n\n", authURL)
		if err != nil {
			return nil, fmt.Errorf("printing authorization URL: %w", err)
		}

		if opts.open != nil {
			err := opts.open(ctx, authURL)
			if err != nil {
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

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, rawURL, http.NoBody)
	if err != nil {
		return fmt.Errorf("building request for %s: %w", rawURL, err)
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
	err = h.Authorize(ctx, req, resp)
	if err != nil {
		return fmt.Errorf("signing in: %w", err)
	}

	_, err = os.Stat(oc.tokenFile)
	if err != nil {
		return fmt.Errorf("%w: %w", errTokenFileMissing, err)
	}

	_, err = fmt.Fprintf(opts.stderr, "Saved the OAuth token to %s\n", oc.tokenFile)
	if err != nil {
		return fmt.Errorf("printing the token file: %w", err)
	}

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
// the first response that carries a code or an error to results. The receiver
// closes the server when the sign-in ends, so the handler answers the browser
// before it sends the result.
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
			answerCallback(w, http.StatusBadRequest, "Sign-in failed: "+q.Get("error")+". You can close this tab.\n")

		case q.Get("code") != "":
			res.result = &auth.AuthorizationResult{
				Code:  q.Get("code"),
				State: q.Get("state"),
				Iss:   q.Get("iss"),
			}

			answerCallback(w, http.StatusOK, "Signed in. You can close this tab.\n")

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

// answerCallback writes a plain text response and flushes it. The
// Content-Length completes the response at the flush, so a close of the
// server after answerCallback returns does not cut it.
func answerCallback(w http.ResponseWriter, status int, text string) {
	h := w.Header()
	h.Set("Content-Type", "text/plain; charset=utf-8")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Length", strconv.Itoa(len(text)))
	w.WriteHeader(status)

	// The redirect already carried the result of the sign-in, so a failed
	// write to the browser does not change it. The response is plain text, so
	// the browser does not run markup in it.
	_, _ = io.WriteString(w, text)            //nolint:errcheck,gosec // See above.
	_ = http.NewResponseController(w).Flush() //nolint:errcheck // See above.
}
