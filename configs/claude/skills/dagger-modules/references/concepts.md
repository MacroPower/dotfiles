# Core Concepts

Match the calls of each example to the layout of your module. [Module Layouts](../SKILL.md#module-layouts) in SKILL.md maps each constructor of `dagger.io/dagger/core` to its method of the global `dag` client.

## Core Types

| Type | Purpose | Example |
| --- | --- | --- |
| `Container` | OCI container image, chainable | `core.NewContainer().From("alpine")` |
| `Directory` | Filesystem directory reference | `core.NewDirectory()`, function args |
| `File` | Single file reference | `container.File("/app/binary")` |
| `Service` | Long-running network service | `container.AsService()` |
| `Secret` | Confidential data (never logged) | `core.SetSecret("key", "value")` |
| `CacheVolume` | Persistent filesystem cache | `core.NewCacheVolume("go-mod")` |
| `GitRepository` | Git repo reference | `core.Git("https://github.com/...")` |
| `Socket` | Unix/TCP socket | SSH auth sockets |
| `LLM` | Conversation with a large language model | `core.NewLLM()` |
| `Workspace` | Project that a function or an LLM reads and changes | Function args, and `dir.AsWorkspace()` in a module that Dagger loads at a 1.0 beta or a later version |
| `Changeset` | File modifications to apply to source | `dir.Changes(baseDir)` |

All types are immutable and content-addressed. Operations on them produce new instances rather than mutating state.

Additional utilities:
- `core.HTTP(url)`: fetches a file over HTTP and returns a `*dagger.File`
- `core.NewDirectory()`: creates an empty directory to build up incrementally
- `core.SetSecret(name, value)`: creates a secret programmatically

Options structs follow the naming convention `dagger.TypeMethodOpts` (for example, `dagger.ContainerAsServiceOpts` and `dagger.ContainerWithExecOpts`).

## The DAG Model

Dagger represents workflows as a Directed Acyclic Graph (DAG). Each operation is a node that takes immutable inputs and produces immutable outputs.

**Why this matters for module design:**
- Operations are lazy — nothing executes until a scalar value is resolved (via `ctx`)
- Identical operations with identical inputs are automatically deduplicated
- The DAG engine handles parallelism — you don't need to manage concurrency for independent operations
- Content addressing means changing any input invalidates downstream caches

**Practical implication:** Build pipelines by chaining operations. Resolve intermediate values only when you need them:

```go
// Good: single pipeline, engine optimizes execution
func (m *MyModule) Build(src *dagger.Directory) *dagger.Container {
    return core.NewContainer().
        From("golang:1.22").
        WithDirectory("/src", src).
        WithWorkdir("/src").
        WithExec([]string{"go", "build", "-o", "app"})
}

// Avoid: unnecessary intermediate resolution
func (m *MyModule) Build(ctx context.Context, src *dagger.Directory) (*dagger.Container, error) {
    ctr := core.NewContainer().From("golang:1.22")
    _, err := ctr.Stdout(ctx) // forces execution prematurely
    // ...
}
```

Use `Sync(ctx)` when you need to force execution for side effects without extracting a scalar:

```go
_, err := container.Sync(ctx)  // forces the pipeline to execute, returns the container
```

## Changesets

Functions can return `*dagger.Changeset` (or `[]*dagger.Changeset`) to represent file modifications that should be applied to the source directory. The `Directory.Changes()` method computes the diff between two directories:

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

The `// +generate` annotation registers the function with the `dagger generate` command, which runs every generator and merges all of their changesets into the source directory. Each `// +generate` function also gets a matching check automatically, so `dagger check` reports whether generated files are stale (committed output drifted from a fresh run). Use `dagger check --generated=false` to run only the explicit checks. To suppress the generated check of one generator, list the generator under `check.skip` in the `[modules.<name>]` entry of its module in `dagger.toml`. `check-generated = false` at the top of `dagger.toml` suppresses the generated checks of every module. 0.x projects list the checks to suppress in the `ignoreChecks` of each toolchain entry in `dagger.json`.

A caller at v1.0.0-beta.33 or a later version gets a `Generator` from a `// +generate` function that returns a `*dagger.Changeset`, and the Go function keeps its signature. The `Changeset()` method of the generator runs the function and returns its changes. Its `Stale()` method returns a check that fails when the function changes a file. The `dagger` CLI calls each module at the version of the CLI. So with the v1.0.0 CLI, `dagger call generate -y` exits 0 and does not write any file. To apply the changes of one generator, run `dagger generate <module>:<function> -y`, such as `dagger generate my-module:generate -y`.

For changesets returned without `// +generate`, the CLI prompts the user to apply them. Use `-y` / `--auto-apply` to apply automatically (useful in CI). Functions can return an array of changesets for multiple independent sets of changes.

## Default Path Resolution

How `+defaultPath` resolves depends on whether the module is in a git repository. The module config directory is the directory that holds the `dagger-module.toml` of the module, or its `dagger.json` in a 0.x project.

**Git repositories:**
| Default path | Context directory | Resolved path |
| --- | --- | --- |
| `/` | Repository root (`/`) | `/` |
| `/src` | Repository root (`/`) | `/src` |
| `.` | Module config directory (`/my-module`) | `/my-module` |
| `..` | Module config directory (`/my-module`) | `/` |

**Non-git directories:**
| Default path | Context directory | Resolved path |
| --- | --- | --- |
| `/` | Module config directory (`/my-module`) | `/my-module` |
| `.` | Module config directory (`/my-module`) | `/my-module` |

In git repos, absolute paths resolve from the repo root, and relative paths resolve from the module config directory. Outside git repos, all paths resolve from the module config directory.

These rules resolve a path against the module that declares the argument, and against the Git repository that holds that module. [Toolchain Design](toolchains.md) covers the modules whose paths resolve against the project that installs them.
