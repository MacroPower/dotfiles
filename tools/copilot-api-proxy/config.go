package main

import (
	"fmt"
	"os"
	"strings"

	"go.jacobcolvin.com/dotfiles/tools/copilot-api-proxy/auth"
)

// Config holds the proxy's runtime configuration, assembled from the
// environment by [Load].
type Config struct {
	// Models maps an Anthropic tier ("opus", "sonnet", "haiku", "default") to
	// the Copilot model id it is served by.
	Models map[string]string

	Editor auth.EditorHeaders

	ListenAddr string
	DataDir    string
	MasterKey  string
	APIBase    string

	// CopilotToken (GH_COPILOT_TOKEN) is an explicit GitHub token that overrides
	// the persisted login token. GitHubToken (GITHUB_TOKEN) is a last-resort
	// fallback used only when neither is set, because a generic GITHUB_TOKEN is
	// usually a PAT or gh-CLI token the Copilot exchange rejects. Precedence:
	// GH_COPILOT_TOKEN > login store > GITHUB_TOKEN.
	CopilotToken string
	GitHubToken  string

	// Control-plane auth endpoint overrides. Empty values keep the public
	// github.com defaults. GHEHost is a convenience that derives all three URLs
	// from a single GitHub Enterprise host; the per-URL overrides take
	// precedence over the derived values. See [Config.ResolveEndpoints].
	DeviceCodeURL   string
	AccessTokenURL  string
	CopilotTokenURL string
	GHEHost         string

	// AccountType selects the Copilot data-plane host by subscription tier:
	// individual, business, or enterprise (empty defaults to individual). See
	// [Config.AccountTypeBaseURL]. It does not affect the token exchange.
	AccountType string

	// LogLevel is debug|info|warn|error (default info). LogFile, when set,
	// receives JSON logs; otherwise serve and login log text to stderr and run
	// remains silent. See [newLogger].
	LogLevel string
	LogFile  string

	// BetaAllowPrefixes lists the Anthropic-Beta name prefixes forwarded
	// upstream. Copilot rejects unrecognized betas with a 400, so only betas
	// whose name begins with one of these prefixes are forwarded and the rest
	// are stripped (see [filterBetas]). Matching is by prefix because beta names
	// carry dated suffixes. Defaults to [defaultBetaAllowPrefixes];
	// COPILOT_BETA_ALLOW (comma-separated) replaces it.
	BetaAllowPrefixes []string
}

// Load reads configuration from the environment, applying defaults.
func Load() Config {
	def := auth.DefaultEditorHeaders()

	return Config{
		ListenAddr:   envOr("COPILOT_PROXY_ADDR", "127.0.0.1:9876"),
		DataDir:      os.Getenv("COPILOT_PROXY_DATA_DIR"),
		MasterKey:    os.Getenv("COPILOT_PROXY_MASTER_KEY"),
		CopilotToken: os.Getenv("GH_COPILOT_TOKEN"),
		GitHubToken:  os.Getenv("GITHUB_TOKEN"),
		APIBase:      os.Getenv("COPILOT_API_BASE"),

		DeviceCodeURL:   os.Getenv("COPILOT_DEVICE_CODE_URL"),
		AccessTokenURL:  os.Getenv("COPILOT_ACCESS_TOKEN_URL"),
		CopilotTokenURL: os.Getenv("COPILOT_TOKEN_URL"),
		GHEHost:         os.Getenv("COPILOT_GHE_HOST"),
		AccountType:     os.Getenv("COPILOT_ACCOUNT_TYPE"),
		LogLevel:        os.Getenv("COPILOT_PROXY_LOG_LEVEL"),
		LogFile:         os.Getenv("COPILOT_PROXY_LOG_FILE"),
		Models: map[string]string{
			"opus":    envOr("COPILOT_MODEL_OPUS", "claude-opus-5.5"),
			"sonnet":  envOr("COPILOT_MODEL_SONNET", "claude-sonnet-5.5"),
			"haiku":   envOr("COPILOT_MODEL_HAIKU", "claude-haiku-4.5"),
			"default": envOr("COPILOT_MODEL_DEFAULT", "claude-sonnet-5.5"),
		},
		BetaAllowPrefixes: betaAllowPrefixes(),
		Editor: auth.EditorHeaders{
			EditorVersion: envOr("COPILOT_EDITOR_VERSION", def.EditorVersion),
			PluginVersion: envOr("COPILOT_PLUGIN_VERSION", def.PluginVersion),
			UserAgent:     envOr("COPILOT_USER_AGENT", def.UserAgent),
			IntegrationID: envOr("COPILOT_INTEGRATION_ID", def.IntegrationID),
			APIVersion:    envOr("COPILOT_API_VERSION", def.APIVersion),
		},
	}
}

// ModelFor maps a requested Anthropic model name to a configured Copilot model
// id by tier. The tier is detected by substring; unrecognized names map to the
// default tier.
func (c Config) ModelFor(requested string) string {
	r := strings.ToLower(requested)
	switch {
	case strings.Contains(r, "opus"):
		return c.Models["opus"]
	case strings.Contains(r, "haiku"):
		return c.Models["haiku"]
	case strings.Contains(r, "sonnet"):
		return c.Models["sonnet"]
	default:
		return c.Models["default"]
	}
}

// ResolveEndpoints returns the auth endpoints to use, applying any overrides
// from the configuration over the public GitHub defaults. The boolean reports
// whether any override was applied, so callers can leave the defaults wired by
// [auth.NewManager] untouched when nothing changed.
//
// GHEHost derives all three URLs from a single GitHub Enterprise host; the
// per-URL overrides (DeviceCodeURL, AccessTokenURL, CopilotTokenURL) take
// precedence over the derived values.
func (c Config) ResolveEndpoints() (auth.Endpoints, bool) {
	ep := auth.DefaultEndpoints()
	changed := false

	if h := c.GHEHost; h != "" {
		ep.DeviceCode = "https://" + h + "/login/device/code"
		ep.AccessToken = "https://" + h + "/login/oauth/access_token"
		ep.CopilotToken = "https://api." + h + "/copilot_internal/v2/token"
		changed = true
	}

	if c.DeviceCodeURL != "" {
		ep.DeviceCode = c.DeviceCodeURL
		changed = true
	}

	if c.AccessTokenURL != "" {
		ep.AccessToken = c.AccessTokenURL
		changed = true
	}

	if c.CopilotTokenURL != "" {
		ep.CopilotToken = c.CopilotTokenURL
		changed = true
	}

	return ep, changed
}

// AccountTypeBaseURL maps [Config.AccountType] to its Copilot data-plane host,
// following the convention shared by the established proxies. An empty
// AccountType returns ("", nil), meaning "no account-type override"; an
// unrecognized value is an error so a typo never silently builds
// api.<typo>.githubcopilot.com. The returned host does not affect the token
// exchange, which is plan-independent.
func (c Config) AccountTypeBaseURL() (string, error) {
	switch strings.ToLower(strings.TrimSpace(c.AccountType)) {
	case "":
		return "", nil
	case "individual":
		return "https://api.githubcopilot.com", nil
	case "business":
		return "https://api.business.githubcopilot.com", nil
	case "enterprise":
		return "https://api.enterprise.githubcopilot.com", nil
	default:
		return "", fmt.Errorf(
			"invalid COPILOT_ACCOUNT_TYPE %q: want individual, business, or enterprise",
			c.AccountType,
		)
	}
}

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}

	return def
}

// betaAllowPrefixes returns the configured Anthropic-Beta allow prefixes,
// preferring a COPILOT_BETA_ALLOW override over the built-in default set.
func betaAllowPrefixes() []string {
	if v := os.Getenv("COPILOT_BETA_ALLOW"); v != "" {
		return splitList(v)
	}

	return defaultBetaAllowPrefixes
}

// splitList splits a comma-separated list into trimmed, non-empty tokens.
func splitList(s string) []string {
	var out []string

	for tok := range strings.SplitSeq(s, ",") {
		if tok = strings.TrimSpace(tok); tok != "" {
			out = append(out, tok)
		}
	}

	return out
}
