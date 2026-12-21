# Development

Contributor-facing build, test, container and release notes. Code style, schema rules and the docs index for agents working in the repo are in [`AGENTS.md`](../AGENTS.md).

## Prerequisites

- Go 1.25.8 or higher (see `go.mod`)

## Building from source

```bash
git clone https://github.com/obukhovaa/opencode.git
cd opencode
make build
```

## Testing

```bash
go test ./...              # all packages
go test ./internal/config  # one package
make test                  # lint + full test suite; run before opening a PR
make test-e2e              # scripts/test/*.sh against a freshly built binary
```

Changing a field in `.opencode.json` means regenerating the schema: `make schema` (CI runs `make schema-check`).

### E2E and providers

Run `make test-e2e-offline` with no provider credentials for the local
fixtures. Run `make test-e2e-live` for the three real API scripts or
`make test-e2e` for both groups. The release tag hook runs both groups.

By default, the runner executes shared checks once and tests session storage
on **both SQLite and MySQL**. Each live script makes real requests on each
backend. The MySQL pass requires local Docker and uses a fresh MySQL 8.0.39
container with tmpfs storage, a random loopback port and one database per
script. It ignores inherited DSNs, verifies migrations and removes the
container on success or failure. No manual database setup is required.

```bash
make test-e2e-offline E2E_DB=sqlite  # no Docker or live provider
make test-e2e-offline E2E_DB=mysql   # disposable MySQL, no live provider
E2E_DB=both bash scripts/test/serve.sh
```

The flow, card and paging scripts use their MySQL storage suites on the
MySQL pass. SQLite fixtures and rendering checks remain in the SQLite pass.
The independent `make test-mysql` integration target still uses Compose on
port 3307.

Export `LLM_PROVIDER_API_KEY` and `LLM_PROVIDER_API_URL` (the provider base
URL including the route, such as `https://gateway.example/bedrock`) in the
calling shell or CI job. The default `OPENCODE_TEST_MODEL` is
`bedrock.claude-sonnet-5-5`. The full suite needs image and PDF inputs,
thinking replay and native tool search. Missing credentials fail the live
and full targets before the build.

Each script, even when launched directly, gets a private temporary home.
The runner ignores personal profiles, global agents and memory settings.
Only live scripts receive credentials and a generated `e2e` profile.
See [e2e-setup](../.agents/skills/e2e-setup/SKILL.md) for direnv, CI,
provider selection and per-test tool overrides.

## Docker

Build and run OpenCode in a container:

```bash
# Build the Docker image (cross-compiles a Linux binary automatically)
make docker-build
```

All CLI arguments are passed through directly:

```bash
# Non-interactive prompt
docker run opencode:latest -p "Explain context in Go" -f json -q

# Run a flow
docker run opencode:latest -F my-flow -A key1=value1 -A key2=value2

# With timeout
docker run opencode:latest -p "Refactor this module" -t 5m -q
```

Mount your configuration and workspace as volumes:

```bash
docker run -ti --rm \
  -e LOCAL_ENDPOINT_API_KEY="${LOCAL_ENDPOINT_API_KEY}" \
  -e LOCAL_ENDPOINT="${LOCAL_ENDPOINT}" \
  -e VERTEXAI_PROJECT="${VERTEXAI_PROJECT}" \
  -e VERTEXAI_LOCATION="${VERTEXAI_LOCATION:-global}" \
  -e VERTEXAI_LOCATION_COUNT="${VERTEXAI_LOCATION_COUNT:-us-east5}" \
  -v ~/.opencode.json:/workspace/.opencode.json \
  -v $(pwd):/workspace \
  --network opencode_default \
  opencode:latest  # you can pass args here, e.g. -p "Analyze this codebase"
```

To run non-interactively, pass any of the [command-line flags](../README.md#command-line-flags):

```bash
docker run --rm \
  -v ~/.opencode.json:/workspace/.opencode.json \
  -v $(pwd):/workspace \
  --network opencode_default \
  opencode:latest -p "Analyze this codebase" -q
```

The container uses `/workspace` as its working directory. Mount `.opencode.json` there to provide configuration — it is not baked into the image.

## Release

```bash
make release SCOPE=patch
# or
make release SCOPE=minor
```

The pre-push hook runs the E2E suite for release tags. It clears repository-local
Git environment variables before testing so temporary Git repositories remain
isolated, including when releasing from a linked worktree.
