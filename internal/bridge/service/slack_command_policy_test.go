package service

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/opencode-ai/opencode/internal/bridge"
)

func TestSlackIdentityCanDisableBuiltInCommands(t *testing.T) {
	svc, _ := newCancelTestService(t, &cancelStubAgent{})
	if err := json.Unmarshal([]byte(`{"enabled":true,"apps":[{"id":"support","enabled":true,"disableCommands":true},{"id":"developer","enabled":true}]}`), &svc.cfg.Channels.Slack); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	in := bridge.Inbound{Peer: bridge.PeerRef{Channel: "slack", Identity: "support", PeerID: "C1|1.1"}}
	for cmd := range svc.ChatCommands() {
		if !svc.commandAvailableForChannel(cmd, "slack") {
			continue
		}
		in.Command = cmd
		got := svc.handleChatCommand(ctx, in)
		if got == nil || got.Text != "Chat commands are disabled for this Slack app." {
			t.Fatalf("command %s: got %+v", cmd, got)
		}
	}
	in.Command = "unknown"
	if got := svc.handleChatCommand(ctx, in); got != nil {
		t.Errorf("unknown slash text should go to the agent: %+v", got)
	}
	in.Peer.Identity, in.Command = "developer", "help"
	if got := svc.handleChatCommand(ctx, in); got == nil || strings.Contains(got.Text, "disabled for this Slack app") {
		t.Errorf("developer app lost its command handler: %+v", got)
	}
}
