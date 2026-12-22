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
	t.Setenv("OPENCODE_BRIDGE_LOCALE", "")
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
	require.Equal(t, "Could not deliver your message. Please try again.", sends[0].Text)
}

func TestInputFailureLocale(t *testing.T) {
	for _, tc := range []struct{ locale, want string }{
		{"ru", "Не удалось доставить сообщение. Попробуйте ещё раз."},
		{"unknown", "Could not deliver your message. Please try again."},
	} {
		t.Run(tc.locale, func(t *testing.T) {
			t.Setenv("OPENCODE_BRIDGE_LOCALE", tc.locale)
			r, ad := newAckRouter(t)
			in := bridge.Inbound{Peer: bridge.PeerRef{Channel: "slack", Identity: "default", PeerID: "C1"}, Text: "PRIVATE"}
			r.svc.rejectAcceptedInput(context.Background(), "opaque-session", in)
			sends := ad.Sends()
			require.Len(t, sends, 1)
			require.Equal(t, tc.want, sends[0].Text)
		})
	}
}
