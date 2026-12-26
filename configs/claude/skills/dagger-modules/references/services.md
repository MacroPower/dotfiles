# Services

Match the calls of each example to the layout of your module. [Module Layouts](../SKILL.md#module-layouts) in SKILL.md maps each constructor of `dagger.io/dagger/core` to its method of the global `dag` client.

## Creating services

Any container with exposed ports can become a service. Use `AsService()` options to control startup:

```go
// Using the container's default entrypoint
func (m *MyModule) Database() *dagger.Service {
    return core.NewContainer().
        From("postgres:16").
        WithEnvVariable("POSTGRES_PASSWORD", "test").
        WithEnvVariable("POSTGRES_DB", "testdb").
        WithExposedPort(5432).
        AsService(dagger.ContainerAsServiceOpts{UseEntrypoint: true})
}

// Using a custom command
func (m *MyModule) HttpServer() *dagger.Service {
    return core.NewContainer().
        From("python").
        WithWorkdir("/srv").
        WithNewFile("index.html", "Hello, world!").
        WithExposedPort(8080).
        AsService(dagger.ContainerAsServiceOpts{
            Args: []string{"python", "-m", "http.server", "8080"},
        })
}
```

## Binding services

Use `WithServiceBinding` to make a service accessible from another container:

```go
func (m *MyModule) Test(ctx context.Context, src *dagger.Directory) (string, error) {
    db := m.Database()
    return core.NewContainer().
        From("golang:1.22").
        WithDirectory("/src", src).
        WithWorkdir("/src").
        WithServiceBinding("db", db).
        WithEnvVariable("DATABASE_URL", "postgres://postgres:test@db:5432/testdb").
        WithExec([]string{"go", "test", "./..."}).
        Stdout(ctx)
}
```

## Reading service state

The cache key of a `WithExec` covers the container and the definition of each service that the container binds. It does not cover the data that other commands wrote to the running service. So a command that reads from a service can return the output of an earlier run, and a test can pass when it must fail.

Set a variable to a new value, such as the current time, before each command that reads state back from a service. Do not share one value between commands, because a repeated read with the same value returns the output of the first read, even within one run. Set the variable before each `WithExec` that writes state too. Cached writes do not run again, so a service that starts empty does not hold their data.

Also put `// +cache="never"` above each function that reads or writes the state. By default, Dagger returns the earlier result of a function whose inputs did not change. The function then does not run, and the variable does not get a new value. Put the pragma above each function that calls such a function too, such as the `All` function of a test module. Otherwise Dagger can return the earlier result of `All` without running the tests. [Function caching](caching.md#function-caching) in caching.md lists the cache settings.

In this example, each call of `client` returns a container with a new value of the variable:

```go
// +cache="never"
func (m *MyModule) TestSet(ctx context.Context) error {
    db, err := core.NewContainer().
        From("redis:7-alpine").
        WithExposedPort(6379).
        AsService(dagger.ContainerAsServiceOpts{UseEntrypoint: true}).
        Start(ctx)
    if err != nil { return err }
    defer db.Stop(ctx)

    client := func() *dagger.Container {
        return core.NewContainer().
            From("redis:7-alpine").
            WithServiceBinding("db", db).
            WithEnvVariable("CACHE_BUST", time.Now().String())
    }

    _, err = client().WithExec([]string{"redis-cli", "-h", "db", "set", "key", "value"}).Sync(ctx)
    if err != nil { return err }

    got, err := client().WithExec([]string{"redis-cli", "-h", "db", "get", "key"}).Stdout(ctx)
    if err != nil { return err }
    if strings.TrimSpace(got) != "value" { return fmt.Errorf("unexpected value: %q", got) }
    return nil
}
```

## Service endpoints

Each service has named endpoints. Dagger names the endpoint of an exposed port after its protocol and its number, so `WithExposedPort(8080)` gives the endpoint `tcp-8080`. `svc.Endpoints(ctx)` lists the names of the endpoints of a service.

To pass the URL of an endpoint to a container, bind the service and set a variable to the URL:

```go
func (m *MyModule) Fetch(ctx context.Context) (string, error) {
    return core.NewContainer().
        From("alpine:3.22").
        WithServiceBinding("www", m.HttpServer()).
        WithServiceEndpointVariable("WWW_URL", "www", "tcp-8080", dagger.ContainerWithServiceEndpointVariableOpts{
            Scheme: "http",
        }).
        WithExec([]string{"sh", "-c", `wget -qO- "$WWW_URL"`}).
        Stdout(ctx)
}
```

`WithServiceEndpointVariable` takes the name of the variable, the alias of the binding, and the name of the endpoint. The variable holds a URL such as `http://tcp-8080.www:8080`. Without `Scheme`, the URL takes the app protocol of the endpoint as its scheme, and the value is `host:port` when the endpoint has no app protocol.

`svc.EndpointByName("tcp-8080")` returns the `*dagger.ServiceEndpoint` with that name. `EndpointByPort(8080)` and `EndpointByPath(path)` return the endpoint at a TCP port or at a Unix socket path. They fail when no endpoint or more than one endpoint matches.

A Dagger client that runs on the host reaches a service through a tunnel. `Host().Tunnel(svc)` returns a `*dagger.HostTunnel`, and its `Address(ctx, "tcp-8080")` starts the tunnel and returns the `host:port` of the endpoint on the host. The tunnel listens on 127.0.0.1 at the port of each TCP endpoint. Pass `svc.WithTCPPort("tcp-8080", 0)` to `Tunnel` to take a free host port, and call `Stop` on the tunnel after you use it.

Dagger serves these calls to each module and client at v1.0.0-beta.33 or a later version. A module at an earlier version gets `svc.Endpoint(ctx, dagger.ServiceEndpointOpts{Scheme: "http", Port: 8080})` in their place. That call returns the URL of a port of the service, and `Host().Tunnel` returns a `*dagger.Service` at that version.

## Exposing to host

`dagger start` runs the services of the workspace and forwards the ports that they expose to the host. The command runs until you stop it with Ctrl+C. It takes the names of the services to start, and `-l` lists the services:

```shell
dagger start             # every service of the workspace
dagger start database    # only the services that you name
dagger start -l          # list the services and start none
```

Every function that returns a `*dagger.Service` and does not require an argument is a service. The function does not need a pragma, so `dagger start` runs the `Database` and `HttpServer` functions in [Creating services](#creating-services). The objects that the main object returns can hold services too. `dagger start -l` lists the `Database` service of the object that an `Infra` function returns as `infra/database`.

The name of a service is its function name in kebab case. A service of a module that is not the workspace main module carries the install name of the module first, as in `my-module/database`.

`dagger start` also runs each function that returns a service only for other functions to bind, such as `Database`, which `Test` binds in [Binding services](#binding-services). To keep a service out of `dagger start` and `dagger start -l`, list it under `up.skip` in the `[modules.<name>]` entry of its module in `dagger.toml`:

```toml
[modules.my-module]
source = ".dagger/modules/my-module"
up.skip = ["database", "infra/database"]
```

Each entry of `up.skip` names a service without the module name, and a pattern can use `*` to match many names. 0.x projects list those services in the `ignoreServices` of the toolchain entry in `dagger.json`.

A service that no `[ports.<host-port>]` table names opens each of its ports under the same number on the host. To use other host ports, add `[ports.<host-port>]` tables to `dagger.toml`. The `backendService` key of each table names the service as `<module>:<service>`, and its `backendPort` key holds the port of the service. After a table names a service, `dagger start` opens only the host ports of the tables that name it. `dagger start` fails with `port collision detected` when two of the services that it starts claim the same host port. In that case, name the services to start, or map one of them to another host port.

0.x projects have no `dagger.toml`. Do not create one to map a port, because Dagger then loads only the modules of `dagger.toml` and stops loading the toolchains of `dagger.json`. In a 0.x project, list the mappings in the `portMappings` of the toolchain entry in `dagger.json`:

```json
{
  "toolchains": [
    {
      "name": "web-app",
      "source": "toolchains/web-app",
      "portMappings": {
        "web": ["3000:80"]
      },
      "ignoreServices": ["redis", "infra:database"]
    }
  ]
}
```

Each key of `portMappings` names a service of the toolchain without the toolchain name, and each value lists `<host-port>:<service-port>` pairs. The mappings replace the same-number ports of the service, as a `[ports.<host-port>]` table does. `ignoreServices` names services the same way, and Dagger reads it as the `up.skip` of the toolchain. A colon or a slash can separate the parts of a name, as in `infra:database`.

Dagger reads `portMappings` and `ignoreServices` only from the entries of `toolchains`. A 0.x `dagger.json` that defines a module of its own through its `name` and `sdk` keys has no key that skips or remaps the services of that module. To leave one of those services out, name the services to start, as in `dagger start web`. To give one of them another host port, run `dagger call <function> up --ports <host-port>:<service-port>`.

To expose the service that one function returns, call `up` on the service. This form also reaches a function that requires arguments, and `--ports` maps a host port to a port of the service:

```shell
dagger call database up --ports 5432:5432
```

Dagger 0.x named the command `dagger up`, and it ran only the functions that carry the `// +up` pragma. Dagger 1.0 accepts the command and the pragma as well, but `dagger --help` lists only `dagger start`, and a service does not need the pragma.

## Accepting host services

Functions can receive services already running on the host as arguments:

```go
func (m *MyModule) UserList(ctx context.Context, svc *dagger.Service) (string, error) {
    return core.NewContainer().
        From("mariadb:10.11.2").
        WithServiceBinding("db", svc).
        WithExec([]string{"mysql", "--user=root", "--password=secret", "--host=db", "-e", "SELECT Host, User FROM mysql.user"}).
        Stdout(ctx)
}
```

Callers pass host services as `tcp://HOST:PORT` or `udp://HOST:PORT`:
```shell
dagger call user-list --svc=tcp://localhost:3306
```

## Interdependent services

Assign custom hostnames for service-to-service communication:

```go
func (m *MyModule) Services(ctx context.Context) (*dagger.Service, error) {
    svcA := core.NewContainer().From("nginx").
        WithExposedPort(80).
        AsService(dagger.ContainerAsServiceOpts{UseEntrypoint: true}).
        WithHostname("svca")

    svcB := core.NewContainer().From("nginx").
        WithServiceBinding("svca", svcA).
        WithExposedPort(80).
        AsService(dagger.ContainerAsServiceOpts{UseEntrypoint: true}).
        WithHostname("svcb")

    // Start explicitly when services reference each other
    svcA, err := svcA.Start(ctx)
    if err != nil { return nil, err }
    svcB, err = svcB.Start(ctx)
    if err != nil { return nil, err }

    return svcB, nil
}
```

## Service lifecycle

- Started lazily when a dependent container runs
- Health-checked before clients execute
- De-duplicated within a session (same service definition = same instance)
- Stopped after a 10-second grace period when no longer referenced
- Use `Start(ctx)` / `Stop(ctx)` for explicit lifecycle control:

```go
svc, err := svc.Start(ctx)
if err != nil { return err }
defer svc.Stop(ctx)
```

## Persisting service state

Use cache volumes for service data that should survive restarts:

```go
func (m *MyModule) Redis() *dagger.Service {
    return core.NewContainer().
        From("redis:7").
        WithMountedCache("/data", core.NewCacheVolume("redis-data")).
        WithExposedPort(6379).
        AsService(dagger.ContainerAsServiceOpts{UseEntrypoint: true})
}
```
