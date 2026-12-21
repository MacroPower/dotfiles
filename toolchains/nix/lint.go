package main

import (
	"context"
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"
	"sync"

	"dagger/nix/internal/dagger"
)

const (
	// golangciLintVersion is the golangci-lint image tag used by
	// [Nix.CheckLint] and [Nix.CheckLintTools].
	golangciLintVersion = "v2.11" // renovate: datasource=github-releases depName=golangci/golangci-lint

	// toolchainSubpath is the path of this toolchain from the root of
	// the project source.
	toolchainSubpath = "toolchains/nix"

	// toolsSubpath is the path of the directory of the tools from the
	// root of the project source.
	toolsSubpath = "tools"

	// toolModuleGlob matches the go.mod file of each Go module under
	// toolsSubpath, from the root of the project source.
	toolModuleGlob = toolsSubpath + "/**/go.mod"

	// lintDir is the directory of the lint container that stands for
	// the root of the project source.
	lintDir = "/src"
)

var (
	// goModules holds the path of each Go module of the toolchain from
	// the root of the toolchain. Each Go module is also a Dagger module.
	// golangci-lint does not lint a Go module that is nested in the
	// module of its working directory. [Nix.CheckLint] therefore runs it
	// in each module of this list.
	goModules = []string{".", "tests"}

	// toolGoModules holds the path of each Go module under tools/ from
	// the root of the project source. [Nix.CheckLintTools] runs
	// golangci-lint in each module of this list. It fails when tools/
	// holds a Go module that the list leaves out, so add each Go tool
	// to the list.
	toolGoModules = []string{
		"tools/cookie",
		"tools/copilot-api-proxy",
		"tools/hook-router",
		"tools/mcp-destiny",
		"tools/mcp-fetch",
		"tools/mcp-git",
		"tools/mcp-http-proxy",
		"tools/mcp-kubectx",
		"tools/mcp-opentofu",
	}
)

// lintSource returns the directory of this toolchain in the project
// source, with the generated bindings of each Go module. The code of a
// module imports its bindings, so golangci-lint cannot check the types
// of the module without them. The ignore list of the project source
// leaves the bindings out, so the function generates them.
func (m *Nix) lintSource() *dagger.Directory {
	src := m.Source.Directory(toolchainSubpath)
	withBindings := src

	for _, mod := range goModules {
		bindings := src.
			AsModuleSource(dagger.DirectoryAsModuleSourceOpts{SourceRootPath: mod}).
			GeneratedContextDirectory()
		withBindings = withBindings.WithDirectory("/", bindings)
	}

	return withBindings
}

// lintBase returns a golangci-lint container that holds the linter
// configuration of the project source at [lintDir]/.golangci.yaml. The
// working directory of the container is [lintDir]. A caller mounts
// each Go module under [lintDir] at its path in the project source.
// golangci-lint then reads that configuration in each of those
// modules, because it searches the parents of its working directory.
// The container mounts the caches of Go and of golangci-lint.
func (m *Nix) lintBase() *dagger.Container {
	return dag.Container().
		From("golangci/golangci-lint:"+golangciLintVersion).
		WithMountedCache("/go/pkg/mod", dag.CacheVolume("go-modules")).
		WithEnvVariable("GOMODCACHE", "/go/pkg/mod").
		WithMountedCache("/go/build-cache", dag.CacheVolume("go-build")).
		WithEnvVariable("GOCACHE", "/go/build-cache").
		WithFile(lintDir+"/.golangci.yaml", m.Source.File(".golangci.yaml")).
		WithWorkdir(lintDir).
		WithMountedCache("/root/.cache/golangci-lint", dag.CacheVolume("golangci-lint-"+golangciLintVersion))
}

// lintModules runs golangci-lint in each Go module of mods in ctr.
// mods holds the path of each module from the root of the project
// source, and ctr holds each module at that path under [lintDir]. The
// function lints the modules at the same time and returns after every
// lint ends, so one run reports the findings of each module. It names
// the module of each failed lint by its path in mods.
func lintModules(ctx context.Context, ctr *dagger.Container, mods []string) error {
	// No run of golangci-lint depends on another, so the runs start at
	// the same time. errs keeps the order of mods, whichever run ends
	// first.
	errs := make([]error, len(mods))

	var wg sync.WaitGroup

	for i, mod := range mods {
		wg.Go(func() {
			_, err := ctr.
				WithWorkdir(path.Join(lintDir, mod)).
				WithExec([]string{"golangci-lint", "run"}).
				Sync(ctx)
			if err != nil {
				errs[i] = fmt.Errorf("linting %s: %w", mod, err)
			}
		})
	}

	wg.Wait()

	return errors.Join(errs...)
}

// CheckLint verifies that golangci-lint passes on each Go module of
// this toolchain, which includes the test module. It reads the modules
// from toolchains/nix in the project source and the linter
// configuration from .golangci.yaml at the root of that source. It
// lints the modules at the same time and returns after every lint ends,
// so one run reports the findings of each module.
//
// +check
func (m *Nix) CheckLint(ctx context.Context) error {
	ctr := m.lintBase().
		WithMountedDirectory(path.Join(lintDir, toolchainSubpath), m.lintSource())

	mods := make([]string, 0, len(goModules))
	for _, mod := range goModules {
		mods = append(mods, path.Join(toolchainSubpath, mod))
	}

	return lintModules(ctx, ctr, mods)
}

// CheckLintTools verifies that golangci-lint passes on each Go module
// under tools/ in the project source, with the linter configuration
// from .golangci.yaml at the root of that source. It lints the modules
// at the same time and returns after every lint ends, so one run
// reports the findings of each module.
//
// The check reads the modules from a list in the toolchain. Before it
// lints them, it fails when a go.mod file under tools/ lies in a
// directory that the list leaves out. So a new Go tool cannot skip the
// lint.
//
// +check
func (m *Nix) CheckLintTools(ctx context.Context) error {
	files, err := m.Source.Glob(ctx, toolModuleGlob)
	if err != nil {
		return fmt.Errorf("listing %s: %w", toolModuleGlob, err)
	}

	err = checkToolModules(files)
	if err != nil {
		return err
	}

	ctr := m.lintBase().
		WithMountedDirectory(path.Join(lintDir, toolsSubpath), m.Source.Directory(toolsSubpath))

	return lintModules(ctx, ctr, toolGoModules)
}

// checkToolModules returns an error that names the directory of each
// go.mod file of files that toolGoModules does not list. files holds
// the path of each go.mod file under tools/ from the root of the
// project source.
func checkToolModules(files []string) error {
	var missing []string

	for _, file := range files {
		dir := path.Dir(file)
		if !slices.Contains(toolGoModules, dir) && !slices.Contains(missing, dir) {
			missing = append(missing, dir)
		}
	}

	if len(missing) == 0 {
		return nil
	}

	slices.Sort(missing)

	return fmt.Errorf(
		"toolGoModules in %s/lint.go does not list the Go modules %s",
		toolchainSubpath,
		strings.Join(missing, ", "),
	)
}
