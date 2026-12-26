# Dependencies and Monorepos

Match the calls of each example to the layout of your module. [Module Layouts](../SKILL.md#module-layouts) in SKILL.md maps each constructor of `dagger.io/dagger/core` to its method of the global `dag` client.

## Module Dependencies

### Installing

Run the `dagger module client` commands from the directory of the module that takes the dependency. Each `add`, `update`, and `rm` regenerates that module, and `-y` applies the changes.

```shell
dagger module client add github.com/user/module@v1.0.0 --sdk=go -y
```

The command records the dependency in the `clients` list of the module in `dagger.toml`. What the SDK then generates depends on the layout of the module:

- **Generated entrypoint**: the SDK generates a client package in `internal/dagger/clients/<name>/`, where `<name>` is the module name of the dependency. It does not write the dependency to `dagger-module.toml`.
- **Go runtime**: the SDK writes the matching `[[dependencies]]` entry of `dagger-module.toml`, and it generates the bindings of the dependency in `internal/dagger/`. The next `dagger generate` replaces each manual edit of that entry except a changed `name`, so do not edit it by hand.

### Using in code

A module with a generated entrypoint calls a dependency through its client package. The `New` function of the package takes the constructor arguments of the dependency and returns its main object:

```go
import "dagger/my-module/internal/dagger/clients/golang"

func (m *MyModule) Build(ctx context.Context, src *dagger.Directory) *dagger.Directory {
    return golang.New().Build(src)
}
```

The name of a client package is the name of its directory in lowercase without the hyphens, such as `mydep` for `clients/my-dep/`. So import such a package under that name, as in `import mydep "dagger/my-module/internal/dagger/clients/my-dep"`.

The optional arguments of a constructor go in an options struct that the package names after the dependency, as in `mydep.New(mydep.MyDepOpts{Source: src})`. The optional arguments of a function go in a struct such as `mydep.MyDepBuildOpts`.

A module on the Go runtime calls a dependency through the global `dag` client, as in `dag.Golang().Build(src)`. Its options structs live in the `internal/dagger` package, as in `dagger.MyDepOpts`.

### Local dependencies

```shell
dagger module client add ./path/to/local-module --sdk=go -y
```

Generate the bindings of the local module before you add it, as [Install Dependencies](../SKILL.md#5-install-dependencies) in SKILL.md describes. Both modules must be in the same git repository. Write a local path with a leading `./` or `../`. The command rejects a bare name such as `local-module`.

### Managing dependencies

```shell
dagger module client list --sdk=go              # list the dependencies, with the TARGET that rm takes
dagger module client update --sdk=go -y         # update every dependency of the module
dagger module client rm <TARGET> --sdk=go -y    # remove
```

Module references use the format `[proto://]host/repo[/subpath][@version]`.

### Workspace modules

`dagger install` and `dagger uninstall` do not change the dependencies of a module. They act on the modules that the workspace installs, in `dagger.toml`:

```shell
dagger install github.com/user/module@v1.0.0   # install a module in the workspace
dagger module update module-name                # refresh the version of an installed module
dagger uninstall module-name                    # remove
dagger lock update                              # refresh the pins in dagger.lock
```

## Monorepo Patterns

### Top-level orchestrator

```
repo/
├── dagger.toml                  # workspace config: installs the modules
├── ci/
│   ├── dagger-module.toml       # orchestrator module, the workspace main
│   └── main.go
├── services/
│   ├── api/
│   │   ├── dagger-module.toml   # API module
│   │   └── main.go
│   └── web/
│       ├── dagger-module.toml   # Web module
│       └── main.go
└── shared/
    ├── dagger-module.toml       # Shared utilities module
    └── main.go
```

The orchestrator module takes the service modules as dependencies and orchestrates cross-service operations. `dagger.toml` installs it as the workspace main, so `dagger call` takes its functions without a module name.

### Shared build patterns

Extract common build logic into a shared module that other modules depend on:

```go
// shared/main.go
type Shared struct{}

func (s *Shared) GolangBuildEnv(src *dagger.Directory) *dagger.Container {
    return core.NewContainer().
        From("golang:1.22").
        WithDirectory("/src", src).
        WithWorkdir("/src").
        WithMountedCache("/go/pkg/mod", core.NewCacheVolume("go-mod")).
        WithMountedCache("/root/.cache/go-build", core.NewCacheVolume("go-build"))
}
```

Even if unnecessary CI jobs trigger in a monorepo, Dagger's layer cache means most finish nearly instantly. CI event filters are a secondary optimization.
