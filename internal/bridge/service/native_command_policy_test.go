package service

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/opencode-ai/opencode/internal/bridge"
)

func TestNativeIdentityCanDisableBuiltInCommands(t *testing.T) {
	for _, tc := range []struct{ channel, collection string }{{"slack", "apps"}, {"telegram", "bots"}, {"mattermost", "instances"}} {
		t.Run(tc.channel, func(t *testing.T) {
			svc, _ := newCancelTestService(t, &cancelStubAgent{})
			if err := json.Unmarshal([]byte(`{"`+tc.channel+`":{"enabled":true,"`+tc.collection+`":[{"id":"support","enabled":true,"disableCommands":true},{"id":"developer","enabled":true}]}}`), &svc.cfg.Channels); err != nil {
				t.Fatal(err)
			}
			ctx := context.Background()
			in := bridge.Inbound{Peer: bridge.PeerRef{Channel: tc.channel, Identity: "support", PeerID: "C1|1.1"}}
			for cmd := range svc.ChatCommands() {
				if !svc.commandAvailableForChannel(cmd, tc.channel) {
					continue
				}
				in.Command = cmd
				got := svc.handleChatCommand(ctx, in)
				if got == nil || got.Text != "Chat commands are disabled for this identity." {
					t.Fatalf("command %s: got %+v", cmd, got)
				}
			}
			in.Command = "unknown"
			if got := svc.handleChatCommand(ctx, in); got != nil {
				t.Errorf("unknown slash text should go to the agent: %+v", got)
			}
			in.Peer.Identity, in.Command = "developer", "help"
			if got := svc.handleChatCommand(ctx, in); got == nil || strings.Contains(got.Text, "disabled for this identity") {
				t.Errorf("developer app lost its command handler: %+v", got)
			}
		})
	}
}
