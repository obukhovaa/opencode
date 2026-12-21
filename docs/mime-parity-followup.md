# Gemini MIME parity follow-up

This implementation deliberately preserves the legacy Gemini MIME subtype for the approved provider-request parity contract. For example, image/png is encoded as png. Correcting that pre-existing mismatch is deferred to a separate change; it is not an attachment type restriction.

The pinned dependency is google.golang.org/genai v1.52.1. Its [Blob definition](https://github.com/googleapis/go-genai/blob/v1.52.1/types.go#L1234) requires an IANA MIME type. Static tracing through [blobToMldev](https://github.com/googleapis/go-genai/blob/v1.52.1/models.go#L62) and [request serialization](https://github.com/googleapis/go-genai/blob/v1.52.1/api_client.go#L269) shows that the supplied MIME value is copied to the wire without subtype expansion. This is source evidence, not a live request capture or a claim of observed server rejection.

The retained conversion is in [gemini.go](../internal/llm/provider/gemini.go). [Provider parity tests](../internal/llm/provider/attachment_order_test.go) compare complete rendered image/PDF/CSV payloads against [frozen pre-implementation fixtures](../internal/llm/provider/testdata/legacy-attachments). Gemini has no MIME exception in those comparisons, and telemetry-only filename metadata cannot change the request.
