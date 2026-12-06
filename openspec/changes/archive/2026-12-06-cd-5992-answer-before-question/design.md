## Decisions

Inspect assistant text and tool results since the latest non-synthetic user message. A non-error tool result records the held question and lets the model provide its answer before it asks again. Unattended sessions keep their existing automatic answer path.

Preserve the distinction between an omitted setting and an explicit false through markdown and JSON overlays. Resolve the default when constructing the agent.
