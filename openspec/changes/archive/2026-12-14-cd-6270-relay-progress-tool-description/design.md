## Design

Keep the name and description in the same in-flight call record so overlapping calls cannot mix labels. Extract only the exact JSON key `description`. Collapse whitespace and cap the label at 120 runes plus a truncation mark. A missing, non-string or blank value produces no additional wire field.

Only the external progress frame changes. A downstream consumer decides which tools have user-facing labels. A terminal frame never retains a previous call's label.
