// CI functions of the dotfiles repository
//
// Each check runs one target of the root Taskfile in the Devbox
// environment of the repository, through the devbox toolchain of
// github.com/MacroPower/x. Developers run the same targets on their
// machines without Dagger, so CI and a local run execute the same
// commands with the same tools.

package main

import (
	"context"
	"fmt"

	"dagger/ci/internal/dagger"
)

const (
	// cacheNamespace prefixes the name of each cache volume of the
	// module.
	cacheNamespace = "go.jacobcolvin.com/dotfiles/ci"

	// devboxUser is the user of the devbox container. It owns each
	// mounted cache, so that the tasks can write to the cache.
	devboxUser = "devbox"

	// devboxHome is the home directory of devboxUser.
	devboxHome = "/home/" + devboxUser

	// nixConfig holds the Nix settings of the devbox container. The Nix
	// of that container does not turn on flakes by default.
	nixConfig = "experimental-features = nix-command flakes\nmax-jobs = auto\n"
)

// Ci runs the checks of the dotfiles repository in its Devbox
// environment. Create instances with [New].
type Ci struct {
	// Project source directory.
	Source *dagger.Directory
}

// New creates a [Ci] module with the project source directory.
func New(
	// Project source directory.
	// +defaultPath="/"
	// +ignore=["**/.git", "result", "lima/result*", "lima/*.qcow2*", ".devbox", ".direnv", ".playwright-cli", ".task", ".worktrees", ".claude/worktrees", "**/.claude/scheduled_tasks.lock", "**/.ruff_cache", "**/__pycache__", "tools/*/target", "tools/prose-lint/harper", "sbom.cdx.json", "secrets/.doppler-tmp.json", "secrets/*.tmp"]
	source *dagger.Directory,
) *Ci {
	return &Ci{Source: source}
}

// env returns the container of the Devbox environment with the project
// source. It mounts the caches of Go, golangci-lint, and Nix, so that a
// run reuses the work of earlier runs.
func (m *Ci) env() *dagger.Container {
	owner := dagger.ContainerWithMountedCacheOpts{Owner: devboxUser}

	return dag.Devbox(dagger.DevboxOpts{
		Source:         m.Source,
		CacheNamespace: cacheNamespace,
	}).
		WithSource().
		WithEnvVariable("NIX_CONFIG", nixConfig).
		WithMountedCache(devboxHome+"/.cache/nix", dag.CacheVolume(cacheNamespace+":nix-cache"), owner).
		WithMountedCache(devboxHome+"/go/pkg/mod", dag.CacheVolume(cacheNamespace+":gomod"), owner).
		WithEnvVariable("GOMODCACHE", devboxHome+"/go/pkg/mod").
		// A mount at pkg/mod leaves pkg to root, and go writes the state
		// of the checksum database to pkg/sumdb.
		WithMountedCache(devboxHome+"/go/pkg/sumdb", dag.CacheVolume(cacheNamespace+":gosumdb"), owner).
		WithMountedCache(devboxHome+"/.cache/go-build", dag.CacheVolume(cacheNamespace+":gobuild"), owner).
		WithEnvVariable("GOCACHE", devboxHome+"/.cache/go-build").
		WithMountedCache(devboxHome+"/.cache/golangci-lint", dag.CacheVolume(cacheNamespace+":golangci-lint"), owner)
}

// runTask runs one target of the root Taskfile in the Devbox
// environment. It returns an error when the target fails.
func (m *Ci) runTask(ctx context.Context, target string) error {
	_, err := m.env().
		WithExec([]string{"devbox", "run", "--", "task", target}).
		Sync(ctx)
	if err != nil {
		return fmt.Errorf("running task %s: %w", target, err)
	}

	return nil
}

// Lint runs `task lint`, which checks the format and the lint rules of
// the repository.
//
// +check
func (m *Ci) Lint(ctx context.Context) error {
	return m.runTask(ctx, "lint")
}

// Test runs `task test`, which runs the Go and the Python tests of the
// repository.
//
// +check
func (m *Ci) Test(ctx context.Context) error {
	return m.runTask(ctx, "test")
}

// FlakeCheck runs `task nix:flake-check`, which evaluates the flake and
// each host configuration for every system.
//
// +check
func (m *Ci) FlakeCheck(ctx context.Context) error {
	return m.runTask(ctx, "nix:flake-check")
}
