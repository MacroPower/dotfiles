// Integration tests for the [Dev] module. Individual tests are annotated
// with +check so `dagger check -m toolchains/dev/tests` runs them all
// concurrently.
//
// Security invariant: no test in this module should use
// InsecureRootCapabilities or ExperimentalPrivilegedNesting.
// These options bypass container sandboxing and are only appropriate
// for interactive use (Dev terminal). Adding either to a test
// function requires explicit security review justification.

package main

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sync/errgroup"

	"dagger/tests/internal/dagger"
)

const (
	// hmBin is the stable path to home-manager managed binaries.
	hmBin = "/home/dev/.local/state/home-manager/gcroots/current-home/home-path/bin"

	// homeDir is the home directory for the dev container user.
	homeDir = "/home/dev"

	// sandboxUID is the user ID that terrarium init drops to ahead of
	// the sandboxed process.
	sandboxUID = "1000"

	// sandboxGID is the group ID that terrarium init drops to ahead of
	// the sandboxed process.
	sandboxGID = "1000"

	// terrariumConfigPath is the XDG config path where terrarium
	// looks for its configuration YAML.
	terrariumConfigPath = homeDir + "/.config/terrarium/config.yaml"

	// claudeStateDir is the mount point of the claude-state cache
	// volume, which holds the state of Claude Code.
	claudeStateDir = "/claude-state"

	// commandHistoryDir is the mount point of the cache volume that
	// holds the shell history.
	commandHistoryDir = "/commandhistory"

	// anthropicDomain is the domain of the Anthropic API.
	anthropicDomain = "anthropic.com"

	// githubDomain is the domain of GitHub.
	githubDomain = "github.com"

	// terrariumBin is the program that configures and starts the
	// sandbox.
	terrariumBin = "terrarium"

	// generateSubcommand is the terrarium subcommand that writes the
	// config files of the sandbox.
	generateSubcommand = "generate"

	// initSubcommand is the terrarium subcommand that starts the
	// sandbox and runs a command in it.
	initSubcommand = "init"

	// containerInitBin is the runtime init script of the shell image,
	// which prepares the persisted state and then runs its arguments.
	containerInitBin = "container-init"

	// setprivBin is the program that runs a command as another user.
	setprivBin = "setpriv"

	// mkdirCmd is the program that creates a directory.
	mkdirCmd = "mkdir"

	// testCmd is the program that checks the type of a file.
	testCmd = "test"

	// whichCmd is the program that finds a command on PATH.
	whichCmd = "which"
)

// Tests provides integration tests for the [Dev] module.
type Tests struct{}

// configFile creates a dagger.File from an inline YAML string, used to
// pass sandbox configs in tests.
func configFile(yaml string) *dagger.File {
	return dag.CurrentModule().Source().
		WithNewFile("config.yaml", yaml).
		File("config.yaml")
}

// allDomainsYAML is an egress rule with all default domains for testing.
const allDomainsYAML = `egress:
  - toCIDRSet:
      - cidr: 0.0.0.0/0
        except:
          - 10.0.0.0/8
          - 172.16.0.0/12
          - 192.168.0.0/16
          - 169.254.0.0/16
          - 100.64.0.0/10
      - cidr: "::/0"
        except:
          - "fc00::/7"
          - "fe80::/10"
    toFQDNs:
      - matchName: "anthropic.com"
      - matchPattern: "*.anthropic.com"
      - matchName: "kagi.com"
      - matchPattern: "*.kagi.com"
      - matchName: "github.com"
      - matchPattern: "*.github.com"
      - matchName: "githubusercontent.com"
      - matchPattern: "*.githubusercontent.com"
      - matchName: "api.githubcopilot.com"
      - matchName: "golang.org"
      - matchPattern: "*.golang.org"
      - matchName: "go.dev"
      - matchPattern: "*.go.dev"
      - matchName: "gopkg.in"
      - matchName: "go.googlesource.com"
      - matchName: "cs.opensource.google"
      - matchName: "dl.google.com"
      - matchName: "packages.cloud.google.com"
      - matchName: "repo1.maven.org"
      - matchName: "repo.maven.apache.org"
      - matchName: "nixos.org"
      - matchPattern: "*.nixos.org"
      - matchName: "registry.npmjs.org"
      - matchName: "pypi.org"
      - matchPattern: "*.pypi.org"
      - matchName: "files.pythonhosted.org"
      - matchName: "crates.io"
      - matchPattern: "*.crates.io"
      - matchName: "rust-lang.org"
      - matchPattern: "*.rust-lang.org"
      - matchName: "releases.hashicorp.com"
      - matchName: "registry.terraform.io"
`

// All runs every test that carries +check in parallel.
// [Tests.TestAggregates] fails when a test with that pragma is missing
// here.
func (m *Tests) All(ctx context.Context) error {
	eg, ctx := errgroup.WithContext(ctx)

	eg.Go(m.TestAggregates)
	eg.Go(func() error { return m.TestDevBase(ctx) })
	eg.Go(func() error { return m.TestDevBaseEnv(ctx) })
	eg.Go(func() error { return m.TestDevBaseKagiKey(ctx) })
	eg.Go(func() error { return m.TestDevBaseShellConfig(ctx) })
	eg.Go(func() error { return m.TestDevBaseNoBuildArtifacts(ctx) })
	eg.Go(func() error { return m.TestDevBaseClaudeState(ctx) })
	eg.Go(func() error { return m.TestDevBaseMcpSync(ctx) })
	eg.Go(func() error { return m.TestDevBaseKrewPlugins(ctx) })
	eg.Go(func() error { return m.TestSandboxBase(ctx) })
	eg.Go(func() error { return m.TestSandboxStateVolumes(ctx) })
	eg.Go(func() error { return m.TestSandboxPersistedState(ctx) })
	eg.Go(func() error { return m.TestSandboxHistoryLink(ctx) })
	eg.Go(func() error { return m.TestSandboxLockedVolumes(ctx) })
	eg.Go(func() error { return m.TestSandboxFreshState(ctx) })
	eg.Go(func() error { return m.TestSandboxKrewPlugins(ctx) })
	eg.Go(func() error { return m.TestSandboxKrewRoot(ctx) })
	eg.Go(func() error { return m.TestSandboxEgressRules(ctx) })
	eg.Go(func() error { return m.TestSandboxAdditionalPorts(ctx) })
	eg.Go(func() error { return m.TestSandboxTCPForward(ctx) })
	eg.Go(func() error { return m.TestSandboxLogging(ctx) })
	eg.Go(func() error { return m.TestSandboxCIDRNoExcept(ctx) })
	eg.Go(func() error { return m.TestSandboxMethodRestriction(ctx) })
	eg.Go(func() error { return m.TestSandboxOpenPortRange(ctx) })
	eg.Go(func() error { return m.TestSandboxPathNormalization(ctx) })
	eg.Go(func() error { return m.TestSandboxWildcardDnsmasq(ctx) })
	eg.Go(func() error { return m.TestAtuinDaemon(ctx) })
	eg.Go(func() error { return m.TestCheckLintTestModule(ctx) })
	eg.Go(func() error { return m.TestFormatTestModule(ctx) })
	eg.Go(func() error { return m.TestFormatExitStatus(ctx) })
	eg.Go(func() error { return m.TestFormatTypeError(ctx) })

	err := eg.Wait()
	if err != nil {
		return fmt.Errorf("running the +check tests: %w", err)
	}

	return nil
}

// AllFull runs every test of the module in parallel. It adds to
// [Tests.All] the tests that do not carry +check, such as the network,
// MITM, publish, and shell image tests. [Tests.TestAggregates] fails
// when a test is missing here.
func (m *Tests) AllFull(ctx context.Context) error {
	eg, ctx := errgroup.WithContext(ctx)

	eg.Go(func() error { return m.All(ctx) })
	eg.Go(func() error { return m.TestSandboxNetwork(ctx) })
	eg.Go(func() error { return m.TestSandboxRuntimeConfig(ctx) })
	eg.Go(func() error { return m.TestPublishSandboxImage(ctx) })
	eg.Go(func() error { return m.TestSandboxGenDefault(ctx) })
	eg.Go(func() error { return m.TestSandboxGenCustomConfig(ctx) })
	eg.Go(func() error { return m.TestSandboxMitmPaths(ctx) })
	eg.Go(func() error { return m.TestSandboxMitmMethods(ctx) })
	eg.Go(func() error { return m.TestSandboxHttpFiltering(ctx) })
	eg.Go(func() error { return m.TestSandboxRefusedDNS(ctx) })
	eg.Go(func() error { return m.TestSandboxPathNormalizationE2E(ctx) })
	eg.Go(func() error { return m.TestPublish(ctx) })
	eg.Go(func() error { return m.TestShellSSHReady(ctx) })
	eg.Go(func() error { return m.TestShellSSHLogin(ctx) })
	eg.Go(func() error { return m.TestShellRelinkManaged(ctx) })
	eg.Go(func() error { return m.TestShellMcpSync(ctx) })

	err := eg.Wait()
	if err != nil {
		return fmt.Errorf("running every test: %w", err)
	}

	return nil
}

// TestDevBase verifies that [Dev.DevBase] produces a container with essential
// development tools available on PATH. This validates the tool installation
// pipeline without requiring an interactive terminal session.
//
// +check
func (m *Tests) TestDevBase(ctx context.Context) error {
	ctr := dag.Dev().DevBase()

	tools := []string{
		// Shell and core.
		"fish", "git", "vim", "direnv", "tmux",
		// Development.
		"go", "node", "npm", "task", "dagger",
		// CLI utilities.
		"rg", "fd", "bat", "fzf", "eza", "jq", "yq", "tree", "gh", "delta",
		// Kubernetes.
		"kubectl", "helm", "kustomize", "k9s",
		// Nix.
		"nh",
	}
	for _, tool := range tools {
		_, err := ctr.WithExec([]string{whichCmd, tool}).Sync(ctx)
		if err != nil {
			return fmt.Errorf("%s not found in dev container: %w", tool, err)
		}
	}

	return nil
}

// TestDevBaseEnv verifies that [Dev.DevBase] sets the expected environment
// variables. These are set explicitly in buildBase and DevBase, not inherited
// from the base image.
//
// +check
func (m *Tests) TestDevBaseEnv(ctx context.Context) error {
	ctr := dag.Dev().DevBase()

	checks := map[string]struct {
		want     string
		contains []string
	}{
		"HOME":       {want: "/home/dev"},
		"USER":       {want: "dev"},
		"EDITOR":     {want: "vim"},
		"TERM":       {want: "xterm-256color"},
		"IS_SANDBOX": {want: "1"},
		"PATH": {contains: []string{
			"/home/dev/.local/state/home-manager/gcroots/current-home/home-path/bin",
			"/home/dev/.nix-profile/bin",
			"/nix/var/nix/profiles/default/bin",
		}},
	}

	for name, tc := range checks {
		val, err := ctr.EnvVariable(ctx, name)
		if err != nil {
			return fmt.Errorf("reading env %s: %w", name, err)
		}

		if tc.want != "" && val != tc.want {
			return fmt.Errorf("env %s: expected %q, got %q", name, tc.want, val)
		}

		for _, seg := range tc.contains {
			if !strings.Contains(val, seg) {
				return fmt.Errorf("env %s: missing segment %q: %s", name, seg, val)
			}
		}
	}

	return nil
}

// TestDevBaseKagiKey verifies that [Dev.DevBase] passes the Kagi API
// key to the container as the secret variable KAGI_API_KEY. A process
// of the container must read the key from its environment, and the
// config of the container must not hold the key. The engine writes
// each variable of the config to the ID of the container and to the
// trace of the call that sets the variable. A publish of the container
// writes the variable to the config of the image.
//
// +check
func (m *Tests) TestDevBaseKagiKey(ctx context.Context) error {
	// The value is not a credential. The test wraps it in a secret
	// because DevBase takes the key as a secret.
	want := "value-of-the-test-key"

	ctr := dag.Dev().DevBase(dagger.DevDevBaseOpts{
		KagiAPIKey: dag.SetSecret("test-kagi-api-key", want),
	})

	val, err := ctr.EnvVariable(ctx, "KAGI_API_KEY")
	if err != nil {
		return fmt.Errorf("reading env KAGI_API_KEY: %w", err)
	}

	if val != "" {
		return fmt.Errorf("env KAGI_API_KEY: the container config holds the key")
	}

	// The engine replaces the value of a secret variable in the output
	// of an exec. The shell therefore compares the value, and the test
	// reads only the exit status.
	_, err = ctr.
		WithExec([]string{"sh", "-c", `[ "$KAGI_API_KEY" = "$1" ]`, "sh", want}).
		Sync(ctx)
	if err != nil {
		return fmt.Errorf("comparing KAGI_API_KEY of a process with the key: %w", err)
	}

	return nil
}

// TestDevBaseShellConfig verifies that fish shell configuration is properly
// activated by home-manager and the history symlink is in place.
//
// +check
func (m *Tests) TestDevBaseShellConfig(ctx context.Context) error {
	ctr := dag.Dev().DevBase()

	checks := map[string][]string{
		"fish config dir":      {testCmd, "-d", "/home/dev/.config/fish/conf.d"},
		"fish history symlink": {testCmd, "-L", "/home/dev/.local/share/fish/fish_history"},
		"fish functions dir":   {testCmd, "-d", "/home/dev/.config/fish/functions"},
	}

	for desc, cmd := range checks {
		_, err := ctr.WithExec(cmd).Sync(ctx)
		if err != nil {
			return fmt.Errorf("%s: %w", desc, err)
		}
	}

	return nil
}

// TestDevBaseNoBuildArtifacts verifies that the dev container does not
// contain the dotfiles source tree used during the build. The source is
// only needed for nix build + activate and should be removed afterward.
//
// +check
func (m *Tests) TestDevBaseNoBuildArtifacts(ctx context.Context) error {
	ctr := dag.Dev().DevBase()

	_, err := ctr.WithExec([]string{testCmd, "!", "-e", "/dotfiles"}).Sync(ctx)
	if err != nil {
		return fmt.Errorf("/dotfiles should not exist in dev container: %w", err)
	}

	return nil
}

// mcpSyncScript checks that container-init syncs the MCP servers of a
// persisted claude.json with the container that runs it (see
// toolchains/dev/scripts/container-init.sh). It seeds /claude-state with
// the file of an older build. That file holds a server that the
// container does not declare and a server from `claude mcp add`, and
// /claude-state holds no record. The first container-init run must add
// every server of the container, keep the user's server, and remove the
// older build's server. The second run must remove a server that the
// record names and the container does not declare.
//
// The fake store hash stands in for a server of an older build, whose
// store path does not exist after an update.
const mcpSyncScript = `set -e
servers="$HOME/.config/mcp/mcp.json"
state=/claude-state/claude.json
record=/claude-state/mcp-servers.json
fail() { echo "$1"; exit 1; }

[ -f "$servers" ] || fail "the container declares no MCP server"

# Simulate a volume from an older build: a server that only the older
# build declared, a server from claude mcp add, and no record.
mkdir -p /claude-state
jq -n '{mcpServers: {
  dropped: {type: "stdio", command: "/nix/store/00000000000000000000000000000000-dropped-mcp/bin/dropped-mcp"},
  mine: {type: "stdio", command: "npx", args: ["mine-mcp"]}
}}' >"$state"

container-init true

[ "$(readlink -f "$HOME/.claude.json")" = "$state" ] ||
  fail "~/.claude.json does not resolve to the volume"
jq -e '.mcpServers | has("dropped") | not' "$state" >/dev/null ||
  fail "the server of the older build is still in the file"
jq -e '.mcpServers.mine.command == "npx"' "$state" >/dev/null ||
  fail "the sync changed the server from claude mcp add"
jq -e --slurpfile declared "$servers" '.mcpServers | del(.mine) == $declared[0].mcpServers' "$state" >/dev/null ||
  fail "the file does not hold the servers of the container"
jq -e --slurpfile declared "$servers" '. == ($declared[0].mcpServers | keys)' "$record" >/dev/null ||
  fail "the record does not name the servers of the container"

# Add a server that the record names and the container does not
# declare. Its command is not in the Nix store, so only the record
# marks it.
jq '.mcpServers.remote = {type: "http", url: "https://remote.example/mcp"}' "$state" >"$state.next"
mv "$state.next" "$state"
jq '. + ["remote"]' "$record" >"$record.next"
mv "$record.next" "$record"

container-init true

jq -e '.mcpServers | has("remote") | not' "$state" >/dev/null ||
  fail "a server that the record names is still in the file"
jq -e '.mcpServers | has("mine")' "$state" >/dev/null ||
  fail "the second sync removed the server from claude mcp add"
echo OK
`

// TestDevBaseMcpSync verifies that the container-init of [Dev.DevBase]
// syncs the MCP servers of a persisted claude.json with the build (see
// mcpSyncScript). The terminal sessions of the dev container start
// through container-init, so each start runs the sync.
//
// +check
func (m *Tests) TestDevBaseMcpSync(ctx context.Context) error {
	// Without the mounts, /claude-state and /commandhistory lie in the
	// root file system of this container. The test therefore leaves the
	// files that the dev container persists in the cache volumes as they
	// are.
	_, err := dag.Dev().DevBase().
		WithoutMount(claudeStateDir).
		WithoutMount(commandHistoryDir).
		WithExec([]string{"sh", "-c", mcpSyncScript}).
		Sync(ctx)
	if err != nil {
		return fmt.Errorf("container-init MCP sync: %w", err)
	}

	return nil
}

// claudeStateScript checks that the dev container keeps ~/.claude.json
// in the claude-state cache volume. The container must mount the volume
// at /claude-state, and ~/.claude.json must be a link to the claude.json
// of the volume. The script reads the link and not the file, so it
// passes on a volume of any content.
const claudeStateScript = `set -e
fail() { echo "$1"; exit 1; }

grep -q ' /claude-state ' /proc/self/mountinfo ||
  fail "the container does not mount /claude-state"
[ "$(readlink "$HOME/.claude.json")" = /claude-state/claude.json ] ||
  fail "~/.claude.json is not a link to the claude.json of the volume"
echo OK
`

// TestDevBaseClaudeState verifies that [Dev.DevBase] keeps
// ~/.claude.json in the claude-state cache volume (see
// claudeStateScript), so that the file outlives the container.
//
// +check
func (m *Tests) TestDevBaseClaudeState(ctx context.Context) error {
	_, err := dag.Dev().DevBase().
		WithExec([]string{"sh", "-c", claudeStateScript}).
		Sync(ctx)
	if err != nil {
		return fmt.Errorf("claude-state volume: %w", err)
	}

	return nil
}

// krewPluginsScript checks that a container holds the krew plugins that
// the activation of its build installed. The krew root must not be a
// mount point, because a volume there hides the plugins of the build.
// The bin directory of the krew root must hold an executable file for
// each plugin that home/kubernetes.nix declares for every host. The
// shell sessions of the container have that directory on PATH.
//
// krew names the file of a plugin kubectl-<name>, and it writes each
// hyphen of the name as an underscore.
const krewPluginsScript = `set -e
krew_root="$HOME/.krew"
fail() { echo "$1"; exit 1; }

if grep -qF " $krew_root " /proc/self/mountinfo; then
  fail "a mount at $krew_root hides the krew plugins of the build"
fi
for plugin in blame gadget get_all graph krew netshoot tree; do
  [ -x "$krew_root/bin/kubectl-$plugin" ] ||
    fail "$krew_root/bin holds no executable kubectl-$plugin"
done
echo OK
`

// TestDevBaseKrewPlugins verifies that [Dev.DevBase] holds the krew
// plugins of its build (see krewPluginsScript). [Dev.Shell] opens that
// container, so its shell sessions run the plugins that the home
// configuration declares.
//
// +check
func (m *Tests) TestDevBaseKrewPlugins(ctx context.Context) error {
	_, err := dag.Dev().DevBase().
		WithExec([]string{"sh", "-c", krewPluginsScript}).
		Sync(ctx)
	if err != nil {
		return fmt.Errorf("krew plugins of the dev container: %w", err)
	}

	return nil
}

// TestSandboxBase verifies that [Dev.SandboxBase] layers the terrarium
// config, environment, and user setup on top of the base container.
// Checks that config YAML exists, terrarium binary is on PATH, required
// binaries are reachable, the non-root user exists, and IS_SANDBOX_NETWORK
// is set.
//
// +check
func (m *Tests) TestSandboxBase(ctx context.Context) error {
	ctr := dag.Dev().SandboxBase()

	// Verify config YAML exists with egress rules.
	cfgContent, err := ctr.File(terrariumConfigPath).Contents(ctx)
	if err != nil {
		return fmt.Errorf("reading config.yaml: %w", err)
	}

	for _, want := range []string{"egress", "toFQDNs", "matchName", anthropicDomain, githubDomain, "golang.org"} {
		if !strings.Contains(cfgContent, want) {
			return fmt.Errorf("config.yaml missing %q", want)
		}
	}

	// Verify terrarium binary is on PATH and executable.
	_, err = ctr.WithExec([]string{whichCmd, terrariumBin}).Sync(ctx)
	if err != nil {
		return fmt.Errorf("terrarium not on PATH: %w", err)
	}

	// Verify IS_SANDBOX_NETWORK env var.
	val, err := ctr.EnvVariable(ctx, "IS_SANDBOX_NETWORK")
	if err != nil {
		return fmt.Errorf("reading IS_SANDBOX_NETWORK: %w", err)
	}

	if val != "1" {
		return fmt.Errorf("IS_SANDBOX_NETWORK: expected 1, got %q", val)
	}

	// Verify that binaries referenced by terrarium init are reachable.
	for _, bin := range []string{"envoy", setprivBin} {
		_, err := ctr.WithExec([]string{"sh", "-c", hmBin + "/" + bin + " --version"}).Sync(ctx)
		if err != nil {
			return fmt.Errorf("%s not reachable at %s/%s: %w", bin, hmBin, bin, err)
		}
	}

	// Verify non-root user exists in /etc/passwd.
	passwd, err := ctr.File("/etc/passwd").Contents(ctx)
	if err != nil {
		return fmt.Errorf("reading /etc/passwd: %w", err)
	}

	if !strings.Contains(passwd, "dev:x:1000:1000") {
		return fmt.Errorf("/etc/passwd missing dev user entry")
	}

	return nil
}

// TestSandboxStateVolumes verifies that [Dev.SandboxBase] mounts
// /claude-state and /commandhistory from cache volumes other than the
// volumes of [Dev.DevBase]. container-init gives the volumes of the
// sandbox to the session user at each start. The root session of
// [Dev.Shell] runs outside the egress filter. It starts the MCP servers
// that the claude.json of its own volume names. Its fish writes the
// fish_history of its own volume as root. With a shared volume, the
// sandbox can add an MCP server to the dev shell or a command to its
// fish history. It can also plant a link that the dev shell follows as
// root.
//
// The test compares the device and the inode of the mounts, so it does
// not write to any volume.
//
// +check
func (m *Tests) TestSandboxStateVolumes(ctx context.Context) error {
	for _, dir := range []string{claudeStateDir, commandHistoryDir} {
		shell, err := volumeID(ctx, dag.Dev().DevBase(), dir)
		if err != nil {
			return fmt.Errorf("volume of the dev shell: %w", err)
		}

		sandbox, err := volumeID(ctx, dag.Dev().SandboxBase(), dir)
		if err != nil {
			return fmt.Errorf("volume of the sandbox: %w", err)
		}

		if shell == sandbox {
			return fmt.Errorf("the sandbox mounts the %s volume of the dev shell (%s)", dir, sandbox)
		}
	}

	return nil
}

// volumeID returns the device and the inode of dir in ctr. It fails when
// ctr mounts nothing at dir.
func volumeID(ctx context.Context, ctr *dagger.Container, dir string) (string, error) {
	out, err := ctr.
		WithExec([]string{"grep", "-q", " " + dir + " ", "/proc/self/mountinfo"}).
		WithExec([]string{"stat", "-c", "%d:%i", dir}).
		Stdout(ctx)
	if err != nil {
		return "", fmt.Errorf("mount at %s: %w", dir, err)
	}

	return strings.TrimSpace(out), nil
}

// rootStateScript leaves /claude-state and /commandhistory the way root
// leaves them. root owns both directories, as the engine creates a cache
// volume, and each file in them, as a session of root writes them.
// claude.json has mode 0600.
const rootStateScript = `set -e
mkdir -p /claude-state /commandhistory
(umask 077 && echo '{"numStartups": 1}' >/claude-state/claude.json)
echo '- cmd: seeded' >/commandhistory/fish_history
chown -R 0:0 /claude-state /commandhistory
`

// sessionStateScript checks, as the session user of the sandbox, the
// state that container-init persists in /claude-state and /commandhistory
// (see toolchains/dev/scripts/container-init.sh). The user must read
// ~/.claude.json, and the file must hold the MCP servers of the
// container. The sync that writes the servers replaces the file, so
// container-init must run the sync as that user.
//
// Claude Code and fish write a file in place, or they write a new file
// next to it and rename the new file. The user must therefore write
// each file and create files in each directory.
const sessionStateScript = `set -e
state="$HOME/.claude.json"
histfile="$HOME/.local/share/fish/fish_history"
servers="$HOME/.config/mcp/mcp.json"
fail() { echo "$1"; exit 1; }

[ "$(id -u)" = 1000 ] || fail "the session runs as uid $(id -u)"
[ "$(readlink -f "$state")" = /claude-state/claude.json ] ||
  fail "~/.claude.json does not resolve to the volume"
[ "$(readlink -f "$histfile")" = /commandhistory/fish_history ] ||
  fail "fish_history does not resolve to the volume"

jq -e '.numStartups == 1' "$state" >/dev/null ||
  fail "the session user cannot read the persisted ~/.claude.json"
jq -e --slurpfile declared "$servers" '.mcpServers == $declared[0].mcpServers' "$state" >/dev/null ||
  fail "~/.claude.json does not hold the MCP servers of the container"
[ "$(stat -c %u:%g /claude-state/mcp-servers.json)" = 1000:1000 ] ||
  fail "the session user does not own the record of the MCP server sync"

true >>"$state" ||
  fail "the session user cannot write ~/.claude.json"
jq '.numStartups = 2' "$state" >/claude-state/claude.json.next ||
  fail "the session user cannot create a file in /claude-state"
mv /claude-state/claude.json.next /claude-state/claude.json ||
  fail "the session user cannot replace the persisted claude.json"
jq -e '.numStartups == 2' "$state" >/dev/null ||
  fail "~/.claude.json does not hold what the session user wrote"

echo '- cmd: session' >>"$histfile" ||
  fail "the session user cannot write fish_history"
cp "$histfile" /commandhistory/fish_history.next ||
  fail "the session user cannot create a file in /commandhistory"
mv /commandhistory/fish_history.next /commandhistory/fish_history ||
  fail "the session user cannot replace the persisted fish_history"
[ "$(cat "$histfile")" = "- cmd: seeded
- cmd: session" ] ||
  fail "fish_history does not hold what root and the session user wrote"
echo OK
`

// plantLinksScript leaves the volumes the way a session that attacks the
// next start leaves them. root creates /etc/persist-victim with mode
// 0600, so the session user can neither read nor write it. The session
// user then replaces claude.json and the record of the MCP server sync
// with links to that file, and fish_history with a link to the missing
// /etc/persist-created.
const plantLinksScript = `set -e
(umask 077 && echo '{"victim": true}' >/etc/persist-victim)
setpriv --reuid=1000 --regid=1000 --clear-groups sh -c '
  set -e
  for f in /claude-state/claude.json /claude-state/mcp-servers.json; do
    ln -s /etc/persist-victim "$f.link"
    mv "$f.link" "$f"
  done
  ln -s /etc/persist-created /commandhistory/fish_history.link
  mv /commandhistory/fish_history.link /commandhistory/fish_history
'
`

// linkedStateScript checks, as root, the volumes that plantLinksScript
// left after the next start of container-init. container-init must not
// write the file that a link names or create the file that a dangling
// link names. It must replace each link with a regular file, and
// claude.json must hold the MCP servers of the container and nothing of
// /etc/persist-victim. Every file in the volumes must belong to the
// session user, because a write of root into the volumes follows a link
// that the user plants there.
const linkedStateScript = `set -e
servers="$HOME/.config/mcp/mcp.json"
fail() { echo "$1"; exit 1; }

[ "$(stat -c %u:%g:%a /etc/persist-victim)" = 0:0:600 ] ||
  fail "container-init changed the owner or the mode of the file that a link names"
[ "$(cat /etc/persist-victim)" = '{"victim": true}' ] ||
  fail "container-init wrote the file that a link names"
for f in /etc/persist-victim.*; do
  if [ -e "$f" ]; then
    fail "container-init wrote $f next to the file that a link names"
  fi
done
[ ! -e /etc/persist-created ] ||
  fail "container-init created the file that a dangling link names"

for f in /claude-state/claude.json /claude-state/mcp-servers.json /commandhistory/fish_history; do
  if [ -L "$f" ] || [ ! -f "$f" ]; then
    fail "$f is not a regular file"
  fi
done
jq -e 'has("victim") | not' /claude-state/claude.json >/dev/null ||
  fail "claude.json holds the content of the file that a link names"
jq -e --slurpfile declared "$servers" '.mcpServers == $declared[0].mcpServers' /claude-state/claude.json >/dev/null ||
  fail "claude.json does not hold the MCP servers of the container"
[ -z "$(find /claude-state /commandhistory \( ! -user 1000 -o ! -group 1000 \) -print)" ] ||
  fail "root owns a file in the volumes"
echo OK
`

// TestSandboxPersistedState verifies that the non-root user of the
// sandbox can read and write the state that the container persists (see
// sessionStateScript). The sandbox persists it in the
// sandbox-claude-state and sandbox-shell-history cache volumes. Both
// volumes start with the files of root (see rootStateScript).
//
// The session starts the way [Dev.Sandbox] starts it. container-init
// runs as root, and the command that it execs drops to the user.
// setpriv stands in for terrarium init, which needs
// InsecureRootCapabilities for its firewall.
//
// The session user owns the volumes and can replace a file in them with
// a link. The test then starts container-init again and requires that
// root writes nothing through the links (see plantLinksScript and
// linkedStateScript).
//
// +check
func (m *Tests) TestSandboxPersistedState(ctx context.Context) error {
	// Without the mounts, /claude-state and /commandhistory lie in the
	// root file system of this container. The test therefore leaves the
	// files that the sandbox persists in the cache volumes as they are.
	_, err := dag.Dev().SandboxBase().
		WithoutMount(claudeStateDir).
		WithoutMount(commandHistoryDir).
		WithExec([]string{"sh", "-c", rootStateScript}).
		WithExec([]string{
			containerInitBin,
			setprivBin, "--reuid=1000", "--regid=1000", "--clear-groups",
			"sh", "-c", sessionStateScript,
		}).
		WithExec([]string{"sh", "-c", plantLinksScript}).
		WithExec([]string{containerInitBin, "sh", "-c", linkedStateScript}).
		Sync(ctx)
	if err != nil {
		return fmt.Errorf("persisted state of the sandbox user: %w", err)
	}

	return nil
}

// historyLinkScript leaves /commandhistory the way a session leaves it
// when it attacks the fish history link of the build at the next start.
// The build links ~/.local/share/fish/fish_history to
// /commandhistory/fish_history. root creates the directory
// /etc/persist-dir. The session user replaces fish_history with a link
// to that directory. It then removes its own write permission from
// /commandhistory, so container-init must give that permission back
// before it can remove the link.
const historyLinkScript = `set -e
histfile="$HOME/.local/share/fish/fish_history"
fail() { echo "$1"; exit 1; }

[ "$(readlink "$histfile")" = /commandhistory/fish_history ] ||
  fail "the build does not link fish_history to the volume"
mkdir -p /commandhistory /etc/persist-dir
chown 1000:1000 /commandhistory
setpriv --reuid=1000 --regid=1000 --clear-groups sh -c '
  set -e
  rm -f /commandhistory/fish_history
  ln -s /etc/persist-dir /commandhistory/fish_history
  chmod 0555 /commandhistory
'
`

// historyLinkStateScript checks, as root, what the next start of
// container-init leaves after historyLinkScript. The fish history link
// of the build must still name /commandhistory/fish_history.
// /etc/persist-dir must remain empty, because container-init must not
// create its link in the directory that the link of the session names.
const historyLinkStateScript = `set -e
histfile="$HOME/.local/share/fish/fish_history"
fail() { echo "$1"; exit 1; }

[ -z "$(find /etc/persist-dir -mindepth 1 -print)" ] ||
  fail "container-init created a file in the directory that a link in the volume names"
[ "$(readlink "$histfile")" = /commandhistory/fish_history ] ||
  fail "fish_history does not link to the volume"
echo OK
`

// TestSandboxHistoryLink verifies that container-init does not follow
// the fish history link of the build through a link that the session
// leaves at /commandhistory/fish_history (see historyLinkScript and
// historyLinkStateScript). The session user owns that file. When the
// file is a link to a directory, ln without -n creates its new link in
// that directory as root. container-init gives the user write permission
// on /commandhistory and removes the link before ln runs. The test
// therefore also passes with an ln without -n. ln -n covers a
// concurrent session that plants the link again after the removal.
//
// As in [Tests.TestSandboxPersistedState], the test does not mount the
// cache volumes of the sandbox.
//
// +check
func (m *Tests) TestSandboxHistoryLink(ctx context.Context) error {
	_, err := dag.Dev().SandboxBase().
		WithoutMount(claudeStateDir).
		WithoutMount(commandHistoryDir).
		WithExec([]string{"sh", "-c", historyLinkScript}).
		WithExec([]string{containerInitBin, "sh", "-c", historyLinkStateScript}).
		Sync(ctx)
	if err != nil {
		return fmt.Errorf("fish history link of the sandbox: %w", err)
	}

	return nil
}

// lockedVolumesScript leaves the volumes the way a session leaves them
// when it makes the next start hang. The session user replaces
// claude.json, the record of the MCP server sync, and fish_history with
// FIFOs. It then removes its own write permission from /claude-state and
// /commandhistory. container-init must give that permission back before
// it can remove the FIFOs.
const lockedVolumesScript = `set -e
mkdir -p /claude-state /commandhistory
chown 1000:1000 /claude-state /commandhistory
setpriv --reuid=1000 --regid=1000 --clear-groups sh -c '
  set -e
  for f in /claude-state/claude.json /claude-state/mcp-servers.json /commandhistory/fish_history; do
    rm -f "$f"
    mkfifo "$f"
  done
  chmod 0555 /claude-state /commandhistory
'
`

// lockedVolumesStateScript checks, as root, what the next start of
// container-init leaves after lockedVolumesScript. Each FIFO must be a
// regular file of the session user again.
const lockedVolumesStateScript = `set -e
fail() { echo "$1"; exit 1; }

for f in /claude-state/claude.json /claude-state/mcp-servers.json /commandhistory/fish_history; do
  if [ -L "$f" ] || [ ! -f "$f" ]; then
    fail "$f is not a regular file"
  fi
  [ "$(stat -c %u:%g "$f")" = 1000:1000 ] ||
    fail "the session user does not own $f"
done
echo OK
`

// backupFifoScript leaves /claude-state the way a session leaves it when
// it makes the next start hang through the copy that the MCP server sync
// keeps of a malformed claude.json. The session user writes a claude.json
// that does not hold a JSON object. It then creates a FIFO at each name
// that the time of the next start predicts for that copy. The names run
// from 5 seconds before to 600 seconds after the time of the script,
// inclusive.
const backupFifoScript = `set -e
setpriv --reuid=1000 --regid=1000 --clear-groups sh -c '
  set -e
  echo "{\"mcpServers\":" >/claude-state/claude.json
  now=$(date +%s)
  for t in $(seq $((now - 5)) $((now + 600))); do
    mkfifo "/claude-state/claude.json.bak.$t"
  done
'
`

// backupFifoStateScript checks, as root, what the next start of
// container-init leaves after backupFifoScript. The sync must keep one
// copy of the malformed claude.json in a regular file and write the MCP
// servers of the container into claude.json. A FIFO must stand at the
// name that the time of the sync predicts. Without that FIFO, the sync
// did not meet the FIFOs of backupFifoScript, and the test fails.
const backupFifoStateScript = `set -e
servers="$HOME/.config/mcp/mcp.json"
fail() { echo "$1"; exit 1; }

backup=$(find /claude-state -maxdepth 1 -name 'claude.json.bak.*' -type f)
if [ -z "$backup" ] || [ "$(printf '%s\n' "$backup" | wc -l)" != 1 ]; then
  fail "the MCP server sync did not keep exactly one copy of the malformed claude.json"
fi
[ "$(cat "$backup")" = '{"mcpServers":' ] ||
  fail "$backup does not hold the malformed claude.json"
ts=${backup#/claude-state/claude.json.bak.}
ts=${ts%%.*}
[ -p "/claude-state/claude.json.bak.$ts" ] ||
  fail "no FIFO stands at the name that the time of the sync predicts"
jq -e --slurpfile declared "$servers" '.mcpServers == $declared[0].mcpServers' /claude-state/claude.json >/dev/null ||
  fail "claude.json does not hold the MCP servers of the container"
echo OK
`

// sparseStartScript leaves the volumes the way a session leaves them
// when it makes each later start and each later session slow. Then it
// starts container-init as root with the script in $1. The session user
// extends claude.json, the record of the MCP server sync, and
// fish_history to sparse files of 1 TiB. A sparse file costs no disk
// space. The sync reads the whole claude.json and the whole record, and
// fish reads the whole fish_history. Each read of 1 TiB takes about 15
// minutes or more.
//
// The script starts container-init in the exec that extends the files.
// In a later exec, the files lie in a lower layer of the overlay file
// system of the container. The chown of container-init then makes the
// kernel copy the files to the layer of that exec.
const sparseStartScript = `set -e
setpriv --reuid=1000 --regid=1000 --clear-groups truncate -s 1T \
  /claude-state/claude.json /claude-state/mcp-servers.json /commandhistory/fish_history
exec timeout 300 container-init sh -c "$1"
`

// sparseStateScript checks, as root, what container-init leaves after
// sparseStartScript. At each of the three paths, it requires a regular
// file of the session user that holds at most 256 MiB. container-init
// must keep each sparse file under the path with the suffix .oversized.
// claude.json must hold the MCP servers of the container.
const sparseStateScript = `set -e
servers="$HOME/.config/mcp/mcp.json"
fail() { echo "$1"; exit 1; }

for f in /claude-state/claude.json /claude-state/mcp-servers.json /commandhistory/fish_history; do
  if [ -L "$f" ] || [ ! -f "$f" ]; then
    fail "$f is not a regular file"
  fi
  [ "$(stat -c %u:%g "$f")" = 1000:1000 ] ||
    fail "the session user does not own $f"
  [ "$(stat -c %s "$f")" -le 268435456 ] ||
    fail "container-init left a file of more than 256 MiB at $f"
  [ "$(stat -c %s "$f.oversized" 2>/dev/null)" = 1099511627776 ] ||
    fail "container-init did not keep the sparse file at $f.oversized"
done
jq -e --slurpfile declared "$servers" '.mcpServers == $declared[0].mcpServers' /claude-state/claude.json >/dev/null ||
  fail "claude.json does not hold the MCP servers of the container"
echo OK
`

// TestSandboxLockedVolumes verifies that a file that the session leaves
// in the volumes does not make a later start or a later session of the
// sandbox hang. The session user owns the volumes, so it can leave a
// FIFO at a file that container-init or fish opens. It can also lock the
// directory that holds the FIFO (see lockedVolumesScript and
// lockedVolumesStateScript). The claude.json seed opens such a FIFO for
// writing, and the MCP server sync and fish read it. Each blocks until
// another process opens the other end.
//
// The session can also write a malformed claude.json and leave a FIFO
// at each name that the sync can pick for its copy of that file (see
// backupFifoScript and backupFifoStateScript).
//
// Last, the session extends the files that the sync and fish read to
// sparse files that take hours to read. container-init must move each
// of them out of the way (see sparseStartScript and sparseStateScript).
//
// timeout ends a start that hangs, and the test then fails. The test
// covers the files that a session leaves before a start, not the files
// that a session creates during a start. A session that runs during the
// start can still make the claude.json seed or the sync reach its limit
// of 60 seconds. No step of the test reaches that limit.
//
// As in [Tests.TestSandboxPersistedState], the test does not mount the
// cache volumes of the sandbox.
//
// +check
func (m *Tests) TestSandboxLockedVolumes(ctx context.Context) error {
	// The engine caches each exec by its arguments. backupFifoStateScript
	// needs the FIFOs that backupFifoScript creates at the time of this
	// run, so the extra argument makes the engine run backupFifoScript in
	// each call.
	run := strconv.FormatInt(time.Now().UnixNano(), 10)

	_, err := dag.Dev().SandboxBase().
		WithoutMount(claudeStateDir).
		WithoutMount(commandHistoryDir).
		WithExec([]string{"sh", "-c", lockedVolumesScript}).
		WithExec([]string{"timeout", "300", containerInitBin, "sh", "-c", lockedVolumesStateScript}).
		WithExec([]string{"sh", "-c", backupFifoScript, "sh", run}).
		WithExec([]string{"timeout", "300", containerInitBin, "sh", "-c", backupFifoStateScript}).
		WithExec([]string{"sh", "-c", sparseStartScript, "sh", sparseStateScript}).
		Sync(ctx)
	if err != nil {
		return fmt.Errorf("locked volumes of the sandbox: %w", err)
	}

	return nil
}

// freshPrepScript leaves /claude-state and /commandhistory as empty
// directories of root, the way the engine creates a new cache volume.
// It adds the key persistSeed to the claude.json that the activation
// wrote and keeps a copy of that file in /tmp/activation.json. The
// claude.json of the activation might hold only the MCP servers, and
// the MCP server sync writes them into a missing file too. The key
// therefore shows whether container-init seeded the volume from the
// file of the activation. The script writes that file in place, so the
// file keeps the owner and the mode that the build gave it.
const freshPrepScript = `set -e
state="$HOME/.claude.json"
fail() { echo "$1"; exit 1; }

if [ -L "$state" ] || [ ! -f "$state" ]; then
  fail "~/.claude.json is not the regular file that the activation wrote"
fi
mkdir -p /claude-state /commandhistory
[ -z "$(find /claude-state /commandhistory -mindepth 1 -print)" ] ||
  fail "the volumes are not empty"
chown 0:0 /claude-state /commandhistory
jq '.persistSeed = true' "$state" >/tmp/activation.json
cat /tmp/activation.json >"$state"
`

// freshStateScript checks, as the session user of the sandbox, what the
// first start of container-init leaves in the volumes of
// freshPrepScript. The user must own both directories and every file in
// them. /claude-state/claude.json must hold each key of the claude.json
// that the activation wrote, and the MCP servers of the container.
// /commandhistory/fish_history must be a regular file.
const freshStateScript = `set -e
state="$HOME/.claude.json"
histfile="$HOME/.local/share/fish/fish_history"
servers="$HOME/.config/mcp/mcp.json"
fail() { echo "$1"; exit 1; }

[ "$(id -u)" = 1000 ] || fail "the session runs as uid $(id -u)"
for dir in /claude-state /commandhistory; do
  [ "$(stat -c %u:%g "$dir")" = 1000:1000 ] ||
    fail "the session user does not own $dir"
done

[ "$(readlink -f "$state")" = /claude-state/claude.json ] ||
  fail "~/.claude.json does not resolve to the volume"
if [ -L /claude-state/claude.json ] || [ ! -f /claude-state/claude.json ]; then
  fail "/claude-state/claude.json is not a regular file"
fi
jq -e --slurpfile activation /tmp/activation.json \
  'del(.mcpServers) == ($activation[0] | del(.mcpServers))' "$state" >/dev/null ||
  fail "container-init did not seed claude.json from the claude.json that the activation wrote"
jq -e --slurpfile declared "$servers" '.mcpServers == $declared[0].mcpServers' "$state" >/dev/null ||
  fail "~/.claude.json does not hold the MCP servers of the container"

[ "$(readlink -f "$histfile")" = /commandhistory/fish_history ] ||
  fail "fish_history does not resolve to the volume"
if [ -L /commandhistory/fish_history ] || [ ! -f /commandhistory/fish_history ]; then
  fail "/commandhistory/fish_history is not a regular file"
fi

[ -z "$(find /claude-state /commandhistory \( ! -user 1000 -o ! -group 1000 \) -print)" ] ||
  fail "root owns a file in the volumes"
echo OK
`

// TestSandboxFreshState verifies the first start of the sandbox on new
// cache volumes (see freshPrepScript). container-init must seed the
// claude.json of the sandbox volume from the claude.json that the
// activation wrote. It must write the volumes as the session user (see
// freshStateScript). The build of [Dev.SandboxBase] writes nothing into
// the volume. The settings of the activation therefore reach the
// sandbox only through the seed of container-init.
//
// As in [Tests.TestSandboxPersistedState], setpriv stands in for
// terrarium init, and the test does not mount the cache volumes of the
// sandbox.
//
// +check
func (m *Tests) TestSandboxFreshState(ctx context.Context) error {
	_, err := dag.Dev().SandboxBase().
		WithoutMount(claudeStateDir).
		WithoutMount(commandHistoryDir).
		WithExec([]string{"sh", "-c", freshPrepScript}).
		WithExec([]string{
			containerInitBin,
			setprivBin, "--reuid=1000", "--regid=1000", "--clear-groups",
			"sh", "-c", freshStateScript,
		}).
		Sync(ctx)
	if err != nil {
		return fmt.Errorf("first start of the sandbox on new volumes: %w", err)
	}

	return nil
}

// sandboxKrewOwnerScript checks the owners of the krew root of the
// sandbox, and it runs as the sandbox user. The sandbox user must be
// able to write the krew root and its bin, index, receipts, and store
// directories. krew writes to them when it updates the index or
// installs a plugin. The sandbox user and its group must not own a file
// in a plugin directory of the store. The setup of the sandbox user
// leaves the plugins of the build to root. A chown of those plugins
// puts a second copy of them into the published sandbox image.
const sandboxKrewOwnerScript = `set -e
krew_root="$HOME/.krew"
fail() { echo "$1"; exit 1; }

for dir in "$krew_root" "$krew_root/bin" "$krew_root/index" \
  "$krew_root/receipts" "$krew_root/store"; do
  [ -w "$dir" ] || fail "the sandbox user cannot write $dir"
done
owned=$(find "$krew_root/store" -mindepth 1 \
  \( -uid "$(id -u)" -o -gid "$(id -g)" \) -print -quit)
if [ -n "$owned" ]; then
  fail "the sandbox user owns $owned of the krew plugins of the build"
fi
echo OK
`

// TestSandboxKrewPlugins verifies that [Dev.SandboxBase] holds the krew
// plugins of its build, and that the sandbox user can run them (see
// krewPluginsScript). It also verifies that the sandbox user can
// install a plugin but does not own the plugins of the build (see
// sandboxKrewOwnerScript). terrarium init drops to the sandbox user
// ahead of the sandboxed process.
//
// +check
func (m *Tests) TestSandboxKrewPlugins(ctx context.Context) error {
	_, err := dag.Dev().SandboxBase().
		WithUser(sandboxUID + ":" + sandboxGID).
		WithExec([]string{"sh", "-c", krewPluginsScript}).
		WithExec([]string{"sh", "-c", sandboxKrewOwnerScript}).
		Sync(ctx)
	if err != nil {
		return fmt.Errorf("krew plugins of the sandbox: %w", err)
	}

	return nil
}

// TestSandboxKrewRoot verifies that the sandbox user can write the
// krew root of [Dev.SandboxBase]. It also verifies that the krew root
// of [Dev.DevBase] holds no file of the sandbox user. The check covers
// the file that the test writes and each file that a sandboxed process
// wrote before. [Dev.Shell] opens the container of [Dev.DevBase] as
// root with no egress filter. Its shell sessions run the programs in
// the bin directory of the krew root. A krew root that the two
// containers share therefore lets a sandboxed process run a program as
// root.
//
// Each container keeps its krew root in its own root filesystem, so
// the engine discards the empty file that the test writes. The test
// still removes the file. Two containers can share a krew root only
// through a cache volume, and a cache volume keeps the file.
//
// +check
func (m *Tests) TestSandboxKrewRoot(ctx context.Context) error {
	krewRoot := homeDir + "/.krew"

	// The engine caches each exec by its arguments, so a name that no
	// earlier run used makes the engine run the execs of this test.
	probeName := fmt.Sprintf("sandbox-probe-%d", time.Now().UnixNano())
	probe := krewRoot + "/" + probeName

	sandbox := dag.Dev().SandboxBase().WithUser(sandboxUID + ":" + sandboxGID)

	_, err := sandbox.WithExec([]string{"touch", probe}).Sync(ctx)
	if err != nil {
		return fmt.Errorf("writing the krew root as the sandbox user: %w", err)
	}

	// find prints the probe and each file that the sandbox user or its
	// group owns.
	seen, seenErr := dag.Dev().DevBase().
		WithExec([]string{
			"find", krewRoot,
			"(", "-name", probeName, "-o", "-uid", sandboxUID, "-o", "-gid", sandboxGID, ")",
			"-print",
		}).
		Stdout(ctx)

	// Remove the probe before the test reports a shared volume, so that
	// the probe does not remain in the volume of the dev container.
	_, err = sandbox.WithExec([]string{"rm", "-f", probe}).Sync(ctx)
	if err != nil {
		return fmt.Errorf("removing the probe: %w", err)
	}

	if seenErr != nil {
		return fmt.Errorf("listing the krew root of the dev container: %w", seenErr)
	}

	if seen = strings.TrimSpace(seen); seen != "" {
		return fmt.Errorf("the krew root of the dev container holds files of the sandbox user:\n%s", seen)
	}

	return nil
}

// TestSandboxEgressRules verifies that selecting specific egress rules
// writes only the provided config YAML (not the default domains).
//
// +check
func (m *Tests) TestSandboxEgressRules(ctx context.Context) error {
	ctr := dag.Dev().SandboxBase(dagger.DevSandboxBaseOpts{
		SandboxConfig: configFile(`egress:
  - toFQDNs:
      - matchName: "golang.org"
      - matchPattern: "*.golang.org"
      - matchName: "go.dev"
      - matchPattern: "*.go.dev"
      - matchName: "gopkg.in"
      - matchName: "go.googlesource.com"
      - matchName: "cs.opensource.google"
`),
	})

	// Check config.yaml contains the specified domains.
	cfgContent, err := ctr.File(terrariumConfigPath).Contents(ctx)
	if err != nil {
		return fmt.Errorf("reading config.yaml: %w", err)
	}

	if !strings.Contains(cfgContent, "golang.org") {
		return fmt.Errorf("config.yaml missing golang.org")
	}

	for _, unwanted := range []string{githubDomain, anthropicDomain} {
		if strings.Contains(cfgContent, unwanted) {
			return fmt.Errorf("config.yaml should not contain %q with only go domains", unwanted)
		}
	}

	// Verify terrarium can generate config from the provided YAML.
	ctr = ctr.WithExec([]string{terrariumBin, generateSubcommand})

	envoyConf, err := ctr.File("/etc/envoy-sandbox.yaml").Contents(ctx)
	if err != nil {
		return fmt.Errorf("reading generated envoy config: %w", err)
	}

	if !strings.Contains(envoyConf, "golang.org") {
		return fmt.Errorf("generated envoy config missing golang.org")
	}

	for _, unwanted := range []string{githubDomain, anthropicDomain} {
		if strings.Contains(envoyConf, unwanted) {
			return fmt.Errorf("generated envoy config should not contain %s with only go domains", unwanted)
		}
	}

	return nil
}

// TestSandboxAdditionalPorts verifies that extra ports in the config YAML
// produce the expected terrarium generate output with iptables REDIRECT
// rules and an Envoy TLS passthrough listener.
//
// +check
func (m *Tests) TestSandboxAdditionalPorts(ctx context.Context) error {
	ctr := dag.Dev().SandboxBase(dagger.DevSandboxBaseOpts{
		SandboxConfig: configFile(allDomainsYAML + `  - toFQDNs:
      - matchName: "extra.example.com"
    toPorts:
      - ports:
          - port: "8080"
`),
	})

	ctr = ctr.WithExec([]string{terrariumBin, generateSubcommand})

	rules, err := ctr.File("/etc/iptables-sandbox.rules").Contents(ctx)
	if err != nil {
		return fmt.Errorf("reading iptables rules: %w", err)
	}

	if !strings.Contains(rules, "--dport 8080") {
		return fmt.Errorf("iptables rules missing REDIRECT for port 8080")
	}

	envoyConf, err := ctr.File("/etc/envoy-sandbox.yaml").Contents(ctx)
	if err != nil {
		return fmt.Errorf("reading envoy config: %w", err)
	}

	if !strings.Contains(envoyConf, "tls_passthrough_8080") {
		return fmt.Errorf("envoy config missing listener for port 8080")
	}

	if !strings.Contains(envoyConf, "extra.example.com") {
		return fmt.Errorf("envoy config missing extra.example.com in port 8080 listener")
	}

	return nil
}

// TestSandboxTCPForward verifies that tcpForwards in the config YAML
// produces the expected terrarium generate output with TCP forward
// listener, STRICT_DNS cluster, and iptables redirect rule.
//
// +check
func (m *Tests) TestSandboxTCPForward(ctx context.Context) error {
	ctr := dag.Dev().SandboxBase(dagger.DevSandboxBaseOpts{
		SandboxConfig: configFile(allDomainsYAML + `tcpForwards:
  - port: 22
    host: github.com
`),
	})

	ctr = ctr.WithExec([]string{terrariumBin, generateSubcommand})

	rules, err := ctr.File("/etc/iptables-sandbox.rules").Contents(ctx)
	if err != nil {
		return fmt.Errorf("reading iptables rules: %w", err)
	}

	if !strings.Contains(rules, "--to-port 15022") {
		return fmt.Errorf("iptables rules missing REDIRECT for port 22")
	}

	envoyConf, err := ctr.File("/etc/envoy-sandbox.yaml").Contents(ctx)
	if err != nil {
		return fmt.Errorf("reading envoy config: %w", err)
	}

	for _, want := range []string{"tcp_forward_22", "STRICT_DNS", githubDomain} {
		if !strings.Contains(envoyConf, want) {
			return fmt.Errorf("envoy config missing %q for tcp forward", want)
		}
	}

	return nil
}

// TestSandboxLogging verifies that enabling sandbox logging in the config
// YAML produces terrarium generate output with access logs in Envoy and
// LOG targets in iptables drop rules.
//
// +check
func (m *Tests) TestSandboxLogging(ctx context.Context) error {
	ctr := dag.Dev().SandboxBase(dagger.DevSandboxBaseOpts{
		SandboxConfig: configFile(allDomainsYAML + `logging:
  dns:
    enabled: true
  envoy:
    accessLog:
      enabled: true
  firewall:
    enabled: true
`),
	})

	ctr = ctr.WithExec([]string{terrariumBin, generateSubcommand})

	envoyConf, err := ctr.File("/etc/envoy-sandbox.yaml").Contents(ctx)
	if err != nil {
		return fmt.Errorf("reading envoy config: %w", err)
	}

	if !strings.Contains(envoyConf, "access_log") {
		return fmt.Errorf("envoy config missing access_log with logging enabled")
	}

	rules, err := ctr.File("/etc/iptables-sandbox.rules").Contents(ctx)
	if err != nil {
		return fmt.Errorf("reading iptables rules: %w", err)
	}

	if !strings.Contains(rules, "LOG") {
		return fmt.Errorf("iptables rules missing LOG target with logging enabled")
	}

	return nil
}

// TestSandboxCIDRNoExcept verifies that omitting toCIDRSet except entries
// (or omitting toCIDRSet entirely) does not generate anti-rebinding DROP
// rules, allowing traffic to private IP ranges.
//
// +check
func (m *Tests) TestSandboxCIDRNoExcept(ctx context.Context) error {
	ctr := dag.Dev().SandboxBase(dagger.DevSandboxBaseOpts{
		SandboxConfig: configFile(`egress:
  - toFQDNs:
      - matchName: "github.com"
      - matchPattern: "*.github.com"
`),
	})

	ctr = ctr.WithExec([]string{terrariumBin, generateSubcommand})

	rules, err := ctr.File("/etc/iptables-sandbox.rules").Contents(ctx)
	if err != nil {
		return fmt.Errorf("reading iptables rules: %w", err)
	}

	// Anti-rebinding rules should NOT be present.
	for _, unwanted := range []string{"10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16"} {
		if strings.Contains(rules, unwanted) {
			return fmt.Errorf("iptables rules should not contain %q without CIDR except entries", unwanted)
		}
	}

	// Core structure should still be intact.
	for _, want := range []string{
		"REDIRECT",
		"--to-port 15443",
		"-j ACCEPT",
		"-j DROP",
	} {
		if !strings.Contains(rules, want) {
			return fmt.Errorf("iptables rules missing %q", want)
		}
	}

	return nil
}

// TestSandboxMethodRestriction verifies that method-restricted allow rules
// in the config YAML produce terrarium generate output with Envoy config
// containing :method header matchers and 403 catch-all routes. Also
// verifies that MITM certs are generated for method-only restricted domains.
//
// +check
func (m *Tests) TestSandboxMethodRestriction(ctx context.Context) error {
	ctr := dag.Dev().SandboxBase(dagger.DevSandboxBaseOpts{
		SandboxConfig: configFile(`egress:
  - toFQDNs:
      - matchName: api.example.com
    toPorts:
      - rules:
          http:
            - method: GET
  - toFQDNs:
      - matchName: api2.example.com
    toPorts:
      - rules:
          http:
            - path: /v1/
              method: GET
            - path: /v1/
              method: POST
  - toFQDNs:
      - matchName: cdn.example.com
`),
	})

	ctr = ctr.WithExec([]string{terrariumBin, generateSubcommand})

	envoyConf, err := ctr.File("/etc/envoy-sandbox.yaml").Contents(ctx)
	if err != nil {
		return fmt.Errorf("reading envoy config: %w", err)
	}

	// Method-only restricted domain should have :method header matcher.
	for _, want := range []string{
		"restricted_api.example.com",
		":method",
		"exact: GET",
		"direct_response",
	} {
		if !strings.Contains(envoyConf, want) {
			return fmt.Errorf("envoy config missing %q for method-restricted rule", want)
		}
	}

	// Paths+methods combined domain should have both path prefix and
	// regex method matcher.
	for _, want := range []string{
		"restricted_api2.example.com",
		"/v1/",
		"safe_regex",
	} {
		if !strings.Contains(envoyConf, want) {
			return fmt.Errorf("envoy config missing %q for paths+methods rule", want)
		}
	}

	// Unrestricted domain should not have :method in its virtual host.
	if !strings.Contains(envoyConf, "cdn.example.com") {
		return fmt.Errorf("envoy config missing unrestricted domain cdn.example.com")
	}

	return nil
}

// TestSandboxNetwork verifies the sandbox network filtering end-to-end
// by activating nftables, dnsmasq, and Envoy via terrarium init and
// testing real traffic. Unlike [Tests.TestSandboxBase] (which only checks
// config presence), this test loads the firewall and validates that
// allowed domains are reachable, blocked domains fail to resolve, and
// direct IP connections are dropped.
//
// Security review: InsecureRootCapabilities is required because
// terrarium init needs CAP_NET_ADMIN to load nftables rules and start
// dnsmasq/Envoy. The init script drops to uid 1000 before running the
// test assertions, so all network probes execute unprivileged.
//
// Not annotated with +check because it requires InsecureRootCapabilities.
// Run manually:
//
//	dagger call -m toolchains/dev/tests test-sandbox-network
func (m *Tests) TestSandboxNetwork(ctx context.Context) error {
	ctr := dag.Dev().SandboxBase()

	script := `set -e

echo "=== Assertion 1: allowed domain is reachable ==="
wget --spider --timeout=10 https://proxy.golang.org 2>&1
echo "PASS: proxy.golang.org reachable"

echo "=== Assertion 2: blocked domain is not reachable ==="
if timeout 10 wget --spider --timeout=5 https://example.com 2>/dev/null; then
  echo "FAIL: example.com should not be reachable"
  exit 1
fi
echo "PASS: example.com not reachable"

echo "=== Assertion 3: direct IP connection blocked by firewall ==="
if timeout 10 wget --spider --timeout=5 http://1.1.1.1 2>/dev/null; then
  echo "FAIL: direct IP connection to 1.1.1.1 should be blocked"
  exit 1
fi
echo "PASS: direct IP connection to 1.1.1.1 blocked"

echo "=== Assertion 4: allowed domain on non-allowed port is blocked ==="
if timeout 10 wget --spider --timeout=5 http://github.com:8080 2>/dev/null; then
  echo "FAIL: github.com:8080 should not be reachable"
  exit 1
fi
echo "PASS: github.com:8080 not reachable"

echo "=== All sandbox network assertions passed ==="
`

	_, err := ctr.
		WithExec([]string{mkdirCmd, "-p", commandHistoryDir, claudeStateDir}).
		WithExec(
			[]string{terrariumBin, initSubcommand, "--", "sh", "-c", script},
			dagger.ContainerWithExecOpts{
				InsecureRootCapabilities: true,
			},
		).
		Sync(ctx)
	if err != nil {
		return fmt.Errorf("sandbox network filtering: %w", err)
	}

	return nil
}

// TestSandboxRuntimeConfig verifies the full end-to-end runtime config
// path: mount a YAML config with only go domains, verify go.dev is
// reachable and example.com is blocked.
//
// Security review: InsecureRootCapabilities is required because
// terrarium init needs CAP_NET_ADMIN. The init script drops to uid 1000
// before running the test assertions.
//
// Not annotated with +check because it requires InsecureRootCapabilities.
// Run manually:
//
//	dagger call -m toolchains/dev/tests test-sandbox-runtime-config
func (m *Tests) TestSandboxRuntimeConfig(ctx context.Context) error {
	configYAML := `egress:
  - toFQDNs:
      - matchName: "golang.org"
      - matchPattern: "*.golang.org"
      - matchName: "go.dev"
      - matchPattern: "*.go.dev"
      - matchName: "gopkg.in"
      - matchName: "go.googlesource.com"
      - matchName: "cs.opensource.google"
`
	// Use a SandboxBase with the go-only config file.
	ctr := dag.Dev().SandboxBase(dagger.DevSandboxBaseOpts{
		SandboxConfig: dag.CurrentModule().Source().
			WithNewFile("sandbox-config.yaml", configYAML).
			File("sandbox-config.yaml"),
	})

	script := `set -e

echo "=== Assertion 1: go domain is reachable ==="
wget --spider --timeout=10 https://go.dev 2>&1
echo "PASS: go.dev reachable"

echo "=== Assertion 2: non-go domain is blocked ==="
if timeout 10 wget --spider --timeout=5 https://example.com 2>/dev/null; then
  echo "FAIL: example.com should not be reachable"
  exit 1
fi
echo "PASS: example.com not reachable"

echo "=== All runtime config assertions passed ==="
`

	_, err := ctr.
		WithExec([]string{mkdirCmd, "-p", commandHistoryDir, claudeStateDir}).
		WithExec(
			[]string{terrariumBin, initSubcommand, "--", "sh", "-c", script},
			dagger.ContainerWithExecOpts{
				InsecureRootCapabilities: true,
			},
		).
		Sync(ctx)
	if err != nil {
		return fmt.Errorf("sandbox runtime config: %w", err)
	}

	return nil
}

// sandboxClaudeJSONScript checks that the published sandbox image keeps
// the claude.json of its build. The image runs without the claude-state
// volume, so ~/.claude.json must be a regular file. A link into the
// volume dangles in the image. The file must hold the MCP servers that
// the image declares. The sandbox user must own the file, because
// terrarium init drops to that user ahead of Claude Code.
const sandboxClaudeJSONScript = `set -e
state="$HOME/.claude.json"
servers="$HOME/.config/mcp/mcp.json"
fail() { echo "$1"; exit 1; }

[ ! -L "$state" ] || fail "~/.claude.json is a link to $(readlink "$state")"
[ -f "$state" ] || fail "the image holds no ~/.claude.json"
[ -f "$servers" ] || fail "the image declares no MCP server"
jq -e --slurpfile declared "$servers" '.mcpServers == $declared[0].mcpServers' "$state" >/dev/null ||
  fail "~/.claude.json does not hold the MCP servers of the image"
[ "$(stat -c %u "$state")" = 1000 ] ||
  fail "the sandbox user does not own ~/.claude.json"
echo OK
`

// TestPublishSandboxImage verifies that [Dev.PublishSandbox] builds a
// container with terrarium binary, default config.yaml, correct
// entrypoint, the claude.json of the build, and no pre-baked firewall
// configs.
//
// Not annotated with +check because it rebuilds from scratch. Run manually:
//
//	dagger call -m toolchains/dev/tests test-publish-sandbox-image
func (m *Tests) TestPublishSandboxImage(ctx context.Context) error {
	image := fmt.Sprintf("ttl.sh/dotfiles-sandbox-ci-%d", time.Now().UnixNano())
	password := dag.SetSecret("ttl-dummy-password", "unused")

	addr, err := dag.Dev().PublishSandbox(ctx, password, dagger.DevPublishSandboxOpts{
		Tags:  []string{"1h"},
		Image: image,
	})
	if err != nil {
		return fmt.Errorf("publish sandbox: %w", err)
	}

	if !strings.Contains(addr, "sha256:") {
		return fmt.Errorf("expected sha256 digest in address, got: %s", addr)
	}

	ctr := dag.Container().From(addr)

	// Verify entrypoint and default args. The terrarium wrapper is the
	// entrypoint so a runtime command override replaces fish while
	// keeping the firewall setup in front of it.
	ep, err := ctr.Entrypoint(ctx)
	if err != nil {
		return fmt.Errorf("reading entrypoint: %w", err)
	}

	if strings.Join(ep, " ") != "terrarium init --" {
		return fmt.Errorf("expected entrypoint [terrarium init --], got %v", ep)
	}

	args, err := ctr.DefaultArgs(ctx)
	if err != nil {
		return fmt.Errorf("reading default args: %w", err)
	}

	if strings.Join(args, " ") != "fish" {
		return fmt.Errorf("expected default args [fish], got %v", args)
	}

	// Verify terrarium binary is on PATH.
	_, err = ctr.WithExec([]string{whichCmd, terrariumBin}).Sync(ctx)
	if err != nil {
		return fmt.Errorf("terrarium not found: %w", err)
	}

	// Verify default config.yaml exists.
	cfgContent, err := ctr.File(terrariumConfigPath).Contents(ctx)
	if err != nil {
		return fmt.Errorf("reading default config.yaml: %w", err)
	}

	if !strings.Contains(cfgContent, "egress") {
		return fmt.Errorf("default config.yaml missing egress")
	}

	// Verify that the image keeps the claude.json of its build.
	_, err = ctr.WithExec([]string{"sh", "-c", sandboxClaudeJSONScript}).Sync(ctx)
	if err != nil {
		return fmt.Errorf("claude.json of the sandbox image: %w", err)
	}

	// Verify no pre-baked firewall configs (they are generated at runtime).
	for _, path := range []string{
		"/etc/envoy-sandbox.yaml",
		"/etc/iptables-sandbox.rules",
		"/etc/ip6tables-sandbox.rules",
	} {
		_, err := ctr.WithExec([]string{testCmd, "!", "-f", path}).Sync(ctx)
		if err != nil {
			return fmt.Errorf("pre-baked config should not exist at %s", path)
		}
	}

	return nil
}

// TestSandboxGenDefault verifies that terrarium generate with the default
// config.yaml produces the expected output files.
//
// Not annotated with +check because it requires building the full image.
// Run manually:
//
//	dagger call -m toolchains/dev/tests test-sandbox-gen-default
func (m *Tests) TestSandboxGenDefault(ctx context.Context) error {
	image := fmt.Sprintf("ttl.sh/dotfiles-sandbox-gen-ci-%d", time.Now().UnixNano())
	password := dag.SetSecret("ttl-dummy-password", "unused")

	addr, err := dag.Dev().PublishSandbox(ctx, password, dagger.DevPublishSandboxOpts{
		Tags:  []string{"1h"},
		Image: image,
	})
	if err != nil {
		return fmt.Errorf("publish sandbox: %w", err)
	}

	ctr := dag.Container().From(addr)

	// Run terrarium generate.
	ctr = ctr.WithExec([]string{terrariumBin, generateSubcommand})

	// Verify generated files exist and contain expected content.
	envoyConf, err := ctr.File("/etc/envoy-sandbox.yaml").Contents(ctx)
	if err != nil {
		return fmt.Errorf("reading generated envoy config: %w", err)
	}

	for _, want := range []string{githubDomain, "golang.org", anthropicDomain} {
		if !strings.Contains(envoyConf, want) {
			return fmt.Errorf("generated envoy config missing %q", want)
		}
	}

	iptRules, err := ctr.File("/etc/iptables-sandbox.rules").Contents(ctx)
	if err != nil {
		return fmt.Errorf("reading generated iptables rules: %w", err)
	}

	if !strings.Contains(iptRules, "REDIRECT") {
		return fmt.Errorf("generated iptables rules missing REDIRECT")
	}

	// dnsmasq config is no longer generated by generate; it is
	// produced at runtime by init when the upstream DNS is known.
	_, err = ctr.WithExec([]string{testCmd, "!", "-f", "/etc/dnsmasq-sandbox.conf.tmpl"}).Sync(ctx)
	if err != nil {
		return fmt.Errorf("dnsmasq template should not exist after generate: %w", err)
	}

	return nil
}

// TestSandboxGenCustomConfig verifies that terrarium generate with a custom
// config produces output containing only the specified domains.
//
// Not annotated with +check because it requires building the full image.
// Run manually:
//
//	dagger call -m toolchains/dev/tests test-sandbox-gen-custom-config
func (m *Tests) TestSandboxGenCustomConfig(ctx context.Context) error {
	image := fmt.Sprintf("ttl.sh/dotfiles-sandbox-gen-custom-ci-%d", time.Now().UnixNano())
	password := dag.SetSecret("ttl-dummy-password", "unused")

	addr, err := dag.Dev().PublishSandbox(ctx, password, dagger.DevPublishSandboxOpts{
		Tags:  []string{"1h"},
		Image: image,
	})
	if err != nil {
		return fmt.Errorf("publish sandbox: %w", err)
	}

	customConfig := `egress:
  - toFQDNs:
      - matchName: "golang.org"
      - matchPattern: "*.golang.org"
      - matchName: "go.dev"
      - matchPattern: "*.go.dev"
      - matchName: "gopkg.in"
      - matchName: "go.googlesource.com"
      - matchName: "cs.opensource.google"
      - matchName: api.company.com
`

	ctr := dag.Container().From(addr).
		WithNewFile(terrariumConfigPath, customConfig).
		WithExec([]string{terrariumBin, generateSubcommand})

	envoyConf, err := ctr.File("/etc/envoy-sandbox.yaml").Contents(ctx)
	if err != nil {
		return fmt.Errorf("reading generated envoy config: %w", err)
	}

	if !strings.Contains(envoyConf, "golang.org") {
		return fmt.Errorf("generated envoy config missing golang.org")
	}

	if !strings.Contains(envoyConf, "api.company.com") {
		return fmt.Errorf("generated envoy config missing api.company.com")
	}

	// github.com should NOT be present (only go domains + custom).
	if strings.Contains(envoyConf, githubDomain) {
		return fmt.Errorf("generated envoy config should not contain github.com")
	}

	return nil
}

// TestSandboxMitmPaths verifies that path-restricted HTTPS filtering works
// end-to-end via the MITM pipeline. Domains with path restrictions only
// allow requests to those path prefixes, returning 403 for everything
// else. This exercises CA generation, leaf cert signing, trust store
// installation, TLS termination, and HTTP path inspection.
//
// Security review: InsecureRootCapabilities is required because
// terrarium init needs CAP_NET_ADMIN to load nftables rules and start
// dnsmasq/Envoy. The init script drops to uid 1000 before running the
// test assertions, so all network probes execute unprivileged.
//
// Not annotated with +check because it requires InsecureRootCapabilities.
// Run manually:
//
//	dagger call -m toolchains/dev/tests test-sandbox-mitm-paths
func (m *Tests) TestSandboxMitmPaths(ctx context.Context) error {
	// Custom config: proxy.golang.org restricted to /github.com/ prefix,
	// plus go domains unrestricted for contrast.
	ctr := dag.Dev().SandboxBase(dagger.DevSandboxBaseOpts{
		SandboxConfig: configFile(`egress:
  - toFQDNs:
      - matchName: "golang.org"
      - matchPattern: "*.golang.org"
      - matchName: "go.dev"
      - matchPattern: "*.go.dev"
      - matchName: "gopkg.in"
      - matchName: "go.googlesource.com"
      - matchName: "cs.opensource.google"
  - toFQDNs:
      - matchName: proxy.golang.org
    toPorts:
      - rules:
          http:
            - path: /github.com/
`),
	})

	script := `set -e

echo "=== Assertion 1: allowed path on path-restricted domain succeeds (MITM) ==="
wget -q -O /dev/null --timeout=15 https://proxy.golang.org/github.com/stretchr/testify/@latest
echo "PASS: allowed path on proxy.golang.org reachable"

echo "=== Assertion 2: disallowed path returns 403 (MITM enforcement) ==="
status=$(wget --server-response -O /dev/null --timeout=15 https://proxy.golang.org/blocked-path 2>&1 | grep -o 'HTTP/[^ ]* [0-9]*' | tail -1 | grep -o '[0-9]*$') || true
if [ "$status" != "403" ]; then
  echo "FAIL: expected 403 for blocked path, got: $status"
  exit 1
fi
echo "PASS: disallowed path on proxy.golang.org returned 403"

echo "=== Assertion 3: unrestricted domain still works ==="
wget --spider --timeout=10 https://go.dev 2>&1
echo "PASS: unrestricted domain go.dev reachable"

echo "=== Assertion 4: completely blocked domain fails ==="
if timeout 10 wget --spider --timeout=5 https://example.com 2>/dev/null; then
  echo "FAIL: example.com should not be reachable"
  exit 1
fi
echo "PASS: example.com not reachable"

echo "=== All MITM path assertions passed ==="
`

	_, err := ctr.
		WithExec([]string{mkdirCmd, "-p", commandHistoryDir, claudeStateDir}).
		WithExec(
			[]string{terrariumBin, initSubcommand, "--", "sh", "-c", script},
			dagger.ContainerWithExecOpts{
				InsecureRootCapabilities: true,
			},
		).
		Sync(ctx)
	if err != nil {
		return fmt.Errorf("sandbox mitm path filtering: %w", err)
	}

	return nil
}

// TestSandboxMitmMethods verifies that method-restricted HTTPS filtering
// works end-to-end via the MITM pipeline. Domains with method restrictions
// only allow requests using those HTTP methods, returning 403 for
// everything else. This exercises the :method header matching in Envoy.
//
// Security review: InsecureRootCapabilities is required because
// terrarium init needs CAP_NET_ADMIN to load nftables rules and start
// dnsmasq/Envoy. The init script drops to uid 1000 before running the
// test assertions, so all network probes execute unprivileged.
//
// Not annotated with +check because it requires InsecureRootCapabilities.
// Run manually:
//
//	dagger call -m toolchains/dev/tests test-sandbox-mitm-methods
func (m *Tests) TestSandboxMitmMethods(ctx context.Context) error {
	ctr := dag.Dev().SandboxBase(dagger.DevSandboxBaseOpts{
		SandboxConfig: configFile(`egress:
  - toFQDNs:
      - matchName: "golang.org"
      - matchPattern: "*.golang.org"
      - matchName: "go.dev"
      - matchPattern: "*.go.dev"
      - matchName: "gopkg.in"
      - matchName: "go.googlesource.com"
      - matchName: "cs.opensource.google"
  - toFQDNs:
      - matchName: proxy.golang.org
    toPorts:
      - rules:
          http:
            - method: GET
            - method: HEAD
`),
	})

	script := `set -e

echo "=== Assertion 1: GET on method-restricted domain succeeds ==="
wget -q -O /dev/null --timeout=15 https://proxy.golang.org/github.com/stretchr/testify/@latest
echo "PASS: GET on proxy.golang.org allowed"

echo "=== Assertion 2: POST on method-restricted domain returns 403 ==="
status=$(wget --server-response -O /dev/null --timeout=15 --post-data="" https://proxy.golang.org/github.com/stretchr/testify/@latest 2>&1 | grep -o 'HTTP/[^ ]* [0-9]*' | tail -1 | grep -o '[0-9]*$') || true
if [ "$status" != "403" ]; then
  echo "FAIL: expected 403 for POST, got: $status"
  exit 1
fi
echo "PASS: POST on proxy.golang.org returned 403"

echo "=== Assertion 3: unrestricted domain still works ==="
wget --spider --timeout=10 https://go.dev 2>&1
echo "PASS: unrestricted domain go.dev reachable"

echo "=== All MITM method assertions passed ==="
`

	_, err := ctr.
		WithExec([]string{mkdirCmd, "-p", commandHistoryDir, claudeStateDir}).
		WithExec(
			[]string{terrariumBin, initSubcommand, "--", "sh", "-c", script},
			dagger.ContainerWithExecOpts{
				InsecureRootCapabilities: true,
			},
		).
		Sync(ctx)
	if err != nil {
		return fmt.Errorf("sandbox mitm method filtering: %w", err)
	}

	return nil
}

// TestSandboxHttpFiltering verifies HTTP (port 80) host filtering
// end-to-end. The HTTP listener filters by Host header, allowing
// requests to domains in enabled groups and blocking everything else.
//
// Security review: InsecureRootCapabilities is required because
// terrarium init needs CAP_NET_ADMIN to load nftables rules and start
// dnsmasq/Envoy. The init script drops to uid 1000 before running the
// test assertions, so all network probes execute unprivileged.
//
// Not annotated with +check because it requires InsecureRootCapabilities.
// Run manually:
//
//	dagger call -m toolchains/dev/tests test-sandbox-http-filtering
func (m *Tests) TestSandboxHttpFiltering(ctx context.Context) error {
	ctr := dag.Dev().SandboxBase()

	script := `set -e

echo "=== Assertion 1: allowed domain over HTTP ==="
wget --spider --timeout=10 http://proxy.golang.org 2>&1
echo "PASS: proxy.golang.org reachable over HTTP"

echo "=== Assertion 2: blocked domain over HTTP ==="
if timeout 10 wget --spider --timeout=5 http://example.com 2>/dev/null; then
  echo "FAIL: example.com should not be reachable over HTTP"
  exit 1
fi
echo "PASS: example.com not reachable over HTTP"

echo "=== All HTTP filtering assertions passed ==="
`

	_, err := ctr.
		WithExec([]string{mkdirCmd, "-p", commandHistoryDir, claudeStateDir}).
		WithExec(
			[]string{terrariumBin, initSubcommand, "--", "sh", "-c", script},
			dagger.ContainerWithExecOpts{
				InsecureRootCapabilities: true,
			},
		).
		Sync(ctx)
	if err != nil {
		return fmt.Errorf("sandbox http filtering: %w", err)
	}

	return nil
}

// TestSandboxOpenPortRange verifies that a UDP port range open-port
// rule (toPorts without L3 selectors, with endPort) produces iptables
// rules with --dport start:end range syntax instead of silently
// dropping the range.
//
// +check
func (m *Tests) TestSandboxOpenPortRange(ctx context.Context) error {
	ctr := dag.Dev().SandboxBase(dagger.DevSandboxBaseOpts{
		SandboxConfig: configFile(allDomainsYAML + `  - toPorts:
      - ports:
          - port: "8000"
            endPort: 9000
            protocol: UDP
`),
	})

	ctr = ctr.WithExec([]string{terrariumBin, generateSubcommand})

	rules, err := ctr.File("/etc/iptables-sandbox.rules").Contents(ctx)
	if err != nil {
		return fmt.Errorf("reading iptables rules: %w", err)
	}

	if !strings.Contains(rules, "--dport 8000:9000") {
		return fmt.Errorf("iptables rules missing port range --dport 8000:9000, got:\n%s", rules)
	}

	return nil
}

// TestSandboxPathNormalization verifies that Envoy path normalization
// fields (normalize_path, merge_slashes, path_with_escaped_slashes_action)
// are present in the generated Envoy config for HCM listeners.
//
// +check
func (m *Tests) TestSandboxPathNormalization(ctx context.Context) error {
	ctr := dag.Dev().SandboxBase(dagger.DevSandboxBaseOpts{
		SandboxConfig: configFile(`egress:
  - toFQDNs:
      - matchName: "example.com"
    toPorts:
      - ports:
          - port: "80"
          - port: "443"
        rules:
          http:
            - path: /api/
`),
	})

	ctr = ctr.WithExec([]string{terrariumBin, generateSubcommand})

	envoyConf, err := ctr.File("/etc/envoy-sandbox.yaml").Contents(ctx)
	if err != nil {
		return fmt.Errorf("reading envoy config: %w", err)
	}

	for _, want := range []string{
		"normalize_path: true",
		"merge_slashes: true",
		"path_with_escaped_slashes_action: UNESCAPE_AND_REDIRECT",
	} {
		if !strings.Contains(envoyConf, want) {
			return fmt.Errorf("envoy config missing %q", want)
		}
	}

	return nil
}

// TestSandboxWildcardDnsmasq verifies that wildcard matchPattern entries
// use dnsmasq's /*.domain/ syntax to exclude the bare parent domain,
// matching Cilium's exclusion of the bare domain from single-star wildcards.
//
// +check
func (m *Tests) TestSandboxWildcardDnsmasq(ctx context.Context) error {
	ctr := dag.Dev().SandboxBase(dagger.DevSandboxBaseOpts{
		SandboxConfig: configFile(`egress:
  - toFQDNs:
      - matchPattern: "*.example.com"
    toPorts:
      - ports:
          - port: "443"
`),
	})

	// Run terrarium generate to produce the dnsmasq config.
	ctr = ctr.WithExec([]string{terrariumBin, generateSubcommand})

	dnsmasqConf, err := ctr.File("/etc/dnsmasq.conf").Contents(ctx)
	if err != nil {
		return fmt.Errorf("reading dnsmasq config: %w", err)
	}

	// Wildcard matchPattern must use /*.example.com/ syntax.
	if !strings.Contains(dnsmasqConf, "server=/*.example.com/") {
		return fmt.Errorf("dnsmasq config missing wildcard server directive, got:\n%s", dnsmasqConf)
	}

	// Bare /example.com/ form must NOT appear (it would match the parent domain).
	if strings.Contains(dnsmasqConf, "server=/example.com/") {
		return fmt.Errorf("dnsmasq config has bare domain server directive (should be wildcard), got:\n%s", dnsmasqConf)
	}

	return nil
}

// TestSandboxRefusedDNS verifies that blocked domains receive REFUSED
// (rcode 5) instead of NXDOMAIN (rcode 3), matching Cilium's default
// --tofqdns-dns-reject-response-code=refused behavior. The refuse DNS
// server runs on port 5553 and dnsmasq forwards unmatched queries to it.
//
// Security review: InsecureRootCapabilities is required because
// terrarium init needs CAP_NET_ADMIN to load nftables rules and start
// dnsmasq/Envoy. The init script drops to uid 1000 before running the
// test assertions, so all network probes execute unprivileged.
//
// Not annotated with +check because it requires InsecureRootCapabilities.
// Run manually:
//
//	dagger call -m toolchains/dev/tests test-sandbox-refused-dns
func (m *Tests) TestSandboxRefusedDNS(ctx context.Context) error {
	ctr := dag.Dev().SandboxBase(dagger.DevSandboxBaseOpts{
		SandboxConfig: configFile(`egress:
  - toFQDNs:
      - matchName: "allowed.example.com"
    toPorts:
      - ports:
          - port: "443"
`),
	})

	// Use Node.js (available in DevBase) to query DNS and inspect rcode.
	// Node's dns module uses the system resolver, but we need raw rcode
	// access, so use dgram to send a hand-crafted DNS query.
	script := `set -e

echo "=== Assertion 1: blocked domain gets REFUSED ==="
rcode=$(node -e "
const dgram = require('dgram');
const c = dgram.createSocket('udp4');
// Minimal DNS query for blocked.example.com A record
const buf = Buffer.alloc(41);
buf.writeUInt16BE(0x1234, 0); // ID
buf.writeUInt16BE(0x0100, 2); // flags: RD=1
buf.writeUInt16BE(1, 4);      // QDCOUNT=1
// QNAME: blocked.example.com
let off = 12;
for (const label of ['blocked','example','com']) {
  buf[off++] = label.length;
  buf.write(label, off); off += label.length;
}
buf[off++] = 0; // root
buf.writeUInt16BE(1, off); off += 2; // QTYPE=A
buf.writeUInt16BE(1, off); off += 2; // QCLASS=IN
c.send(buf.slice(0,off), 53, '127.0.0.1', (err) => { if(err) { console.log(-1); process.exit(1); } });
c.on('message', (msg) => { console.log(msg.readUInt16BE(2) & 0xf); c.close(); });
setTimeout(() => { console.log(-1); c.close(); }, 5000);
")
if [ "$rcode" != "5" ]; then
  echo "FAIL: expected rcode 5 (REFUSED) for blocked domain, got: $rcode"
  exit 1
fi
echo "PASS: blocked domain got REFUSED (rcode 5)"

echo "=== Assertion 2: allowed domain does not get REFUSED ==="
rcode=$(node -e "
const dgram = require('dgram');
const c = dgram.createSocket('udp4');
const buf = Buffer.alloc(41);
buf.writeUInt16BE(0x1234, 0);
buf.writeUInt16BE(0x0100, 2);
buf.writeUInt16BE(1, 4);
let off = 12;
for (const label of ['allowed','example','com']) {
  buf[off++] = label.length;
  buf.write(label, off); off += label.length;
}
buf[off++] = 0;
buf.writeUInt16BE(1, off); off += 2;
buf.writeUInt16BE(1, off); off += 2;
c.send(buf.slice(0,off), 53, '127.0.0.1', (err) => { if(err) { console.log(-1); process.exit(1); } });
c.on('message', (msg) => { console.log(msg.readUInt16BE(2) & 0xf); c.close(); });
setTimeout(() => { console.log(-1); c.close(); }, 5000);
")
if [ "$rcode" = "5" ]; then
  echo "FAIL: allowed domain should not get REFUSED, got rcode: $rcode"
  exit 1
fi
echo "PASS: allowed domain did not get REFUSED (rcode $rcode)"

echo "=== All REFUSED DNS assertions passed ==="
`

	_, err := ctr.
		WithExec([]string{mkdirCmd, "-p", commandHistoryDir, claudeStateDir}).
		WithExec(
			[]string{terrariumBin, initSubcommand, "--", "sh", "-c", script},
			dagger.ContainerWithExecOpts{
				InsecureRootCapabilities: true,
			},
		).
		Sync(ctx)
	if err != nil {
		return fmt.Errorf("sandbox REFUSED DNS: %w", err)
	}

	return nil
}

// TestSandboxPathNormalizationE2E verifies that Envoy's path normalization
// works end-to-end: a request to //api//foo is normalized to /api/foo and
// matches a /api/ path rule via MITM inspection, while /blocked is rejected.
//
// Security review: InsecureRootCapabilities is required because
// terrarium init needs CAP_NET_ADMIN to load nftables rules and start
// dnsmasq/Envoy. The init script drops to uid 1000 before running the
// test assertions, so all network probes execute unprivileged.
//
// Not annotated with +check because it requires InsecureRootCapabilities.
// Run manually:
//
//	dagger call -m toolchains/dev/tests test-sandbox-path-normalization-e-2-e
func (m *Tests) TestSandboxPathNormalizationE2E(ctx context.Context) error {
	ctr := dag.Dev().SandboxBase(dagger.DevSandboxBaseOpts{
		SandboxConfig: configFile(`egress:
  - toFQDNs:
      - matchName: "golang.org"
      - matchPattern: "*.golang.org"
      - matchName: "go.dev"
      - matchPattern: "*.go.dev"
      - matchName: "gopkg.in"
      - matchName: "go.googlesource.com"
      - matchName: "cs.opensource.google"
  - toFQDNs:
      - matchName: proxy.golang.org
    toPorts:
      - rules:
          http:
            - path: /github.com/
`),
	})

	script := `set -e

echo "=== Assertion 1: double-slash path gets normalized and matches /github.com/ rule ==="
wget -q -O /dev/null --timeout=15 "https://proxy.golang.org//github.com//stretchr/testify/@latest"
echo "PASS: //github.com//stretchr/testify/@latest normalized and matched"

echo "=== Assertion 2: disallowed path still returns 403 ==="
status=$(wget --server-response -O /dev/null --timeout=15 https://proxy.golang.org/blocked-path 2>&1 | grep -o 'HTTP/[^ ]* [0-9]*' | tail -1 | grep -o '[0-9]*$') || true
if [ "$status" != "403" ]; then
  echo "FAIL: expected 403 for blocked path, got: $status"
  exit 1
fi
echo "PASS: /blocked-path returned 403"

echo "=== All path normalization assertions passed ==="
`

	_, err := ctr.
		WithExec([]string{mkdirCmd, "-p", commandHistoryDir, claudeStateDir}).
		WithExec(
			[]string{terrariumBin, initSubcommand, "--", "sh", "-c", script},
			dagger.ContainerWithExecOpts{
				InsecureRootCapabilities: true,
			},
		).
		Sync(ctx)
	if err != nil {
		return fmt.Errorf("sandbox path normalization: %w", err)
	}

	return nil
}

// TestAtuinDaemon verifies that the atuin daemon can start and accept
// connections inside the dev container. The container lacks systemd, so
// the daemon must be started manually; this test validates that the data
// directory is created and the daemon socket becomes available.
//
// +check
func (m *Tests) TestAtuinDaemon(ctx context.Context) error {
	ctr := dag.Dev().DevBase()

	// Start the daemon the same way wrapWithAtuinDaemon does and wait
	// for the unix socket to appear, confirming the daemon is ready.
	_, err := ctr.WithExec([]string{
		"sh", "-c",
		`atuin daemon >/dev/null 2>&1 & ` +
			`for i in 1 2 3 4 5 6 7 8 9 10; do ` +
			`  test -S "$HOME/.local/share/atuin/atuin.sock" && break; ` +
			`  sleep 0.5; ` +
			`done && ` +
			`test -S "$HOME/.local/share/atuin/atuin.sock"`,
	}).Sync(ctx)
	if err != nil {
		return fmt.Errorf("atuin daemon: %w", err)
	}

	return nil
}

// TestPublish verifies that [Dev.PublishShell] builds and pushes a container to
// a registry with the expected OCI metadata. Uses ttl.sh as an anonymous
// temporary registry (images expire after the tag duration).
//
// Not annotated with +check because it depends on external network access
// to ttl.sh and rebuilds the nix environment from scratch (no cache
// volumes), making it slow. Run manually:
//
//	dagger call -m toolchains/dev/tests test-publish
func (m *Tests) TestPublish(ctx context.Context) error {
	image := fmt.Sprintf("ttl.sh/dotfiles-dev-ci-%d", time.Now().UnixNano())
	password := dag.SetSecret("ttl-dummy-password", "unused")

	addr, err := dag.Dev().PublishShell(ctx, password, dagger.DevPublishShellOpts{
		Tags:  []string{"1h"},
		Image: image,
	})
	if err != nil {
		return fmt.Errorf("publish: %w", err)
	}

	// Verify the result contains a sha256 digest reference.
	if !strings.Contains(addr, "sha256:") {
		return fmt.Errorf("expected sha256 digest in address, got: %s", addr)
	}

	// Pull the published image back and verify metadata.
	ctr := dag.Container().From(addr)

	// Verify there is no entrypoint and fish is the default command:
	// runtime command overrides must exec directly instead of being
	// parsed by fish as a script path.
	ep, err := ctr.Entrypoint(ctx)
	if err != nil {
		return fmt.Errorf("reading entrypoint: %w", err)
	}

	if len(ep) != 0 {
		return fmt.Errorf("expected empty entrypoint, got %v", ep)
	}

	args, err := ctr.DefaultArgs(ctx)
	if err != nil {
		return fmt.Errorf("reading default args: %w", err)
	}

	if strings.Join(args, " ") != "fish -l" {
		return fmt.Errorf("expected default args [fish -l], got %v", args)
	}

	// Verify OCI labels.
	labels := map[string]string{
		"org.opencontainers.image.source":      "https://github.com/MacroPower/dotfiles",
		"org.opencontainers.image.description": "Development container with nix home-manager tools",
	}
	for key, want := range labels {
		got, err := ctr.Label(ctx, key)
		if err != nil {
			return fmt.Errorf("reading label %s: %w", key, err)
		}

		if got != want {
			return fmt.Errorf("label %s: expected %q, got %q", key, want, got)
		}
	}

	return nil
}

// TestShellSSHReady verifies the static half of the shell image's SSH
// readiness (see toolchains/dev/ssh.go): the sshd privilege-separation
// user, an unlocked root shadow entry, root's passwd entry pointing at
// /home/dev and the fish login wrapper, the executable helper scripts,
// and the CMD-only image config.
//
// Not annotated with +check because it builds the full shell image
// (snapshot + strip). Run manually:
//
//	dagger call -m toolchains/dev/tests test-shell-sshready
func (m *Tests) TestShellSSHReady(ctx context.Context) error {
	ctr := dag.Dev().BuildShell()

	// No entrypoint, fish as default command: runtime command overrides
	// must exec directly instead of being parsed by fish as a script
	// path.
	ep, err := ctr.Entrypoint(ctx)
	if err != nil {
		return fmt.Errorf("reading entrypoint: %w", err)
	}

	if len(ep) != 0 {
		return fmt.Errorf("expected empty entrypoint, got %v", ep)
	}

	args, err := ctr.DefaultArgs(ctx)
	if err != nil {
		return fmt.Errorf("reading default args: %w", err)
	}

	if strings.Join(args, " ") != "fish -l" {
		return fmt.Errorf("expected default args [fish -l], got %v", args)
	}

	// sshd privsep user and group.
	passwd, err := ctr.File("/etc/passwd").Contents(ctx)
	if err != nil {
		return fmt.Errorf("reading /etc/passwd: %w", err)
	}

	if !strings.Contains(passwd, "sshd:x:74:74:") {
		return fmt.Errorf("/etc/passwd missing sshd privsep user")
	}

	group, err := ctr.File("/etc/group").Contents(ctx)
	if err != nil {
		return fmt.Errorf("reading /etc/group: %w", err)
	}

	if !strings.Contains(group, "sshd:x:74:") {
		return fmt.Errorf("/etc/group missing sshd group")
	}

	// Root's passwd entry: HOME at /home/dev, login shell at the fish
	// wrapper.
	var rootOK bool

	for line := range strings.SplitSeq(passwd, "\n") {
		fields := strings.Split(line, ":")
		if len(fields) == 7 && fields[0] == "root" {
			if fields[5] != homeDir || fields[6] != "/usr/local/bin/fish-login" {
				return fmt.Errorf("root passwd entry not rewritten: %s", line)
			}

			rootOK = true
		}
	}

	if !rootOK {
		return fmt.Errorf("/etc/passwd missing root entry")
	}

	// If the image ships a shadow file, root must not be locked there:
	// OpenSSH refuses all auth (even pubkey) for locked accounts.
	shadowCheck := `[ ! -f /etc/shadow ] || ` +
		`awk -F: '$1=="root"{locked = ($2=="" || $2 ~ /^[!*]/)} END{exit locked}' /etc/shadow`
	_, err = ctr.WithExec([]string{"sh", "-c", shadowCheck}).Sync(ctx)
	if err != nil {
		return fmt.Errorf("root is locked in /etc/shadow: %w", err)
	}

	// Helper scripts are baked in, executable, and on PATH.
	for _, script := range []string{"fish-login", containerInitBin, "sshd-entrypoint", "relink-managed"} {
		path := "/usr/local/bin/" + script
		_, err := ctr.WithExec([]string{testCmd, "-x", path}).Sync(ctx)
		if err != nil {
			return fmt.Errorf("%s not executable: %w", path, err)
		}

		_, err = ctr.WithExec([]string{"sh", "-c", "command -v " + script}).Sync(ctx)
		if err != nil {
			return fmt.Errorf("%s not on PATH: %w", script, err)
		}
	}

	// sshd runtime prerequisites.
	for desc, cmd := range map[string][]string{
		"privsep chroot": {testCmd, "-d", "/var/empty"},
		"lastlog":        {testCmd, "-f", "/var/log/lastlog"},
		"sshd binary":    {"sh", "-c", "command -v sshd"},
	} {
		_, err := ctr.WithExec(cmd).Sync(ctx)
		if err != nil {
			return fmt.Errorf("%s: %w", desc, err)
		}
	}

	return nil
}

// TestShellSSHLogin verifies SSH login end-to-end: the shell image runs
// sshd-entrypoint as a Dagger service (host key generation, literal
// authorized_keys via SSH_AUTHORIZED_KEYS, container-init pass-through)
// and a client connects with the matching private key. The remote
// command must run inside fish with the home-manager environment
// (HOME=/home/dev, hm bin dir on PATH) set up by the login wrapper.
//
// Not annotated with +check because it builds the full shell image
// (snapshot + strip). Run manually:
//
//	dagger call -m toolchains/dev/tests test-shell-sshlogin
func (m *Tests) TestShellSSHLogin(ctx context.Context) error {
	// Client keypair generated inside the dev container; the public half
	// is injected via SSH_AUTHORIZED_KEYS so no network fetch happens.
	keygen := dag.Dev().DevBase().
		WithExec([]string{"ssh-keygen", "-t", "ed25519", "-N", "", "-f", "/tmp/id"})
	pub, err := keygen.File("/tmp/id.pub").Contents(ctx)
	if err != nil {
		return fmt.Errorf("generating client key: %w", err)
	}

	server := dag.Dev().BuildShell().
		WithEnvVariable("SSH_AUTHORIZED_KEYS", pub).
		WithExposedPort(22).
		AsService(dagger.ContainerAsServiceOpts{
			// Through container-init to cover its exec pass-through.
			Args: []string{containerInitBin, "sshd-entrypoint"},
		})

	out, err := keygen.
		WithServiceBinding("shell", server).
		WithExec([]string{
			"ssh",
			"-o", "StrictHostKeyChecking=no",
			"-o", "UserKnownHostsFile=/dev/null",
			"-o", "IdentitiesOnly=yes",
			"-i", "/tmp/id",
			"root@shell",
			"echo HOME=$HOME; echo FISH=$FISH_VERSION; echo USER=$USER",
		}).
		Stdout(ctx)
	if err != nil {
		return fmt.Errorf("ssh login: %w", err)
	}

	// FISH_VERSION proves the login wrapper handed off to fish; HOME and
	// USER prove the wrapper pinned the home-manager environment.
	for _, want := range []string{"HOME=" + homeDir + "\n", "USER=root"} {
		if !strings.Contains(out, want) {
			return fmt.Errorf("ssh session env missing %q, got:\n%s", want, out)
		}
	}

	fishRe := regexp.MustCompile(`FISH=\d`)
	if !fishRe.MatchString(out) {
		return fmt.Errorf("remote command did not run in fish, got:\n%s", out)
	}

	return nil
}

// TestShellRelinkManaged verifies that relink-managed heals a persisted
// config dir whose home-manager symlinks were left pointing at an older
// image's generation (see toolchains/dev/scripts/relink-managed.sh). It
// dangles a managed link, seeds non-managed user state and an orphaned
// home-manager-owned dead link, runs the heal, and asserts the managed
// link is restored to the current generation, user state is untouched,
// and the orphan is pruned.
//
// Not annotated with +check because it builds the full shell image
// (snapshot + strip). Run manually:
//
//	dagger call -m toolchains/dev/tests test-shell-relink-managed
func (m *Tests) TestShellRelinkManaged(ctx context.Context) error {
	// CLAUDE.md is a guaranteed home-manager-managed symlink
	// (home/claude.nix home.file.".claude/CLAUDE.md"). The fake store
	// hash stands in for an older image's generation that no longer
	// exists after an update.
	const script = `set -e
canary="$HOME/.claude/CLAUDE.md"
fake=/nix/store/00000000000000000000000000000000-home-manager-files

# Baseline: the managed canary resolves in the fresh image.
good=$(readlink -f "$canary")
[ -e "$good" ] || { echo "baseline canary target missing: $good"; exit 1; }

# Simulate a persisted volume from an older image: point the managed
# link at a now-nonexistent generation, seed non-managed user state, and
# drop an orphaned home-manager-owned dead link inside a managed dir.
ln -sfn "$fake/.claude/CLAUDE.md" "$canary"
mkdir -p "$HOME/.claude/projects"
echo userdata > "$HOME/.claude/projects/foo.jsonl"
ln -sfn "$fake/.claude/removed-skill" "$HOME/.claude/orphan-link"

# Pre-heal: the canary dangles.
[ -e "$canary" ] && { echo "expected dangling canary before heal"; exit 1; }

relink-managed

# Post-heal: canary resolves to the current generation again...
[ -e "$canary" ] || { echo "canary still dangling after heal"; exit 1; }
[ "$(readlink -f "$canary")" = "$good" ] || { echo "canary not healed to original target"; exit 1; }
# ...non-managed user state is untouched...
[ "$(cat "$HOME/.claude/projects/foo.jsonl")" = "userdata" ] || { echo "user state clobbered"; exit 1; }
# ...and the orphaned managed dead link was pruned.
[ -L "$HOME/.claude/orphan-link" ] && { echo "orphan link not pruned"; exit 1; }
echo OK
`

	_, err := dag.Dev().BuildShell().
		WithEnvVariable("HOME", homeDir).
		WithExec([]string{"sh", "-c", script}).
		Sync(ctx)
	if err != nil {
		return fmt.Errorf("relink-managed heal: %w", err)
	}

	return nil
}

// TestShellMcpSync verifies that the container-init of the published
// shell image syncs the MCP servers of a persisted claude.json with the
// image (see mcpSyncScript).
//
// Not annotated with +check because it builds the full shell image
// (snapshot + strip). Run manually:
//
//	dagger call -m toolchains/dev/tests test-shell-mcp-sync
func (m *Tests) TestShellMcpSync(ctx context.Context) error {
	_, err := dag.Dev().BuildShell().
		WithEnvVariable("HOME", homeDir).
		WithExec([]string{"sh", "-c", mcpSyncScript}).
		Sync(ctx)
	if err != nil {
		return fmt.Errorf("container-init MCP sync: %w", err)
	}

	return nil
}

const (
	// lintProbePath is the path of the Go file that [lintProbeToolchain]
	// adds to the test module, from the root of the toolchain.
	lintProbePath = "tests/lint_probe.go"

	// lintProbeSource is the content of the file at [lintProbePath]. It
	// lacks the space that gofmt puts after a comma, so golangci-lint
	// reports the file and golangci-lint --fix rewrites it.
	lintProbeSource = "package main\n\nvar _ = []int{1,2}\n"

	// lintProbeFixed is the content of the file at [lintProbePath] after
	// golangci-lint --fix rewrites [lintProbeSource].
	lintProbeFixed = "package main\n\nvar _ = []int{1, 2}\n"

	// unfixableProbeSource is the content of a file at [lintProbePath]
	// that golangci-lint --fix cannot fix in full. It holds the fault
	// of [lintProbeSource] and a function that no code calls.
	// golangci-lint reports that function and does not remove it. So
	// golangci-lint --fix exits with status 1 on the file, unless a
	// flag sets another status for a run that leaves an issue.
	unfixableProbeSource = "package main\n\nvar _ = []int{1,2}\n\nfunc lintProbeUnused() {}\n"

	// unfixableProbeFixed is the content of the file at [lintProbePath]
	// after golangci-lint --fix rewrites [unfixableProbeSource].
	unfixableProbeFixed = "package main\n\nvar _ = []int{1, 2}\n\nfunc lintProbeUnused() {}\n"

	// typeErrorProbeName is the name that [typeErrorProbeSource] calls.
	// No code declares it.
	typeErrorProbeName = "lintProbeUndefined"

	// typeErrorProbeSource is the content of a file at [lintProbePath]
	// that does not compile. It holds the fault of [lintProbeSource] and
	// a function whose body calls [typeErrorProbeName]. golangci-lint
	// reports the call as a typecheck issue and fixes nothing in the
	// module. The engine still generates the bindings of the module,
	// because it does not check the body of a function for them.
	typeErrorProbeSource = "package main\n\nvar _ = []int{1,2}\n\n" +
		"func lintProbeTypeError() { " + typeErrorProbeName + "() }\n"

	// rejectedLintConfig is a .golangci.yaml file that golangci-lint
	// rejects, because the file enables a linter that golangci-lint
	// does not have. golangci-lint then exits with status 3 and reads
	// no Go file.
	rejectedLintConfig = "version: \"2\"\nlinters:\n  enable:\n    - nosuchlinter\n"
)

// lintProbeToolchain returns the source directory of the dev toolchain
// with one more Go file in its test module. The file holds source at
// [lintProbePath].
func lintProbeToolchain(source string) *dagger.Directory {
	return dag.Dev().Toolchain().WithNewFile(lintProbePath, source)
}

// changesetPaths holds the paths that a changeset adds, modifies, and
// removes.
type changesetPaths struct {
	added    []string
	modified []string
	removed  []string
}

// readChangesetPaths returns the paths that changes adds, modifies, and
// removes.
func readChangesetPaths(ctx context.Context, changes *dagger.Changeset) (changesetPaths, error) {
	added, err := changes.AddedPaths(ctx)
	if err != nil {
		return changesetPaths{}, fmt.Errorf("listing the added paths: %w", err)
	}

	modified, err := changes.ModifiedPaths(ctx)
	if err != nil {
		return changesetPaths{}, fmt.Errorf("listing the modified paths: %w", err)
	}

	removed, err := changes.RemovedPaths(ctx)
	if err != nil {
		return changesetPaths{}, fmt.Errorf("listing the removed paths: %w", err)
	}

	return changesetPaths{added: added, modified: modified, removed: removed}, nil
}

// equal reports whether p and other hold the same paths in the same
// order.
func (p changesetPaths) equal(other changesetPaths) bool {
	return slices.Equal(p.added, other.added) &&
		slices.Equal(p.modified, other.modified) &&
		slices.Equal(p.removed, other.removed)
}

// TestCheckLintTestModule verifies that [Dev.CheckLint] lints the test
// module of the toolchain. The check passes on the source of the
// toolchain. It fails after the test adds a file with a finding to the
// test module. The test requires the error of that check to name the
// lint of the test module and no other lint.
//
// +check
func (m *Tests) TestCheckLintTestModule(ctx context.Context) error {
	err := dag.Dev().CheckLint(ctx)
	if err != nil {
		return fmt.Errorf("linting the toolchain: %w", err)
	}

	err = dag.Dev().CheckLint(ctx, dagger.DevCheckLintOpts{Toolchain: lintProbeToolchain(lintProbeSource)})
	if err == nil {
		return fmt.Errorf("CheckLint passed with a finding in %s", lintProbePath)
	}

	// CheckLint names the module of each failed lint by its path from
	// the root of the repository.
	want := "linting toolchains/dev/tests:"
	if !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), "linting toolchains/dev:") {
		return fmt.Errorf("expected only the lint of the test module to fail, got: %w", err)
	}

	return nil
}

// checkProbeFix returns nil when [Dev.Format] fixes only the probe file
// of a toolchain. The toolchain is the source of the dev toolchain with
// source at [lintProbePath]. checkProbeFix returns an error unless the
// changeset of Format modifies only that file and names it by its path
// from the root of the repository. It also returns an error unless the
// fixed file holds want.
func checkProbeFix(ctx context.Context, source, want string) error {
	changes := dag.Dev().Format(dagger.DevFormatOpts{Toolchain: lintProbeToolchain(source)})

	got, err := readChangesetPaths(ctx, changes)
	if err != nil {
		return fmt.Errorf("formatting the toolchain with %s: %w", lintProbePath, err)
	}

	probe := "toolchains/dev/" + lintProbePath

	wantPaths := changesetPaths{modified: []string{probe}}
	if !got.equal(wantPaths) {
		return fmt.Errorf("expected changes %+v, got %+v", wantPaths, got)
	}

	content, err := changes.After().File(probe).Contents(ctx)
	if err != nil {
		return fmt.Errorf("reading the fixed %s: %w", probe, err)
	}

	if content != want {
		return fmt.Errorf("fixed %s: expected %q, got %q", probe, want, content)
	}

	return nil
}

// TestFormatTestModule verifies that [Dev.Format] fixes a file of the
// test module and that its changeset holds only the fixed file. The
// changeset of the source of the toolchain is empty, so it holds none
// of the generated bindings that Format lints with. Then the test adds
// a file with a finding to the test module. The changeset of that
// source modifies only the file, names it by its path from the root of
// the repository, and holds its fixed content.
//
// +check
func (m *Tests) TestFormatTestModule(ctx context.Context) error {
	clean, err := readChangesetPaths(ctx, dag.Dev().Format())
	if err != nil {
		return fmt.Errorf("formatting the toolchain: %w", err)
	}

	if !clean.equal(changesetPaths{}) {
		return fmt.Errorf("expected no changes to the toolchain, got %+v", clean)
	}

	return checkProbeFix(ctx, lintProbeSource, lintProbeFixed)
}

// TestFormatExitStatus verifies that [Dev.Format] passes a run of
// golangci-lint that leaves an issue and fails when golangci-lint
// cannot run. First the test adds a file to the test module that holds
// a fault that golangci-lint fixes and an issue that it cannot fix.
// Format returns the fix of that file. Then the test passes Format a
// .golangci.yaml file that golangci-lint rejects. golangci-lint fixes
// nothing with that file, and the changeset of Format fails with the
// exit status of golangci-lint. The test fails when Format returns an
// empty changeset for that run.
//
// +check
func (m *Tests) TestFormatExitStatus(ctx context.Context) error {
	err := checkProbeFix(ctx, unfixableProbeSource, unfixableProbeFixed)
	if err != nil {
		return fmt.Errorf("formatting a file with an issue that golangci-lint cannot fix: %w", err)
	}

	rejected := dag.Dev(dagger.DevOpts{
		Source: dag.Directory().WithNewFile(".golangci.yaml", rejectedLintConfig),
	})

	_, err = readChangesetPaths(ctx, rejected.Format())
	if err == nil {
		return errors.New("expected Format to fail on a .golangci.yaml file that golangci-lint rejects")
	}

	// Dagger returns a dagger.ExecError for a step whose command exits
	// with a status that the step does not accept. The step of Format
	// exits with the status of golangci-lint, which is 3 on
	// rejectedLintConfig.
	want := 3

	var execErr *dagger.ExecError

	if !errors.As(err, &execErr) || execErr.ExitCode != want {
		return fmt.Errorf("expected exit status %d of golangci-lint, got: %w", want, err)
	}

	return nil
}

// TestFormatTypeError verifies that [Dev.Format] fails on a module that
// does not compile. The test adds a file to the test module that holds
// a fault that golangci-lint fixes and a call of a name that no code
// declares. golangci-lint reports the call as a typecheck issue and
// fixes nothing in the module. The step of Format that formats the
// test module then exits with status 1 and names toolchains/dev/tests
// on stderr, and its stdout carries the typecheck issue. The test
// fails when Format returns an empty changeset for that run.
//
// +check
func (m *Tests) TestFormatTypeError(ctx context.Context) error {
	changes := dag.Dev().Format(dagger.DevFormatOpts{Toolchain: lintProbeToolchain(typeErrorProbeSource)})

	_, err := readChangesetPaths(ctx, changes)
	if err == nil {
		return fmt.Errorf("expected Format to fail on the type error of %s", lintProbePath)
	}

	var execErr *dagger.ExecError

	if !errors.As(err, &execErr) {
		return fmt.Errorf("expected the error of a failed step, got: %w", err)
	}

	// The step exits with status 1, the default status of golangci-lint
	// for a run that leaves an issue.
	wantStatus := 1
	if execErr.ExitCode != wantStatus {
		return fmt.Errorf("expected exit status %d, got %d: %w", wantStatus, execErr.ExitCode, err)
	}

	// The stderr of the step names the module of lintProbePath by its
	// path from the root of the repository.
	wantStderr := "toolchains/dev/tests does not compile"
	if !strings.Contains(execErr.Stderr, wantStderr) {
		return fmt.Errorf("expected stderr to hold %q, got %q", wantStderr, execErr.Stderr)
	}

	// The stdout of the step holds the text report of golangci-lint.
	// That report puts the name of the linter in parentheses after the
	// text of each issue.
	wantStdout := "(typecheck)"
	if !strings.Contains(execErr.Stdout, wantStdout) || !strings.Contains(execErr.Stdout, typeErrorProbeName) {
		return fmt.Errorf("expected a %s issue that names %s, got stdout %q",
			wantStdout, typeErrorProbeName, execErr.Stdout)
	}

	return nil
}
