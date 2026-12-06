## Context

Composition shares ordinary MCP dispatch. It keeps child text outside model history and projects the post-hook JSON. Diverse MCP catalogs can declare schema and read-only annotations, but many text-returning tools do not publish their response schema.

## Goals / Non-Goals

Discover authorized reads and inspect their shape while preserving the explicit wrapper grant, child permissions, and bounded execution. The runtime keeps the declarative read plan and the post-hook JSON contract. Draft-note response filtering belongs with the GitLab workspace rollout.

## Decisions

- `mode: auto` opts into read-only annotations from the workspace's configured MCP servers. An explicit `readTools` entry covers a reviewed tool with no annotation. The default `allowlist` mode preserves existing configurations and schema enums. In both modes false vetoes composition. The runtime rechecks eligibility at dispatch, including effective-name uniqueness and step denials.
- A `describe` request uses the existing resolved tool snapshot. Return compact declared input and output metadata with stable ordering and bounded size. For an endpoint with no schema, a plan can explicitly select a shape below a JSON pointer. It receives limited keys and types from post-hook text, with no scalar values. Keys can contain data, so callers should use shape inspection on known record objects.
- `parallel: true` groups consecutive unbound reads with a fixed maximum of three. A step with bindings is a barrier. Duplicate requests form separate groups so repetition accounting remains effective. Collect actual dispatch outcomes and process results in plan order. A failure prevents subsequent groups. Scoped permission observers pause enclosing timers only when all outstanding group members are waiting for approval.
- At the ordinary MCP size cap, hidden children return a byte-only limit marker before writing scratch files. The ordinary direct-call overflow behavior stays available. Link Langfuse child spans to the actual wrapper span while keeping their summaries free of arguments and response values.

## Risks / Trade-offs

- Incorrect server annotations can misclassify operations. Auto mode is an explicit trust choice for configured servers and relies on regular access controls. Operators can use the exact list for endpoints that require review or are poorly annotated.
- An already-admitted sibling can finish within the failed group. The result distinguishes discarded siblings and retains the requested processed prefix.
- Declared schemas describe metadata, and the post-hook text may differ. Observed shapes remain invocation-local and subject to existing projection bounds.

## Migration Plan

Ship the runtime and generated schema together. Existing workspaces continue with exact-list eligibility. Enable automatic eligibility by setting the mode and granting the builtin to the intended agents. Update the Piano Developer workspace during the c2-agent release after verifying the deployed GitLab MCP annotations, schema, and filters. Keep the two existing declared reads and pilot `gitlab_mr_discussions` and `gitlab_get_merge_request_approval_state` for review. Evaluate `gitlab_get_merge_request_notes` and `gitlab_list_draft_notes` for compact verification after publication.
