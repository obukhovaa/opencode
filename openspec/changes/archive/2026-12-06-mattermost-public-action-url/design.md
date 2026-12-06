## Decisions

Resolve the trimmed public base in the adapter factory. Keep registration on its configured internal endpoint and use the existing shared secret for action tokens.

## Migration

Set the optional public base when internal registration and inbound callbacks require separate routes.
