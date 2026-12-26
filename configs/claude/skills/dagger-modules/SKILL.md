---
name: dagger-modules
description: >-
  ALWAYS load BEFORE creating or editing Dagger modules, Dagger Functions, or
  Dagger-based CI pipelines.
---

# Dagger Modules: Go SDK

This skill covers the full lifecycle of building Dagger modules in Go: initialization, function design, types, caching, services, secrets, LLM integration, testing, dependencies, toolchains, and publishing.

This skill targets the Dagger **v1.0.0** CLI, and each command in it is a command of that version. Dagger 1.0 splits the `dagger.json` of Dagger 0.x into two config files, and this skill teaches those two files.

| File | Role |
| --- | --- |
| `dagger.toml` | Workspace config: the modules that a repository installs, their settings, and its SDKs |
| `dagger-module.toml` | Manifest of one module: its name, and the generated entrypoint or the runtime that Dagger loads it through |

Dagger 1.0 also runs a project that keeps its 0.x `dagger.json`. But in that project, the commands that install or remove modules, change the dependencies of a module, or create a module fail until `dagger workspace migrate` converts the project. Read [Dagger 0.x](#dagger-0x) before you change a project that holds a `dagger.json`.

Dagger detects a coding agent from its environment. Under an agent, the commands in this list run only when a flag says what to do with the changes that they return. `-y` (`--auto-apply`) applies the changes, and `--no-apply` shows them and writes nothing.

- `dagger generate`
- `dagger module init`
- `dagger workspace migrate` and `dagger module migrate`
- `dagger module client add`, `update`, and `rm`, which take `-y` and not `--no-apply`

`dagger call` and `dagger functions` are the 0.x names of `dagger api call` and `dagger api functions`. Dagger 1.0 runs both names, and `dagger --help` lists only the `dagger api` names.

The Go SDK is a Dagger module, `dagger.io/sdk/go`, that a workspace installs. This skill describes Go SDK v1.16.0, which targets Dagger v1.0.0. The `go.mod` of a new module declares **Go 1.27**, or Go 1.27.0 when the module is on the Go runtime. [Go version](references/go-modules.md#go-version) in go-modules.md covers those versions, the `go.mod` of an existing module, and the `go` command of an earlier release.

## Quick Reference

Each reference file covers one topic. Read only the files whose topic your task needs.

| Topic | Reference |
| --- | --- |
| Go code patterns, such as constructors, arguments, return types, enums, and error handling | [go-patterns.md](references/go-patterns.md) |
| Common recipes, such as builds, containers, and secrets | [cookbook.md](references/cookbook.md) |
| Core types, the DAG model, changesets, and how `+defaultPath` resolves | [concepts.md](references/concepts.md) |
| Function caching, layer caching, cache volumes, and cache invalidation | [caching.md](references/caching.md) |
| Service bindings, cached reads, endpoints, host ports, and service lifecycle | [services.md](references/services.md) |
| Secret arguments, secret providers, registry authentication, and Dockerfile secrets | [secrets.md](references/secrets.md) |
| Toolchain design, check functions, and toolchain customization | [toolchains.md](references/toolchains.md) |
| Module dependencies, workspace modules, and monorepos | [dependencies.md](references/dependencies.md) |
| LLM conversations, tools, workspaces, and MCP servers | [llm.md](references/llm.md) |
| Test modules, parallel tests, and testable examples | [testing.md](references/testing.md) |
| Publishing, versioning, GitHub Actions, and GitLab CI | [publishing.md](references/publishing.md) |
| `dagger-module.toml`, `dagger.toml`, `dagger.lock`, `engineVersion`, API names, and layout settings | [module-config.md](references/module-config.md) |
| The Go version of a module, `go.work`, and private Go modules | [go-modules.md](references/go-modules.md) |

## Module Layouts

Go SDK v1.16.0 generates a module in one of two layouts. Find the layout of a module before you edit it, because the layout sets its manifest, its package clause, and its API client.

`dagger module init go` creates a module with a generated entrypoint. The `dagger.json` modules of a 0.x project are on the Go runtime, and they remain there after `dagger workspace migrate` or `dagger module migrate` converts them. [Layout settings](references/module-config.md#layout-settings) in module-config.md covers the settings that create a new module on the Go runtime and that move a module from the Go runtime to a generated entrypoint.

| Attribute | Generated entrypoint | Go runtime |
| --- | --- | --- |
| `dagger-module.toml` | Holds an `[entrypoint]` table | Holds a `[runtime]` table |
| Package clause | `package my_module`, after the module name | `package main` |
| Dagger API | The constructors of `dagger.io/dagger/core`, such as `core.NewContainer()` | The methods of the global `dag` client, such as `dag.Container()` |
| Dependencies | One client package for each dependency, as in `mydep.New()` | The methods of `dag`, as in `dag.MyDep()` |

A module with a generated entrypoint has no `dag`. When its code calls `dag`, `dagger generate` fails with `undefined: dag`, and the error names the `globalClient` setting. That setting serves code that moves from the Go runtime, and [Layout settings](references/module-config.md#layout-settings) covers it. In new code, call the constructors of the `dagger.io/dagger/core` package. Each constructor carries the name of its `dag` method, and it takes the prefix `New` when a type of the Dagger API has that name, as `Container` does.

| Generated entrypoint | Go runtime |
| --- | --- |
| `core.NewContainer()` | `dag.Container()` |
| `core.NewDirectory()` | `dag.Directory()` |
| `core.NewCacheVolume("go-mod")` | `dag.CacheVolume("go-mod")` |
| `core.NewCurrentModule()` | `dag.CurrentModule()` |
| `core.NewLLM()` | `dag.LLM()` |
| `core.Git(url)` | `dag.Git(url)` |
| `core.HTTP(url)` | `dag.HTTP(url)` |
| `core.SetSecret(name, value)` | `dag.SetSecret(name, value)` |
| `mydep.New()` | `dag.MyDep()` |

The bindings of the module also set the package that names the types of the Dagger API:

| Bindings | Types |
| --- | --- |
| Go runtime | The `internal/dagger` package of the module declares them, as in `*dagger.Container` and `dagger.ContainerWithExecOpts` |
| Types of `dagger.io/dagger/core`, as in each new module with a generated entrypoint | That package declares them, as in `*core.Container` and `core.ContainerWithExecOpts`. The `main.go` that `dagger module init` writes names them there |

In modules that take their types from `dagger.io/dagger/core`, the `internal/dagger` package declares an alias only for each core type that the module used when `dagger generate` last ran. So when your code names a `dagger.` type that the module did not use before, the module fails to compile with an error such as `undefined: dagger.ContainerAsServiceOpts` until you run `dagger generate -y`. When the module has a `// +generate` function, that command also builds the module from the old bindings, so it fails with the same error. In that case, run `dagger generate WorkspaceSDK.generate -y`, which generates only the bindings. Each `core.` type compiles without a generate step. Most examples of this skill spell each type as `dagger.`, so write `core.` in its place in such a module.

Match each call to the layout of the module that you edit. Where an example of this skill calls the client of the other layout, translate the call with the table. In a module on the Go runtime, do not import `dagger.io/dagger/core`. The bindings of that module declare their own types, so a `*core.Container` is not a `*dagger.Container` there.

A module that moved from the Go runtime to a generated entrypoint keeps `package main`. It also keeps `dag` when its `globalClient` setting is `true`, so leave the existing calls of `dag` as they are. Call the core constructors in such a module only when its scope in `dagger.toml` sets `unifiedClients = true`. Without that setting, the module keeps the bindings of the Go runtime, which declare their own types, and it cannot use other modules.

## Module Creation Workflow

### 1. Initialize

Run these commands inside a Git repository.

```shell
# Once per workspace: install the Go SDK
dagger module install dagger.io/sdk/go

# Create the module
dagger module init go --name my-module -y
```

`dagger module install` records the SDK in `dagger.toml`, and it creates that file when the repository has none. `dagger init` creates only `dagger.toml`, so it does not create a module.

`dagger module init` creates the module in `.dagger/modules/my-module`, beside `dagger.toml`, and installs it in the workspace under the name `my-module`. It writes these files:
- `dagger-module.toml`: the module manifest
- `main.go`: a starter main object, in a package that the SDK names after the module, such as `my_module`
- `go.mod` and `go.sum`: standard Go module files
- `dagger.gen.go`, `.dagger-generated.json`, `cmd/my-module-dispatch/`, and `internal/dagger/`: generated code

With `--path <dir>`, the command creates the module in `<dir>`, relative to the current directory, and does not install it in the workspace. Add `--install` to install it, or `--main` to install it as the workspace main.

The main object name must match the module name in PascalCase. For `my-module`, the struct is `MyModule`.

### 2. Structure

```
.dagger/modules/my-module/
├── dagger-module.toml        # Manifest (generated)
├── go.mod
├── go.sum
├── main.go                   # Main object + functions
├── build.go                  # Additional functions (same package)
├── dagger.gen.go             # Generated code (do not edit)
├── .dagger-generated.json    # Record of the generated files (do not edit)
├── cmd/
│   └── my-module-dispatch/   # Generated code (do not edit)
└── internal/
    └── dagger/               # Generated code (do not edit)
        ├── dagger.gen.go     # Types of the Dagger API
        ├── clients/          # One client package per dependency
        └── entrypoint/       # main.dang and dang.toml, which Dagger loads the module through
```

Commit the generated code. Dagger loads a module that has a `dagger-module.toml` from its committed generated code, so the module fails to load without that code.

The SDK generates the client package of each dependency in `internal/dagger/clients/<name>/`, where `<name>` is the module name of the dependency.

A module on the Go runtime has no `cmd/` directory and no `internal/dagger/entrypoint/` directory. Its `internal/dagger/` directory holds `dagger.gen.go`, `core/`, and one bindings file for the module and for each dependency, such as `my-dep.gen.go`.

Split across multiple files in the same package freely. Only the top-level package is part of the public API. Give each Go file of the module directory the package clause of `main.go`, because the SDK refuses to generate a module directory that declares two packages.

Go SDK v1.16.0 does not add a module of either layout to a `go.work` file above the module directory. When the repository has a `go.work` file, add the new module from the directory of that file, as in `go work use .dagger/modules/my-module`. [Go workspaces](references/go-modules.md#go-workspaces) in go-modules.md covers the errors that the `go` command reports until `go.work` lists the module.

In a sub-package, import `dagger.io/dagger/core`, and call the core constructors and name the types there as in the module package:

```go
package utils

import "dagger.io/dagger/core"

func DoThing() *core.Directory {
    return core.NewContainer().From("golang:1.22").Directory("/src")
}
```

In a module on the Go runtime, a sub-package imports `dagger/<module>/internal/dagger` for the types, and `dag` exists only in the main package. Pass `dag` to the sub-package as a `*dagger.Client` parameter, and call the methods of that parameter there, as in `client.Container()`.

### 3. Write Functions

Every exported method on the main object becomes a Dagger Function. Read [go-patterns.md](references/go-patterns.md) for the full catalog of patterns.

A minimal module:

```go
package my_module

import (
    "context"

    "dagger.io/dagger/core"
)

type MyModule struct{}

func (m *MyModule) Build(ctx context.Context, src *core.Directory) *core.Container {
    return core.NewContainer().
        From("golang:1.22").
        WithDirectory("/src", src).
        WithWorkdir("/src").
        WithExec([]string{"go", "build", "-o", "app", "."})
}
```

### 4. Develop and Test

```shell
# Regenerate the bindings, and run every // +generate function of the workspace
dagger generate -y

# List the functions of an installed module
dagger functions my-module

# Call a function of an installed module
dagger call my-module build --src=.

# Call a function of a module that the workspace does not install, such as tests/
dagger call -m tests all

# Debug: drop into container shell at any point
dagger call my-module build --src=. terminal
```

Run `dagger generate -y` after every edit of a hand-written Go file of a module, even when the edit changes only a comment, an import, or a function body. The bindings hold the doc comments of the module and the line number of each object and function. So an edit that changes a doc comment or moves a declaration to another line makes them stale. The bindings of each local module that depends on the edited module also hold those comments and line numbers, and one run from the directory of `dagger.toml` regenerates every module of the workspace. On stale bindings, `dagger check` fails with `generated files are not up to date`. Commit the regenerated bindings with the change.

When the edited module has a `// +generate` function, or is a local dependency of a module that has one, regenerate in two passes:

```shell
# Regenerate only the bindings
dagger generate WorkspaceSDK.generate -y

# Run every // +generate function from the new bindings
dagger generate -y
```

A single `dagger generate -y` runs the `// +generate` functions from the old bindings. After you rename or remove a function, a module does not compile with its old bindings. The layout of the module then sets the result:

- **Generated entrypoint**: the command fails with an error such as `(*MyModule).Build undefined`. It does not apply any change, so the next run fails with the same error.
- **Go runtime**: the command regenerates the bindings and exits 0, but it does not run the `// +generate` functions of the module. It lists the module under `SKIPPED MODULES`.

`dagger call` and `dagger functions` take the install name of a module before the function name. The functions of the workspace main module do not take a module name. The functions of a module that `-m <path>` loads do not take one either. The other examples in this skill leave the module name out.

The version at which Dagger loads a module sets its API names. Each module at v1.0.0-beta.26 or a later version gets GraphQL-style names, and so does each new module. So `dagger call` names the method `E2ETest` as `e2e-test`, and it names the enum value of `TargetOSLinux` as `LINUX`. A raise of the version of an existing module from an earlier release renames parts of its API and of the core API. [API names](references/module-config.md#api-names) in module-config.md lists the renames.

### 5. Install Dependencies

Run the `dagger module client` commands from the module directory.

```shell
# Add a module dependency
dagger module client add github.com/user/module@version --sdk=go -y

# List the dependencies, with the TARGET that rm takes
dagger module client list --sdk=go

# Update the dependencies
dagger module client update --sdk=go -y

# Remove a dependency
dagger module client rm <TARGET> --sdk=go -y
```

`add` and `rm` change the `clients` list of the module in `dagger.toml`, and each `add`, `update`, and `rm` regenerates the module. The SDK then generates one client package for each dependency in `internal/dagger/clients/<name>/`, where `<name>` is the module name of the dependency. The name of the package is `<name>` in lowercase without its hyphens, so import the package under that name. Its `New` function takes the constructor arguments of the dependency and returns the main object of the dependency:

```go
import mydep "dagger/my-module/internal/dagger/clients/my-dep"

func (m *MyModule) Greet(ctx context.Context) (string, error) {
    return mydep.New().Hello(ctx)
}
```

A module on the Go runtime has no client packages. The SDK writes the `[[dependencies]]` entries of its `dagger-module.toml`, and its code calls a dependency through `dag`, as in `dag.MyDep().Hello(ctx)`. The next `dagger generate` replaces each manual edit of those entries except a changed `name`, so do not edit them by hand.

To create a module and a local dependency of it, generate the dependency before you write the code that calls it:

1. Create both modules with `dagger module init`. `dagger generate` skips a module directory that you create by hand, because `dagger.toml` does not list it.
2. Write the dependency, and run `dagger generate WorkspaceSDK.generate -y` from the directory of `dagger.toml`. From the directory of a module, the command regenerates only that module and the dependencies in its `clients` list.
3. Add the dependency to the calling module with `dagger module client add`.
4. Write the code that calls the dependency, and regenerate again.

`dagger module client add` reads the API of the dependency from its committed bindings. When those bindings are stale, the layout of the calling module sets the result:

- **Generated entrypoint**: the command compiles the calling module. So when the code already calls the new API, the command fails with an error such as `mydep.New().Hello undefined`. `dagger generate` then also fails, because the module imports a client package that does not exist. To recover, remove the calling code, and continue from step 2.
- **Go runtime**: the command does not compile the calling module. It fails only when the dependency does not compile with its old bindings, and the errors name the `dagger.gen.go` of the dependency. To recover, run `dagger generate -y` from the directory of `dagger.toml`, and then run the `add` command again from the module directory. You can keep the calling code.

After the calling module has the client, you can change both modules and regenerate them in one run.

`dagger install <ref>` and `dagger uninstall <name>` do not change a module. They add a module to the workspace and remove one, in `dagger.toml`. `dagger module update <name>` refreshes the version of an installed module, and `dagger lock update` refreshes the pins in `dagger.lock`.

## Dagger 0.x

Dagger 1.0 removed or changed several commands of Dagger 0.x, and it replaced `dagger.json`. This section maps each of those commands to its 1.0 form, and it covers a project that keeps its `dagger.json`.

### Commands

Do not run a command from the left column with the 1.0 CLI. It fails, or it does something else.

| Dagger 0.x | Dagger 1.0 |
| --- | --- |
| `dagger init --sdk=go --name=<name>` creates a module | `dagger module init go --name <name>` creates a module. `dagger init` rejects the `--sdk` and `--name` flags and creates only `dagger.toml`. |
| `dagger develop` regenerates the module code | Removed. `dagger generate` regenerates the bindings. |
| `dagger install <ref>` adds a dependency to a module | `dagger module client add <ref> --sdk=go` adds a dependency. `dagger install <ref>` installs a module in the workspace. |
| `dagger uninstall <name>` removes a dependency | `dagger module client rm <TARGET> --sdk=go` removes a dependency. `dagger uninstall <name>` removes a module from the workspace. |
| `dagger update <name>` updates a dependency | Fails. `dagger module client update` updates the dependencies of a module, `dagger module update` updates an installed module, and `dagger lock update` refreshes `dagger.lock`. |
| `dagger toolchain install <ref>` | Removed. `dagger install <ref>` installs the module in the workspace. |
| `dagger up` starts the services of the functions marked `// +up` | `dagger start` starts the service of every function that returns a `*dagger.Service` and does not require an argument, with or without the pragma. `dagger up` is a hidden alias of `dagger start`. |
| `dagger` with no arguments starts the interactive shell | Prints usage. `dagger -c '...'` and `dagger <file>` run Dagger Shell scripts. |

### Projects

A 0.x project holds a `dagger.json` and no `dagger.toml`. Dagger 1.0 runs the project without a migration, and it prints this notice:

```text
No workspace config found, inferring from dagger.json.
Run 'dagger workspace migrate' when ready. More info: https://docs.dagger.io/reference/upgrade-to-workspaces
```

The commands of this skill behave as follows in a 0.x project:

- `dagger call`, `dagger functions`, `dagger check`, `dagger generate`, and `dagger start` work. Dagger loads the modules and the toolchains from `dagger.json`.
- Dagger regenerates the bindings of a `dagger.json` module each time it loads the module. Changed functions do not need a generate step, and the `.gitignore` of the module keeps the generated files out of git.
- The commands that install modules, or that change the dependencies of a module, fail with `workspace is using legacy dagger.json config; run dagger workspace migrate first`. `dagger install`, `dagger module install`, and `dagger module client add` are among them. `dagger uninstall` fails with `module "<name>" is not installed in the workspace`. `dagger module init go` fails with `unknown command "go" for "dagger module init"`, because the CLI reads the SDKs of `dagger module init` from `dagger.toml`.
- `dagger workspace migrate` works, and it writes `dagger.toml` and the `dagger-module.toml` of each module that it converts. [Migration](#migration) says when to run it.
- `dagger module migrate` runs for a module whose `dagger.json` names an SDK and no toolchains or blueprint, and it writes the `dagger-module.toml` of that module. But in a project that has no `dagger.toml`, the command registers no SDK for the module, and `dagger generate` generates bindings only for the SDKs that `dagger.toml` registers. So the converted module fails to load until its bindings exist, and no command can generate them. Run `dagger module migrate` only after `dagger workspace migrate`.
- To add a dependency or a toolchain, edit `dagger.json`. A module lists its dependencies under `dependencies`, and the project lists its toolchains under `toolchains`. Each entry holds a `name` and a `source`.
- No 1.0 command creates a module in a 0.x project. To add one, copy `dagger.json`, `go.mod`, `go.sum`, `.gitignore`, and `main.go` from an existing module of the project. Write the new name into the `name` of `dagger.json`, the module path `dagger/<name>` of `go.mod`, the import of `dagger/<name>/internal/dagger` in `main.go`, and the main object. Then list the new module in the `dependencies` or the `toolchains` of the module or the project that uses it. For a test module, list the module under test in the `dependencies` of the test module instead.

### Migration

You should migrate a 0.x project only when the user asks for the migration. The migration replaces the `dagger.json` of the project and of each local module that the project installs. So it does not belong in a change that has another purpose.

1. Preview the migration with `dagger workspace migrate --no-apply`.
2. Apply it with `dagger workspace migrate -y`.
3. Generate the bindings with `dagger generate -y`. A migrated module fails to load until its bindings exist.
4. Commit `dagger.toml`, each `dagger-module.toml`, the generated code, and `dagger.lock`.

The migration installs each toolchain in `dagger.toml` as a module, and it removes the generated files from the `.gitignore` of each module. With `-y`, it skips each `dagger.json` module that the project does not install, such as a test module. After step 3, `dagger module migrate <path> -y` converts one of those skipped modules and registers its SDK scope in `dagger.toml`. Then run `dagger generate -y` again. Before step 3, the command fails for a module that depends on a migrated module, because the bindings of that dependency do not exist yet.

Before you migrate, give each module of the repository its own module path in `go.mod`, and change the imports of its `internal/dagger` package to match. When two modules declare the same path, such as two test modules at `dagger/tests`, both migrate commands can fail with `no required module provides package go.opentelemetry.io/otel/log/noop`.

When the source of a module is the repository root, the migration converts its `dagger.json` in place and does not install the module in `dagger.toml`. Plain `dagger call` then stops reaching the functions of the module, and the migration explains the change in `.dagger/migration-report.md`. Load the module with `-m .`, as in `dagger call -m . <function>`.

## Key Design Principles

### Functions are the building blocks
Each function should do one thing well. Accept typed inputs, return typed outputs. Functions run in sandboxed containers, so they do not have implicit access to the host.

### Lazy evaluation
Dagger operations are lazy. They execute only when a call that takes `ctx` resolves a scalar value. Build pipelines by chaining operations. Resolve intermediate values only when you need them. To force execution for side effects without extracting a value, call `Sync(ctx)`.

### Immutability drives caching
Every Dagger operation takes immutable inputs and produces immutable outputs. This content-addressing enables automatic caching. Embrace the functional, pipeline-style approach.

### Chain, do not orchestrate
Instead of imperative step-by-step scripting, compose operations into pipelines using method chaining. The DAG engine handles execution order, parallelism, and caching.

### Constructor for module-wide config
Use a `New()` constructor to accept module-wide configuration (source directory, base image, flags). Store config in exported struct fields so it serializes correctly.

```go
func New(
    // Project source directory, which defaults to the repository root
    // +optional
    // +defaultPath="/"
    // +ignore=["**/.git", "**/node_modules"]
    source *dagger.Directory,
) *MyModule {
    return &MyModule{Source: source}
}

type MyModule struct {
    Source *dagger.Directory
}
```

`dagger module init` puts the module in `.dagger/modules/<name>`. So in a Git repository, `+defaultPath="."` names the module directory, and `+defaultPath="/"` names the repository root. A module that another repository installs reads the project through a `*dagger.Workspace` argument instead, because its `/` names the root of its own repository. [Toolchain Design](references/toolchains.md) shows an example.

### Return the right type
- Return `*dagger.Container` when callers might chain further operations
- Return `*dagger.Directory` or `*dagger.File` for build artifacts
- Return `string` only for final output (stdout, computed values)
- Return `*MyModule` itself for builder-pattern chaining (`With*` methods)
- Return `error` alongside any type when operations can fail

## Function Arguments

Annotate arguments with Go comments to control their behavior:

```go
func (m *MyModule) Build(
    ctx context.Context,
    // Source code directory, which defaults to the repository root
    // +defaultPath="/"
    // +ignore=["**/.git", "**/vendor"]
    source *dagger.Directory,
    // Go build tags
    // +optional
    tags string,
    // Target OS
    // +default="linux"
    goos string,
    // Base container image
    // +defaultAddress="golang:1.22"
    base *dagger.Container,
) *dagger.Container {
```

Key annotations:
- `// +optional`: argument is not required. When omitted, Go scalars receive their zero value (`""`, `0`, `false`), and pointer and object types receive `nil`
- `// +default="value"`: default value for scalar arguments
- `// +defaultPath="."`: default path for Directory/File args. In git repos: absolute paths resolve from the repo root, relative paths from the directory of the module config file. Outside git repos: all paths resolve from the directory of the module config file
- `// +defaultAddress="image:tag"`: default image for Container args (for example, `"alpine:latest"` or `"golang:1.22"`)
- `// +ignore=["pattern", ...]`: exclude files from Directory/File args using gitignore-style patterns. Supports negation (`!`) to re-include. Order matters: `["*", "!**/*.go"]` includes only Go files
- `// +private`: hide a struct field from the API (still serialized)

Supported argument types: `string`, `bool`, `int`, `float64`, `[]string`, `*dagger.Directory`, `*dagger.File`, `*dagger.Container`, `*dagger.Service`, `*dagger.Secret`, `*dagger.Socket`, enums, and custom types.

## Caching Strategy

### Function caching (result-level)
By default, Dagger keeps the result of a function until the inputs of the function change or the engine needs the disk space. Functions that fetch data from outside Dagger, such as through an HTTP request of their own code, need a cache setting to return fresh data. Control the caching with a comment annotation above the function:

```go
// +cache="10m"
func (m *MyModule) FetchData(ctx context.Context) (string, error) {
```

Options: `"10s"`, `"10m"`, `"10h"` (TTL), `"session"` (current session only), `"never"` (always re-execute). Each TTL is at least 1 second, and Dagger does not cap it.

Cache key = module source code + argument values + parent object values. Any change invalidates.

Function caching and layer caching are independent. Even with `cache="never"`, unchanged internal steps, such as a `WithExec`, still use layer caching.

Modules whose `engineVersion` is lower than v0.19.4 default to `"session"` caching. To keep that default, add `disableDefaultFunctionCaching = true` to the module config before a manual edit or a generation raises the `engineVersion` to v0.19.4 or a later version. Neither the Dagger v1.0.0 CLI nor Go SDK v1.16.0 adds the flag. [dagger-module.toml](references/module-config.md#dagger-moduletoml) in module-config.md covers how to raise the `engineVersion` and when generation raises it. Remove the flag after you review the caching of each function, and the functions take the default caching.

Only the manifest of a module on the Go runtime declares an `engineVersion` and takes the flag. Do not add the flag to the manifest of a module with a generated entrypoint, because Go SDK v1.16.0 then refuses to generate the module.

### Cache volumes (filesystem-level)
Mount persistent caches for package managers and build caches:

```go
core.NewContainer().
    WithMountedCache("/go/pkg/mod", core.NewCacheVolume("go-mod")).
    WithEnvVariable("GOMODCACHE", "/go/pkg/mod").
    WithMountedCache("/root/.cache/go-build", core.NewCacheVolume("go-build")).
    WithEnvVariable("GOCACHE", "/root/.cache/go-build")
```

Cache volumes are scoped to the defining module by default. Pass them explicitly to share across modules.

### Cache invalidation
To bust a specific step's cache, inject a changing input:

```go
WithEnvVariable("CACHE_BUST", time.Now().String()).
WithExec([]string{"go", "build", "./..."})
```

The variable gets a new value only when Dagger runs the function. So put `// +cache="never"` above the function that sets the variable and above each function that calls it. Otherwise Dagger can return the earlier result of the function, and the step does not run again.

Commands that read state back from a service need the same variable with a new value for each command. [Services](#services) explains why.

See [caching.md](references/caching.md) for detailed caching guidance.

## Toolchains

Toolchains are modules designed for direct consumption without writing code. They provide ready-to-use functions and checks, so teams can add CI/CD capabilities with zero Dagger code.

```shell
# Users install your toolchain into their workspace
dagger install github.com/you/my-toolchain

# And use it directly
dagger call my-toolchain build
dagger check
```

`dagger install` records the module under `[modules.my-toolchain]` in the `dagger.toml` of the project. Toolchain is the Dagger 0.x name for such a module. 0.x projects list their toolchains under `toolchains` in `dagger.json`, and [Dagger 0.x](#dagger-0x) covers how to add one.

Dagger resolves `+defaultPath` against the Git repository that holds the module that declares it. So in a toolchain from another repository, `/` names the root of the toolchain repository, not the project. Dagger resolves the path against the project that installs the module in two cases only. Either the module is a toolchain or the blueprint of a 0.x project, or its `dagger.toml` entry sets `legacy-default-path = true`. `dagger workspace migrate` writes that key for each toolchain and for the blueprint that it migrates.

Without `legacy-default-path`, a toolchain reads the project through a `*dagger.Workspace` argument, which Dagger fills from the workspace. [Toolchain Design](references/toolchains.md) shows an example.

A good toolchain:
- Focuses on a single tool (eslint, pytest, golangci-lint) rather than being monolithic
- Takes a `*dagger.Workspace` argument in `New` and reads the project with `ws.Directory("/")`, so it works without explicit args
- Provides check functions (annotated with `// +check`) that integrate with `dagger check`
- Includes sensible defaults with customization via optional arguments

### Writing check functions

Annotate each check function with `// +check`. A check function does not take any required argument, but it can take optional arguments that have defaults. It returns only `error`, and the check fails when the error is not nil. To check a command, run the container with `Sync(ctx)` and return the error of `Sync`. `Sync` returns an error when the command exits with a non-zero code. Each check in this example runs a command that way:

```go
// Lint runs golangci-lint on the source code
// +check
func (m *MyModule) Lint(ctx context.Context) error {
    _, err := core.NewContainer().
        From("golangci/golangci-lint:latest").
        WithDirectory("/src", m.Source).
        WithWorkdir("/src").
        WithExec([]string{"golangci-lint", "run"}).
        Sync(ctx)
    return err
}

// Build verifies the project compiles
// +check
func (m *MyModule) Build(ctx context.Context) error {
    _, err := core.NewContainer().
        From("golang:1.22").
        WithDirectory("/src", m.Source).
        WithWorkdir("/src").
        WithExec([]string{"go", "build", "./..."}).
        Sync(ctx)
    return err
}
```

Do not return a `*dagger.Container` or another value from a check function. Dagger applies this rule to each module that it loads at a 1.0 beta or a later version. When a check function of such a module returns a value, Dagger fails to load the module with `check <Object>.<function> must return Void`. `Void` is the Dagger return type of a Go function that returns only `error`.

Every module that `dagger module init` creates loads at a 1.0 beta or a later version. Dagger loads a module on the Go runtime at the version that its `engineVersion` declares, and Go SDK v1.16.0 writes v1.0.0 there. A module with a generated entrypoint does not declare an `engineVersion`. Dagger loads it at the version that its `internal/dagger/entrypoint/dang.toml` declares, and Go SDK v1.16.0 writes v1.0.0 there too. [dagger-module.toml](references/module-config.md#dagger-moduletoml) in module-config.md covers the two manifests and that file.

Dagger does not apply the rule to a module whose `engineVersion` is lower than 1.0, such as a `dagger.json` module of a 0.x project. A check function of such a module can return a `*dagger.Container`. Dagger then runs the container, and the check fails when a command of the container exits with a non-zero code. Return only `error` from each check function that you add to such a module, so that the module still loads after its `engineVersion` rises to 1.0.

Checks from toolchains are namespaced: `dagger check my-toolchain:lint`. Run all checks from a toolchain with `dagger check my-toolchain:*`. List available checks with `dagger check -l`. `dagger check` resolves against the entire workspace (all modules and toolchains it contains), not just the current module. Pass `--fail-fast` to cancel remaining checks on the first failure.

### Toolchain customization

0.x projects customize a toolchain in its entry of the `toolchains` list in `dagger.json`:

```json
{
  "toolchains": [
    {
      "source": "github.com/you/golangci-lint-toolchain@v1.0.0",
      "customizations": [
        {
          "function": ["lint"],
          "argument": "version",
          "default": "v1.58.0"
        }
      ],
      "ignoreChecks": ["experimental-*"]
    }
  ]
}
```

1.0 workspaces hold these choices under `[modules.<name>]` in `dagger.toml`. The `settings` table sets the constructor arguments of the module, and `check.skip` lists the checks that `dagger check` leaves out. `dagger workspace migrate` converts each customization that has a setting to match.

See [toolchains.md](references/toolchains.md) for full toolchain design patterns.

## Services

Turn any container with exposed ports into a service with `AsService()`, then bind it to other containers with `WithServiceBinding()`. Services start lazily, are health-checked, de-duplicated within a session, and stop automatically after a 10-second grace period.

```go
func (m *MyModule) Test(ctx context.Context) (string, error) {
    db := core.NewContainer().
        From("postgres:16").
        WithEnvVariable("POSTGRES_PASSWORD", "test").
        WithExposedPort(5432).
        AsService(dagger.ContainerAsServiceOpts{UseEntrypoint: true})

    return core.NewContainer().
        From("golang:1.22").
        WithServiceBinding("db", db).
        WithExec([]string{"go", "test", "./..."}).
        Stdout(ctx)
}
```

`AsService` options: `UseEntrypoint: true` runs the container's default entrypoint; `Args: []string{...}` specifies a custom command.

The cache key of a `WithExec` covers the container and the definition of each bound service, not the data that other commands wrote to the running service. So a command that reads from a service can return the output of an earlier read. Set a variable to a new value, such as `WithEnvVariable("CACHE_BUST", time.Now().String())`, before each command that reads state back from a service. Do not share one value between commands. Set the variable before each `WithExec` that writes the state too, because cached writes do not run again.

Also put `// +cache="never"` above each function that reads or writes the state and above each function that calls it. Otherwise Dagger can return the earlier result of the function without running it. [Reading service state](references/services.md#reading-service-state) in services.md shows an example.

Key patterns:
- **Expose to host**: `dagger start` runs every function that returns a `*dagger.Service` and does not require an argument, and `dagger start -l` lists those functions
- **Expose one service**: `dagger call my-service up --ports 8080:80`
- **Accept host services**: `dagger call test --db=tcp://localhost:5432`
- **Custom hostnames**: `svc.WithHostname("mydb")` for service-to-service communication
- **Explicit lifecycle**: `svc.Start(ctx)` / `svc.Stop(ctx)` for precise control
- **Endpoints**: `ctr.WithServiceBinding("api", svc).WithServiceEndpointVariable("API_URL", "api", "tcp-8080", dagger.ContainerWithServiceEndpointVariableOpts{Scheme: "http"})` sets `API_URL` to the URL of port 8080 of the service. A module at a version earlier than v1.0.0-beta.33 calls `svc.Endpoint(ctx, dagger.ServiceEndpointOpts{Scheme: "http", Port: 8080})` instead
- **Persistent state**: mount cache volumes on service containers for data that should survive restarts

See [services.md](references/services.md) for advanced patterns (interdependent services, host services, persistent state, explicit lifecycle, endpoints).

## Secrets

Accept secrets as typed `*dagger.Secret` arguments, never as plain strings. Dagger never writes secrets to logs, and it never caches them on disk. It scrubs them from stdout and stderr, and it scopes them to the module that defines them.

Callers pass secrets via providers:

```shell
dagger call deploy --token=env://API_TOKEN
dagger call deploy --token=file://./token.txt
dagger call deploy --token=cmd://"vault read ..."
dagger call deploy --token=op://vault/item/field            # 1Password
dagger call deploy --token=vault://secret/deploy/api.token  # HashiCorp Vault
dagger call deploy --token=aws+sm://prod/github/token       # AWS Secrets Manager
```

Each `vault://` address has the form `vault://<mount>/<path>.<field>`. The first path segment names the KVv2 mount, and the field follows the last dot.

Always pass a full `<provider>://` scheme. Dagger 1.0 rejects a bare name such as `API_TOKEN`, and it rejects the short form `env:API_TOKEN`.

You can persist function arguments, including secret references, as user-defaults in a local `.env` file. Name each variable `MODULE_ARG` or `TYPE_FUNC_ARG`. Dagger matches the names without regard to case. Dagger stores the *reference* (for example, `env://API_TOKEN`), never the raw secret value, so the `.env` does not hold any secret material.

By default, secrets with identical plaintext share cache entries. For rotating secrets that should still share cache, use a `cacheKey`:

```shell
dagger call deploy --token=env://API_TOKEN?cacheKey=my-stable-key
```

Functions that return values referencing secrets created via `core.SetSecret()` behave as session-scoped caching regardless of configured TTL.

See [secrets.md](references/secrets.md) and [cookbook.md](references/cookbook.md) for secret code patterns.

## LLM Integration

The `LLM` type holds one conversation with a large language model. To use the model, queue a prompt, run the model with `Loop()`, and read the reply. Dagger v1.0.0 marks the LLM API as experimental.

```go
// Summarize returns a summary of a text
func (m *MyModule) Summarize(ctx context.Context, text string) (string, error) {
    return core.NewLLM().
        WithSystemPrompt("Summarize the text of the user in three sentences.").
        WithPrompt(text).
        Loop().
        LastReply(ctx)
}
```

`WithPrompt` queues the prompt and does not call the model. `Loop()` sends the queued prompt and runs the model until the model ends its turn. Dagger sends the prompt text unchanged and does not replace a `$name` in it, so build the text in Go.

The model acts only through the tools that the function gives it:

- `WithTools(object)` makes each eligible function of one Dagger object a tool. The Go comment of the function becomes the description of the tool.
- `WithMCPServer(name, service)` adds the tools of an external MCP server.
- `WithWorkspace(ws)` binds the workspace that the tools read and change. After the loop, `Workspace()` returns that workspace with the changes.

Modules on the Go runtime whose `engineVersion` is a 1.0 beta or a later version bind their own functions with `WithTools(dag.CurrentNode())`. With Go SDK v1.16.0, `core.CurrentNode()` fails in a module with a generated entrypoint. So choose the layout before you create a module that binds its own functions. [Tools](references/llm.md#tools) in llm.md covers the failure, and [Tool functions](references/llm.md#tool-functions) covers the arguments and the return types of a tool function.

Dagger serves `WithTools`, `WithWorkspace`, and `CurrentNode` only to a module that it loads at a 1.0 beta or a later version. The generated bindings of a module whose `engineVersion` is lower than 1.0, such as a `dagger.json` module of a 0.x project, do not declare these calls. So such a module fails to compile when it makes one of them, and it gives the model tools only through `WithMCPServer`. [LLM API methods](references/llm.md#llm-api-methods) in llm.md lists the changes that a raise of the `engineVersion` needs.

Dagger v1.0.0 does not declare an `Env` type. A module that calls `dag.Env()`, `WithEnv`, `Env().Output()`, `WithPromptVar`, or `History` fails to compile in each layout. [Removed API](references/llm.md#removed-api) in llm.md gives the replacement of each call.

### MCP integration

`WithMCPServer` takes a `*dagger.Service` that runs an MCP server. Dagger starts the service and talks to the server over its standard input and output:

```go
mcpServer := core.NewContainer().
    From("golang").
    WithExec([]string{"go", "install", "golang.org/x/tools/gopls@latest"}).
    WithExec([]string{"go", "install", "github.com/isaacphi/mcp-language-server@latest"}).
    WithDirectory("/src", source).
    WithWorkdir("/src").
    AsService(dagger.ContainerAsServiceOpts{
        Args: []string{"mcp-language-server", "--workspace", "/src", "--lsp", "gopls"},
    })

reply, err := core.NewLLM().
    WithMCPServer("lsp", mcpServer).
    WithPrompt("your prompt").
    Loop().
    LastReply(ctx)
```

To expose a module as an MCP server to a tool such as Claude Desktop or Cursor, run `dagger -m <module> mcp`. The command skips each module whose constructor requires an argument other than a `*dagger.Workspace`. `dagger --help` does not list the command, and Dagger v1.0.0 marks it as experimental.

See [LLM Integration](references/llm.md) for the tools, the workspace, and the methods of the `LLM` type.

## Testing Modules

Create a test module as a dependency:

```
my-module/
├── main.go
├── dagger-module.toml
├── tests/
│   ├── main.go
│   └── dagger-module.toml    # manifest of the test module
└── examples/
    └── go/
        ├── main.go
        └── dagger-module.toml  # testable examples (optional)
```

```shell
# From the directory of my-module
dagger module init go --name tests --path tests -y
cd tests && dagger module client add .. --sdk=go -y
```

`--path` creates the test module without installing it in the workspace, so load it with `-m`. Run tests from the parent directory with `dagger call -m tests all`, or from within the tests directory with `dagger call -m . all`.

Test functions are Dagger Functions that exercise the module under test. They call it through the client package that `dagger module client add` generates:

```go
import (
    "context"

    "dagger.io/dagger/core"

    mymodule "dagger/tests/internal/dagger/clients/my-module"
)

type Tests struct{}

func (t *Tests) TestBuild(ctx context.Context) error {
    src := core.NewCurrentModule().Source()
    _, err := mymodule.New(mymodule.MyModuleOpts{Source: src}).
        Build().
        Sync(ctx)
    return err
}

// All runs all tests — conventional entry point
func (t *Tests) All(ctx context.Context) error {
    if err := t.TestBuild(ctx); err != nil { return err }
    return nil
}
```

`MyModuleOpts` holds the optional arguments of the constructor of `my-module`. A test module on the Go runtime calls `dag.MyModule(dagger.MyModuleOpts{Source: src})` in place of `mymodule.New`.

Tests that write to a service and read the data back can pass on the result of an earlier run. Set a variable to a new value before each command of such a test that reads or writes, and put `// +cache="never"` above the test and above `All`. [Services](#services) explains why.

For parallel test execution, use `github.com/sourcegraph/conc/pool` or `golang.org/x/sync/errgroup`:

```go
import "github.com/sourcegraph/conc/pool"

func (t *Tests) All(ctx context.Context) error {
    p := pool.New().WithErrors().WithContext(ctx)
    p.Go(t.TestBuild)
    p.Go(t.TestLint)
    p.Go(t.TestUnit)
    return p.Wait()
}
```

**Testable examples**: Create an `examples/go/` module that both shows usage and acts as integration tests. These serve as documentation on daggerverse.dev and improve module discoverability.

## Publishing

1. Describe the module in the comment that opens `main.go`, above the `package` clause. Dagger v1.0.0 publishes the comment as the description of the module in each layout
2. Document functions with Go comments (they become API docs)
3. Run `dagger generate -y` and commit the generated code, because Dagger loads a published module from its committed bindings
4. Tag with semver: `git tag v1.0.0 && git push --tags`
5. First `dagger call` from someone indexes it on [daggerverse.dev](https://daggerverse.dev)

## Changesets

Functions can return a `*dagger.Changeset` to represent file modifications for the Dagger CLI to apply to the source directory. This is useful for code generation, formatting, and other source-modifying operations. Annotate a generator with `// +generate` to register it with the `dagger generate` command:

```go
// Generate runs go generate and returns changes to apply
// +generate
func (m *MyModule) Generate() *dagger.Changeset {
    generated := core.NewContainer().
        From("golang:1.22").
        WithDirectory("/app", m.Source).
        WithWorkdir("/app").
        WithExec([]string{"go", "generate", "./..."}).
        Directory("/app")
    return generated.Changes(m.Source)
}
```

`dagger generate` runs every `// +generate` function and merges their changesets into the source directory. Each `// +generate` function also gets a matching check automatically, so `dagger check` reports stale generated files. To run only the explicit checks, run `dagger check --generated=false`. To suppress the generated check of one generator, list the generator under `check.skip` in the `[modules.<name>]` entry of its module in `dagger.toml`. `check-generated = false` at the top of `dagger.toml` suppresses the generated checks of every module. 0.x projects list the checks to suppress in the `ignoreChecks` of each toolchain entry in `dagger.json`.

A caller at v1.0.0-beta.33 or a later version gets a `Generator` from a `// +generate` function that returns a `*dagger.Changeset`, and the Go function keeps its signature. The `Changeset()` method of the generator runs the function and returns its changes. Its `Stale()` method returns a check that fails when the function changes a file. The `dagger` CLI calls each module at the version of the CLI. So with the v1.0.0 CLI, `dagger call generate -y` exits 0 and does not write any file. To apply the changes of one generator, run `dagger generate <module>:<function> -y`, such as `dagger generate my-module:generate -y`.

When a function returns a changeset directly (not via `// +generate`), the CLI flag `-y` / `--auto-apply` applies it to the source directory. Functions can also return `[]*dagger.Changeset` for multiple sets of changes.

## Dagger Shell

Dagger Shell is a bash-style language for testing and debugging modules. Pipe syntax translates to function chaining. Pass a script inline with `-c`, or pass the path of a script file:

```shell
# Inline script
dagger -c 'build --src=. | publish ttl.sh/my-app'

# Test a function
dagger -c 'lint'

# Script file
dagger ./ci.dsh
```

`dagger` with no arguments prints usage. It does not start an interactive shell.

Key differences from `dagger call`:
- Pipe `|` chains function calls: `build | publish` means `build().publish()`
- Required args are positional, optional args use flags
- Shell variables: `ctr=$(container | from alpine)`
- Background jobs: `test & lint & .wait`

## CI Integration

Dagger pipelines run identically locally and in CI. Write pipeline logic in Dagger Functions, keep CI YAML minimal (just install Dagger and call `dagger check` or `dagger call`). See [publishing.md](references/publishing.md) for GitHub Actions and GitLab CI examples.

## Common Patterns Summary

| Pattern | When to Use | Reference |
| --- | --- | --- |
| Multi-stage build | Compile in one container, run in minimal image | [cookbook.md](references/cookbook.md) |
| Multi-platform build | Build for multiple OS/arch combinations | [cookbook.md](references/cookbook.md) |
| Builder pattern | `With*` methods returning `*MyModule` | [go-patterns.md](references/go-patterns.md) |
| `With()` composition | Reusable container modification functions | [go-patterns.md](references/go-patterns.md) |
| Concurrent execution | `errgroup`/`conc/pool` for parallel operations | [cookbook.md](references/cookbook.md) |
| Custom types | Group related data and functions | [go-patterns.md](references/go-patterns.md) |
| Service binding | Test against databases, APIs | [services.md](references/services.md) |
| Cache volumes | Speed up package manager installs | [caching.md](references/caching.md) |
| LLM agents | AI-powered code generation and review | [llm.md](references/llm.md) |
| Error inspection | Handle exec failures gracefully | [go-patterns.md](references/go-patterns.md) |
| Changesets | Return source modifications from functions | SKILL.md (above) |
| Mount vs copy | `WithMountedDirectory` (fast, temp) vs `WithDirectory` (persisted) | [cookbook.md](references/cookbook.md) |
| Minimal images | `WithRootfs` for scratch-like containers | [cookbook.md](references/cookbook.md) |
| Interactive debug | `Terminal()` for shell access mid-pipeline | [cookbook.md](references/cookbook.md) |
| Registry auth | `WithRegistryAuth` for private registries | [cookbook.md](references/cookbook.md) |
| Custom telemetry | `Tracer()` for named spans in UI | [cookbook.md](references/cookbook.md) |
| MCP servers | Expose modules to Claude/Cursor or connect external MCP | [llm.md](references/llm.md) |
