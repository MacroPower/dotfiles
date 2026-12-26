# Publishing and CI

## Publishing & Versioning

1. **Describe the module** in the comment that opens `main.go`, above the `package` clause. Dagger v1.0.0 publishes the comment as the description of the module in each layout, as in this example.
   ```go
   // Build and test Go applications

   package main
   ```

2. **Document all functions** with Go comments, which become the API docs

3. **Commit the generated code**: run `dagger generate -y` and commit the result, because Dagger loads a published module from its committed bindings

4. **Use semantic versioning**: `git tag v1.0.0 && git push --tags`

5. **Auto-indexed** on daggerverse.dev on first remote use

6. **Create examples** as separate modules in an `examples/` directory, where they serve as both documentation and integration tests

## CI Integration

### GitHub Actions

```yaml
name: CI
on: [push]
jobs:
  check:
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@v4
      - uses: dagger/dagger-for-github@v8
      - run: dagger check
```

### GitLab CI

```yaml
test:
  image: alpine:latest
  services:
    - docker:dind
  before_script:
    - apk add curl
    - curl -fsSL https://dl.dagger.io/dagger/install.sh | BIN_DIR=/usr/local/bin sh
  script:
    - dagger check
```

### Key principle

Write your pipeline logic in Dagger Functions, not in CI YAML. The CI config should be minimal — just install Dagger and call `dagger check` or `dagger call`. This makes pipelines portable across any CI system and testable locally.
