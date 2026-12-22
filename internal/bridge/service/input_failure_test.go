package service

import (
	"bytes"
	"context"
	"log/slog"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/opencode-ai/opencode/internal/bridge"
)

func TestAttachmentFailureDiagnosticsExcludeInput(t *testing.T) {
	var buf bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(old) })
	r, ad := newAckRouter(t)
	in := bridge.Inbound{Peer: bridge.PeerRef{Channel: "slack", Identity: "default", PeerID: "C1"}, Text: "SENTINEL_PRIVATE_TEXT", Attachments: []bridge.Attachment{{FileName: "SENTINEL_NAME.pdf", FilePath: "/SENTINEL_PATH", MimeType: "SENTINEL_MIME", Content: []byte("SENTINEL_CONTENT")}}}
	removed := false
	in.AttachmentFailed = func() { removed = true }
	r.svc.logInboundAudit(in)
	r.svc.rejectAcceptedInput(context.Background(), "opaque-session", in)
	require.True(t, removed)
	require.NotContains(t, buf.String(), "SENTINEL")
	require.Contains(t, buf.String(), "flow_input_rejected")
	sends := ad.Sends()
	require.Len(t, sends, 1)
	require.Equal(t, inputFailureCopy, sends[0].Text)
}
