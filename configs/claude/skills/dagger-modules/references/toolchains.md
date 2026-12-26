# Toolchain Design

Match the calls of each example to the layout of your module. [Module Layouts](../SKILL.md#module-layouts) in SKILL.md maps each constructor of `dagger.io/dagger/core` to its method of the global `dag` client.

Toolchains are modules optimized for zero-code consumption. Instead of importing one, users install it and call its functions directly.

## Design principles

1. **Single-tool focus**: one toolchain per tool (golangci-lint, not "Go toolchain"). This enables independent updates, tool-specific customization, and mixing across language stacks
2. **Workspace input**: take a `*dagger.Workspace` argument in `New` and read the project with `ws.Directory("/")`, so the toolchain works without explicit args
3. **Checks**: expose validation functions that integrate with `dagger check`
4. **Defaults**: give each optional argument a default, so the toolchain runs with no arguments

## Example toolchain

```go
func New(
    // The project that installs the toolchain, filled by Dagger
    ws *dagger.Workspace,
) *GolangciLint {
    return &GolangciLint{
        Source: ws.Directory("/", dagger.WorkspaceDirectoryOpts{
            Exclude: []string{"**/.git", "**/vendor"},
        }),
    }
}

type GolangciLint struct {
    Source *dagger.Directory
}

// Lint runs golangci-lint on the source code
// +check
func (m *GolangciLint) Lint(
    ctx context.Context,
    // +optional
    // +default="v1.57.2"
    version string,
) error {
    _, err := core.NewContainer().
        From("golangci/golangci-lint:" + version).
        WithDirectory("/src", m.Source).
        WithWorkdir("/src").
        WithMountedCache("/root/.cache/golangci-lint", core.NewCacheVolume("golangci-lint")).
        WithExec([]string{"golangci-lint", "run"}).
        Sync(ctx)
    return err
}
```

## Check functions

Check functions are the key integration point with `dagger check`:
- Annotate with `// +check` above the function
- Must not require any arguments (optional args with defaults are fine)
- Return only `error`, and the check fails when the error is not nil
- To check a command, run the container with `Sync(ctx)` and return the error of `Sync`, as `Lint` does in the [example toolchain](#example-toolchain). `Sync` returns an error when the command exits with a non-zero code
- A module that Dagger loads at a 1.0 beta or a later version fails to load when one of its check functions returns a value, such as a `*dagger.Container`. The error is `check <Object>.<function> must return Void`, and `Void` is the Dagger return type of a Go function that returns only `error`
- Dagger does not apply that rule to a module whose `engineVersion` is lower than 1.0, such as a `dagger.json` module of a 0.x project. A check function of such a module can return a `*dagger.Container`. Dagger then runs the container, and the check fails when a command of the container exits with a non-zero code
- Checks execute in parallel for maximum performance
- Checks from toolchains are namespaced: `dagger check golangci-lint:lint`
- Pattern-based filtering: `dagger check '*:lint-*'`, `dagger check 'golangci-lint:*'`. A pattern without a module name, such as `lint-*`, matches only the checks of the workspace main module
- List checks: `dagger check -l`
- `dagger check` (and `dagger generate`) resolve against the entire workspace (all modules and toolchains it contains), not just the current module
- `--fail-fast` cancels remaining checks on the first failure
- `// +generate` functions contribute their own checks. Skip those checks with `dagger check --generated=false` (see [Changesets](concepts.md#changesets) in concepts.md)

## Installation and usage

```shell
# Install into the workspace
dagger install github.com/you/golangci-lint-toolchain@v1.0.0

# Custom name
dagger install github.com/you/toolchain --name lint

# Use
dagger call lint lint
dagger check          # runs all checks from all toolchains
dagger check lint:*   # runs checks from "lint" toolchain only
```

`dagger install` records the module under `[modules.<name>]` in the `dagger.toml` of the project. Toolchain is the Dagger 0.x name for such a module. 0.x projects list their toolchains under `toolchains` in `dagger.json`, and Dagger 1.0 has no command that adds an entry to that list, so edit the file.

## Default path context

Dagger resolves `+defaultPath` against the Git repository that holds the module that declares it, as [Default Path Resolution](concepts.md#default-path-resolution) in concepts.md describes. It resolves the path against the project that installs the module in two cases only:

- The module is a toolchain or the blueprint of a 0.x project.
- The `dagger.toml` entry of the module sets `legacy-default-path = true`. `dagger workspace migrate` writes that key for each toolchain and for the blueprint that it migrates.

Toolchains read the project without that key through a `*dagger.Workspace` argument, as the [example toolchain](#example-toolchain) does. Dagger fills the argument from the workspace of a call that starts outside a module, such as a `dagger call` or a `dagger check`.

When a dependency takes a `*dagger.Workspace` argument, the module that calls it, such as a test module, should take one too and pass it to the dependency. The generated client takes a required workspace argument of the dependency as a parameter, and a `nil` there panics with `unexpected nil pointer for argument "ws"`. The client also lets the caller leave out an optional workspace argument of a constructor or a function. In Dagger v1.0.0 with Go SDK v1.16.0, the layout of the calling module then sets the result:

- **Go runtime**: the call fails with `no current workspace: workspace arguments are not inherited by module runtime calls; pass a Workspace explicitly`.
- **Generated entrypoint**: Dagger fills the argument from the workspace of the `dagger call` that started the calling function. But the cache key of the calling function does not include that workspace. So under the default caching, a later call can return the result of another project, or of the files before an edit.

  Passing the workspace prevents the stale result. So does a `+cache="session"` or `+cache="never"` annotation, but only when each function that Dagger calls on the way to the dependency carries one. When a function calls another function of its own module as plain Go, Dagger does not see that inner call, so the annotation of the inner function has no effect. For example, when `dagger call` names `All` and `All` calls `t.TestBuild(ctx)`, an annotation on `TestBuild` alone does not help.

`+defaultPath` serves the modules that read the repository that holds them, such as a module inside the project that it builds. It also serves the toolchains and the blueprint of a 0.x project. `ws.Directory` takes `Exclude` and `Include` patterns in place of `+ignore`. `ws.File` reads one file, and `ws.FindUp` returns the workspace path of the nearest file or directory with a given name.

## Customization in dagger.json

0.x projects customize a toolchain in `dagger.json`, without forking the toolchain:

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
        },
        {
          "argument": "source",
          "defaultPath": "/my-subdirectory"
        }
      ],
      "ignoreChecks": ["experimental-*"]
    }
  ]
}
```

Three customization mechanisms:
1. **Override argument defaults**: change default values for function arguments
2. **Override `defaultPath`**: redirect source directory for functions using `+defaultPath`
3. **Ignore checks**: skip specific checks by name (supports glob patterns, scoped to the toolchain)

1.0 workspaces hold these choices under `[modules.<name>]` in `dagger.toml`. The `settings` table sets the constructor arguments of the module, and `check.skip` lists the checks that `dagger check` leaves out. `dagger workspace migrate` converts each customization that has a setting to match.
