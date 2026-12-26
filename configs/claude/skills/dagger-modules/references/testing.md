# Testing Strategy

Match the calls of each example to the layout of your module. [Module Layouts](../SKILL.md#module-layouts) in SKILL.md maps each constructor of `dagger.io/dagger/core` to its method of the global `dag` client.

## Test module pattern

Create a `tests/` subdirectory that holds a module of its own, and add the parent module as its dependency:

```shell
cd my-module
dagger module init go --name tests --path tests -y
cd tests
dagger module client add .. --sdk=go -y
```

`--path` creates the test module without installing it in the workspace, so each command that calls it loads it with `-m`. The test module calls the parent module through the client package that `dagger module client add` generates:

```go
// tests/main.go
package tests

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
    if err := t.TestBuild(ctx); err != nil {
        return err
    }
    return nil
}
```

A test module on the Go runtime declares `package main` and imports `dagger/tests/internal/dagger`. It calls `dag.MyModule(dagger.MyModuleOpts{Source: src})` in place of `mymodule.New`.

## Running tests

```shell
# From the parent module directory
dagger call -m tests all

# Or from inside the tests directory
cd tests && dagger call -m . all
```

## Testing with services

```go
func (t *Tests) TestWithDB(ctx context.Context) error {
    db := core.NewContainer().
        From("postgres:16").
        WithEnvVariable("POSTGRES_PASSWORD", "test").
        WithExposedPort(5432).
        AsService(dagger.ContainerAsServiceOpts{UseEntrypoint: true})

    _, err := mymodule.New().
        Test(mymodule.MyModuleTestOpts{Db: db}).
        Sync(ctx)
    return err
}
```

## Parallel test execution

Using `github.com/sourcegraph/conc/pool` (recommended — simpler API than errgroup):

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

Or with `golang.org/x/sync/errgroup`:

```go
import "golang.org/x/sync/errgroup"

func (t *Tests) All(ctx context.Context) error {
    eg, gctx := errgroup.WithContext(ctx)
    eg.Go(func() error { return t.TestBuild(gctx) })
    eg.Go(func() error { return t.TestLint(gctx) })
    eg.Go(func() error { return t.TestUnit(gctx) })
    return eg.Wait()
}
```

## Testable examples

Create an `examples/go/` module that both showcases usage and acts as integration tests. Example functions serve as documentation on daggerverse.dev and improve module discoverability:

```shell
# From the directory of my-module
dagger module init go --name examples --path examples/go -y
cd examples/go
dagger module client add ../.. --sdk=go -y
```

```go
// examples/go/main.go
import mymodule "dagger/examples/internal/dagger/clients/my-module"

type Examples struct{}

func (e *Examples) MyModuleBuild(ctx context.Context) error {
    _, err := mymodule.New().Build().Sync(ctx)
    return err
}
```
