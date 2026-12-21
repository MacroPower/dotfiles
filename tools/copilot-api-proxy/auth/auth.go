package auth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	defaultClientID = "Iv1.b507a08c87ecfe98"
	defaultScope    = "read:user"

	defaultDeviceCodeURL   = "https://github.com/login/device/code"
	defaultAccessTokenURL  = "https://github.com/login/oauth/access_token"
	defaultCopilotTokenURL = "https://api.github.com/copilot_internal/v2/token"

	// fallbackAPIBase is used only when the token exchange omits endpoints.api
	// and no override is configured. The exchange response is authoritative.
	fallbackAPIBase = "https://api.githubcopilot.com"

	// freshnessWindow is the slack before a token's stated expiry within which
	// it is treated as stale, so a token is never handed out moments before it
	// would expire mid-request.
	freshnessWindow = 60 * time.Second

	// fallbackRefresh is used when the exchange omits refresh_in.
	fallbackRefresh = 25 * time.Minute

	// minRefreshInterval floors the proactive refresh cadence so a short or
	// past-due refresh_in cannot spin the refresh loop.
	minRefreshInterval = 30 * time.Second
)

// Sentinel errors.
var (
	// ErrNoGitHubToken indicates no GitHub OAuth token is available; the login
	// subcommand must be run first.
	ErrNoGitHubToken = errors.New("no github token")

	// ErrUnauthorized indicates the GitHub token was rejected by Copilot's
	// token endpoint (revoked, or the account lacks a Copilot seat).
	ErrUnauthorized = errors.New("github token rejected by copilot")

	// ErrTokenEndpointNotFound indicates the Copilot token-exchange endpoint
	// returned 404. The token host is typically wrong for the account: a
	// Copilot Business/Enterprise seat or a GitHub Enterprise host whose token
	// endpoint is not api.github.com, or an account with no active Copilot seat.
	// It is kept distinct from [ErrUnauthorized] so a misrouted exchange is not
	// mistaken for a rejected credential.
	ErrTokenEndpointNotFound = errors.New("copilot token endpoint not found")
)

// EditorHeaders are the static editor-identification headers Copilot requires
// on every request. The exact values are not load-bearing across a wide range
// of versions, but the set must be present or the edge rejects the request.
type EditorHeaders struct {
	EditorVersion string
	PluginVersion string
	UserAgent     string
	IntegrationID string
	APIVersion    string
}

// DefaultEditorHeaders returns a working set of editor headers.
func DefaultEditorHeaders() EditorHeaders {
	return EditorHeaders{
		EditorVersion: "vscode/1.104.3",
		PluginVersion: "copilot-chat/0.26.7",
		UserAgent:     "GitHubCopilotChat/0.26.7",
		IntegrationID: "vscode-chat",
		APIVersion:    "2025-04-01",
	}
}

// Apply sets the editor headers on h, leaving any field with an empty value
// to its default.
func (e EditorHeaders) Apply(h http.Header) {
	d := DefaultEditorHeaders()
	h.Set("Editor-Version", orDefault(e.EditorVersion, d.EditorVersion))
	h.Set("Editor-Plugin-Version", orDefault(e.PluginVersion, d.PluginVersion))
	h.Set("User-Agent", orDefault(e.UserAgent, d.UserAgent))
	h.Set("Copilot-Integration-Id", orDefault(e.IntegrationID, d.IntegrationID))
	h.Set("X-GitHub-Api-Version", orDefault(e.APIVersion, d.APIVersion))
}

// Endpoints are the GitHub and Copilot auth URLs. Override for GitHub
// Enterprise; the zero value uses the public defaults.
type Endpoints struct {
	DeviceCode   string
	AccessToken  string
	CopilotToken string
}

// DefaultEndpoints returns the public GitHub/Copilot auth URLs.
func DefaultEndpoints() Endpoints {
	return Endpoints{
		DeviceCode:   defaultDeviceCodeURL,
		AccessToken:  defaultAccessTokenURL,
		CopilotToken: defaultCopilotTokenURL,
	}
}

// CopilotToken is a resolved short-lived session token and the plan-specific
// API base URL it is valid against.
type CopilotToken struct {
	Bearer    string
	BaseURL   string
	ExpiresAt time.Time
	RefreshAt time.Time
}

func (t CopilotToken) fresh(now time.Time) bool {
	return t.Bearer != "" && now.Before(t.ExpiresAt.Add(-freshnessWindow))
}

// Option configures a [Manager] or [Login]. The available options are:
//   - [WithGitHubToken]
//   - [WithFallbackGitHubToken]
//   - [WithDataDir]
//   - [WithHTTPClient]
//   - [WithEndpoints]
//   - [WithEditorHeaders]
//   - [WithAPIBaseOverride]
//   - [WithAccountTypeBase]
//   - [WithLogger]
type Option func(*options)

type options struct {
	githubToken     string
	fallbackToken   string
	dataDir         string
	client          *http.Client
	clientID        string
	scope           string
	endpoints       Endpoints
	editor          EditorHeaders
	apiBaseOverride string
	accountTypeBase string
	logger          *slog.Logger
}

// WithGitHubToken supplies the GitHub OAuth token directly, taking precedence
// over the token store. It is an [Option].
func WithGitHubToken(tok string) Option { return func(o *options) { o.githubToken = tok } }

// WithFallbackGitHubToken supplies a GitHub OAuth token used only when no
// [WithGitHubToken] is given and the token store is empty. It exists so a
// generic ambient GITHUB_TOKEN remains a last resort rather than shadowing the
// token minted by [Login]. It is an [Option].
func WithFallbackGitHubToken(tok string) Option { return func(o *options) { o.fallbackToken = tok } }

// WithDataDir sets the directory used to load and persist the GitHub token. It
// is an [Option].
func WithDataDir(dir string) Option { return func(o *options) { o.dataDir = dir } }

// WithHTTPClient sets the client used for auth requests. It is an [Option].
func WithHTTPClient(c *http.Client) Option { return func(o *options) { o.client = c } }

// WithEndpoints overrides the GitHub/Copilot auth URLs. It is an [Option].
func WithEndpoints(e Endpoints) Option { return func(o *options) { o.endpoints = e } }

// WithEditorHeaders overrides the editor identification headers. It is an
// [Option].
func WithEditorHeaders(e EditorHeaders) Option { return func(o *options) { o.editor = e } }

// WithAPIBaseOverride forces the upstream base URL instead of reading it from
// the token exchange. It is an [Option].
func WithAPIBaseOverride(base string) Option { return func(o *options) { o.apiBaseOverride = base } }

// WithAccountTypeBase sets the data-plane base URL derived from the Copilot
// account type (individual/business/enterprise). It is consulted only when no
// [WithAPIBaseOverride] is set, and takes precedence over the exchange's
// endpoints.api so a plan tier can steer traffic to the per-plan host. It is
// an [Option].
func WithAccountTypeBase(base string) Option { return func(o *options) { o.accountTypeBase = base } }

// WithLogger sets the logger used for the token lifecycle (exchange, refresh,
// device flow). Defaults to a discarding logger. It is an [Option].
func WithLogger(l *slog.Logger) Option { return func(o *options) { o.logger = l } }

func newOptions(opts ...Option) options {
	o := options{
		client:    &http.Client{Timeout: 30 * time.Second},
		clientID:  defaultClientID,
		scope:     defaultScope,
		endpoints: DefaultEndpoints(),
		editor:    DefaultEditorHeaders(),
		logger:    slog.New(slog.DiscardHandler),
	}
	for _, fn := range opts {
		fn(&o)
	}
	if o.client == nil {
		o.client = &http.Client{Timeout: 30 * time.Second}
	}
	if o.logger == nil {
		o.logger = slog.New(slog.DiscardHandler)
	}
	return o
}

// Manager owns one GitHub account's credentials and keeps the Copilot session
// token fresh. It is safe for concurrent use.
type Manager struct {
	client          *http.Client
	clientID        string
	endpoints       Endpoints
	editor          EditorHeaders
	apiBaseOverride string
	accountTypeBase string
	ghToken         string
	tokenSource     string
	log             *slog.Logger

	// refreshMu serializes token exchanges so concurrent callers coalesce.
	refreshMu sync.Mutex

	mu      sync.RWMutex
	current CopilotToken
}

// NewManager constructs a Manager. If no token is supplied via
// [WithGitHubToken], it is loaded from the data directory.
func NewManager(opts ...Option) (*Manager, error) {
	o := newOptions(opts...)

	dir := o.dataDir
	if dir == "" {
		d, err := DefaultDataDir()
		if err != nil {
			return nil, err
		}
		dir = d
	}

	// Precedence: an explicit token (GH_COPILOT_TOKEN) wins, then the persisted
	// login token, then a generic fallback (GITHUB_TOKEN). The fallback ranks
	// last so an ambient GITHUB_TOKEN -- usually a PAT or gh-CLI token the
	// exchange rejects -- never shadows the token minted by Login.
	tok, source := strings.TrimSpace(o.githubToken), "gh_copilot_token"
	if tok == "" {
		if stored, err := LoadGitHubToken(dir); err == nil && stored != "" {
			tok, source = stored, "login_store"
		}
	}
	if tok == "" {
		if fb := strings.TrimSpace(o.fallbackToken); fb != "" {
			tok, source = fb, "github_token"
		}
	}
	if tok == "" {
		source = ""
	}

	return &Manager{
		client:          o.client,
		clientID:        o.clientID,
		endpoints:       o.endpoints,
		editor:          o.editor,
		apiBaseOverride: o.apiBaseOverride,
		accountTypeBase: o.accountTypeBase,
		ghToken:         tok,
		tokenSource:     source,
		log:             o.logger,
	}, nil
}

// Start performs the initial token exchange and launches the background
// refresh loop, which runs until ctx is cancelled. It returns
// [ErrNoGitHubToken] if no GitHub token is configured.
func (m *Manager) Start(ctx context.Context) error {
	if m.ghToken == "" {
		return ErrNoGitHubToken
	}
	m.log.Debug("starting token manager", "token_endpoint", m.endpoints.CopilotToken, "token_source", m.tokenSource)
	// Only a ghu_ device-flow token is reliably accepted by the exchange; a
	// gho_ (gh CLI) or PAT typically 404s/403s. Surface a likely mismatch so a
	// shadowing GITHUB_TOKEN is diagnosable rather than a bare 404.
	if !strings.HasPrefix(m.ghToken, "ghu_") {
		m.log.Warn("github token is not a ghu_ device-flow token; the copilot exchange usually rejects other kinds",
			"token_source", m.tokenSource, "token_kind", tokenKind(m.ghToken))
	}
	if _, err := m.doRefresh(ctx, ""); err != nil {
		return err
	}
	go m.refreshLoop(ctx)
	return nil
}

// Current returns a valid session token and base URL, refreshing on demand if
// the cached token is within the freshness window.
func (m *Manager) Current(ctx context.Context) (CopilotToken, error) {
	m.mu.RLock()
	cur := m.current
	m.mu.RUnlock()
	if cur.fresh(time.Now()) {
		return cur, nil
	}
	return m.doRefresh(ctx, cur.Bearer)
}

// ForceRefresh mints a new session token after an upstream rejection. If
// another caller already replaced stale, its result is returned without a new
// exchange.
func (m *Manager) ForceRefresh(ctx context.Context, stale string) (CopilotToken, error) {
	return m.doRefresh(ctx, stale)
}

// doRefresh exchanges the GitHub token for a session token under refreshMu. If
// stale is non-empty and the current bearer no longer equals it, another
// caller already refreshed and that token is returned instead.
func (m *Manager) doRefresh(ctx context.Context, stale string) (CopilotToken, error) {
	m.refreshMu.Lock()
	defer m.refreshMu.Unlock()

	if stale != "" {
		m.mu.RLock()
		cur := m.current
		m.mu.RUnlock()
		// Coalesce only if a peer already minted a different, still-fresh token;
		// otherwise fall through and exchange so a forced refresh always yields a
		// usable token.
		if cur.Bearer != stale && cur.fresh(time.Now()) {
			m.log.Debug("reusing token minted by concurrent refresh")
			return cur, nil
		}
	}

	tok, err := m.exchange(ctx)
	if err != nil {
		return CopilotToken{}, err
	}

	m.mu.Lock()
	m.current = tok
	m.mu.Unlock()
	return tok, nil
}

func (m *Manager) refreshLoop(ctx context.Context) {
	for {
		m.mu.RLock()
		refreshAt := m.current.RefreshAt
		m.mu.RUnlock()

		d := time.Until(refreshAt)
		if d < minRefreshInterval {
			d = minRefreshInterval
		}

		m.log.Debug("scheduling token refresh", "in_seconds", int(d.Seconds()))
		timer := time.NewTimer(d)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}

		if _, err := m.doRefresh(ctx, ""); err != nil {
			m.log.Warn("proactive token refresh unsuccessful; will retry", "error", err)
			select {
			case <-ctx.Done():
				return
			case <-time.After(30 * time.Second):
			}
		}
	}
}

// tokenResponse is the Copilot token-exchange response. expires_at and
// refresh_in may be encoded as numbers or strings, so they decode via
// [jsonInt].
type tokenResponse struct {
	Token     string  `json:"token"`
	ExpiresAt jsonInt `json:"expires_at"`
	RefreshIn jsonInt `json:"refresh_in"`
	Endpoints struct {
		API string `json:"api"`
	} `json:"endpoints"`
}

func (m *Manager) exchange(ctx context.Context) (CopilotToken, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, m.endpoints.CopilotToken, nil)
	if err != nil {
		return CopilotToken{}, fmt.Errorf("build token request: %w", err)
	}
	req.Header.Set("Authorization", "token "+m.ghToken)
	req.Header.Set("Accept", "application/json")
	m.editor.Apply(req.Header)

	m.log.Debug("exchanging github token for copilot session token", "url", m.endpoints.CopilotToken)

	resp, err := m.client.Do(req)
	if err != nil {
		return CopilotToken{}, fmt.Errorf("exchange token: %w", err)
	}
	defer resp.Body.Close()

	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))

	if resp.StatusCode != http.StatusOK {
		// Surface the upstream status and body: the body of a 401/404 is the
		// signal that distinguishes a missing seat from a misrouted host.
		m.log.Warn("copilot token exchange returned non-ok status",
			"status", resp.StatusCode,
			"url", m.endpoints.CopilotToken,
			"body", truncate(strings.TrimSpace(string(body)), 256))
	}

	switch {
	case resp.StatusCode == http.StatusUnauthorized:
		return CopilotToken{}, fmt.Errorf("%w: status %d", ErrUnauthorized, resp.StatusCode)
	case resp.StatusCode == http.StatusNotFound:
		return CopilotToken{}, fmt.Errorf("%w: GET %s returned 404; for a Copilot Business/Enterprise or GitHub Enterprise account set COPILOT_TOKEN_URL (or COPILOT_GHE_HOST) to the correct token host, and verify an active Copilot seat", ErrTokenEndpointNotFound, m.endpoints.CopilotToken)
	case resp.StatusCode != http.StatusOK:
		return CopilotToken{}, fmt.Errorf("exchange token: status %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}

	var tr tokenResponse
	if err := json.Unmarshal(body, &tr); err != nil {
		return CopilotToken{}, fmt.Errorf("decode token response: %w", err)
	}
	if tr.Token == "" {
		return CopilotToken{}, errors.New("token exchange returned empty token")
	}

	now := time.Now()

	refreshIn := time.Duration(tr.RefreshIn) * time.Second
	if refreshIn <= 0 {
		refreshIn = fallbackRefresh
	}
	refreshAt := now.Add(refreshIn - freshnessWindow)
	if !refreshAt.After(now) {
		refreshAt = now.Add(time.Second)
	}

	expiresAt := time.Unix(int64(tr.ExpiresAt), 0)
	if tr.ExpiresAt == 0 || expiresAt.Before(now) {
		expiresAt = now.Add(refreshIn)
	}

	base := m.apiBaseOverride
	source := "override"
	if base == "" && m.accountTypeBase != "" {
		base, source = m.accountTypeBase, "account-type"
	}
	if base == "" {
		base, source = tr.Endpoints.API, "exchange"
	}
	if base == "" {
		base, source = fallbackAPIBase, "fallback"
	}
	base = strings.TrimRight(base, "/")

	// base_url and its source are the first thing to check when an account
	// authenticates but requests 404: a "fallback" source on a Business or
	// Enterprise account means the exchange omitted endpoints.api and traffic
	// is heading to the wrong host.
	m.log.Info("minted copilot session token",
		"base_url", base,
		"base_url_source", source,
		"expires_at", expiresAt.UTC().Format(time.RFC3339),
		"refresh_at", refreshAt.UTC().Format(time.RFC3339))

	return CopilotToken{
		Bearer:    tr.Token,
		BaseURL:   base,
		ExpiresAt: expiresAt,
		RefreshAt: refreshAt,
	}, nil
}

// tokenKind returns the GitHub token's type prefix (ghu_, gho_, ghp_,
// github_pat_, ...) for logging, so a wrong token is identifiable without
// exposing the secret itself.
func tokenKind(tok string) string {
	for _, p := range []string{"github_pat_", "ghu_", "gho_", "ghp_", "ghs_", "ghr_"} {
		if strings.HasPrefix(tok, p) {
			return p
		}
	}
	return "unknown"
}

// truncate shortens s to at most n bytes, appending an ellipsis marker when it
// trims, so logged response bodies remain bounded.
func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}

// jsonInt decodes a JSON value that may be a number or a numeric string.
type jsonInt int64

func (n *jsonInt) UnmarshalJSON(b []byte) error {
	s := strings.Trim(string(b), `"`)
	if s == "" || s == "null" {
		*n = 0
		return nil
	}
	v, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return fmt.Errorf("parse int %q: %w", s, err)
	}
	*n = jsonInt(v)
	return nil
}

func orDefault(v, def string) string {
	if v == "" {
		return def
	}
	return v
}
