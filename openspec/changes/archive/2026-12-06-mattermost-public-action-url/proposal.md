## Why

Mattermost may reach button callbacks through a public URL while the runner registers through a private URL.

## What Changes

Allow the public action base to be configured independently, with the existing registrar URL as a fallback.

## Capabilities

### Modified Capabilities

- `chat-bridge-adapters` covers the callback base and text fallback for Mattermost single-select questions.

## Impact

Bridge adapter construction, deployment environment and operator documentation.
