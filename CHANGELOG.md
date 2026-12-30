# Changelog

## Unreleased

- Text typed on the `external` channel answers a question exactly as typed. A number selects a choice only where the numbered list was shown, and only a repeated button click is dropped as stale (CD-6642).
- Add the `notice` inbound source on `POST /router/inbound`: automatic context that never answers a question, is held while a question is open and then delivered as ordinary input (CD-6560).
- A flow step entered again through a `cycle: true` rule while its earlier pass still runs now replaces that pass instead of failing with a busy session.
- Add bounded chat attachment delivery, question follow-ups, durable flow recovery and opt-in Langfuse media capture (CD-6470).
- Preserve legacy Gemini MIME encoding for provider request parity. Correcting its pre-existing subtype-versus-IANA mismatch is deferred to a separate change.
- Use messages[].id as the sole file-message identity, preserving per-item attachments, retry correlation and one-item pending-question behavior.
- Fix file delivery callback ownership, question-drop retry cleanup, original-ID acknowledgements and legacy blank Gemini text parity.
- Preserve legacy text-only question error responses and queued single-item batch behavior.
