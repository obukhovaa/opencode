package telegram

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/opencode-ai/opencode/internal/bridge"
)

// TestSendToolHeader: a message whose tool header is in its own field looks
// the same as one with the header written at the start of its text,
// including where long text is split or cut.
func TestSendToolHeader(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("0123456789 word\n\n", MarkdownChunkLimit/10)
	cases := []struct {
		name string
		out  bridge.Outbound
		// shown is the whole text the platform must get.
		shown string
	}{
		{"header above text", bridge.Outbound{ToolHeader: "⌛ bash, question", Text: "Checking."}, "⌛ bash, question\nChecking."},
		{"mention first", bridge.Outbound{ToolHeader: "⌛ bash", Text: "Checking.", Mention: "@alice"}, "@alice ⌛ bash\nChecking."},
		{"no header", bridge.Outbound{Text: "All done."}, "All done."},
		{"header counts towards the length limits", bridge.Outbound{ToolHeader: "⌛ bash", Text: long}, "⌛ bash\n" + long},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			send := func(out bridge.Outbound) []string {
				a, mock, _ := newAdapter(t, Identity{ID: "default", Token: "tg-token"})
				out.Peer = bridge.PeerRef{Channel: "telegram", Identity: "default", PeerID: "12345"}
				if r := a.Send(context.Background(), out); !r.Delivered {
					t.Fatalf("send: %v", r.Err)
				}
				mock.mu.Lock()
				defer mock.mu.Unlock()
				var texts []string
				for _, c := range mock.sendMsg {
					texts = append(texts, c.Text)
				}
				return texts
			}

			got, want := send(tc.out), send(bridge.Outbound{Text: tc.shown})
			if len(got) == 0 || !reflect.DeepEqual(got, want) {
				t.Errorf("messages = %.200q, want %.200q", got, want)
			}
		})
	}
}
