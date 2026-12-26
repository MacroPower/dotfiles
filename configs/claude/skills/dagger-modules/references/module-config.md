# Module Configuration

## dagger-module.toml

`dagger-module.toml` is the manifest of one module. `dagger module init` creates it, and Go SDK v1.16.0 writes one of two manifests. The manifest of a module with a generated entrypoint holds an `[entrypoint]` table. The manifest of a module on the Go runtime holds a `[runtime]` table. [Module Layouts](../SKILL.md#module-layouts) in SKILL.md lists what else differs between the two layouts.

### Generated entrypoint

A module that `dagger module init go` creates loads through an entrypoint that the SDK generates in `internal/dagger/entrypoint/`. Go SDK v1.16.0 writes this manifest for such a module:

```toml
name = "my-module"

[entrypoint]
kind = "dang"
source = "./internal/dagger/entrypoint"
```

At each generation, the SDK writes the whole manifest again from the name of the module and its entrypoint. So do not edit the manifest of a module with a generated entrypoint. These keys do not work there as they do in the manifest of a module on the Go runtime:

- `engineVersion`: the manifest declares none. Dagger v1.0.0 ignores the field there and reads the version of the module from `dang.toml`, as [Entrypoint version](#entrypoint-version) describes. The SDK removes the field when it generates the module again.
- `disableDefaultFunctionCaching`: Go SDK v1.16.0 refuses to generate a module whose manifest holds the flag, and the error says that `dagger-module.toml has settings a Dang entrypoint cannot carry`. The version in `dang.toml` sets the caching default, so at the version that the SDK writes, each function without a `+cache` annotation takes the default caching.
- `include`: Go SDK v1.16.0 does not write the key. The Dagger v1.0.0 engine ignores the key in this manifest when the manifest does not hold any pre-v2 key, such as `engineVersion` or `disableDefaultFunctionCaching`. The engine loads the files that the `sources` member of the generated entrypoint returns, and the next `dagger generate` replaces a manual edit of that member. [File/directory filters](#filedirectory-filters) covers the files that such a module loads.
- `[[dependencies]]`: the manifest does not list any dependency. The SDK lists the `go` module, `github.com/dagger/go`, which builds the module, in `dang.toml`, as [Entrypoint version](#entrypoint-version) shows. The SDK generates a client package for each dependency that `dagger module client add` records, and [Module Dependencies](dependencies.md#module-dependencies) in dependencies.md covers those packages.

### Entrypoint version

Dagger loads a module with a generated entrypoint at the version that `internal/dagger/entrypoint/dang.toml` declares. At each generation, Go SDK v1.16.0 writes the release that it targets there, and the `go` module that builds the module:

```toml
dang = "2.1"

[imports.Dagger]
dagger = "v1.0.0"

[imports.Dagger.modules.go]
source = "github.com/dagger/go@f69d10fa111c67caf715581f36918ccf72bb0dc0"
```

The `targetVersion` setting of the Go SDK pins another release. Go SDK v1.16.0 refuses to generate a module whose `targetVersion` is lower than v1.0.0.

The SDK manages the `dang`, `imports.Dagger.dagger`, and `imports.Dagger.modules.go` keys, and the next `dagger generate` replaces a manual edit of them. It refuses to generate the module when the file declares another module under an import, such as `imports.Dagger.modules.lib`, and the error names that module.

When the file lists the `go` module and does not declare a `dagger` version, the module fails to load with `import "Dagger" declares modules but no Dagger version`. When the file is missing, the module fails to load with `"go" not found`. Commit the file with the other generated code, and do not list it in `.gitignore`, because Dagger loads a local module without its ignored files.

### Go runtime

This example is the manifest of a module on the Go runtime:

```toml
name = "my-module"
engineVersion = "v1.0.0"

[runtime]
source = "go"

[[dependencies]]
name = "golang"
source = "github.com/user/golang@v1.0.0"
```

Each time the SDK generates a module on the Go runtime, it rewrites the `[[dependencies]]` entries, and it keeps the version that `engineVersion` declares. To change the `engineVersion`, edit the field, and then run `dagger generate -y` to generate the bindings for that version.

Modules whose `engineVersion` is lower than v0.19.4 default to `"session"` caching. To keep that default, add `disableDefaultFunctionCaching = true` to the manifest before a manual edit or a generation raises the field to v0.19.4 or a later version. Neither the Dagger v1.0.0 CLI nor Go SDK v1.16.0 adds the flag. Without the flag, each function without a `+cache` annotation takes the default caching. [Backwards compatibility (pre-v0.19.4)](caching.md#backwards-compatibility-pre-v0194) in caching.md covers the flag.

In the manifest of a module on the Go runtime, which holds a `[runtime]` table, Go SDK v1.16.0 writes the field in these cases:

- New manifests get the Dagger release that the SDK targets, which is v1.0.0.
- Existing manifests that declare no `engineVersion` get the version of the running engine.
- Existing manifests that declare `latest` or `current` get the version of the running engine.

Dagger loads a module whose `engineVersion` is `latest` at the version of the running engine. So after the SDK generates such a module, the module remains at the version that the SDK wrote, and it stops following the engine. The SDK also adds a missing `v` prefix to a version, and it writes v0.11.9 in place of any other value that is not a version. These two rewrites write the version at which Dagger already loads the module.

Dagger loads a module on the Go runtime at v0.9.9 when its manifest does not declare an `engineVersion`, and at v0.11.9 when the manifest declares `current`. So when the SDK generates such a module, it raises the field to the version of the running engine, such as v1.0.0. Before you generate such a module, add `disableDefaultFunctionCaching = true` to keep the session caching default. Also make each check function return only `error`. A module that Dagger loads at a 1.0 beta or a later version fails to load when one of its check functions returns a value. [Check functions](toolchains.md#check-functions) in toolchains.md covers the rule.

A raise of the field to v1.0.0-beta.26 or a later version also changes the API names of the module, as [API names](#api-names) describes.

The `dagger.json` of a 0.x module holds the fields of the Go runtime example as JSON, with the `runtime` table under the name `sdk`. The `dagger.json` of a 0.x project also lists its `toolchains`.

### API names

The version at which Dagger loads a module sets the rules that name its functions, arguments, types, and enum values. Modules at v1.0.0-beta.26 or a later version get GraphQL-style names, and modules at an earlier version keep the legacy names. Go SDK v1.16.0 writes v1.0.0 for each new module of either layout, so each new module gets GraphQL-style names. The `dagger.json` modules of a 0.x project keep the legacy names until their `engineVersion` rises. This table gives the names that `dagger call` takes for two functions:

| Go method | Legacy name | GraphQL-style name |
| --- | --- | --- |
| `E2ETest` | `e2-etest` | `e2e-test` |
| `GetHTTPURL` | `get-httpurl` | `get-http-url` |

At every version, Dagger names each enum value of a module in `SCREAMING_SNAKE_CASE` after its Go constant, without the name of the enum type. So the value of `TargetOSLinux TargetOS = "linux"` is `LINUX`, and the function receives the string `"linux"`. The version sets how Dagger splits the name into words. At v1.0.0-beta.26 or a later version, digits and known terms keep their words, as in `ARM64`, `GITHUB`, and `E2E_TEST`. The legacy rules split them, as in `ARM_64`, `GIT_HUB`, and `E_2_E_TEST`.

When the version of a module rises from a release before v1.0.0-beta.26 to that release or a later one, the API of the module takes the new names. Update each caller of a renamed function or enum value, such as a GraphQL query or a module that depends on the module. `dagger call` still accepts the legacy spelling of an enum value, but update each `dagger call` of a renamed function, such as one in CI. The rise also changes the core API that the module sees:

- A few Go identifiers of the generated bindings change, such as `Sha` to `SHA`, `ShortSha` to `ShortSHA`, `Sdks` to `SDKs`, and `VcsIgnoredPaths` to `VCSIgnoredPaths`. Fix each call of an old name.
- The enum values of the core API take `SCREAMING_SNAKE_CASE`, such as `PER_SESSION` for `FunctionCachePolicyPerSession`. Some enum constants change their Go names, such as `ImageMediaTypesOcimediaTypes` to `ImageMediaTypesOci`.
- The experimental `Query.identifier`, `Query.formatIdentifiers`, and `Query.namingDictionary` give way to `Query.naming(version:)`.

At each version, Dagger gives a module function whose name is `load<X>FromID` the API name `load<X>FromId`.

### Layout settings

The settings of the Go SDK select the layout of a module, and they go in a `settings` table of `dagger.toml`. An existing module keeps its layout when these settings are unset. This table gives the effect of each value in Go SDK v1.16.0:

| Setting | Unset | `true` | `false` |
| --- | --- | --- | --- |
| `dangEntrypoint` | A new module gets a generated entrypoint | Moves a module on the Go runtime to a generated entrypoint, and keeps its embedded bindings unless `unifiedClients` is `true` | Creates a new module on the Go runtime, and keeps one there |
| `globalClient` | A module with a generated entrypoint has no `dag` | Generates `dag` in a module with a generated entrypoint | Refused for a module on the Go runtime, which always has `dag` |
| `unifiedClients` | A new module with a generated entrypoint takes its types from `dagger.io/dagger/core` | Moves a module with a generated entrypoint to the types of `dagger.io/dagger/core`, and the SDK refuses it on the Go runtime | Keeps embedded bindings in each layout |

Embedded bindings declare their own types, so the core constructors do not return those types. The SDK also refuses to generate a module with a generated entrypoint and embedded bindings when the module uses another module. The error names the `unifiedClients` setting. So leave `unifiedClients` unset in a new module, and set it to `true` in a module that moves from the Go runtime.

To move a module from the Go runtime to a generated entrypoint, set `dangEntrypoint` and `unifiedClients` to `true` in the settings table of its scope. When the code of the module calls `dag`, also set `globalClient = true`:

```toml
[sdks.go.scopes."path/to/module".settings]
dangEntrypoint = true
unifiedClients = true
globalClient = true
```

Before you move a module, keep the caching that its functions need. A module with a generated entrypoint loads at the version that its `dang.toml` declares. That version is v0.19.4 or later, so each function without a `+cache` annotation takes the default caching. Go SDK v1.16.0 also refuses to generate the module while its manifest holds `disableDefaultFunctionCaching`. So when the module keeps the session default through that flag or through an `engineVersion` lower than v0.19.4, review the caching of each function, as [Backwards compatibility (pre-v0.19.4)](caching.md#backwards-compatibility-pre-v0194) in caching.md describes. Add `// +cache="session"` to each function that needs the session default, and remove the flag from `dagger-module.toml`.

Before you move a module, also make each check function return only `error`. Dagger loads a module with a generated entrypoint at the version that its `dang.toml` declares, and Go SDK v1.16.0 writes v1.0.0 there. So when one of its check functions returns a value, such as a `*dagger.Container`, Dagger fails to load the moved module with `check <Object>.<function> must return Void`. [Check functions](toolchains.md#check-functions) in toolchains.md covers the rule. When the `engineVersion` of the module is earlier than v1.0.0-beta.26, the move also changes its API names, as [API names](#api-names) describes.

Then run `dagger generate -y`. The SDK does not move a module back to the Go runtime. It marks the `dag` that it generates as deprecated, and that `dag` also reaches each dependency, as in `dag.MyDep()`. In new code, call the core constructors.

To create a module on the Go runtime, pass `--dang-entrypoint=false` to `dagger module init go`:

```shell
dagger module init go --name my-module --dang-entrypoint=false -y
```

The command records the setting under `[sdks.go.scopes."<path>".settings]` in `dagger.toml`, where `<path>` is the directory of the module, relative to the directory of `dagger.toml`. So each later generation keeps the module on the Go runtime. To keep an existing module on the Go runtime, set `dangEntrypoint = false` and `unifiedClients = false` in the settings table of its scope.

To set `dangEntrypoint = false` for every Go module of the workspace, put the key under `[modules.<sdk>.settings]`, where `<sdk>` is the module that the `module` key of `[sdks.go]` names. That module is `go-sdk` after `dagger module install dagger.io/sdk/go`, and `dagger-go-sdk` after `dagger workspace migrate`. The SDK then refuses to generate each module of the workspace that already loads through a generated entrypoint. The settings table of a scope overrides `[modules.<sdk>.settings]`. So to keep such a module, set `dangEntrypoint = true` in the settings table of its scope.

Dagger v1.0.0 rejects the key outside a `settings` table, such as directly under `[sdks.go]` or in the scope table itself. Dagger then fails to load the workspace, and the error names the key, such as `unknown field sdks.go.dangEntrypoint`.

## dagger.toml

`dagger.toml` is the config of a workspace. Dagger reads the nearest `dagger.toml` above the current directory, up to the root of the Git repository. The commands of this skill write the file, as in this example:

```toml
[modules.my-module]
source = ".dagger/modules/my-module"

[modules.go-sdk]
source = "dagger.io/sdk/go"

[sdks.go]
module = "go-sdk"

[sdks.go.scopes.".dagger/modules/my-module"]
is-module = true
name = "my-module"
clients = ["github.com/user/golang@v1.0.0"]
```

`[modules.<name>]` records an installed module: its `source`, its `settings`, and `main = true` for the workspace main. `[sdks.<name>]` records an installed SDK and its scopes. Each scope is a directory where the SDK generates code, and its `clients` list holds the dependencies that `dagger module client add` records. The `settings` table of a scope holds the SDK settings of its module, which [Layout settings](#layout-settings) covers.

## Lockfiles

`dagger.lock` sits beside `dagger.toml`. It pins the lookups that the workspace resolved, so that later runs reuse them. The lookups include the images that `container.From()` resolves and the commits behind Git refs. Any Dagger command can update the file, so commit it with your changes.

```shell
dagger lock list                 # print the entries of dagger.lock
dagger lock update               # refresh every entry
dagger lock update 'node:lts*'   # refresh the entries that match a selector
```

## File/directory filters

In a module on the Go runtime, the `include` field of `dagger-module.toml` lists more files and directories to include or exclude when Dagger loads the module itself. It does not filter function arguments, which use `+ignore`. By default, Dagger includes only the module config file and the files under the source directory. Patterns with a `!` prefix exclude the paths that they match. Put the field above the first table of the file:

```toml
include = ["**/*.go", "go.mod", "go.sum", "!**/*_test.go"]
```

Adding `!` exclusion patterns is useful to avoid uploading large cache or generated files that the Dagger Engine does not need.

A module with a generated entrypoint does not take such a list. The Dagger v1.0.0 engine ignores the `include` field of a manifest that has an `[entrypoint]` table and no pre-v2 key, such as `engineVersion` or `disableDefaultFunctionCaching`. A manifest that still holds such a key keeps the meaning of its `include`. Dagger loads the directory of that module without its `.git` directory and without the files that `.gitignore` ignores. It also loads the files that the `sources` member of the generated entrypoint returns. The SDK lists there the files outside the directory that the build reads through a local `replace` directive of `go.mod`.
