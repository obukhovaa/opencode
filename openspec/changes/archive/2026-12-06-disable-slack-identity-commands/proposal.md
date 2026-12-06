## Why

A Slack app serving a scoped conversation may need to answer messages while leaving session and runtime controls to operators. Other Slack apps on the same runtime can retain their existing command behavior.

## What Changes

Add an opt-in boolean on a Slack identity that refuses built-in bridge commands on that identity. Preserve ordinary conversation dispatch and defaults on every other identity.

## Capabilities

### Modified Capabilities

- `chat-bridge` gains per-identity Slack command suppression.

## Impact

Slack bridge command dispatch, configuration schema, documentation and tests.

The same per-identity option applies to Telegram bots and Mattermost instances.
