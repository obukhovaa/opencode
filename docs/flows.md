# Flows

Flows provide deterministic, multi-step agent workflows. A Flow is a YAML-defined directed graph of steps, each with its own agent, prompt template, optional structured output, routing rules, and fallback strategy.

When authoring or editing a flow, prefer the bundled **[flow-creator skill](../.agents/skills/flow-creator/SKILL.md)** — it encodes the YAML spec, design guidelines, common patterns (sequential pipeline, conditional branching, parallel fan-out, postponed and in-process self-loops, interactive human-in-the-loop steps), and the available built-in agents, so the LLM produces a valid file on the first try.

Flows run in two modes — see [Execution Modes](#execution-modes):

- **Direct CLI Mode** — `opencode -F <flow-id>` runs the flow once, prints the JSON envelope, exits.
- **Server Mode** — `opencode serve` exposes HTTP and SSE so an external orchestrator (k8s Job, c2-agent, OpenWork, etc.) can start, observe, and abort flows over the wire. Also supports `--flow` auto-start as a Job entrypoint pattern.

## Quick Start

Create a flow file in your project:

```yaml
# .opencode/flows/review-and-fix.yaml
name: Review and Fix
description: Reviews code and optionally fixes issues
flow:
  steps:
    - id: review
      agent: explorer
      prompt: |
        Review the following for issues:
        ${args.prompt}
      output:
        schema:
          type: object
          properties:
            has_issues:
              type: boolean
            summary:
              type: string
          required: [has_issues, summary]
      rules:
        - if: "${args.has_issues} == true"
          then: fix-issues

    - id: fix-issues
      agent: coder
      prompt: |
        Fix the issues found in the review:
        ${args.summary}
```

Run it:

```bash
opencode -F review-and-fix -p "Check src/main.go for bugs"
```

## Flow Definition Format

Flow files are YAML and are discovered from these locations (project paths take priority):

| Location | Scope |
|----------|-------|
| `.opencode/flows/*.yaml` | Project |
| `.agents/flows/*.yaml` | Project |
| `~/.config/opencode/flows/*.yaml` | Global |
| `~/.agents/flows/*.yaml` | Global |
| `flowPaths` in `.opencode.json` | Custom (namespaced IDs) |

The flow ID is derived from the filename without its extension. For example, `review-and-fix.yaml` becomes the flow ID `review-and-fix`. Both `.yaml` and `.yml` extensions are supported.

### Custom flow paths (`flowPaths`)

`flowPaths` accepts absolute paths, `~` (home directory), and relative paths (resolved against the working directory), mirroring the `agentPaths` option. Each directory is scanned non-recursively; missing paths and non-directories are logged and skipped, as are flows whose derived namespace is invalid (see below):

```json
{
  "flowPaths": ["/workspace/id/flows", "teams/vx/flows"]
}
```

Flows discovered via `flowPaths` get a **namespaced ID** `<namespace>/<basename>`, where the namespace is the basename of the configured directory's **parent** — so `/workspace/id/flows/fix-failing-tests.yaml` becomes `id/fix-failing-tests`, and the relative `teams/vx/flows` yields the namespace `vx`. The namespace is *derived from the directory layout*, not set directly: point each entry at `<…>/<namespace>/<dir>`, where `<dir>` is the directory that holds the YAML files.

The namespace must itself be kebab-case (lowercase alphanumeric with hyphens, no leading/trailing hyphen). If the parent basename is not — e.g. `.team` (leading dot), `My_Team` (uppercase/underscore), or the checkout-directory name that a bare relative path like `flows` resolves against — the namespaced ID fails validation and every flow under that directory is skipped with a warning rather than registered under an unusable ID. This is the one behavioral difference from `agentPaths`, which derives no namespace and takes its ID from the file basename alone.

Because built-in discovery derives IDs from file basenames (which can never contain `/`), a custom-path flow can never collide with or shadow a shared flow ID: a flow ID is either a single kebab-case segment or exactly two kebab-case segments joined by one `/` (64 chars max, separator included). Namespaced flows work everywhere plain ones do (`--flow id/fix-failing-tests`, `POST /flow`, flow listings); in session IDs the `/` is folded to `--` (kebab-case segments can never contain consecutive hyphens, so the folded form cannot collide with any shared flow ID).

### Top-level fields

| Field | Type | Required | Description |
|-------|------|----------|-------------|
| `name` | string | No | Display name |
| `disabled` | bool | No | If true, flow cannot be executed |
| `description` | string | No | Description of the flow |
| `include` | array | No | Local files contributing reusable step templates (see [Shared step templates](#shared-step-templates-include--extends)) |
| `flow` | object | Yes | Flow specification |

### Flow specification

| Field | Type | Required | Description |
|-------|------|----------|-------------|
| `flow.args` | object | No | JSON Schema for expected arguments |
| `flow.session` | object | No | Session configuration (see [Session Management](#session-management)) |
| `flow.maxFallbackEntries` | int | No | Per-run cap on how many times any one step may be entered through `fallback.to`. `0` (unset) means `3`; negative is rejected at load. See [Fallback re-entry](#fallback-re-entry). |
| `flow.steps` | array | Yes | Ordered list of step definitions |

### Step fields

| Field | Type | Required | Description |
|-------|------|----------|-------------|
| `id` | string | Yes | Unique step identifier (kebab-case, max 64 chars) |
| `extends` | array | No | Step-template names (`.`-prefixed) whose keys seed this step (see [Shared step templates](#shared-step-templates-include--extends)) |
| `agent` | string | No | Agent ID to use (defaults to `coder`). Accepts `${args.*}` / `${step.*}` placeholders; a placeholder that does not resolve **fails the step** (its `fallback` fires) — see [Placeholders in `agent`, `model` and `reasoningEffort`](#placeholders-in-agent-model-and-reasoningeffort). |
| `model` | string | No | Per-step override of the agent's model, as a catalog model ID (e.g. `bedrock.eu-claude-sonnet-5`). Accepts `${args.*}` / `${step.*}`. Empty or unresolved means **no override** — the agent's own model runs and the miss is warn-logged. A resolved value the catalog does not know fails the step. Literal values are validated at flow load. Applied to that step's agent instance only — the agent's configuration is never changed. Inheritable via `extends`. |
| `reasoningEffort` | string | No | Per-step override of the agent's reasoning effort: `low`, `medium`, `high`, `xhigh`, `max`. Same substitution and fallback rules as `model`; validated against the model the step actually runs on (`xhigh` / `max` only on models that support them), so an unsupported level fails the step. This check is stricter than the one applied to an agent's `reasoningEffort` in `.opencode.json`: config only coerces the level for OpenAI/local and adaptive-thinking models and passes it through untouched for other reasoning models (Gemini, Yandex, non-adaptive Claude), whereas a step override of `xhigh` / `max` on such a model fails the step. Inheritable via `extends`. |
| `modelPool` | string | No | JSON array of `{model, weight, effort?, shadowWeight?}` the step's model and effort are picked from, deterministically per `modelSeed`; overrides `model` while active. Accepts `${args.*}` / `${step.*}`. See [Model pools and shadow runs](#model-pools-and-shadow-runs). |
| `modelSeed` | string | No | What the pool pick is keyed on (e.g. `${args.mr_links}`); empty or unresolved falls back to the root session id. Needs `modelPool`. |
| `modelShadowRate` | string/number | No | Percentage (0–100) of seeds that also get a shadow model in `args.pool.<step id>`. Needs `modelPool`. |
| `denyTools` | array | No | Tool-name globs (`*` wildcards, case-insensitive) removed from this step's agent and from every subagent it spawns, on top of the agent's own `tools` / `allowTools`. A denied call that still reaches the agent loop gets an error result instead of running. `struct_output` is never denied. Blank entries fail the load; literal values only; inheritable via `extends`; not allowed in dynamic flows. Use it to run a copy of a step read-only, e.g. a shadow review that must not post: `denyTools: ["gitlab_create_*", "router_send"]`. |
| `bestEffort` | bool | No | The step's failure ends its branch without failing the run: the run's terminal status comes from the other steps. Retries and `fallback.to` apply as usual. The failure is still recorded and published as `flow.step.failed`, and every event of the step carries `bestEffort: true`; no error agent event is emitted for it. Inheritable via `extends`. |
| `session.fork` | bool | No | Fork previous step's session |
| `prompt` | string | Yes* | Prompt template with `${args.*}` and `${step.*}` placeholders. *Exactly one of `prompt` / `langfusePromptPath` is required — see [Langfuse-managed prompts](#langfuse-managed-prompts). |
| `langfusePromptPath` | string | Yes* | Path of a prompt in [Langfuse Prompt Management](#langfuse-managed-prompts) to use instead of an inline `prompt`. Mutually exclusive with `prompt`. |
| `langfusePromptLabel` | string | No | Langfuse label to resolve for `langfusePromptPath`. Defaults to `telemetry.langfuse.prompts.label` (itself defaulting to `production`). Only valid alongside `langfusePromptPath`. |
| `output.schema` | object | No | JSON Schema for structured output. Delivered to the model in the message tail, not in the `struct_output` tool definition, so consecutive steps of one agent share a cached prompt prefix — see [Structured Output](structured-output.md#where-the-schema-is-placed). |
| `rules` | array | No | Conditional routing rules |
| `fallback` | object | No | Retry and error routing. See [Fallback](#fallback) — including `on_turns_exhausted` for steps that must not complete silently when cut off at their turn budget. |
| `maxTurns` | int | No | Per-step override for the agent's `maxTurns`. `0` (unset) inherits from the agent. |
| `maxIterations` | int | No | Cap on in-process self-loop iterations. `0` (unset) is unbounded — only the flow timeout applies. When the (N+1)th self-route would exceed the cap, the step fails (and runs its `fallback`). See [Self-Loops](#self-loops). |
| `timeout` | duration | No | Wall-clock deadline for the step's `agent.RunWith` invocation, including the non-interactive end-of-turn wait for any background tasks (`bash run_in_background`, `task async`, `monitor`) the step's agent spawned. Format is a Go duration string (`5m`, `1h30m`). Unset falls back to `OPENCODE_NON_INTERACTIVE_TASK_WAIT_TIMEOUT`; if that is also unset, the wait is bounded only by the surrounding orchestrator's ctx. When the deadline trips, the runtime injects a synthetic Assistant `[wait-timeout]` message into the session log enumerating still-pending tasks, then returns the step's pre-wait result. |
| `compact.threshold` | float | No | Per-step override for the auto-compaction trigger (tokens-used / context-window ratio). Must be in `(0, 1]`; out-of-range values are clamped (`< 0` → default, `> 1` → 1) with a warn. `0` (unset) inherits the agent's `compactionThreshold`, else the global default (`0.95`), so this is strictly opt-in. Precedence: step `compact.threshold` > agent `compactionThreshold` > `0.95`. Set lower (e.g. `0.7`) for context-heavy steps that should compact earlier. The effective threshold drives both the pre-turn check (before the step's first model call) and the tool-use-loop check before each later call. |
| `context` | object | No | Scoped context override for this step: `{ paths, mode, nested }` — see [Context Files](context.md). `paths` lists context files (relative to the working directory; `${agent}`, `${flow.id}`, `${flow.step}`, `${env.VAR}` tokens supported) that `replace` (default when `paths` is set) or `append` to the agent/global context layers; `nested: false` opts the step out of nested-context disclosure. Inheritable via `extends` — deliberately absent from the non-inheritable key set (`id`, `interactive`, `interaction`, `resume_after`), because the orchestrator never reads it and a template supplying a shared per-step context override is exactly what templates are for. |

Besides these fields, each step's agent gets the workspace's [`listingScope`](skills.md#2-scope-the-listing-per-flow-run), resolved against the run's args as they stand when the step starts. It decides which skills and subagent types the step's `skill` and `task` tools describe in full and which they list by name only. Like `denyTools`, it rides the step context, so subagents the step spawns inherit it.

### Rules

```yaml
rules:
  - if: "${args.status} == READY"
    then: implement
  - if: "${args.status} != READY"
    then: skip
```

A rule with no `if` field is an **unconditional transition** — it always matches and advances to the named step:

```yaml
rules:
  - then: next-step    # unconditional — always advances
```

**Steps without rules are terminal.** When a step has no `rules` array, the branch stops there. If you want linear flow progression, declare it explicitly with an unconditional rule.

Supported operators:

| Operator | Description |
|----------|-------------|
| `==` | Equality (string comparison) |
| `!=` | Inequality (string comparison) |
| `=~` | Regex match (pattern delimited by `/`) |
| `<` `<=` `>` `>=` | Numeric comparison |

Numeric operators parse both sides as `float64`. The left-hand value is coerced from int / float / bool (`true` = 1) or, failing that, parsed from its string form; a `sizeof` prefix compares the size. A non-numeric left-hand side returns an error and the rule is skipped (fail-loud, mirroring the string operators) rather than silently matching false. Use them to cap self-loops explicitly, e.g. `${step.iteration} < 3`.

Predicates can reference two scopes:

- `${args.X}` — the flow's accumulated args (structured outputs from prior steps merge in here). A missing key evaluates the predicate to false (no error).
- `${step.X}` — step-scoped variables. Currently `${step.iteration}` (1-based, incremented on each self-route). Unknown `step.` keys are flow-author bugs and produce an error rather than silently matching false. Step variables are **not** stored on `args` and never persisted.

The `sizeof` prefix works on both scopes (`sizeof ${args.items} != 0`, `sizeof ${step.iteration} == 1`).

Multiple atoms can be composed with `&&` (logical AND) and `||` (logical OR), grouped with parentheses. `&&` binds tighter than `||`; evaluation is short-circuited.

```yaml
rules:
  - if: sizeof ${args.blockers} != 0
    then: failed
  - if: sizeof ${args.blockers} == 0 && ${args.build_service_snapshots} == true
    then: build-service-snapshots
  - if: sizeof ${args.blockers} == 0 && ${args.build_service_snapshots} != true && ${args.trigger_review} == true
    then: trigger-review
  - if: (${args.env} == prod || ${args.env} == staging) && ${args.deploy} == true
    then: deploy
```

Composite operators inside `${...}` placeholders and `/.../` regex literals are not interpreted (so `${args.x} =~ /IMPL|REVIEW/` works). Literal `&&` / `||` / `(` / `)` in the right-hand-side of `==` / `!=` are not currently supported.

When multiple rules match, the corresponding steps execute in parallel.

#### Rule fields

| Field | Type | Required | Description |
|-------|------|----------|-------------|
| `if` | string | No | Predicate expression to evaluate. Omit for an unconditional transition. |
| `then` | string | Yes | Step ID to route to when predicate matches |
| `postpone` | bool | No | If true, store the target step as postponed instead of running it immediately |

### Fallback

```yaml
fallback:
  retry: 3
  delay: 10
  to: error-handler
```

| Field | Type | Description |
|-------|------|-------------|
| `retry` | int | Number of retry attempts |
| `delay` | int | Delay between retries (seconds) |
| `to` | string | Step ID to route to after all retries fail |
| `on_turns_exhausted` | string | What a turn-budget exhaustion means for the step: `accept` (default) or `fail`. See [Turn-budget exhaustion](#turn-budget-exhaustion). |

#### Fallback re-entry

A step reached through `fallback.to` bypasses the diamond-convergence guard, so
an escalation target that already ran earlier in the same invocation (standard
step fails → escalated step → `cycle: true` rule back to the standard step →
fails again → escalated step) is admitted again rather than dropped. Two
limits keep that from becoming an infinite loop:

- **Static fallback cycles are rejected at load.** `fallback.to` is never
  templated, so the runtime walks the `step → fallback.to` graph when the flow
  loads and refuses any cycle (`fallback cycle: a -> b -> a`, including
  `a -> a`). Only fallback edges count — a rule edge (even `cycle: true`)
  closing a loop back to a fallback source is the intended escalation shape
  and is allowed.
- **Fallback entries are capped per step per run.** `flow.maxFallbackEntries`
  (default `3`) bounds how many times any single step may be *entered via
  fallback* within one invocation. Entries by rule, initial scheduling,
  self-loop, postpone-resume or `cycle: true` do not count. When the
  `(N+1)`th fallback arrival at a step would exceed the cap, the step is not
  run: the runtime records a `failed` flow state on that step whose error
  names the limit (`step "b" reached maxFallbackEntries=3: fallback re-entry
  limit exceeded …`), emits `flow.step.failed`, enqueues nothing further, and
  the run terminates `flow.failed`. With two steps feeding each other that is
  at most `1 + 2·N` step runs in total.

Raise the key only for flows whose escalation ladder genuinely needs more
passes; a step that keeps failing into the same salvage step is a bug in the
flow, not something to loop on.

```yaml
flow:
  maxFallbackEntries: 5
  steps: [...]
```

#### Turn-budget exhaustion

When a step's agent hits its turn budget (`maxTurns`), the runtime injects one
wrap-up turn with `struct_output` forced, and the step **completes** on the
document that turn produces. Routing rules then evaluate a normal success: no
field distinguishes "the agent finished" from "the agent was cut off mid-task".

For a read-only step that is the right outcome — the wrap-up summary *is* the
result. For a step that leaves state behind (a clone, a branch, an uncommitted
diff on a disposable pod) it is a silent data-loss path: the safety-net step
wired to `fallback.to` never runs, and the work dies with the pod while the job
reports green.

`on_turns_exhausted: fail` routes exhaustion through the same fallback
machinery as an error:

- **Retry first.** Exhaustion consumes the `retry` budget, and each attempt
  re-enters the **same session** with a **fresh turn budget** — same pod, same
  working tree. The retry's prompt is reframed as a continuation ("you ran out
  of tool turns; inspect the working tree, finish only what remains, do not
  duplicate commits or MRs") with the original task appended beneath it, so the
  agent picks up where it stopped instead of redoing the task or simply
  restating its wrap-up summary.
- **Then route.** Once the retry budget is spent, the step fails and routes to
  `fallback.to`.
- **The report survives.** The wrap-up `struct_output`'s top-level fields are
  merged into the args the `fallback.to` step inherits, so a salvage step knows
  what the cut-off run already reported rather than starting blind. When the
  run ended in prose instead of a document, that prose is carried in the step's
  failure message, which the `fallback.to` step reads as its previous-step
  output.

`retry: 0` with `on_turns_exhausted: fail` skips straight to `fallback.to`.

```yaml
- id: implement
  agent: coder
  maxTurns: 200
  fallback:
    retry: 1
    to: salvage-implement
    on_turns_exhausted: fail
```

Things to know before you set it:

- Turn exhaustion is **never** classified as a transient provider error, so a
  step with `resume_after` does not park and auto-resume on it. That is
  deliberate: a resume runs in a fresh workspace, which is exactly where the
  half-finished working tree no longer exists. The same reasoning covers a step
  whose *retry* then died on a real rate limit — once any attempt ran out of
  turns the step will not park, because the tree it left behind is worth more
  than the timed retry.
- A schema-bearing run that produced **neither** a document **nor** prose stays
  on its existing path: a retryable failure reading `expects structured output
  but agent produced empty response`, which gets its own re-prompt. Every other
  exhausted shape — a document, prose only, or a step with no `output.schema`
  at all — becomes a failure under `fail`.
- **`to` is what makes this useful.** `on_turns_exhausted: fail` without a
  `fallback.to` fails the step and stops the flow there; nothing is salvaged.
  Set `to` unless you genuinely only want the exhaustion made visible.
- **The run still reports failed.** A step that routes to `fallback.to` marks
  the whole flow run `flow.failed`, even when the salvage step then pushes the
  branch and opens the MR perfectly. You are trading "green while the work is
  lost" for "red, with the work recovered" — check what keys off your job
  status before rolling this out broadly.
- **Budget the wall clock.** Each attempt gets a full `timeout`, so `timeout:
  2h` with `retry: 2` means a step that reliably exhausts can occupy ~6h, and
  each attempt costs another full turn budget. There is no global cost cap.
- **Careful with `extends`.** `fallback` is merged as one whole key, so a step
  that inherits a template's `fallback` and then declares its own — even just
  to change `retry` — silently drops `on_turns_exhausted` along with everything
  else in the template's block. Repeat the key in the overriding step.

## Shared step templates (`include` / `extends`)

A step reused across several flows can live in one file instead of being
copy-pasted. The shape is GitLab CI's: `include:` at the top of the flow,
`extends:` on the step, and templates are **hidden top-level keys** —
names starting with `.` — in the included file.

```yaml
# .agents/flows/react-on-jira.yaml
include:
  - local: .agents/steps/resolve-team.yaml

flow:
  steps:
    - id: resolve-team
      extends: [".resolve-team"]
      maxTurns: 20            # wins over the template
```

```yaml
# .agents/steps/resolve-team.yaml
.resolve-team:
  agent: demo-manager
  maxTurns: 15
  prompt: |
    # Resolve the owning team
    ...
```

### Merge semantics

- **Shallow, per top-level step key.** A key present on the step replaces
  the template's value **wholly** — including `output`, `rules` and
  `fallback`. There is no deep merge: a step's `output.schema` does not
  merge into the template's schema, it replaces it.
- **Order.** Templates apply left to right (`extends: [".base",
  ".override"]` → `.override` wins), then the step's own keys override all
  of them.
- **An explicit zero counts as a value.** `maxTurns: 0`, `timeout: ""`,
  `agent: ""` and `session: {fork: false}` on the step override the
  template; only an *absent* key inherits.
- **Resolution happens at load time**, before output-schema `$ref`
  resolution and before validation, so a merged step is validated exactly
  as an inline one (kebab-case IDs, duplicate IDs, rule targets naming a
  real step, non-negative `maxTurns`).

### Which keys a template may declare

A key must be a **known step field** — a `promt:` typo is a load error listing
the real fields — **and** must not be one of `id`, `interactive`,
`interaction`, `resume_after`. Everything else is inheritable, including step
fields added later; there is no list to maintain.

Those four are excluded because a flow file may have a **second,
independently released parser** that reads it without resolving templates. A
key such a reader consumes must stay in the flow file where it can see it:

| Key | What breaks if inherited |
|-----|--------------------------|
| `id` | Two flows extending the template collide, and the flow no longer shows which steps it has |
| `interactive` / `interaction` | The reader sees a non-interactive step and the job runs with nobody bound to answer |
| `resume_after` | A reader computing a postpone deadline sees no opt-in, so the step waits indefinitely |

Top-level keys only: a nested field a second reader consumes would ride in
inside an inheritable key.

### Path resolution — note the asymmetry

`include: local:` is **root-relative** — resolved against the working
directory, not the including file — so flows at different depths share one
include line. Absolute paths are honoured as-is.

An `output.schema` `$ref` stays relative to the file declaring it, so a `$ref`
inside a template resolves next to the template. GitLab CI has the same split.
Chained refs are rejected: only one hop is template-relative, so a second would
silently resolve against the flow's directory.

### Limits

- **Templates are leaves** — no `include` in a template file, no `extends` in a
  template. One level, no cycles.
- Only `local:` exists. `remote:`, `project:` and an empty `local:` are errors,
  not ignored entries.
- `extends` naming an unprovided template is an error listing the available
  names — how a forgotten `.` prefix is found.
- **A template must declare at least one key**, or the extending step inherits
  an empty prompt and runs empty.
- Only `.`-prefixed top-level keys are templates.
- **Same name from two includes: the last wins**, replacing the earlier wholly.
- The per-file size cap ([Flow File Size Limit](#flow-file-size-limit)) applies
  to **each** included file.

### How failures surface

Every error above is raised by `parseFlowFile`, and `scanFlowDirectory`
logs it at `WARN` and **skips the flow** — same as any other malformed
flow file. The symptom is a *missing* flow (`flow not found` when
triggered), not a stopped one, so the WARN line is the only diagnosis an
operator gets. It names the file, the template and the offending key.

## Langfuse-managed prompts

A step's prompt can live in [Langfuse Prompt Management](https://langfuse.com/docs/prompt-management)
instead of in the flow YAML, so wording changes ship from the Langfuse UI
with no flow edit, no image build and no deploy.

```yaml
flow:
  steps:
    - id: prepare-plan
      agent: demo-developer
      langfusePromptPath: flows/react-on-jira/prepare-plan   # slashes render as folders in the Langfuse UI
      langfusePromptLabel: staging                           # optional; defaults to "production"
```

Enable it once, in `.opencode.json`:

```json
{
  "telemetry": {
    "langfuse": {
      "publicKey": "env:LANGFUSE_PUBLIC_KEY",
      "secretKey": "env:LANGFUSE_SECRET_KEY",
      "baseURL": "env:LANGFUSE_BASE_URL",
      "prompts": { "enabled": true }
    }
  }
}
```

Prompt management is independent of tracing: `prompts.enabled` with
resolvable credentials is sufficient, and `telemetry.langfuse.enabled` may
stay `false`. See [telemetry.md](telemetry.md#langfuse-prompt-management)
for the full config block.

**Exactly one prompt source per step.** Declaring both `prompt` and
`langfusePromptPath` — or neither — fails at flow load with
`invalid step prompt source`. There is no precedence rule to remember,
deliberately: a step that quietly ran the wrong one of two prompts produces
plausible output and is very hard to notice.

This is a compatibility break: a step with no prompt at all used to load and
send an empty string to the model. Such a flow now fails validation, and
because a flow that fails to parse is skipped with a warning rather than
failing the boot, the operator-visible symptom is `flow not found` — check
the log for `invalid step prompt source` if a flow disappears after
upgrading.

**With `extends`, a declared prompt source replaces the *source*.** The
check runs after template merging, but a step that declares either key does
not inherit the competing one — so overriding a template's `prompt` with
your own `langfusePromptPath` (or the reverse) just works, and overriding an
inherited path with an inline prompt does not leave the template's
`langfusePromptLabel` stranded. `langfusePromptLabel` stays independently
inheritable, so a step *can* declare only a label and take the path from its
template:

```yaml
    - id: prepare-plan
      extends: [".prepare-plan"]     # template supplies langfusePromptPath
      langfusePromptLabel: staging   # this flow runs the staging revision
```

Two templates that between them supply both sources still collide — that is
a real conflict with no author intent to honour, and the error says to check
your `extends` list.

**Nothing else changes.** The resolved text goes through exactly the same
pipeline as an inline prompt: `` !`shell` `` markup expansion, `${args.*}` /
`${step.*}` substitution (applied only to the text around markup, so neither
values nor command output are rescanned), previous-step-output prefixing and
structured output all behave identically. Write `${args.*}` placeholders in
the Langfuse prompt body — opencode's own dialect, not Langfuse's
`{{variable}}` syntax, which passes through verbatim. The trade-off is that
the Langfuse playground will not preview your variables.

> **`` !`shell` `` expansion is part of "identically", and it moves a trust
> boundary.** Markup in a managed prompt is expanded before the model sees
> it, by the same code path as an inline prompt — which runs outside the
> permission system: no `bash` permission check, no allowlist, no prompt.
> An inline prompt has the same power but lives in a code-reviewed,
> version-controlled file. Once a step's prompt comes from Langfuse, write
> access to that prompt in the Langfuse UI is equivalent to shell access in
> every process that references it. Scope Langfuse prompt permissions
> accordingly.

**Freshness and failure.** Resolved prompts are cached in-process for
`cacheTTL` (default 60s). A flow step re-resolves on every run, so for
steps that TTL is the upper bound on how long a UI edit takes to reach a
running process. (Agent *system* prompts differ — see
[telemetry.md](telemetry.md#langfuse-prompt-management).)

If Langfuse is unreachable and a copy is cached, the cached copy is used and
a warning is logged — a step running last minute's prompt beats a step that
cannot run. A failed fetch is remembered briefly, so a sustained outage
costs one request rather than one per step. With nothing cached, the step
fails naming the path and the HTTP status; it never runs the agent on an
empty prompt. That failure is terminal for the step: it happens before the
attempt loop, so `fallback.retry` does not re-try the fetch, though
`fallback.to` still routes. A step that is being *postponed* does not
resolve its prompt at all — it resolves on the attempt that actually runs.

Startup pre-fetches every referenced prompt (`warmup`, on by default) so the
first run does not pay a cold fetch. The pre-fetch runs in the background:
failures are logged, never fail the boot, and never delay it.

**Agent types can do this too** — an agent's *system* prompt takes the same
two keys. See [agents.md](agents.md#langfuse-managed-system-prompts).

## Execution Modes

Flows can be executed in two ways. Both modes use the same flow YAML and engine — only the entrypoint, output channel, and lifecycle differ.

| | Direct CLI | Server |
|---|---|---|
| Entry | `opencode -F <flow-id>` | `opencode serve` + HTTP, or `opencode serve --flow <id>` |
| Output | Single JSON envelope on stdout, then process exits | SSE events on `/event`, snapshot on `/flow/status` |
| Concurrency | One flow per invocation | One flow at a time per process (POST `/flow` returns 409 otherwise) |
| Best for | Local one-shots, CI pipelines that want stdout output | Long-running interactive flows, k8s Jobs with external reconcilers, OpenWork/c2-agent integration |
| Auto-exit | Always — the process exits when the flow terminates | Opt-in via `--flow-exit` (plus optional `--flow-exit-grace`) |
| Interactive steps | Not supported (chat bridge isn't started) | Supported when `router` is configured — see [Bridge docs](bridge.md) |

### Direct CLI Mode

```bash
# Basic flow execution
opencode -F <flow-id> -p "<prompt>"

# With a session prefix (enables resumption)
opencode -F my-flow -s my-prefix -p "do the thing"

# With extra arguments
opencode -F my-flow -p "PROJ-1234" -A "priority=high" -A "team=backend"

# With arguments from a JSON file
opencode -F my-flow -p "PROJ-1234" --args-file flow-args.json

# Fresh start (delete previous state)
opencode -F my-flow -s my-prefix -D -p "restart"
```

#### CLI flags

| Flag | Short | Description |
|------|-------|-------------|
| `--flow` | `-F` | Flow ID to execute |
| `--arg` | `-A` | Flow argument as `key=value` (repeatable) |
| `--args-file` | | JSON file with flow arguments |
| `--prompt` | `-p` | Initial prompt (optional with `--flow`, added to args) |
| `--session` | `-s` | Session prefix for deterministic naming |
| `--delete` | `-D` | Delete previous state and start fresh |

#### CLI output

Direct CLI mode prints a single JSON envelope to stdout when the flow terminates and exits — see [JSON envelope](#json-envelope).

### Server Mode

Run `opencode serve` to expose the flow engine over HTTP. External callers (orchestrators, dashboards, k8s controllers) start and observe flows via REST + SSE. See [`docs/server.md`](server.md) for the general server flags and authentication.

#### Server-only `--flow*` flags

These are honored by `opencode serve` only:

| Flag | Default | Description |
|------|---------|-------------|
| `--flow` | _(unset)_ | Auto-start the named flow once the server is healthy (k8s Job entrypoint pattern). |
| `--flow-args` | _(unset)_ | Path to a JSON file with flow arguments (e.g. reviewers, ticket IDs). Read once at start. |
| `--flow-fresh` | `false` | Discard any existing per-step session state when auto-starting (equivalent to `-D` in direct mode). |
| `--flow-recover-running` | `false` | Treat `running` `flow_states` rows as crash-recovery work: the process that left them is known to be dead, so their steps are resumed in their own sessions instead of replayed. The per-Job pod's spelling of `recoverRunning` on `POST /flow`; only an orchestrator that watched the previous pod die should set it. |
| `--flow-exit` | `false` | Cancel the parent context (shutting the server down) once the auto-started flow terminates. |
| `--flow-exit-grace` | `5s` | Hold the HTTP server up this long after the flow terminates so an external reconciler (`GET /flow/status`) can land before shutdown. Capped at 180 s. Only honored with `--flow-exit`. Allow time for ownership transfer and the next reconciliation pass. A supervisor can terminate the runner after collecting its final status. Set to `0s` to exit immediately. |

`--flow-exit-grace` exists for the k8s pattern where an external controller polls `GET /flow/status` after seeing the pod transition to `Succeeded` — without the grace the server may shut down before the reconciliation read lands. A SIGTERM during the grace short-circuits the wait.

**SIGTERM / SIGINT while a run is in flight** (running or `waiting_for_input`): `opencode serve` cancels the run with `flow.ErrProcessShutdown`, waits up to 5 s for it to unwind, then shuts down and exits with status **143**. The interrupted step is not failed: its `flow_states` row stays `running`, and no `flow.step.failed` / `flow.failed` event is published, so a later run with `--flow-recover-running` resumes it. A signal with no run in flight (idle, completed, failed, postponed) still exits 0. `DELETE /flow` is unchanged: it fails the step and publishes `flow.failed`.

> **Behaviour change.** Prior to the grace flag, `--flow-exit` exited immediately. Existing deployments that relied on immediate exit must now pass `--flow-exit-grace=0s`.

#### HTTP endpoints

| Method | Path | Description |
|--------|------|-------------|
| GET | `/flow` | List every discovered flow YAML (`{id, name, description, disabled, args}`). |
| POST | `/flow` | Start a new run. Body: `{flowID, args, fresh, recoverRunning, startAt, doneSteps, presentSteps}` (the last three: [Starting at a step](#starting-at-a-step)). Returns `202 Accepted` with `{runID, flowID, status, currentStep}`, or `409` if another run is in flight, or `404` for an unknown flow ID. |
| GET | `/flow/status` | Snapshot of the latest run: `{runID, flowID, status, startedAt, completedAt, currentStep, completedSteps, waitingTarget, error}`, or `{"status":"idle"}` if no run has been started in this process. |
| DELETE | `/flow` | Abort the in-flight run. `409` if no run is active. |

`status` values mirror the flow-api spec: `running`, `waiting_for_input`, `completed`, `failed`.

#### SSE events on `/event`

Server mode multiplexes flow lifecycle events onto the existing `/event` SSE stream (the same stream that carries `message.*` / `session.*` events — see [`docs/server.md`](server.md#events-sse)). Each event is a `FlowEvent` JSON payload:

```json
{
  "type": "flow.step.completed",
  "runID": "8f3a…",
  "stepID": "review",
  "sessionID": "1700000000-review-and-fix-review",
  "output": "{\"has_issues\":false}",
  "completedAt": 1780000000123,
  "isStructOutput": true,
  "iteration": 1,
  "cost": 0.0042,
  "contextSize": 12345
}
```

| `type` | When emitted | Notable fields |
|---|---|---|
| `flow.step.started` | A step enters `running`. | `stepID`, `sessionID`, `startedAt`, plus the per-step fields below. |
| `flow.step.completed` | A step finishes successfully. | `stepID`, `output`, `completedAt`, per-step fields. |
| `flow.step.failed` | A step exhausted retries / hit `maxIterations` / errored. | `stepID`, `error`, `failedAt`, per-step fields. |
| `flow.step.postponed` | A step matched a `postpone: true` rule and is parked for resume. | `stepID`, `output`, `completedAt`, per-step fields. |
| `flow.step.retrying` | A step declaring `output.schema` ended a turn with no `struct_output` call, and the engine is spending its one bounded re-prompt. The step is still `running`. | `stepID`, `sessionID`, `output` (the reason), per-step fields. |
| `flow.waiting_for_input` | An `interactive: true` step bound to its peer(s) and is awaiting reviewer reply. | `stepID`, `sessionID`, `target` (resolved PeerRef or array). |
| `flow.completed` | The run terminated successfully. | `runID`, `completedAt`. |
| `flow.failed` | The run failed: a step other than a `bestEffort` one failed. | `runID`, `error`, `failedAt`. |

Per-step fields (present on `flow.step.*` and `flow.waiting_for_input`):

- `isStructOutput` — `true` when the step produced a JSON `struct_output`, mirrored from `flow.FlowState.IsStructOutput`. Orchestrators can render struct vs free-text blocks differently.
- `iteration` — 1-based self-loop iteration number, mirrored from `flow.FlowState.Iteration`. `1` for non-looping steps; bumps on every in-process self-route.
- `cost` — cumulative session cost (USD) at emit time, looked up via `session.Service.Get(state.SessionID).Cost`. It includes the subagent (`task`) sessions the step started: each task run, resumed ones included, adds only its own spend to the parent once. Adding child session costs on top counts them twice. Zero on session-lookup failure.
- `contextSize` — cumulative prompt tokens for the session at emit time. Zero on lookup failure.
- `model` — the model the step's agent runs on: the step's `model` override or pool pick, else the agent's own model. Present on every event once the agent is built; absent for a step that failed before that (an unresolved `agent`, an unknown `model`). `GET /flow/status` step records carry it too.
- `bestEffort` — `true` on every event of a [`bestEffort`](#step-fields) step, whose `flow.step.failed` does not fail the run. `GET /flow/status` step records carry it too.

All six use `omitempty` — older consumers that don't read them ignore the keys.

#### Example: k8s Job entrypoint

```bash
# Job spec command — auto-start a flow with reviewer PeerRefs from a mounted ConfigMap.
opencode serve \
  --hostname 0.0.0.0 \
  --port 4096 \
  --flow review-and-fix \
  --flow-args /etc/flow-args/args.json \
  --flow-exit \
  --flow-exit-grace 10s
```

The Job's controller polls `GET /flow/status` and reads the final snapshot before the pod shuts down.

#### Example: start a flow over HTTP

```bash
# Start
curl -X POST http://127.0.0.1:4096/flow \
  -H 'content-type: application/json' \
  -d '{"flowID":"review-and-fix","args":{"prompt":"Check src/main.go for bugs"}}'
#  -> 202 {"runID":"8f3a…","flowID":"review-and-fix","status":"running","currentStep":null}

# Tail events
curl -N http://127.0.0.1:4096/event

# Snapshot
curl http://127.0.0.1:4096/flow/status

# Abort
curl -X DELETE http://127.0.0.1:4096/flow
```

#### Starting at a step

A caller that already holds the outputs of a flow's early steps can start a run further in, and can have an interactive step ask a person to accept an output it supplies instead of spending a model call on it. Three `POST /flow` fields (and the matching `flow.RunOptions` fields) do this:

| Field | Shape | Effect |
|---|---|---|
| `startAt` | step id | The run enters this step first instead of the flow's first step. |
| `doneSteps` | `{stepID: output}` | Outputs for the steps the flow reaches before `startAt`. Each is recorded as a `completed` step, published as `flow.step.completed`, and merged into args like the step's own output would be. None of them runs. |
| `presentSteps` | `{stepID: {output, question, accept}}` | On an interactive step's first entry in the run (unless that entry continues the step's unfinished work from an earlier run, see below), the engine binds the step as usual, asks `question` (a `question` tool prompt) on the step's session with no model call, and waits. The engine posts only the question, so put what the person should review into its text. The answer `accept` (one of the question's option labels) completes the step with `output`. Any other answer, or a dismissal, runs the step's agent as usual, with the output, the question and the person's answer ahead of its prompt. |

An output is a JSON object for a step that declares `output.schema` and a string otherwise. An object is completed as the step's `struct_output` would complete it: the schema's `default`s fill absent fields, then its `required` fields must be present, and the completed object is what is recorded and routed on.

The engine checks the options before it writes anything, and refuses the run when:

- `startAt` or a `doneSteps` / `presentSteps` key names no step, or `doneSteps` is given without `startAt`;
- an output does not fit its step: an object for a step without `output.schema`, text for one with it, or an object missing a required field that has no default;
- walking from the first step over the supplied outputs, using each step's own rules, reaches a step that is neither in `doneSteps` nor `startAt` (on the way to `startAt` or on a parallel branch), never reaches `startAt`, or routes a done step back to itself or to a postpone;
- a `doneSteps` entry is not on that walk, or `startAt` is itself in `doneSteps`;
- a `doneSteps` entry sits on a branch parallel to `startAt` and `startAt` can route to it through a rule the diamond-convergence guard checks (a join): recorded as done, it would never run after `startAt`. A step that `startAt` can enter only through a `cycle: true` rule (a rewind), a postpone, a self-loop or a fallback is recorded, because the guard lets that arrival through and the step runs again;
- a presented step is not `interactive: true`, is also in `doneSteps`, has no question text, or its `accept` is not one of the question's option labels;
- the run has work a re-trigger would resume (`running`, `postponed`, `waiting_for_input`, or a pending route) and `fresh` is not set, or `recoverRunning` is set alongside `startAt`;
- `presentSteps` is given and the question service is not enabled (no `router.questionMode`).

The walk is the one a later re-trigger takes: a run that started at a step and then parks resumes over the recorded `doneSteps` rows like any other run. A done step's session gets no messages from this run: it is new and empty, or, without `fresh`, the session an earlier run under the same prefix left. A later step with `session.fork` copies that, so pass what such a step needs through args, and combine `startAt` with `fresh` when earlier sessions under the same prefix should not be reused.

A presented question is not bounded by the step's `timeout:` or by the non-interactive wait timeout: it waits, like any question to a person, until it is answered, dismissed or the run is aborted. Those timeouts apply once the step's agent runs. An abort while it waits records the step as `failed`.

A presentation is used once per run, on the step's first entry; a self-loop or cycle back into the step runs its agent. A run that continues the step's own unfinished work from an earlier run does not ask at all. This covers a step whose row the earlier run left `running` (a killed pod, resumed with `recoverRunning`), `postponed`, `waiting_for_input`, or `failed` and resumed (as under `resume_on_failure`), and a self-loop whose next iteration never started. Such a step runs its agent as usual, on the session that holds the earlier attempt. The person may already have declined the output there, and the agent may have started revising it. Asking the question again would let an accept complete the step with the output they asked to change. The same goes for a run interrupted while the presented question was still open, and for a step another step's `postpone` rule parked before it ever ran: the continuation runs the agent, which asks its own question, instead of the presented one. A step with no row, or with a `completed` row from a run that finished, presents as usual when a re-trigger reaches it.

#### Interactive steps

When the chat bridge is configured (a `router` section in `.opencode.json` — see [`docs/bridge.md`](bridge.md)), flow steps can be marked `interactive: true` with an `interaction.target` PeerRef. The flow engine auto-binds the step session to the resolved peer(s), `agent.Run` fans out to the bound peer(s), reviewer replies route back over the bridge, and the step completes when the agent emits `struct_output`. A reviewer message that is not an answer to a pending question reaches the agent mid-turn: it is stored as a user message after the next tool results, before the next model call, and a run that would end (a turn without tool calls, or an accepted `struct_output`) takes another cycle while such input waits. Those extra cycles count against the step's `maxTurns`, and the max-turns wrap-up turn never drains; see [Mid-turn reviewer input](bridge.md#mid-turn-reviewer-input-on-interactive-steps). Server mode emits `flow.waiting_for_input` on `/event` so orchestrators can render a "waiting on reviewer" indicator without polling. See the flow-creator skill's [Interactive Step section](../.agents/skills/flow-creator/SKILL.md#interactive-step-human-in-the-loop-via-chat-bridge) for YAML syntax and supported channels.

A person can stop the agent's current turn on an interactive step without ending the step: `POST /router/control` with `kind: "stop_turn"` (see [the control route](bridge.md#post-routercontrol)) cancels the run with the cause `agent.ErrTurnStopped`. `runStep` treats such a run as a turn that ended waiting for the person: it sets no failure, consumes no `fallback.retry` attempt, sends no `struct_output` re-prompt, takes the stopped turn's prose as no text fallback, writes no failure row and emits no `flow.step.failed`. It waits on the session's inbox and starts the next `RunWith` on the same session when a message arrives; that run drains the inbox at its start. Only that cause takes this path, and only while the flow's own context is alive: a flow cancel, a process shutdown or a job cancel — even one landing right after a stop — fails the step (or leaves it `running` on shutdown) as before, and a non-interactive step is never kept alive by it.

If `router` is unconfigured, interactive steps fail-fast on bind with `flow.ErrInteractiveBridgeDisabled` — they cannot be used in Direct CLI Mode.

## JSON envelope

Direct CLI Mode prints this envelope to stdout when the flow terminates. (Server Mode does not emit this envelope — consumers reconstruct equivalent information from `flow.step.*` and `flow.completed`/`flow.failed` SSE events, or call `GET /flow/status` for a final snapshot.)

## Template Substitution

Prompts support `${args.*}` and `${step.*}` placeholders:

- `${args.prompt}` — Value of the `prompt` argument
- `${args.key}` — Value of any argument by key
- `${args.parent.child}` — Dot-path traversal into nested map values (e.g. `${args.reviewer.email}`)
- `${args}` — Full JSON dump of all arguments
- `${step.iteration}` — Current iteration of the step (1-based, increments per self-route). Always available; equals `1` for non-looping steps.

Dot-paths walk nested `map[string]any` values one segment at a time. If any segment is missing or points to a non-map value, the literal placeholder is preserved so downstream tooling (e.g. `flow.session.prefix` validation) can flag the miss. Top-level exact-key match wins first, so a flat key that literally contains a dot (e.g. `"a.b"` in args) resolves before the resolver falls back to walking `a["b"]`. Predicates use the same resolver, so `${args.reviewer.email} == user@x.com` works in `if:` rules.

Scalar values substitute as plain text (a string verbatim, so quoting in the prompt like `aid: "${args.aid}"` stays valid). A value that is an **array or object** — typically a prior step's structured-output field merged into args — renders as **compact JSON**, so a placeholder like `${args.cited_figures}` hands the model machine-readable data rather than Go's `[map[k:v] ...]` notation. Numbers render in plain decimal (`1000000`, never `1e+06`) whether they sit at the top level or nested inside a composite, and neither form HTML-escapes `<`, `>` or `&`, so URLs with query strings survive intact. Rendering applies to prompts only — `if:` predicates compare against the resolved value's `fmt` form, so predicates on whole arrays/objects are not meaningful (use `sizeof ${args.items}` or a dot-path to a scalar leaf instead).

Step-scoped variables are substituted first so they cannot be shadowed by args of the same name.

Arguments accumulate as the flow progresses. When a step produces structured output, its fields are merged into the args map for subsequent steps. `${step.*}` values are **not** merged into args — they exist only for rendering/predicates and do not leak into downstream steps.

### Placeholders in `agent`, `model` and `reasoningEffort`

The step's `agent`, `model` and `reasoningEffort` fields accept the same `${args.*}` / `${step.*}` placeholders as prompts, so an earlier step (a complexity gate, say) can pick the agent and model tier a later step runs on:

```yaml
- id: estimate
  agent: demo-complexity-gate
  prompt: "Size the task and pick a tier."
  output:
    schema: { type: object, required: [impl_model, impl_effort], properties: { impl_model: { type: string }, impl_effort: { type: string } } }
  rules:
    - then: implement
- id: implement
  agent: demo-developer
  model: ${args.impl_model}             # e.g. bedrock.eu-claude-sonnet-5
  reasoningEffort: ${args.impl_effort}  # low | medium | high | xhigh | max
  prompt: "Implement it."
  fallback: { retry: 0, to: implement-escalated }
```

The three fields deliberately fail differently when a placeholder does not resolve:

- **`agent`** — an unresolved placeholder **fails the step** (and its `fallback.to` fires). An agent id is mandatory; there is no sensible default to run instead.
- **`model` / `reasoningEffort`** — an unresolved or empty value means **no override**: the step runs on the agent's own model / effort and the miss is logged at `WARN`. An override is optional by nature, and flows legitimately reach a step through lanes (restarts, corrections) where the step that would have produced the arg never ran. What does fail the step is a value that *did* resolve but is wrong: a model id the catalog does not know, or an effort the chosen model does not accept.

Literal (non-templated) `model` / `reasoningEffort` values are validated when the flow loads, like any other step field. The override applies to that step's agent instance only — two steps on the same agent id can run different models in the same run, and the agent's configuration is never rewritten.

A step reached through `fallback.to` bypasses the diamond-convergence guard, so an escalation target that already ran earlier in the same invocation is admitted again rather than dropped; see [Fallback re-entry](#fallback-re-entry) for the load-time cycle check and the per-run `flow.maxFallbackEntries` cap that bound it.

## Model pools and shadow runs

A model pool spreads a step over several models: each seed (an MR, say) runs on one model picked from a weighted list, the same seed always picks the same model, and a share of seeds additionally name a second, shadow model that a later, read-only copy of the step can run on for comparison. The weights are set by people from measurements; the harness only picks.

```yaml
- id: review-code
  agent: demo-code-reviewer
  model: ${args.review_model}                 # used when the pool is inactive
  reasoningEffort: ${args.review_effort}      # default effort for pool entries
  modelPool: ${args.review_pool}              # [{"model": "...", "weight": 70}, ...]
  modelSeed: ${args.mr_links}
  modelShadowRate: ${args.review_shadow_rate} # 0..100
  prompt: "Review on ${args.pool.review-code.model} ..."
  rules:
    - then: approve-merge-requests
    - if: ${args.pool.review-code.shadow} == true
      then: review-code-shadow
- id: review-code-shadow
  model: ${args.pool.review-code.shadow_model}
  reasoningEffort: ${args.pool.review-code.shadow_effort}
  bestEffort: true
  denyTools: ["gitlab_create_*", "router_send"]
  prompt: "Review again, return the findings, post nothing."
```

**The pool.** `modelPool` resolves to a JSON array of entries `{"model": "<catalog id>", "weight": <number>, "effort": "<level>", "shadowWeight": <number>}`; `effort` and `shadowWeight` are optional and unknown keys are ignored. A literal pool must be written as a JSON string (`modelPool: '[{"model": "...", "weight": 1}]'`), not as a YAML list.

- The pool is **inactive** — the step's own `model` / `reasoningEffort` apply and nothing is written to args — when the value is empty, unresolved, `[]`, has no usable entry, or every usable entry has weight 0.
- An entry is **skipped with a warning** when its model is not in this build's catalog (built-in or [`customModels`](providers.md#config-defined-models)), its model is empty or repeats an earlier entry's, a weight is negative, or its effort is not a level. A pool can name a model before the image that knows it is deployed; the step then runs on the others.
- A value that is not a JSON array of entry objects **fails the step**, like an unknown `model`.

**The pick.** `hashUnit(s)` takes the first 8 bytes of `sha256(s)` as a big-endian integer `x` and returns `((x >> 11) + 0.5) / 2^53`, a number in (0, 1). Each usable entry with weight `w > 0` scores `w / -ln(hashUnit(seed + ":" + model))`; the highest score wins (ties: the smaller model id). This is weighted rendezvous hashing: adding or removing an entry only moves seeds onto or off that entry, raising a weight only moves seeds onto it, and reordering the list changes nothing. `modelSeed` is substituted and used verbatim (an array arg renders as compact JSON); empty or unresolved, it falls back to the flow's root session id with a warning.

**The effort** is the entry's `effort`, else the step's resolved `reasoningEffort`, clamped to what the picked model accepts: `max` falls to `xhigh` and then `high`, `xhigh` to `high`, and a model that cannot reason gets none.

**Shadow sampling.** With `u = hashUnit(seed + ":shadow")`, the seed is sampled when `u × 100 < modelShadowRate`. The shadow model is a second rendezvous pick among the other usable entries, keyed `seed + ":shadow:" + model` and weighted by `shadowWeight`, else by `weight`, a weight of 0 counting as 1. So an entry with weight 0 and no `shadowWeight` is a shadow-only newcomer (no primary traffic, shadow samples only), and `shadowWeight: 0` keeps an entry out of shadows. Without another eligible entry nothing is sampled. An unset rate is 0; a rate that is not a number from 0 to 100 counts as 0 with a warning. The harness does not run the shadow itself; the flow does, by routing on the flag below.

**What the step and later steps see.** Before the agent is built and the prompt is rendered, the pick is written to `args.pool.<step id>`:

| Key | Value |
|---|---|
| `model`, `effort` | The model and effort the step runs on |
| `bucket` | `floor(u × 100)`, the seed's 0–99 sampling bucket; with an integer rate, `shadow` is `bucket < rate` |
| `shadow` | `true` when the seed was sampled |
| `shadow_model`, `shadow_effort` | The shadow pick, empty when `shadow` is false |

Route on `${args.pool.<step id>.shadow} == true` only: a missing path makes the predicate false, so the shadow branch stays closed on images without pools, when the gate failed, and for teams without a pool. `pool` is reserved for the runtime: a flow whose args schema or a step's output schema declares it fails to load, a run whose caller args contain it is refused, and a `pool` field in a structured output is not merged into args. The step's events report the picked model as `model`.

Literal values are checked at load (a literal pool must decode and its entries be well formed, an unknown model only warns; a literal rate must be a number from 0 to 100), `modelSeed` or `modelShadowRate` without `modelPool` is a load error, the keys are inheritable via `extends`, and dynamic flows reject them.

## Session Management

Each step creates a session with a deterministic ID:

```
<prefix>-<flow-id>-<step-id>
```

This enables:

- **Resumption**: Re-running with the same prefix reuses existing sessions
- **Fresh start**: Adding `-D` deletes all previous sessions and state
- **Inspection**: Session IDs are predictable and can be queried

### Session prefix resolution

The session prefix is chosen using the following priority (highest first):

1. **CLI flag** `--session` / `-s` — always wins when provided
2. **Flow spec** `flow.session.prefix` — used when no CLI flag is given
3. **Fallback** — `<unix-seconds>-<6 hex>` (e.g. `1790751082-3f9a1c`), making each invocation independent. The random suffix keeps two runs started in the same second (e.g. on different processes sharing one database) from deriving the same session IDs; the leading unix second keeps IDs sortable, so look them up by timestamp with a prefix match

The `flow.session.prefix` field accepts either a literal string or an `${args.*}` reference:

```yaml
# Literal constant
flow:
  session:
    prefix: my_static_id
  steps: [...]

# Value from flow args
flow:
  session:
    prefix: ${args.jira_issue_id}
  steps: [...]
```

When `prefix` references an arg variable (e.g. `${args.jira_issue_id}`), the variable must exist in the provided args or the flow will return an error.

A `--session` flag on the CLI always overrides the spec value:

```bash
# Uses "override" as prefix, ignoring whatever flow.session.prefix says
opencode -F my-flow -s override -p "do the thing"
```

### Re-trigger semantics

When `Run` is invoked for a `(prefix, flow_id)` pair that already has `flow_states` rows, the runtime decides between **resume** (continue prior mid-state) and **restart** (re-execute from step 0). The decision is governed by a "resumable work" predicate over the prior rows that folds two checks:

- **Status-driven** — any row in `running` / `postponed` / `waiting_for_input` short-circuits to resume. `failed` is opt-in via `resume_on_failure` (see below); otherwise it counts as terminal.
- **Rule-walk-driven** — for completed rows, the runtime re-evaluates the step's routing rules using the row's persisted args and iteration. If any rule still points at the same step (self-route — the next iteration was never scheduled, e.g. a crash between iter-N-completed and iter-N+1-running) or at a step that hasn't reached terminal, the runtime resumes.

If neither check fires, the prior run terminated cleanly and the runtime **restarts** from step 0. Per-step sessions are preserved on restart, so the agent retains cumulative LLM history across re-triggers. This is the "react on external event" case — a flow keyed by `${args.jira_issue_id}` re-fires when the Jira issue changes and the new comment must be re-evaluated, with the prior conversation still visible.

`--flow-fresh` / `-D` / `{fresh: true}` is the hard reset: deletes both `flow_states` rows AND the per-step session tree, then runs from step 0 with empty LLM history. This is the only path that touches per-step sessions.

`{recoverRunning: true}` on `POST /flow/run` is the **crash-recovery switch**. A `running` `flow_states` row normally means another process is executing the flow right now, so a new run only replays the rows and lets that process finish. An orchestrator that has just watched the pod executing a step get OOM-killed, evicted or deadline-killed knows that owner is dead; sending `recoverRunning: true` with the same session prefix makes the runtime treat the running rows as crash-recovery work instead — each running step is re-entered in its own session with its persisted args and iteration, completed steps keep their cached outputs, and nothing is deleted — so pushed-but-unfinished work is continued rather than lost (GENAI-352). Never send it for a flow whose process may still be alive: two processes would then execute the same step.

A step's `flow_states` row exists from the moment the step starts. The runtime creates the step's session and a `running` row before building the agent or resolving a Langfuse prompt, so a step that fails before any model call is still recorded as `failed` (CD-5457). On MySQL `flow_states.session_id` is a foreign key to `sessions`, so the session is always created first. If the database refuses the write, the failure is still published, and the API still emits `flow.failed`.

> Full contract in [`openspec/specs/flow-runtime-resume/spec.md`](../openspec/specs/flow-runtime-resume/spec.md).

#### `resume_on_failure`

By default a `failed` flow_states row is terminal — the next re-trigger restarts from step 0. Flows that want retry-from-failure semantics (long pipelines where re-doing prior expensive steps after a transient failure is wasteful) can opt in:

```yaml
flow:
  session:
    prefix: ${args.build_id}
    resume_on_failure: true
  steps:
    - id: download-artifacts
      prompt: "..."
    - id: build
      prompt: "..."
    - id: publish
      prompt: "..."
```

With `resume_on_failure: true`, a re-trigger of a run whose latest row is `failed` continues from that failed step instead of restarting. Step args are restored from the failed row, so the retry sees the same inputs the previous attempt had.

Default `false` matches the React-on-event use case: a re-trigger after failure means "the world may have changed, re-evaluate from step 0," not "retry the same step."

Unknown keys inside `session:` (e.g. a typo `resume_on_fail` missing the trailing `ure`) are rejected at flow load time with `ErrInvalidYAML`, naming the offending key so the author can fix the config.

```json
{
  "flow_id": "my-flow",
  "steps": [
    {
      "step_id": "review",
      "session_id": "prefix-my-flow-review",
      "status": "completed",
      "iteration": 3,
      "output": "...",
      "is_struct_output": true,
      "finished_at": 1780000000,
      "context_size": 12345,
      "cost": 0.0021,
      "model": "bedrock.eu-claude-sonnet-5-5"
    }
  ],
  "metrics": {
    "cost": 0.0021,
    "gauge": 12345
  }
}
```

The `steps` array is in completion order; each entry's `status` is its terminal state (`completed`, `failed`, or `postponed`). `metrics.cost` is the flow-wide total: the sum of the step sessions' costs, each of which already includes its subagents (child sessions are not added again); `metrics.gauge` is wall-clock duration in milliseconds.

The envelope contains exactly **one entry per step ID**, even when the step iterated. The latest published state wins:

- `iteration` is the count of how many times the step ran before reaching its terminal state (1-based; `1` for non-looping steps).
- `status` is the terminal status — `completed` if the loop exited cleanly, `failed` if a `maxIterations` cap (or any other error) tripped, `postponed` if the loop suspended itself.
- `output` is the structured output (or text) from the **last** iteration.
- `cost` and `context_size` are session-level totals — because all iterations share one session, these aggregate automatically across the whole loop. `cost` includes the step's subagent sessions; do not add child session costs to it.
- `model` is the model the step ran on (see the `model` event field); an iteration that failed before its agent was built keeps the model an earlier iteration reported.

The intermediate iterations are not surfaced in the JSON envelope. To inspect them, query the session (its messages span all iterations) or Langfuse (one trace per iteration, distinguishable by the `#N` suffix in the trace name).

## Naming Rules

Flow IDs and step IDs must be kebab-case:

- `review-and-fix` ✓
- `analyse-issue` ✓
- `step1` ✓
- `ReviewAndFix` ✗ (uppercase)
- `review_and_fix` ✗ (underscore)
- `-review` ✗ (starts with hyphen)

Maximum length is 64 characters for both flow IDs and step IDs.

## Flow File Size Limit

Each individual flow YAML file is capped at **300 KB (307200 bytes)** by
default. Files above the ceiling are logged at `WARN` with
`msg="Failed to parse flow file" error="invalid flow YAML: file exceeds
NNNN bytes"` and **silently dropped from the registry** — the flow will
not resolve when referenced by `--flow` or `POST /flow/{id}/start`,
producing an `auto-flow start failed err="flow not found"` at
ERROR-level and (with `--flow-exit`) a non-zero process exit.

Override the ceiling with `OPENCODE_MAX_FLOW_FILE_SIZE`. Accepts a raw
integer in bytes or an SI-style suffix (case-insensitive, no fractions):

```sh
OPENCODE_MAX_FLOW_FILE_SIZE=500k opencode serve --flow developer-react-on-jira
OPENCODE_MAX_FLOW_FILE_SIZE=1MB   opencode serve
OPENCODE_MAX_FLOW_FILE_SIZE=524288 opencode serve
```

The env var is read **once** on first flow-registry access — restart
the process to pick up a new value. Invalid or non-positive values are
logged and the default is used.

**Authoring guidance:** if a flow is approaching the ceiling, the two
sustainable ways to shrink it are (a) extract shared prelude / boiler-
plate prompts into fewer, more compact blocks, and (b) split lanes
(status-routed sub-workflows) into sibling flow files. Raising the env
knob is fine as an operational escape hatch but doesn't address the
underlying readability cost of a giant single YAML.

## Examples

### Multi-step analysis flow

```yaml
name: Deep Analysis
description: Analyse, plan, and implement
flow:
  steps:
    - id: analyse
      agent: explorer
      prompt: |
        Analyse the codebase and determine what needs to change for:
        ${args.prompt}
      output:
        schema:
          type: object
          properties:
            plan:
              type: string
            complexity:
              type: string
              enum: [low, medium, high]
          required: [plan, complexity]
      rules:
        - if: "${args.complexity} == high"
          then: detailed-plan
        - if: "${args.complexity} != high"
          then: implement

    - id: detailed-plan
      agent: explorer
      prompt: |
        Create a detailed implementation plan:
        ${args.plan}
      rules:
        - if: "${args.plan} =~ /.+/"
          then: implement

    - id: implement
      agent: workhorse
      prompt: |
        Implement the following plan:
        ${args.plan}
      fallback:
        retry: 2
        delay: 5
```

### Flow with parallel branches

```yaml
name: Parallel Review
description: Run multiple reviews in parallel
flow:
  steps:
    - id: triage
      prompt: |
        Classify this issue: ${args.prompt}
      output:
        schema:
          type: object
          properties:
            needs_security_review:
              type: boolean
            needs_perf_review:
              type: boolean
          required: [needs_security_review, needs_perf_review]
      rules:
        - if: "${args.needs_security_review} == true"
          then: security-review
        - if: "${args.needs_perf_review} == true"
          then: perf-review

    - id: security-review
      agent: explorer
      prompt: "Review for security issues: ${args.prompt}"

    - id: perf-review
      agent: explorer
      prompt: "Review for performance issues: ${args.prompt}"
```

### Flow with error handling

```yaml
name: Safe Deploy
description: Deploy with automatic rollback on failure
flow:
  steps:
    - id: deploy
      agent: workhorse
      prompt: |
        Deploy the changes described here:
        ${args.prompt}
      fallback:
        retry: 2
        delay: 30
        to: rollback

    - id: rollback
      agent: workhorse
      prompt: |
        The deployment failed. Roll back to the previous stable state.
        Original task: ${args.prompt}
```

## Behaviour Notes

### Terminal steps

A step with no `rules` is terminal — the branch stops when it completes. To advance to the next step unconditionally, add a rule with only a `then` field:

```yaml
rules:
  - then: next-step
```

### Parallel execution

When multiple rules on a single step evaluate to true, all matching successor steps run concurrently. Each fork receives its own copy of the accumulated args, so parallel branches cannot interfere with each other.

### Diamond convergence

If two parallel branches both route to the same step (A→B, A→C, B→D, C→D), the first branch to arrive runs step D. The second branch detects that step D is already running and skips it. Step D executes exactly once with the args from whichever branch arrived first.

**Self-loops are exempt** from this guard. A step that routes back to itself (via a rule whose `then` names the step itself) re-enters intentionally — see [Self-Loops](#self-loops) below. The guard only applies when the route comes from a different step.

### Re-entering a running step

A `cycle: true` rule can lead back to a step whose earlier pass still runs, for example when a person goes back and continues again while a parallel step is working. Both passes would use the same step session, so the runtime stops the earlier pass, waits for its session to be free and then starts the new one. The stopped pass has no outcome: no failed state, no retry, no fallback, no rules, and it does not fail the run. The new pass gets the next `${step.iteration}`, and the session keeps the messages of the stopped pass.

The wait is limited to 30 seconds. If the earlier pass has not stopped by then, the new pass fails with `step "x" cannot start again: its earlier pass did not stop within 30s`, and its `fallback.to` applies as for any other failure. A further re-entry during the wait replaces the pass that is waiting.

Only a `cycle: true` rule of another step does this. Self-loops, postpones and fallback arrivals never stop a running pass. An MCP call the stopped pass had already sent may still take effect on the server.

### Session forking

With `session.fork: true`, a new step session copies the previous step's message history, even when the steps use different agents. Resuming an existing session reuses its history without copying it again.

If the previous step was compacted, the fork points to its own copy of the summary. Its first model request starts at the summary and includes the messages that followed it. Earlier messages remain in storage. The fork starts with zero recorded usage and cost.

### Running state guard

If a flow invocation finds steps in `running` status from a previous interrupted run, it returns the existing states without invoking any agents. Use `-D` to force a fresh start.

### Forced `struct_output` on schema steps

A non-interactive step that declares an `output.schema` is expected to finish by calling the `struct_output` tool — conditional [rules](#rules) key off the structured fields, so a step that ends in plain prose leaves those fields unset and can strand routing. Under the default tool choice a model may still opt for prose, especially on long prompts.

When such a step's agent ends its turn with a non-empty text response and no `struct_output`, the runner issues exactly **one** extra bounded wrap-up turn on the same session (`maxTurns: 1`, extended thinking disabled) with `struct_output` forced via the provider's tool choice. The prior prose is already in the session, so the model only has to restructure it. If that turn yields a valid `struct_output` it becomes the step result; if it errors or still returns prose, the runner keeps the original text as a fallback and the step does **not** fail (graceful degradation).

Scope and caveats:

- **Only steps with a schema.** A step with no `output.schema` — including a free-prose step such as a summary — never triggers a wrap-up turn: the agent receives no schema and no `struct_output` tool. An `output:` block with no nested `schema:` counts as no schema.
- **Provider support is best-effort.** The Anthropic client family (Anthropic, AWS Bedrock, GCP Vertex, Moonshot/Kimi) honours forced tool choice; OpenAI and Gemini currently ignore the signal and fall through to the text fallback.
- **Interactive steps are exempt from *forcing*** — see the next section for their (unforced) re-prompt.
- **Turn exhaustion is exempt.** If the turn ended because the step ran out of turn budget, no extra turn is issued — there is nothing left to spend. (On the `maxTurns` gate the agent runtime has additionally already paid for its own forced `struct_output` wrap-up turn; the outer background-task re-entry cap has not, but it is out of budget just the same.)
- **Cost:** at most one extra turn, and only on the path where the agent would otherwise have ended in prose. The step's normal agentic turns keep the provider's default tool choice.

### Recovering a missing `struct_output`

A step's `output.schema` guarantees the *handoff* between steps — the output is validated, merged into args, and `${args.*}` resolves downstream. It cannot guarantee the *production* of that output: "a document must arrive" is not a property of a document. So the engine can only notice the miss after the turn is over.

When a schema-bearing step's agent ends a turn having produced **no usable result** — no `struct_output` call and no message text, or a `struct_output` call the schema rejected — the engine spends exactly **one** bounded re-prompt before failing the step. The nudge names the missing `struct_output` call and lists the schema's required fields (falling back to its property names). The non-interactive forcing turn uses the same nudge, so it names the fields too.

A schema-**rejected** `struct_output` counts as missing throughout: the rejection text (`Output does not match schema: …`) is not a document any downstream step can read, so it is never published as the step's output and never sets `isStructOutput`.

On an **`interactive: true` step** the re-prompt additionally states that `question` is the only primitive that reaches the reviewer and waits for a reply, and it deliberately does **not** force `struct_output` — forcing the tool choice would make `question` unreachable, so an agent that stopped because it needed information from the human would be pushed into inventing an answer instead of asking for one. The re-prompt runs with the step's own `maxTurns` and `timeout`, so a full `question` round-trip still fits.

The bridge is still bound while this happens: the interactive unbind is deferred to the step's own return, not to the end of the agent run, so the re-prompted agent keeps its peer bindings and its interactive-session flag. This matters because it is what lets a 20-turn customer conversation survive one malformed turn instead of dying on it.

Bounds and caveats:

- **Exactly one re-prompt per step**, capped in code — including across `fallback.retry` attempts, which re-run the whole step but do not refill the re-prompt budget.
- **Never on turn exhaustion.** A step that ran out of turns fails without a re-prompt; a retry there has no budget to spend.
- **Only when there is no usable result.** A turn that produced prose keeps the pre-existing behaviour (forced wrap-up on a non-interactive step, text fallback otherwise) — a schema-rejected `struct_output` alongside prose still earns the forcing turn.
- **Observable, not inferred.** The re-prompt emits `flow.step.retrying` on the `/event` SSE stream so an orchestrator sees the recovery rather than guessing from a gap in the timing. It is an in-flight signal only — nothing is persisted to `flow_states`, and the step stays `running`. The event fires only once the re-prompt has actually reached the provider: if it cannot start (the session is still busy after its short retry budget), nothing is emitted and the one-per-step budget stays unspent.
- **The step error carries the agent's last words.** When the step does finally fail this way, the error appends the agent's most recent assistant text — e.g. `step "products" expects structured output but agent produced empty response (re-prompted once for struct_output, still nothing); last assistant message: "I have no tool that can list this client's products, so I cannot present them."` That prose is normally the only artefact explaining why the agent stopped, and it never leaves the session otherwise. It is collapsed to one line and truncated to 1000 bytes, backing the cut off to a rune boundary so the error stays valid UTF-8 (`flow_states.output` is `utf8mb4` on MySQL and rejects anything else). A failure whose `struct_output` call was rejected rather than absent says so: `… empty response (its struct_output call was rejected by the schema)`.

### Postponed steps

A rule can set `postpone: true` to defer a step's execution until the next flow invocation. When a postponed rule matches, the target step is stored with status `postponed` instead of being run immediately. On the next invocation (with the same session prefix), the postponed step is picked up and executed normally.

This is useful when a step discovers a blocker that requires external action (e.g., user input, approval, external service). The step can output the blocker information, and a rule with `postpone: true` routes back to a check step. On re-invocation the check step re-evaluates and either proceeds or postpones again.

```yaml
steps:
  - id: check
    agent: explorer
    prompt: |
      Check if blockers are resolved: ${args.blockers}
      Do work which could create blockers...
    output:
      schema:
        type: object
        properties:
          blockers:
            type: array
            items:
              type: string
        required: [blockers]
    rules:
      - if: sizeof ${args.blockers} != 0
        then: check
        postpone: true
      - if: sizeof ${args.blockers} == 0
        then: implement

  - id: implement
    prompt: |
      Implement the changes now that all blockers are resolved.
      ${args.prompt}
```

### Self-loops

A step can route back to itself to iterate over a workload that doesn't fit in a single agent turn — for example, building libraries level-by-level, polling an external job, or scanning a paginated source.

```yaml
- id: build-level
  agent: coder
  prompt: |
    Build libraries at level ${args.current_level}. Iteration ${step.iteration}.
    Current state: ${args.snapshot_versions}
  output:
    schema:
      type: object
      properties:
        current_level:
          type: integer
        has_more_levels:
          type: boolean
        snapshot_versions:
          type: object
      required: [current_level, has_more_levels, snapshot_versions]
  maxIterations: 20  # safety cap
  rules:
    - if: ${args.has_more_levels} == true
      then: build-level   # self-route
    - if: ${args.has_more_levels} != true
      then: publish
```

Two modes for self-routing:

- **In-process** (`postpone` omitted or `false`) — the next iteration runs in the same flow invocation, immediately after the current one completes. Counts against the flow timeout.
- **Postponed** (`postpone: true`) — the row is marked `postponed`; the step does not re-enter the agent loop. The next iteration runs only when the flow is re-invoked with the same session prefix. Use this when iteration progress depends on external state changing between runs.

Both modes reuse the same step session, so the agent has memory of prior iterations (and the session's cost/tokens aggregate naturally). `${step.iteration}` is 1-based and survives postpone → resume via the `flow_states.iteration` column.

Caveats to design around:

- **Args persist between iterations.** Fields the agent omits from one iteration's structured output stay at the value the prior iteration set. List those fields under `required:` on the output schema — the model's structured-output API enforces required keys, so each iteration is forced to emit the freshly-computed value (e.g. `has_more_levels`). The flow runner itself does not re-validate the output beyond what the schema enforces on the model.
- **Always cap with `maxIterations`** when the termination condition comes from the agent. If the predicate has a bug, an uncapped loop burns through the flow timeout. The cap fires the step's `fallback` so you can route to a clean failure handler. Two notes on cap semantics:
  - The cap counts **in-process** iterations only. A `postpone: true` self-route does not bump the iteration counter, so a postpone loop is not bounded by `maxIterations` — each invocation runs the postponed step once before pausing. Bound those externally (e.g. orchestrator-level retry limits).
  - The cap is a **post-step check**: with `maxIterations: N`, exactly N agent calls happen — iter N's pre-check sees that iter N+1 would exceed the cap and fails the step. If you want a strict token budget below the agent's cost-per-iteration, set the cap one below the desired hard limit.
- **Diamond and self-loop are independent.** A self-loop bypasses the diamond-convergence guard, but a normal (non-self) route into a step still runs at most once per invocation.

## See Also

- [flow-creator skill](../.agents/skills/flow-creator/SKILL.md) — bundled skill for authoring flow YAML
- [Server & ACP Mode](server.md) — general HTTP server flags, auth, and endpoint catalog
- [Chat Bridge](bridge.md) — required for `interactive: true` steps
- [Hooks](hooks.md) — intercept and mutate tool calls inside flow steps via Claude-Code-compatible subprocess hooks (RTK, log redactors, command rewriters)
- [Custom Commands](custom-commands.md)
- [Skills](skills.md)
- [Session Providers](session-providers.md)
- [Structured Output](structured-output.md)

## Dynamic flows in the TUI

Enable `dynamicFlow: {"enabled": true}` on a primary agent (JSON configuration or
markdown frontmatter), then submit `/flow <goal>`. The primary agent receives the
compact dynamic-flow guidance from the flow-creator skill and builds a
self-contained workflow. The full standalone-authoring guide is not injected.
The builder treats complexity limits as ceilings, targets short step prompts,
uses small output schemas only for consumed fields, and retains required review
and verification boundaries. These are planning guidelines, not new hard output
limits. YAML metadata such as `description` belongs alongside `flow`, not inside
it; generated flows normally omit it. OpenSpec must
be installed (`npm install -g @fission-ai/openspec`). When OpenSpec is missing, the TUI offers to install it with npm before planning starts; installation runs only after the user chooses it. The opt-in `flow` tool can also
submit a plan during an ordinary turn; execution waits until that turn releases
its session.

Use `/flow` without a goal to inspect the current flow. The progress page shows
steps, agents, iterations, current output and controls. Cancel pauses the run;
resume recovers its persisted step sessions. Skip is restricted to steps without
structured outputs or conditional/looping routes: downstream required values
must never be invented. Terminate prevents subsequent resume. Cancellation does
not undo external effects already performed by a step.

Chat shows each step's status and, when it completes, fails or postpones, a bounded
excerpt of its output and elapsed wall time for that execution attempt (including
waiting for input). Resuming starts a new timing interval; stopped time is excluded.
Structured step results are rendered as indented JSON code blocks; ordinary
results retain Markdown formatting, both in chat and on the flow page.
Long output points to `/flow` for inspection. These previews reuse existing
output and do not make additional model calls.

The builder chooses a complexity unless `dynamicFlow.flowComplexity` fixes it.
Planning itself is also bounded: a fixed size applies its turn/task limits during
planning; automatic selection uses an M-sized planning ceiling (80 turns and
three parallel tasks), then the chosen size governs execution:

| Size | Steps | Parallel task agents | Turns per step/task | Iterations |
|---|---:|---:|---:|---:|
| XS | 3 | 1 | 20 | 1 |
| S | 5 | 2 | 40 | 1 |
| M | 8 | 3 | 80 | 2 |
| L | 12 | 4 | 120 | 3 |
| XL | 18 | 6 | 180 | 4 |
| XXL | 24 | 8 | 240 | 6 |

Dynamic scheduling runs one flow step at a time; use task fanout inside review
steps for parallelism. Every sequential transition needs an explicit `rules`
edge. A terminal step omits rules. Plans are rejected when unreachable steps,
unknown agents, external references, model/context overrides or excessive limits
would make execution unsafe or misleading. Generated prompt shell markup is
rejected: steps must use the permission-checked bash tool for commands. The initiating primary agent stays
fixed; configured subagent types can handle specialized steps.

Messages sent during execution are persisted and delivered at the next step
boundary. The pinned primary may call `flow` with `operation: update` to amend
unentered downstream work. Entered steps retain their definition and position.
The pending batch is acknowledged only after the step's input args have been
written, so a crash can replay steering but cannot silently lose it.

Definitions and run metadata now live in the configured SQLite/MySQL session
backend. Private, versioned best-effort exports are written under
`~/.agents/flows/dynamic/exports/` (or the active profile's equivalent); recovery
does not depend on those files. Existing profile manifests are imported lazily
only after their project and session ancestry are verified. The session picker
shows the conversation root rather than every internal step.

Each invocation has its own run ID, while all of its step sessions retain the
conversation as their session-tree root. One nonterminal run may own a
conversation; after completion or termination a new invocation gets a new ID.
Resuming addresses the recorded invocation and never regenerates its definition.

## Flows from ordinary bridge conversations

The same opt-in `flow` tool works in an ordinary primary-agent conversation in
Slack, Telegram, Mattermost or an external mediated bridge. `plan` accepts a goal
and uses the bundled builder guidance and configured complexity policy. `create`
remains available for directly submitted generated YAML. The submitting turn
finishes before the controller starts planning/execution; the conversation stays
owned by the flow until terminal or explicitly suspended state.

Progress and final results are delivered to the original conversation. Questions
from step sessions keep their exact request identity and route to authorized root
peers. Explicit answers answer a question. Ordinary text is steering: normally it
is delivered at the next step/iteration boundary. When a question is blocking
progress, steering closes it as unanswered and is injected into that same
session at the next tool boundary. Root conversation history receives each steering message once at a safe delivery
boundary; it is never inserted between a pending root tool call and its result.
Target metadata and receipts are durable, so
an interruption between acceptance and injection does not retarget or lose it.
With concurrent questions, steering targets the adapter's visible request; a
stale visible-request hint never selects a hidden question instead. Input that
arrives before a question is published is claimed at question start, and the
obsolete question closes unanswered before displaying a widget.

A crash with a pending question reissues the same logical question. If an answer
was committed but its tool result was not, recovery writes that result once. A
persisted cancellation result closes the old invocation; the resumed agent may
ask a new question. If a valid durable answer won concurrently with cancellation,
recovery preserves the old result and supplies that answer once as supplemental
user input. Delayed widgets cannot answer a different replacement question.

### Running existing YAML

Use `flow` with `operation: run`, a discovered `flowId`, and `argsJson` containing
a JSON object; the HTTP API accepts the equivalent `args` object. `list` returns
authorized definitions and their argument schemas. Running authored YAML does
not require OpenSpec or call the flow builder.

An agent can restrict this surface with `dynamicFlow.namedFlows`, an exact,
case-sensitive list of discovered flow IDs. Omitted means the existing delegation
checks apply without an additional flow-ID restriction; `[]` hides and denies all
named flows. For example, `dynamicFlow: {enabled: true, namedFlows: []}` still permits
generated planning and execution. The restriction is checked before admission,
on repeated invocations, and when a stored named run resumes or recovers, using
the current configuration of its recorded initiating agent. Removing an ID does
not rewrite the stored definition; cancel/terminate/status remain available.
Standalone CLI/API execution is unchanged.

When an authored interactive step references an absent target argument such as
`${args.reviewer}`, a chat invocation supplies the originating conversation's
`channel`, `identity` and `peerId` as that argument. Thread IDs retain their exact
scope. The effective arguments must still satisfy the authored schema; an
explicit target, including an invalid one, is never replaced. Explicit targets
must already belong to the authorized conversation. No orchestrator argument
injection is needed. Recovery retains explicit targets from the saved invocation;
older runs without a target use the saved origin, not the current caller.
Without a bridge origin there is no default;
standalone flows continue to require their explicit routing arguments.

Named runs snapshot the validated definition, resolved includes/schema references
and effective arguments. The flow tool cannot update them or change their source.
Authored agents, model settings, routing, limits and within-run session forking
remain in effect, subject to the caller's delegation permissions. Step agents
keep their own tool grants; named execution does not intersect those grants with
the caller's tools. Allowlist only workflows whose declared agents and actions
fit the caller's intended authority. A
Langfuse-backed prompt is pinned with its selected content/version at first use
and reused after interruption. Steering is supplemental input, not a graph edit.
Authored shell markup runs only through the invoking primary's bash policy and
current ownership check, using the bounded, environment-filtered shell. Neither
substituted arguments nor command output are rescanned as shell markup.

**Invocation isolation:** a named run gets its own session namespace even if the
YAML declares `flow.session.prefix`. That authored prefix remains in the saved
source, but it does not make independent chat invocations or conversations share
step sessions. Use resume to continue a particular invocation. Standalone CLI/API
flow execution retains its original prefix behavior.

Flow starts (`plan`, `create`, `run`) are forbidden from a flow step or subagent,
including the first standalone step whose session is also its root. Use task
fanout inside a step or start a later top-level invocation from ordinary chat.

### Ownership and recovery

Session-owned runs use backend leases and fencing. State, transcript, inbox and
outbox writes require the current owner; a replacement MySQL worker can recover
without the previous profile filesystem. Origin peer, requester and trusted job
deadline are retained; credentials mapped through MCP flow-argument headers are
not persisted and must be supplied again by trusted admission. Named-flow
recovery cannot replace the original noncredential arguments.

Local SQLite recovery retains local process locking. Remote takeover requires a
compatible external orchestrator and shared MySQL backend. Existing legacy MySQL
runs that still report `running` or `waiting_for_input` have no lease to prove
ownership: adoption refuses them until the original orchestrator reconciles the
old owner. Local SQLite and failed/completed legacy adoption remain supported.

Stop/terminate cancels run-owned work, including its background tasks, while
leaving unrelated historical conversation tasks alone. A hard-deadline-expired
run can be terminalized without granting a new execution lease. Cancellation
cannot undo an external effect that already happened. Deleting the conversation
removes its durable flow metadata and session tree atomically; deleting an
individual durable flow-step session is refused.
