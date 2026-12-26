# Secrets

Match the calls of each example to the layout of your module. [Module Layouts](../SKILL.md#module-layouts) in SKILL.md maps each constructor of `dagger.io/dagger/core` to its method of the global `dag` client.

## Accepting secrets

```go
func (m *MyModule) Publish(
    ctx context.Context,
    // Registry authentication token
    token *dagger.Secret,
    image *dagger.Container,
) (string, error) {
    return image.
        WithRegistryAuth("ghcr.io", "user", token).
        Publish(ctx, "ghcr.io/user/app:latest")
}
```

## Secret as environment variable

```go
core.NewContainer().
    WithSecretVariable("API_TOKEN", token)
```

## Secret as mounted file

```go
core.NewContainer().
    WithMountedSecret("/run/secrets/key", keyFile)
```

## Creating secrets programmatically

```go
secret := core.SetSecret("my-secret", "the-value")
```

## How users pass secrets

```shell
dagger call publish --token=env://GITHUB_TOKEN              # from environment variable
dagger call publish --token=file://~/.token                 # from file
dagger call publish --token=cmd://"vault read ..."          # from command output
dagger call publish --token=op://vault/item/field           # 1Password
dagger call publish --token=vault://secret/ci/github.token  # HashiCorp Vault
dagger call publish --token=aws+sm://prod/github/token      # AWS Secrets Manager
```

Each `vault://` address has the form `vault://<mount>/<path>.<field>`. The first path segment names the KVv2 mount, and the field follows the last dot. The example reads the `token` field of the secret `ci/github` from the `secret` mount.

Always include the full `<provider>://` scheme. Dagger 1.0 rejects a bare name such as `GITHUB_TOKEN`, and it rejects the short form `env:GITHUB_TOKEN`.

Secret references (and other function arguments) can be saved as user-defaults in a local `.env` file. Dagger persists the *reference* (for example, `env://GITHUB_TOKEN`), never the plaintext, so the `.env` holds no secret material.

## Registry authentication

```go
func (m *MyModule) Publish(
    ctx context.Context,
    ctr *dagger.Container,
    token *dagger.Secret,
) (string, error) {
    return ctr.
        WithRegistryAuth("ghcr.io", "username", token).
        Publish(ctx, "ghcr.io/user/app:latest")
}
```

## Secrets in Dockerfile builds

```go
func (m *MyModule) Build(ctx context.Context, src *dagger.Directory, token *dagger.Secret) *dagger.Container {
    // Create a named secret for the Dockerfile RUN --mount=type=secret,id=gh-token
    val, _ := token.Plaintext(ctx)
    buildSecret := core.SetSecret("gh-token", val)
    return src.DockerBuild(dagger.DirectoryDockerBuildOpts{
        Secrets: []*dagger.Secret{buildSecret},
    })
}
```

The secret name (`gh-token`) must match the `--mount=type=secret,id=gh-token` in the Dockerfile.

## Security guarantees

- Secrets are never logged or cached on disk
- Automatically scrubbed from stdout/stderr output
- Scoped to the defining module — must be explicitly passed to other modules
