# Toolchains

This file provides guidance to Claude Code (claude.ai/code) when working with Dagger toolchains in this repository.

## Overview

- `dev`: Development shell and sandbox containers.
- `nix`: Activation, SBOM, and vulnerability scan of the home-manager configurations.

A function belongs here only when its work needs a container. Checks that run a tool on the source are Taskfile targets, and the [Checks section of the root guide](../CLAUDE.md#checks) describes them.

## Code Style

Each toolchain is a Dagger module in `package main`, and Dagger builds the API of the module from its Go code. Dagger publishes each exported method of the main object, such as `Dev` or `Nix`, as a function of the module. It publishes the comments of the module as the descriptions that `dagger functions` and `dagger call --help` print.

### Go Conventions

Follow these conventions in the Go code of each module.

- Take each setting of the module as an argument of the `New` constructor. Set the default of the argument with a Dagger pragma, as `+defaultPath="/"` sets the default of `source`.
- Store each setting in an exported field of the main object, as `New` stores `source` in `Source`. Dagger passes only the exported fields from the constructor to a function.
- Keep each helper unexported, so that Dagger does not publish it as a function.
- Wrap each error that another package returns, such as the error of a Dagger call, with `fmt.Errorf("context: %w", err)`. `task go:lint` runs `golangci-lint` with the root `.golangci.yaml` on each Go module. The `wrapcheck` linter reports each such error that a function returns unwrapped.
- Name the step in the context of the wrap, such as `reading sbom`. Do not write that the step failed, as in `failed to read sbom` or `error reading sbom`.
- Return only `error` from each function that carries the `+check` pragma. To check a command, run its container with `Sync(ctx)` and wrap the error that `Sync` returns, as `runTask` of the `ci` module does. When a check function returns a value, such as a `*dagger.Container`, Dagger fails to load the module.
- Prefer consistency over performance. Do not add a fast path that makes the behavior of a function hard to predict.
- Do not run a `nix profile` command in a function of the `nix` toolchain. The default profile of the container is in `/nix/var/nix`, which `base` mounts from a cache volume, so the profile outlives the run. After nixpkgs-unstable changes a package, `nix profile install` fails on a profile that holds the earlier copy of the package. `TestProfileCommands` in the test module of the `nix` toolchain fails on a Go file of the root module that holds a `nix profile` command.
- Run a tool of nixpkgs in the `nix` toolchain with `nix run`, as `Sbom` does. When the step that runs the tool accepts each exit status, build the tool with `nix build --out-link` in an earlier step and run the tool by its path. Then a failure of nix still fails the function. `grypeBase` also builds grype in an earlier step, so that the step that runs grype fails only when grype fails.
- Mark a function with `+cache="never"` when each call must read data that changes outside the inputs of the function, such as the vulnerability database that grype downloads. Without the pragma, Dagger stores the result of the function. It returns that result to each later call with the same source and arguments, even in a later session. In the function, also give the step that reads the data an input that differs in each call, as `grypeBase` does with the time of the call. The engine reuses the result of a step whose inputs did not change, even in a function that carries the pragma.
- When a function that you add to the `nix` toolchain calls `grypeBase`, add its name to `scanFunctions` in `toolchains/nix/tests/vulnscan.go`. `TestVulnscanCachePragma` in that test module fails when a function of the list does not carry `+cache="never"`.
- Mount a cache volume with `Sharing: dagger.CacheSharingModeLocked` when the tool that writes to the volume takes no lock on its files, as `grypeBase` does for the `grype-db` volume. With the default sharing mode, the steps that mount the volume at the same time write to one directory. With the locked mode, the engine runs those steps one at a time. Each step holds the volume until its command exits, so mount the volume after each step that does not need it. `grypeBase` mounts `grype-db` after the build of grype.
- Set the locked mode in each mount of the `grype-db` volume. Mounts with another sharing mode do not wait for a locked mount, and the engine can give them a directory of their own. Pass the key of the volume as a string literal and the options as a literal in the `WithMountedCache` call. `TestVulnscanDatabaseLocked` in the test module of the `nix` toolchain reads only those literals. It fails on each other use of the volume in a Go file of the root module.
- Format the Go code of each module with `task go:format`, which runs `golangci-lint run --fix --disable govet` with the root `.golangci.yaml`. `task go:lint` fails when a formatter of that file changes a Go file. When it reports `fieldalignment`, reorder the struct fields by hand, because the fix of `govet` deletes their comments.
- Commit the bindings that Dagger generates in each module, `dagger.gen.go` and `internal/dagger/`. Dagger loads a module from them. After every edit of a hand-written Go file of a module, even an edit of only a comment or an import, run `task dagger:generate`. The bindings of the module, and of the test module that depends on it, hold its doc comments and line numbers, so such an edit can make them stale. `task dagger:generate:check` fails on stale bindings.
- List each module that you add in `dagger.toml`, and in `DAGGER_MODULES` of `taskfiles/go/Taskfile.yaml`. The `clients` key of a scope in `dagger.toml` holds the dependencies of a module. Do not edit the `[[dependencies]]` entries of a `dagger-module.toml` file, because Dagger writes them from that key.
- Keep the `engineVersion` of each `dagger-module.toml` file at one version. `task dagger:update` changes all of them.

### Documentation

Follow these conventions in the comments of each module.

- Open `main.go` with a comment that describes the module. Dagger publishes that comment as the description of the module. It reads the comment only from the file that declares the main object, so do not move the comment to a `doc.go` file.
- Leave a blank line between a comment at the top of a file and the `package main` clause. Without the blank line, Go reads the comment as the doc comment of the package. In `task go:lint`, the `godoclint` linter reports each package that carries a doc comment in more than one file.
- Document each exported item with a doc comment. Dagger publishes the doc comment of a function as the description of the function. In `task go:lint`, the `godoclint` linter reports each exported function and each exported method that has no doc comment.
- In the module comment and in each doc comment, explain what the module or the item does and how to use it. Do not list the exported items that the comment covers. `dagger functions` lists the functions of the module, so do not list them in the module comment or in the doc comment of the main object.
- Put a comment above each argument of an exported function, except `ctx`. Dagger publishes the comment as the description of the argument. Put each pragma of the argument, such as `+optional` or `+default`, on a line of its own after the description.
- Put each pragma of a function, such as `+check`, `+generate`, or `+cache`, on a line of its own at the end of the doc comment.
- When a sentence of a comment names a pragma, such as `+check`, do not end a line with that name. Do not write `=` right after the name. Dagger reads a pragma wherever a `+` and the word after it end a line or stand before `=`, even in the middle of a sentence. That rule holds for each comment that can carry a pragma, such as the doc comment of a function and the comment of an argument. Dagger then applies the pragma and removes the word from the description. So a sentence that wraps after `+check` makes its function a check, and `dagger check` runs the function.
- Check each comment for a pragma name that ends a line or stands before `=`, because the tests find only some of those names. `TestAggregates` fails when Dagger reads `+check` from a line that holds more than the pragma, in the doc comment of an exported method of `Tests`. `TestVulnscanCachePragma` fails when Dagger reads `+cache` from a line that holds more than `+cache="never"`, but only in the doc comment of a function that `scanFunctions` lists. No test reads the other pragmas, the comments of arguments, or the doc comments of the functions of the `dev` toolchain.
- Link a Go name with the `[Name]` syntax, such as `[Dev]` for the main object, `[Dev.DevBase]` for a function of the module, and `[withClaudeState]` for a helper.

## Testing

The tests of each toolchain are Dagger functions in the test module at `toolchains/<name>/tests`. The `toolchains` job of `.github/workflows/validate.yaml` runs them in CI. `task go:test` does not run in a toolchain module, so do not add a `_test.go` file. Outside a Dagger session, `go test` fails in these modules, because the generated `internal/dagger` package panics with `DAGGER_SESSION_PORT is not set`.

### Test Functions

Each test is a method of `Tests` that returns an error, such as `func (m *Tests) TestDevBase(ctx context.Context) error`. Follow these conventions in each test.

- Apply the conventions of the Code Style section to the code of a test module.
- Start the name of the method with `Test`. `TestAggregates` counts only those methods as tests.
- Call the toolchain through its `dag` binding, such as `dag.Dev()`, and return an error when a result is wrong.
- Name an expected value `want`.
- Open the doc comment with what the test verifies.
- Set `InsecureRootCapabilities` or `ExperimentalPrivilegedNesting` only in a test that needs it, because each option lets the container bypass its sandbox. Justify the option in a `Security review:` paragraph of the doc comment. The header of `toolchains/dev/tests/main.go` sets this rule.
- End the doc comment with a line that holds only `+check`. `All` calls each test that carries the pragma.
- Leave the pragma off a test that needs `InsecureRootCapabilities`, pushes an image to a registry, or builds the full shell image. Those tests are too privileged or too slow for every run. In the doc comment, say why the test does not carry the pragma, and give the `dagger call` command that runs the test. Keep a word after `+check` on its line in that comment, as in `Not annotated with +check because`. Dagger reads `+check` at the end of a line as the pragma, so the test becomes a check and `dagger check` runs it. `TestAggregates` fails on a line that ends with `+check` after other words.

### Aggregates

`All` and `AllFull` aggregate the tests of a module. Each aggregate reports success without running a test that it does not call, so add each test that you write to its aggregate.

- Call each test that carries `+check` from `All`.
- Call each test that does not carry `+check` from `AllFull`. `AllFull` also calls `All`, so it runs every test of the module.

`TestAggregates` in `aggregates.go` parses the Go files of the module. It fails when `All` or `AllFull` does not call a test that it must call. It also fails when Dagger reads `+check` from a line that holds more than the pragma, in the doc comment of an exported method of `Tests`. Dagger reads the pragma at the end of any line and before any `=`. So such a line can make a test a check that `All` does not call. Each test module holds a copy of `aggregates.go`, so apply each change to every copy.

### Tasks

The tasks in `taskfiles/toolchains/Taskfile.yaml` run one command for each test module that the `INTEGRATION_MODULES` variable lists. In the table, `<module>` stands for the path of the test module.

| Task                               | Command                            | Tests                           |
| ---------------------------------- | ---------------------------------- | ------------------------------- |
| `task toolchains:integration`      | `dagger call -m <module> all`      | Each test that carries `+check` |
| `task toolchains:integration:full` | `dagger call -m <module> all-full` | Every test of the module        |

To run one test, call it by the name that `dagger functions -m <module>` lists, such as `dagger call -m toolchains/dev/tests test-sandbox-network`. Do not run a test module with `dagger check -m <module>`, because that command also runs the checks of the modules that `dagger.toml` installs.

On a Mac, Claude Code points `DAGGER_ENGINE` at the hardened engine of the workmux VM, which refuses `InsecureRootCapabilities`. Run a test that needs that option, or `task toolchains:integration:full`, outside the sandbox with an empty `DAGGER_ENGINE`, such as `DAGGER_ENGINE= dagger call -m toolchains/dev/tests test-sandbox-network`.

When you add a test module, copy `aggregates.go` into it, define `All` and `AllFull`, and add its path to `INTEGRATION_MODULES`. The tasks fail when a directory matches `toolchains/*/tests` and the variable does not list it.
