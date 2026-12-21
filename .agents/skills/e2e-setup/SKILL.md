---
name: e2e-setup
description: Configure OpenCode E2E providers and SQLite/MySQL test runs for local development or CI, troubleshoot make test-e2e or release hook failures, and add tests with isolated profiles and per-test tool settings.
---

# OpenCode E2E setup

Run from the checkout with Go, Bash, Python 3, Git, curl, jq and a local
Docker daemon. Tests use standard Unix utilities and loopback sockets.
RTK is optional. For a Docker-free run select `E2E_DB=sqlite`.

| Command | Scope |
| --- | --- |
| `make test-e2e` | All scripts, including paid requests. Release tags use the same runner. |
| `make test-e2e-offline` | Local fixtures only. No provider settings required. |
| `make test-e2e-live` | Attachments and thinking, native deferred tools, grep on each selected database |
| `bash scripts/test/grep.sh` | One isolated script. Append a binary path to reuse a build. |

## Select the session database

The default `E2E_DB=both` runs shared checks once and storage checks on SQLite
and MySQL. Live tests contact the provider twice per suite, once per backend.
The offline target makes no live LLM requests. Docker may pull `mysql:8.0.39`
on first use. Neither a local MySQL installation nor a configured DSN is needed.

```bash
make test-e2e-offline E2E_DB=sqlite
make test-e2e E2E_DB=mysql
E2E_DB=both bash scripts/test/serve.sh
```

[The MySQL harness](../../../scripts/e2e/mysql_sandbox.py) starts one disposable
container with tmpfs storage on a Docker-assigned loopback port per run.
It creates a separate database and user per script, checks the migrations
and selected persisted rows, and removes the container on exit. Never pass
an existing DSN. Some tagged tests drop tables. The runner discards inherited
`OPENCODE_SESSION_PROVIDER_TYPE`, `OPENCODE_MYSQL_DSN` and `TEST_MYSQL_DSN`.
The separate `make test-mysql` target uses its own Compose service on 3307.

## Configure the live provider

Supply these variables **to the process running the tests**. No OpenCode
installation, global profile, cloud login or private MCP configuration is required.

| Variable | Value |
| --- | --- |
| `LLM_PROVIDER_API_KEY` | Secret key accepted by the gateway |
| `LLM_PROVIDER_API_URL` | Provider base URL, including its route, e.g. `https://gateway.example/bedrock`. Use HTTPS for real keys. |
| `OPENCODE_TEST_MODEL` | Optional OpenCode model ID, default `bedrock.claude-sonnet-5-5` |

For a local direnv setup, put the following in the ignored project `.envrc`,
substituting your gateway and an existing secret variable. Review the file
before running `direnv allow .`. Run `direnv exec . make test-e2e` in a
non-interactive shell. Make and the runner never source `.envrc`.

```bash
export LLM_PROVIDER_API_URL=https://gateway.example/bedrock
export LLM_PROVIDER_API_KEY="${MY_GATEWAY_TOKEN:?load the gateway secret first}"
```

In CI, inject the same variables into a trusted job. For example, a GitHub
Actions step on a Linux runner with Docker after checkout and toolchain setup can use

```yaml
- name: Run OpenCode E2E
  env:
    LLM_PROVIDER_API_KEY: ${{ secrets.LLM_PROVIDER_API_KEY }}
    LLM_PROVIDER_API_URL: ${{ vars.LLM_PROVIDER_API_URL }}
  run: make test-e2e
```

Use the offline target for untrusted PRs. Never print the environment, put a
key in arguments, or upload unreviewed debug captures. The full and live
targets fail before building if either required value is missing.

## Change providers or fixtures

Choose an ID from [the schema](../../../opencode-schema.json) and change
the endpoint and key together. The runner derives the provider from the ID.
For example, use `claude-5.5-sonnet` with an Anthropic-compatible gateway
that accepts bearer authentication. For `vertexai.claude-sonnet-5-5` also
supply `VERTEXAI_PROJECT` and `VERTEXAI_LOCATION`, optionally
`VERTEXAI_LOCATION_COUNT`. The direct Gemini adapter ignores the gateway
URL, so the runner rejects those IDs. Use VertexAI for Gemini. YandexCloud
requires `YANDEXCLOUD_FOLDER_ID`. Use a separate job or script run for each
provider. The full live suite needs a Claude model with PNG, PDF, thinking
replay and native tool search. A model suitable for grep alone may fail the
other two tests. Do not silently skip failed capabilities.

The [runner](../../../scripts/e2e/run.py) gives each script a new temporary
home and XDG directories. It drops inherited OpenCode profiles, memory,
provider variables, hooks and Git repository variables. Only live scripts
receive the selected credentials. OpenCode reads the [base profile](../../../scripts/e2e/profile.json)
from the temporary `~/.config/opencode-e2e/.opencode.json`. Credentials
remain environment references. No personal config or agent tree is copied.
This isolates configuration and discovery. Scripts still run as the local
user and can access the filesystem.

For a new executable `scripts/test/*.sh`, start with

```bash
#!/usr/bin/env bash
source "$(dirname "$0")/../e2e/enter.sh" || exit 1
set -euo pipefail
```

Keep tests offline by default. Give local drivers a dummy provider pointing
at their loopback fixture if needed. Add the basename of a storage test to
`STORAGE` in the runner. For a live script, add it to `LIVE` which already
participates in both database passes. Forward the two OpenCode storage
variables if rebuilding a child environment. Use `GO_STORAGE` for Go suites
that take only the private `TEST_MYSQL_DSN` and run their MySQL-specific
counterparts. Keep SQLite-specific assertions in the SQLite pass. Run OpenCode from a fresh fixture directory. Write
only test-specific overrides to its `.opencode.json`, for example

```json
{
  "agents": {
    "coder": {
      "allowTools": ["ls", "toolsearch"],
      "deferredTools": {"ls": true},
      "maxTurns": 6
    }
  }
}
```

The project file merges over the temporary profile. Arrays replace the base
list. Keep `allowTools` nonempty and avoid combining it with `tools`. For
a different provider within one script, replace the provider entry in its
private profile, update the model for all participating agents, and use
environment references for credentials. Do not point discovery at a real
home. Run `bash scripts/test/e2e_sandbox.sh` to check isolation without
network requests.
