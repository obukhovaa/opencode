## Why

Production traces show that projection substantially reduces single-read response size, independent reads dominate multi-step plans, and incorrect response paths account for most composition failures. The pilot also requires operators to list every endpoint.

## What Changes

- Add annotation-based discovery of already-granted MCP reads, with an exact-list mode for controlled rollouts.
- Expose bounded tool descriptions and response shapes through the existing composition tool.
- Allow plans to run independent reads concurrently within a fixed limit.
- Discard oversized hidden responses without spilling them, and nest child observations under the composition observation.

## Capabilities

### New Capabilities

### Modified Capabilities

- `mcp-read-composition` gains dynamic read eligibility, shape discovery, and bounded parallel reads.

## Impact

OpenCode configuration and schema, MCP registration and dispatch, telemetry, documentation, and regression fixtures. The existing workspace allowlist continues to work. A Piano Developer workspace rollout is a separate release-time change.
