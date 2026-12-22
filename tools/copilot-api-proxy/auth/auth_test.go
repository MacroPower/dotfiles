package auth_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.jacobcolvin.com/dotfiles/tools/copilot-api-proxy/auth"
)

func TestManagerStartAndCurrent(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		status     int
		body       map[string]any
		wantErr    error
		wantBearer string
		wantBase   string
	}{
		"success with numeric expiry": {
			status: http.StatusOK,
			body: map[string]any{
				"token":      "tid=a",
				"expires_at": 9999999999,
				"refresh_in": 1500,
				"endpoints":  map[string]string{"api": "https://api.example.test"},
			},
			wantBearer: "tid=a",
			wantBase:   "https://api.example.test",
		},
		"success with string expiry and trailing slash": {
			status: http.StatusOK,
			body: map[string]any{
				"token":      "tid=b",
				"expires_at": "9999999999",
				"refresh_in": "1500",
				"endpoints":  map[string]string{"api": "https://api.example.test/"},
			},
			wantBearer: "tid=b",
			wantBase:   "https://api.example.test",
		},
		"unauthorized": {
			status:  http.StatusUnauthorized,
			body:    map[string]any{},
			wantErr: auth.ErrUnauthorized,
		},
		"not found maps to token-endpoint-not-found": {
			status:  http.StatusNotFound,
			body:    map[string]any{},
			wantErr: auth.ErrTokenEndpointNotFound,
		},
	}

	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, "token gh", r.Header.Get("Authorization"))
				assert.NotEmpty(t, r.Header.Get("Copilot-Integration-Id"))
				w.WriteHeader(tc.status)

				assert.NoError(t, json.NewEncoder(w).Encode(tc.body))
			}))
			defer srv.Close()

			m, err := auth.NewManager(
				auth.WithGitHubToken("gh"),
				auth.WithEndpoints(auth.Endpoints{CopilotToken: srv.URL}),
				auth.WithDataDir(t.TempDir()),
			)
			require.NoError(t, err)

			err = m.Start(t.Context())
			if tc.wantErr != nil {
				require.ErrorIs(t, err, tc.wantErr)

				return
			}

			require.NoError(t, err)

			tok, err := m.Current(t.Context())
			require.NoError(t, err)
			assert.Equal(t, tc.wantBearer, tok.Bearer)
			assert.Equal(t, tc.wantBase, tok.BaseURL)
		})
	}
}

func TestManagerStartTokenEndpointNotFoundNamesHost(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	m, err := auth.NewManager(
		auth.WithGitHubToken("gh"),
		auth.WithEndpoints(auth.Endpoints{CopilotToken: srv.URL}),
		auth.WithDataDir(t.TempDir()),
	)
	require.NoError(t, err)

	err = m.Start(t.Context())
	require.ErrorIs(t, err, auth.ErrTokenEndpointNotFound)
	// The message names the host that 404'd so a misrouted exchange is
	// diagnosable rather than indistinguishable from a rejected credential.
	assert.Contains(t, err.Error(), srv.URL)
}

func TestExchangeBaseURLPrecedence(t *testing.T) {
	t.Parallel()

	const exchangeHost = "https://api.example.test"

	tests := map[string]struct {
		override        string
		accountTypeBase string
		want            string
	}{
		"exchange endpoints when neither set": {"", "", exchangeHost},
		"account-type beats exchange": {
			"",
			"https://api.business.githubcopilot.com",
			"https://api.business.githubcopilot.com",
		},
		"override beats account-type": {
			"https://override.example",
			"https://api.business.githubcopilot.com",
			"https://override.example",
		},
	}

	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				assert.NoError(t, json.NewEncoder(w).Encode(map[string]any{
					"token":      "tid=x",
					"expires_at": 9999999999,
					"refresh_in": 1500,
					"endpoints":  map[string]string{"api": exchangeHost},
				}))
			}))
			defer srv.Close()

			opts := []auth.Option{
				auth.WithGitHubToken("gh"),
				auth.WithEndpoints(auth.Endpoints{CopilotToken: srv.URL}),
				auth.WithDataDir(t.TempDir()),
			}
			if tc.override != "" {
				opts = append(opts, auth.WithAPIBaseOverride(tc.override))
			}

			if tc.accountTypeBase != "" {
				opts = append(opts, auth.WithAccountTypeBase(tc.accountTypeBase))
			}

			m, err := auth.NewManager(opts...)
			require.NoError(t, err)
			require.NoError(t, m.Start(t.Context()))

			tok, err := m.Current(t.Context())
			require.NoError(t, err)
			assert.Equal(t, tc.want, tok.BaseURL)
		})
	}
}

func TestManagerTokenPrecedence(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		explicit string // WithGitHubToken (GH_COPILOT_TOKEN)
		fallback string // WithFallbackGitHubToken (GITHUB_TOKEN)
		stored   string // persisted login token
		wantAuth string
	}{
		"explicit beats store and fallback": {"ghu_explicit", "ghu_fallback", "ghu_stored", "token ghu_explicit"},
		"store beats fallback":              {"", "ghu_fallback", "ghu_stored", "token ghu_stored"},
		"fallback when nothing else":        {"", "ghu_fallback", "", "token ghu_fallback"},
	}

	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			var gotAuth string

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				gotAuth = r.Header.Get("Authorization")

				assert.NoError(t, json.NewEncoder(w).Encode(map[string]any{
					"token":      "tid=x",
					"expires_at": 9999999999,
					"refresh_in": 1500,
					"endpoints":  map[string]string{"api": "https://api.example.test"},
				}))
			}))
			defer srv.Close()

			dir := t.TempDir()
			if tc.stored != "" {
				require.NoError(t, auth.SaveGitHubToken(dir, tc.stored))
			}

			opts := []auth.Option{
				auth.WithEndpoints(auth.Endpoints{CopilotToken: srv.URL}),
				auth.WithDataDir(dir),
			}
			if tc.explicit != "" {
				opts = append(opts, auth.WithGitHubToken(tc.explicit))
			}

			if tc.fallback != "" {
				opts = append(opts, auth.WithFallbackGitHubToken(tc.fallback))
			}

			m, err := auth.NewManager(opts...)
			require.NoError(t, err)
			require.NoError(t, m.Start(t.Context()))
			assert.Equal(t, tc.wantAuth, gotAuth)
		})
	}
}

func TestManagerStartWithoutToken(t *testing.T) {
	t.Parallel()

	m, err := auth.NewManager(auth.WithDataDir(t.TempDir()))
	require.NoError(t, err)
	require.ErrorIs(t, m.Start(t.Context()), auth.ErrNoGitHubToken)
}

func TestForceRefreshCoalesces(t *testing.T) {
	t.Parallel()

	var calls atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		assert.NoError(t, json.NewEncoder(w).Encode(map[string]any{
			"token":      "tid=" + strconv.Itoa(int(n)),
			"expires_at": 9999999999,
			"refresh_in": 100000,
			"endpoints":  map[string]string{"api": "https://api.example.test"},
		}))
	}))
	defer srv.Close()

	m, err := auth.NewManager(
		auth.WithGitHubToken("gh"),
		auth.WithEndpoints(auth.Endpoints{CopilotToken: srv.URL}),
		auth.WithDataDir(t.TempDir()),
	)
	require.NoError(t, err)
	require.NoError(t, m.Start(t.Context())) // first exchange

	first, err := m.Current(t.Context())
	require.NoError(t, err)

	var wg sync.WaitGroup

	for range 20 {
		wg.Go(func() {
			_, err := m.ForceRefresh(t.Context(), first.Bearer)
			assert.NoError(t, err)
		})
	}

	wg.Wait()

	// One exchange at Start; the 20-way concurrent herd produces exactly one
	// more because the stale-bearer compare short-circuits the rest.
	assert.Equal(t, int32(2), calls.Load())
}
