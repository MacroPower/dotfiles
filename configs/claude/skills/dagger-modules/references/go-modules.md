# Go Versions and Modules

## Go version

The `go` line in the `go.mod` of a module names the earliest Go version that builds the module. In a new module, the layout sets that line, because the layout sets which program creates the `go.mod`:

- **Generated entrypoint**: Go SDK v1.16.0 creates the file, and it writes `go 1.27`.
- **Go runtime**: the Go codegen of the engine creates the file. It writes the minor version of the Go release that built the engine, at patch 0. For Dagger v1.0.0, the line is `go 1.27.0`.

On the host, a `go` command of an earlier release, such as Go 1.26.1, does not build the module with its own toolchain. It downloads a toolchain of the version that the `go` line names, and it runs that toolchain. `GOTOOLCHAIN=auto`, which the Go distribution sets by default, allows the download. With `GOTOOLCHAIN=local`, the command fails with an error such as `go.mod requires go >= 1.27 (running go 1.26.1; GOTOOLCHAIN=local)`.

The engine does not write its Go version to the `go.mod` of an existing module on the Go runtime. But `dagger generate` raises a `go` line earlier than Go 1.27 to `go 1.27`. So read the Go version of such a module from the `go` line of its `go.mod`.

Go SDK v1.16.0 generates a module with a generated entrypoint in a `golang` image of the newest version that the `go` and `toolchain` lines of its `go.mod` name. When they name a version earlier than Go 1.27, the SDK uses a Go 1.27 image. The generation raises an earlier `go` line to `go 1.27`, because the `dagger.io/dagger` library of v1.0.0-beta.29 and later releases requires Go 1.27.

## Go workspaces

Go SDK v1.16.0 does not add a module of either layout to a `go.work` file above the module directory, such as a `go.work` file at the repository root. So when the repository has a `go.work` file, add each new module to it. Run `go work use` from the directory of the `go.work` file, and pass the directory of the module:

```shell
go work use .dagger/modules/my-module
```

Until `go.work` lists the module, Go treats the module as outside the workspace. `go build`, `go vet`, and `go test` then fail in the module directory. When `go.work` does not list any module, `go build` fails with `no modules were found in the current workspace`. When it lists another module, the package pattern of the command selects the error, as in these cases:

| Package pattern | Error |
| --- | --- |
| `.`, or no pattern | `current directory is contained in a module that is not one of the workspace modules listed in go.work` |
| `./...` | `pattern ./...: directory prefix . does not contain modules listed in go.work or their selected dependencies` |

`go work use` also raises the `go` line of `go.work` when the `go.mod` of the module names a later Go version. Keep the raised line. When the `go` line of `go.work` names an earlier version than a listed module requires, the `go` command fails in every module of the workspace with `module <path> listed in go.work file requires go >= <version>`.

## Private Go modules

0.x modules configure access to private Go modules via `goprivate` in the SDK config section of `dagger.json`. `dagger-module.toml` has no `config` key under `[runtime]`, so only a `dagger.json` holds this setting:

```json
{
  "sdk": {
    "config": {
      "goprivate": "github.com/myorg/private-repo"
    }
  }
}
```

Multiple URLs can be comma-separated. The repository name is optional (prefix matching works). Requires `.gitconfig` entry:
```
git config --global url."git@github.com:".insteadOf "https://github.com/"
```

Note: Go vendor mode is not currently supported by Dagger.
