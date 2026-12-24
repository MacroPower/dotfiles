# Go SDK Patterns

Before you copy an example, match its calls to the layout of your module. A module with a generated entrypoint calls the constructors of `dagger.io/dagger/core`, such as `core.NewContainer()`. A module on the Go runtime calls the methods of the global `dag` client, such as `dag.Container()`. [Module Layouts](../SKILL.md#module-layouts) in SKILL.md maps each constructor to its `dag` method.

## Table of Contents

1. [Module Structure](#module-structure)
2. [Constructors](#constructors)
3. [Function Signatures](#function-signatures)
4. [Arguments](#arguments)
5. [Return Types](#return-types)
6. [Builder Pattern (Chaining)](#builder-pattern-chaining)
7. [With() Composition](#with-composition)
8. [Custom Types](#custom-types)
9. [State and Getters](#state-and-getters)
10. [Enumerations](#enumerations)
11. [Interfaces](#interfaces)
12. [Error Handling](#error-handling)
13. [Lazy Evaluation and Sync](#lazy-evaluation-and-sync)
14. [Debugging](#debugging)
15. [Custom Telemetry](#custom-telemetry)
16. [Documentation](#documentation)

---

## Module Structure

### Minimal module

```go
package my_module

import (
    "context"

    "dagger.io/dagger/core"
)

type MyModule struct{}

func (m *MyModule) Hello(ctx context.Context) (string, error) {
    return core.NewContainer().
        From("alpine").
        WithExec([]string{"echo", "hello"}).
        Stdout(ctx)
}
```

`dagger module init go` names the package after the module, with an underscore in place of each hyphen. A module on the Go runtime declares `package main` and calls `dag.Container()`, without the `dagger.io/dagger/core` import.

### Multi-file module

All files share the same package, so give each file the package clause of `main.go`. Only the top-level package is public API:

```
main.go     — MyModule struct + core functions
build.go    — build-related functions
test.go     — test-related functions
```

### Sub-packages

In a sub-package, import `dagger.io/dagger/core`, and call the core constructors and name the types there as in the module package:

```go
// utils/utils.go
package utils

import "dagger.io/dagger/core"

func DoThing() *core.Directory {
    return core.NewContainer().From("golang:1.22").Directory("/src")
}
```

In a module on the Go runtime, a sub-package imports `dagger/<module>/internal/dagger` for the types, and `dag` exists only in the main package. So a sub-package of such a module takes a `*dagger.Client` parameter, and the main package passes `dag` to it:

```go
func DoThing(client *dagger.Client) *dagger.Directory {
    return client.Container().From("golang:1.22").Directory("/src")
}
```

---

## Constructors

### Simple constructor with defaults

```go
func New(
    // +default="Hello"
    greeting string,
    // +default="World"
    name string,
) *MyModule {
    return &MyModule{
        Greeting: greeting,
        Name:     name,
    }
}

type MyModule struct {
    Greeting string
    Name     string
}

func (m *MyModule) Message() string {
    return fmt.Sprintf("%s, %s!", m.Greeting, m.Name)
}
```

### Constructor with complex type defaults

```go
func New(
    // +optional
    ctr *dagger.Container,
) *MyModule {
    if ctr == nil {
        ctr = core.NewContainer().From("alpine:3.14.0")
    }
    return &MyModule{Ctr: *ctr}
}

type MyModule struct {
    Ctr dagger.Container
}
```

### Constructor accepting source directory

This is the most common pattern for build/CI modules:

```go
func New(
    // Project source directory, which defaults to the repository root
    // +defaultPath="/"
    // +ignore=["**/node_modules", "**/.git"]
    source *dagger.Directory,
) *MyModule {
    return &MyModule{Source: source}
}

type MyModule struct {
    Source *dagger.Directory
}
```

In a Git repository, `+defaultPath="/"` names the root of the repository that holds the module. `+defaultPath="."` names the module directory, which `dagger module init` puts in `.dagger/modules/<name>`. A module that another repository installs reads the project through a `*dagger.Workspace` argument instead, as the [example toolchain](architecture.md#example-toolchain) does.

### Important

- Fields must be **exported** (capitalized) to serialize correctly across Dagger calls
- Use `// +private` on struct fields to hide them from the API while keeping serialization
- Each module has exactly one constructor
- Constructor parameters become flags on the `dagger` command directly (for example, `dagger call --name=Foo message`)

---

## Function Signatures

### Basic patterns

```go
// No args, no error
func (m *MyModule) Version() string

// With context and error (needed for any Dagger API call that resolves a value)
func (m *MyModule) Build(ctx context.Context) (string, error)

// Accepting and returning Dagger types (lazy — no ctx needed)
func (m *MyModule) Container(src *dagger.Directory) *dagger.Container

// Returning void with possible error
func (m *MyModule) Verify(ctx context.Context) error
```

### Check functions

Annotate functions with `// +check` to register them as checks that run with `dagger check`. A check function takes no required argument, but it can take optional arguments that have defaults. It returns only `error`, and the check fails when the error is not nil. To check a command, run the container with `Sync(ctx)` and return the error of `Sync`. `Sync` returns an error when the command exits with a non-zero code. Each check in this example runs a command that way:

```go
// Lint runs the linter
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

Do not return a `*dagger.Container` or another value from a check function. Dagger applies this rule to each module that it loads at a 1.0 beta or a later version. When a check function of such a module returns a value, Dagger fails to load the module with `check <Object>.<function> must return Void`. [Check functions](architecture.md#check-functions) in architecture.md covers the modules whose `engineVersion` is lower than 1.0.

### When to include `context.Context`

Include `ctx` whenever the function makes Dagger API calls that resolve values (`.Stdout(ctx)`, `.Sync(ctx)`, `.Export(ctx, ...)`). If the function constructs a pipeline and resolves nothing, `ctx` is not needed.

### When to return `error`

Return `error` alongside your value type whenever the function calls operations that can fail — essentially any API call that takes `ctx`.

---

## Arguments

### Strings with defaults

```go
func (m *MyModule) Greet(
    // Who to greet
    // +default="World"
    name string,
) string {
    return "Hello, " + name
}
```

### Optional arguments

When `// +optional` is used, omitted Go scalar arguments receive their zero value (`""` for strings, `0` for ints, `false` for bools). Omitted pointer/object types receive `nil`. Check for zero values to detect whether the caller provided the argument:

```go
func (m *MyModule) Build(
    ctx context.Context,
    src *dagger.Directory,
    // +optional
    tags string,
) *dagger.Container {
```

### Directory and File arguments

```go
func (m *MyModule) Lint(
    // Source code, which defaults to the repository root
    // +defaultPath="/"
    // +ignore=["**/.git", "**/vendor"]
    src *dagger.Directory,
) *dagger.Container {
```

### Container arguments with default address

```go
func (m *MyModule) Version(
    ctx context.Context,
    // +defaultAddress="alpine:latest"
    ctr *dagger.Container,
) (string, error) {
    return ctr.WithExec([]string{"cat", "/etc/alpine-release"}).Stdout(ctx)
}
```

The `+defaultAddress` annotation provides a default container image when the caller omits the argument. Valid formats: `alpine:latest`, `golang:1.22`, `ghcr.io/owner/image:tag`.

### Secret arguments

```go
func (m *MyModule) Publish(
    ctx context.Context,
    // Registry token
    token *dagger.Secret,
) (string, error) {
```

### Array arguments

```go
func (m *MyModule) Build(
    ctx context.Context,
    // Build targets
    targets []string,
) *dagger.Directory {
```

### Boolean arguments

```go
func (m *MyModule) Build(
    ctx context.Context,
    // Enable verbose output
    // +optional
    verbose bool,
) (string, error) {
```

### Socket arguments

```go
func (m *MyModule) ClonePrivate(
    ctx context.Context,
    // SSH socket for authentication
    sshSocket *dagger.Socket,
) *dagger.Directory {
    return core.Git("git@github.com:user/repo.git",
        dagger.GitOpts{SSHAuthSocket: sshSocket}).
        Ref("main").Tree()
}
```

### Numeric arguments

```go
func (m *MyModule) Add(a int, b int) int { return a + b }
func (m *MyModule) Divide(a float64, b float64) float64 { return a / b }
```

---

## Return Types

### Returning containers (chainable)

```go
func (m *MyModule) Build(src *dagger.Directory) *dagger.Container {
    return core.NewContainer().
        From("golang:1.22").
        WithDirectory("/src", src).
        WithWorkdir("/src").
        WithExec([]string{"go", "build", "-o", "app"})
}
```

Callers can chain: `dagger call build --src=. publish --address=...`

### Returning directories/files

```go
func (m *MyModule) Build(src *dagger.Directory) *dagger.Directory {
    return core.NewContainer().
        From("golang:1.22").
        WithDirectory("/src", src).
        WithWorkdir("/src").
        WithExec([]string{"go", "build", "-o", "app"}).
        Directory("/src")
}
```

Callers can export: `dagger call build --src=. export --path=./out`

### Returning strings (final values)

```go
func (m *MyModule) Version(ctx context.Context) (string, error) {
    return core.NewContainer().
        From("alpine").
        WithExec([]string{"cat", "/etc/os-release"}).
        Stdout(ctx)
}
```

### Returning custom types

```go
type TestResult struct {
    Report   *dagger.File
    ExitCode int
}

func (m *MyModule) Test(ctx context.Context) (*TestResult, error) {
    // ...
}
```

---

## Builder Pattern (Chaining)

Return `*MyModule` from `With*` methods to enable fluent chaining:

```go
type MyModule struct {
    Greeting string
    Name     string
}

func (m *MyModule) WithGreeting(ctx context.Context, greeting string) (*MyModule, error) {
    m.Greeting = greeting
    return m, nil
}

func (m *MyModule) WithName(ctx context.Context, name string) (*MyModule, error) {
    m.Name = name
    return m, nil
}

func (m *MyModule) Message(ctx context.Context) (string, error) {
    greeting := m.Greeting
    if greeting == "" { greeting = "Hello" }
    name := m.Name
    if name == "" { name = "World" }
    return fmt.Sprintf("%s, %s!", greeting, name), nil
}
```

The `ctx`/`error` signature is the canonical pattern. If your `With*` methods do no async work, you can simplify to `func (m *MyModule) WithGreeting(greeting string) *MyModule` — both forms work.

Usage: `dagger call with-greeting --greeting=Hi with-name --name=Dagger message`

---

## With() Composition

The `With()` method on Dagger types accepts a function for reusable modifications. The type `dagger.WithContainerFunc` (defined as `func(*dagger.Container) *dagger.Container`) creates composable helpers:

```go
func EnvVariables(envs map[string]string) dagger.WithContainerFunc {
    return func(c *dagger.Container) *dagger.Container {
        for k, v := range envs {
            c = c.WithEnvVariable(k, v)
        }
        return c
    }
}

func (m *MyModule) Build(src *dagger.Directory) *dagger.Container {
    return core.NewContainer().
        From("golang:1.22").
        WithDirectory("/src", src).
        With(EnvVariables(map[string]string{
            "CGO_ENABLED": "0",
            "GOOS":        "linux",
            "GOARCH":      "amd64",
        })).
        WithExec([]string{"go", "build", "-o", "app"})
}
```

This pattern keeps container modification logic modular and testable.

---

## Custom Types

Define additional types alongside the main object. They are accessible only through chaining from the main object:

```go
import (
    "dagger.io/dagger/core"

    "dagger/my-module/internal/dagger"
)

type MyModule struct{}

func (m *MyModule) DaggerOrganization() *Organization {
    url := "https://github.com/dagger"
    return &Organization{
        URL:          url,
        Repositories: []*dagger.GitRepository{core.Git(url + "/dagger")},
        Members: []*Account{
            {"jane", "jane@example.com"},
            {"john", "john@example.com"},
        },
    }
}

type Organization struct {
    URL          string
    Repositories []*dagger.GitRepository
    Members      []*Account
}

type Account struct {
    Username string
    Email    string
}

func (a *Account) URL() string {
    return "https://github.com/" + a.Username
}
```

Custom types are automatically prefixed with the main object name in the API schema (for example, `MyModuleOrganization` and `MyModuleAccount`).

---

## State and Getters

Exported struct fields are automatically exposed as getter functions in the API:

```go
type MyModule struct {
    // The greeting to use (exposed as API function)
    Greeting string
    // Who to greet (hidden from API)
    // +private
    Name string
}
```

`Greeting` becomes queryable: `dagger call --name=Foo greeting` returns `"Hello"`.
`Name` is serialized but not exposed as a function.

---

## Enumerations

Restrict argument values to a predefined set:

```go
type TargetOS string

const (
    // Linux
    TargetOSLinux   TargetOS = "linux"
    // macOS
    TargetOSDarwin  TargetOS = "darwin"
    // Windows
    TargetOSWindows TargetOS = "windows"
)

func (m *MyModule) Build(
    ctx context.Context,
    // Target operating system
    targetOS TargetOS,
) *dagger.Container {
```

Comments above each const value become descriptions in the API. Dagger names each value in `SCREAMING_SNAKE_CASE` after its constant, without the name of the enum type. So callers pass `LINUX` for `TargetOSLinux`, and the function receives the string of the constant, `"linux"`. Before v1.0.0-beta.26, Dagger splits digits and acronyms of the name into more words, as [API names](architecture.md#api-names) in architecture.md describes.

Do not name an enum `Platform`. The Dagger API has a scalar of that name, so the module fails to load with `could not resolve enum def Platform`.

---

## Interfaces

Define abstract types for loose coupling between modules:

```go
type Buildable interface {
    DaggerObject
    Build(ctx context.Context) (*dagger.Directory, error)
}

func (m *MyModule) Deploy(ctx context.Context, app Buildable) error {
    dir, err := app.Build(ctx)
    // deploy dir...
}
```

Any module implementing the `Build` method can be passed as a `Buildable`. The SDK auto-generates conversion functions (for example, `AsMyModuleBuildable()`).

Interface function signature rules:
- Must embed `DaggerObject`
- Functions returning scalars/arrays: must accept `context.Context` and return `error`
- Functions returning chainable objects: must NOT return `error`, do not need `context.Context`
- Argument names are required (they map to GraphQL field argument names)

---

## Error Handling

### Standard Go errors

```go
func (m *MyModule) Build(ctx context.Context) (string, error) {
    out, err := core.NewContainer().
        From("golang:1.22").
        WithExec([]string{"go", "build", "./..."}).
        Stdout(ctx)
    if err != nil {
        return "", fmt.Errorf("build failed: %w", err)
    }
    return out, nil
}
```

### Inspecting execution errors

Use `*dagger.ExecError` to access stderr from failed commands:

```go
func (m *MyModule) Test(ctx context.Context) (string, error) {
    out, err := core.NewContainer().
        From("golang:1.22").
        WithExec([]string{"go", "test", "./..."}).
        Stdout(ctx)
    if err != nil {
        var e *dagger.ExecError
        if errors.As(err, &e) {
            return "", fmt.Errorf("tests failed:\n%s", e.Stderr)
        }
        return "", err
    }
    return out, nil
}
```

### Continuing after errors

Use `Expect: dagger.ReturnTypeAny` to allow non-zero exit codes instead of treating them as errors:

```go
func (m *MyModule) Test(ctx context.Context) (*TestResult, error) {
    ctr, err := core.NewContainer().
        From("golang:1.22").
        WithDirectory("/src", m.Source).
        WithWorkdir("/src").
        WithExec([]string{"go", "test", "-json", "./..."}, dagger.ContainerWithExecOpts{
            Expect: dagger.ReturnTypeAny,
        }).
        Sync(ctx)
    if err != nil {
        return nil, err
    }

    exitCode, _ := ctr.ExitCode(ctx)
    return &TestResult{
        Report:   ctr.File("/src/test-report.json"),
        ExitCode: exitCode,
    }, nil
}
```

### Input validation

```go
func (m *MyModule) Divide(a, b int) (int, error) {
    if b == 0 {
        return 0, fmt.Errorf("division by zero")
    }
    return a / b, nil
}
```

---

## Lazy Evaluation and Sync

Dagger operations are lazy — nothing executes until a scalar value (string, int, bool) is resolved. Use `Sync(ctx)` to force evaluation when you need side effects without extracting a value:

```go
// Force execution: Sync returns the object after executing the pipeline
func (m *MyModule) Deploy(ctx context.Context) error {
    _, err := core.NewContainer().
        From("alpine").
        WithExec([]string{"deploy.sh"}).
        Sync(ctx)
    return err
}

// Lazy: just builds the pipeline, nothing executes yet
func (m *MyModule) BuildEnv(src *dagger.Directory) *dagger.Container {
    return core.NewContainer().
        From("golang:1.22").
        WithDirectory("/src", src).
        WithWorkdir("/src")
}
```

Avoid resolving intermediate values prematurely — let the DAG engine optimize the entire pipeline.

---

## Debugging

### Interactive terminal

Drop into a container's shell at any point in the pipeline using `Terminal()`:

```go
func (m *MyModule) Debug(src *dagger.Directory) *dagger.Container {
    return core.NewContainer().
        From("golang:1.22").
        WithDirectory("/src", src).
        WithWorkdir("/src").
        WithExec([]string{"go", "build", "./..."}).
        Terminal()  // drops into interactive shell here
}
```

You can chain multiple `Terminal()` calls to inspect the container at different stages. From the CLI, attach a terminal to any function's output:

```shell
dagger call build --src=. terminal
```

For directories, specify a container and shell:

```go
dir.Terminal(dagger.DirectoryTerminalOpts{
    Container: core.NewContainer().From("ubuntu"),
    Cmd:       []string{"/bin/bash"},
})
```

---

## Custom Telemetry

A custom span shows one step of a function under a name of its own, in the terminal UI of Dagger and in the traces of Dagger Cloud. This example gets the tracer from the `Tracer` function of the module package, and it ends the span with `EndWithCause` of `github.com/dagger/otel-go`:

```go
import (
    "context"

    telemetry "github.com/dagger/otel-go"

    "dagger/my-module/internal/dagger"
)

// Deploy publishes an image in a span of its own
func (m *MyModule) Deploy(ctx context.Context, image *dagger.Container) (rerr error) {
    ctx, span := Tracer().Start(ctx, "deploying to production")
    defer telemetry.EndWithCause(span, &rerr)

    _, err := image.Publish(ctx, "registry.example.com/my-app:latest")
    return err
}
```

The example compiles in each layout. The generated `dagger.gen.go` of the module package declares `Tracer`. The generated code also imports `github.com/dagger/otel-go`, so the `go.mod` of the module already requires it. The import names the package `telemetry`, because the package declares the name `otel`.

Pass the `ctx` that `Start` returns to each Dagger call of the step, so that Dagger shows the call under the span.

`EndWithCause` ends the span, and it reads the error of the function through the pointer to the named return value `rerr`. When the error is not nil, `EndWithCause` marks the span as failed. The message of the returned error then holds a `[traceparent:<trace-id>-<span-id>]` marker, which names the span where the error began.

Do not import `dagger/my-module/internal/telemetry`, which the cookbook of the Dagger 0.21 docs imports. Dagger v1.0.0 and Go SDK v1.16.0 do not generate that package. So a module that imports it does not compile, and the `go` command reports `package dagger/my-module/internal/telemetry is not in std`.

---

## Documentation

Go comments on types and functions become API documentation:

```go
// MyModule provides CI/CD functions for Go projects.
type MyModule struct{}

// Build compiles the Go application and returns the build container.
// The container includes the compiled binary at /app.
func (m *MyModule) Build(
    ctx context.Context,
    // Source code directory containing go.mod
    src *dagger.Directory,
) *dagger.Container {
```

Write the description of a module in the comment before the `package` clause of the file that declares the main object. Dagger v1.0.0 publishes that comment for a module of each layout. It publishes only the first comment block of that file and drops each block after it, so put the whole description in one block. Blank lines end a comment block, so separate the paragraphs of the description with an empty `//` line:

```go
// A simple example module to say hello.
//
// Further documentation for the module here.
package main
```

When that file opens with a license header, Dagger publishes the header as the description.

These comments appear in `dagger functions`, `dagger call --help`, and on daggerverse.dev. LLM integration depends on these comments as well. When `WithTools` binds an object to an LLM, the comment of each function becomes the description of its tool. The model reads those descriptions to choose a tool and its arguments.
