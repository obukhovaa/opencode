## Decisions

Keep execution and discovery mutually exclusive. Only a sole step has an unambiguous default return. Preserve exact pointers and all existing limits. Accept caller-specified alternatives in order on the authorized post-hook JSON. Explicit optionality omits missing keys, counts each omission and marks the result incomplete. Missing data can never become a valid null binding. Shape inspections and value reads use separate per-tool repetition streaks, with the original value-read block still checked at probe admission.

## Rollout

Ship ordinary explicit-return examples first. Verify both array forms, absent fields, nulls and required-field failures through real tool dispatch before releasing the runtime.
