package mattermost

import (
	"strings"
	"testing"

	"github.com/opencode-ai/opencode/internal/bridge"
)

// TestSendToolHeader: a message whose tool header is in its own field looks
// the same as one with the header written at the start of its text,
// including where long text is split or cut.
func TestSendToolHeader(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("0123456789 word\n\n", MaxTextLength/10)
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
			mock := newMockServer(t, User{ID: "bot123", Username: "testbot"})
			a, _, _ := startAdapter(t, Identity{ID: "default", AccessToken: "tok"}, mock, 4)
			tc.out.Peer = bridge.PeerRef{Channel: "mattermost", Identity: "default", PeerID: "dm_ch1"}
			if r := a.Send(ctxBg(t), tc.out); !r.Delivered {
				t.Fatalf("send: %v", r.Err)
			}

			mock.mu.Lock()
			defer mock.mu.Unlock()
			if len(mock.createPostCalls) != 1 {
				t.Fatalf("createPostCalls = %d, want 1", len(mock.createPostCalls))
			}
			want := truncateRunes(tc.shown, MaxTextLength)
			if got := mock.createPostCalls[0].Message; got != want {
				t.Errorf("message = %.80q (%d bytes), want %.80q (%d bytes)", got, len(got), want, len(want))
			}
		})
	}
}
