package slack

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
			a, mock, _ := newAdapter(t, Identity{ID: "default", BotToken: "xoxb-test", AppToken: "xapp-test"})
			peer := bridge.PeerRef{Channel: "slack", Identity: "default", PeerID: "D123"}
			tc.out.Peer = peer
			for _, out := range []bridge.Outbound{tc.out, {Peer: peer, Text: tc.shown}} {
				if r := a.Send(context.Background(), out); !r.Delivered {
					t.Fatalf("send: %v", r.Err)
				}
			}

			posts := mock.Posts()
			if len(posts) != 2 {
				t.Fatalf("posts = %d, want 2", len(posts))
			}
			if posts[0].Text != posts[1].Text {
				t.Errorf("text = %.80q, want %.80q", posts[0].Text, posts[1].Text)
			}
			got, want := decodeMarkdownBlocks(t, posts[0].Blocks), decodeMarkdownBlocks(t, posts[1].Blocks)
			if len(got) == 0 || !reflect.DeepEqual(got, want) {
				t.Errorf("blocks = %.200q, want %.200q", posts[0].Blocks, posts[1].Blocks)
			}
		})
	}
}
