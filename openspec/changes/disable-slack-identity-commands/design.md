## Decisions

Check the live channel identity configuration after recognizing a built-in command and before invoking its handler. Use the existing configuration read lock. A refusal is a handled reply, including for aliases and heartbeat commands, so it cannot fall through to an agent run. Unrecognized slash-prefixed messages follow the ordinary conversation path. The default boolean value preserves existing apps.

## Rollout

An operator sets the field only after the runtime that understands it is available. The feature requires no new database state.
