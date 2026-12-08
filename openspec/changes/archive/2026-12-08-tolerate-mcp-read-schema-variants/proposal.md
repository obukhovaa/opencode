## Why

Common single-step execution requests omit the return list. Schema differences between endpoints and optional metadata can also interrupt otherwise useful reads.

## What Changes

Allow the single-step shorthand, bounded explicit selector alternatives, optional display fields, actionable validation hints, and a bounded shape-probe recovery path.

## Capabilities

### Modified Capabilities

- `mcp-read-composition` gains compatible execution and selection forms.

## Impact

The compose schema, parser, projection, repetition accounting and documentation. No configuration migration.
