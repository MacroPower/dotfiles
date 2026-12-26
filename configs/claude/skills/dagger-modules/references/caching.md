# Caching In Depth

Match the calls of each example to the layout of your module. [Module Layouts](../SKILL.md#module-layouts) in SKILL.md maps each constructor of `dagger.io/dagger/core` to its method of the global `dag` client.

## Function caching

Controls whether the entire function re-executes:

| Annotation | Behavior |
| --- | --- |
| (default) | Cached until the inputs change or the engine needs the disk space |
| `// +cache="10m"` | Cached for 10 minutes |
| `// +cache="session"` | Cached within current engine session only |
| `// +cache="never"` | Always re-executes |

Cache key = module source code + argument values + parent object values. Any change invalidates.

Duration format: integer + `"s"` (seconds), `"m"` (minutes), or `"h"` (hours). Each TTL is at least 1 second, and Dagger does not cap it.

Functions that fetch data from outside Dagger, such as through an HTTP request of their own code, need a TTL, `"session"`, or `"never"` to return fresh data. The default keeps their result until the inputs of the function change.

## Layer caching

Independent of function caching. Each `WithExec`, `WithFile`, `WithDirectory` etc. is individually cached by the container engine. Even if a function re-runs (`cache="never"`), unchanged internal steps still cache.

## Secrets and caching

Secrets are never cached on disk. Functions returning values that reference secrets created via `core.SetSecret()` behave as "session" caching regardless of configured TTL.

By default, layer cache entries are keyed on the secret's plaintext value — different values invalidate cache. For rotating secrets that should share cache (such as frequently rotated tokens that are functionally equivalent), callers can set a stable `cacheKey`:

```shell
dagger call deploy --token=env://API_TOKEN?cacheKey=my-stable-key
```

## Cache volumes

Persist filesystem state across runs. Package managers use cache volumes to reuse downloads between runs:

```go
// Go module + build cache
func (m *MyModule) buildEnv(src *dagger.Directory) *dagger.Container {
    return core.NewContainer().
        From("golang:1.22").
        WithDirectory("/src", src).
        WithWorkdir("/src").
        WithMountedCache("/go/pkg/mod", core.NewCacheVolume("go-mod")).
        WithEnvVariable("GOMODCACHE", "/go/pkg/mod").
        WithMountedCache("/root/.cache/go-build", core.NewCacheVolume("go-build")).
        WithEnvVariable("GOCACHE", "/root/.cache/go-build")
}
```

Common cache volume patterns:

| Tool | Cache Path | Volume Name | Env Var |
| --- | --- | --- | --- |
| Go modules | `/go/pkg/mod` | `go-mod` | `GOMODCACHE` |
| Go build | `/root/.cache/go-build` | `go-build` | `GOCACHE` |
| npm | `/root/.npm` | `npm-cache` | |
| pip | `/root/.cache/pip` | `pip-cache` | |
| Maven | `/root/.m2` | `maven-cache` | |
| Cargo | `/root/.cargo` | `cargo-cache` | |

Cache volumes are scoped to the defining module by default. Pass them explicitly to share across modules.

## Cache invalidation

To bust a specific step's cache, inject a changing input, and put `// +cache="never"` above the function:

```go
// +cache="never"
func (m *MyModule) FreshBuild(ctx context.Context, src *dagger.Directory) *dagger.Container {
    return core.NewContainer().
        From("golang:1.22").
        WithDirectory("/src", src).
        WithWorkdir("/src").
        WithEnvVariable("CACHE_BUST", time.Now().String()).
        WithExec([]string{"go", "build", "./..."})
}
```

The variable gets a new value only when Dagger runs the function. By default, Dagger returns the earlier result of a function whose inputs did not change, and the build does not run again. So put the pragma above each function that calls `FreshBuild` too.

The pragma does not replace the variable. Without the variable, Dagger runs the function and takes the build from the layer cache.

Commands that read state back from a service need the same variable with a new value for each command, because their cache key does not cover the data in the service. [Reading service state](services.md#reading-service-state) in services.md shows an example.

## Backwards compatibility (pre-v0.19.4)

Modules whose `engineVersion` is lower than v0.19.4 default to `"session"` caching for all functions. To keep that default, add a flag to the module config before a manual edit or a generation raises the `engineVersion` to v0.19.4 or a later version. Neither the Dagger v1.0.0 CLI nor Go SDK v1.16.0 adds the flag. [dagger-module.toml](module-config.md#dagger-moduletoml) in module-config.md covers how to raise the `engineVersion` and when generation raises it. The `dagger-module.toml` of a module on the Go runtime holds the flag in this form, and a 0.x `dagger.json` holds it as `"disableDefaultFunctionCaching": true`:

```toml
disableDefaultFunctionCaching = true
```

The flag preserves the session default. After you review the caching of each function and add the `// +cache` annotations that the functions need, remove the flag to opt in to the default caching.

Do not add the flag to the manifest of a module with a generated entrypoint. Such a manifest does not declare an `engineVersion`, and Go SDK v1.16.0 refuses to generate a module whose entrypoint manifest holds the flag.
