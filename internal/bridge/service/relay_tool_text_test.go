package service

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/opencode-ai/opencode/internal/app"
	"github.com/opencode-ai/opencode/internal/bridge"
	"github.com/opencode-ai/opencode/internal/config"
	agentpkg "github.com/opencode-ai/opencode/internal/llm/agent"
	"github.com/opencode-ai/opencode/internal/message"
	"github.com/opencode-ai/opencode/internal/pubsub"
)

// newRelayTestSvc is newProgressTestSvc with a relay peer that takes
// structured progress, as the external adapter does.
func newRelayTestSvc(t *testing.T, cfg *bridge.Config) (*Service, *editorStubAdapter, *relayerStubAdapter) {
	t.Helper()
	svc, ed, _ := newProgressTestSvc(t, cfg)
	relay := &relayerStubAdapter{stubAdapter: *newStubAdapter("external", "relay")}
	svc.adapters[adapterKey("external", "relay")] = relay
	return svc, ed, relay
}

// TestHandleInbound_RelayGetsFailureAsProgress drives a whole run without a
// progress card. Slack keeps its cards. The relay peer never gets tool
// activity as text: a failed call reaches it as progress, closed by one
// terminal state, and a run with no failure sends it no progress at all.
func TestHandleInbound_RelayGetsFailureAsProgress(t *testing.T) {
	const rawError = "cat /srv/data/list.txt: permission denied"
	tests := []struct {
		name      string
		cfg       *bridge.Config
		fails     bool
		wantCards []string // prefixes, in any order: cards are posted concurrently
	}{
		{"full, failure", &bridge.Config{ToolUpdatesEnabled: true, ToolUpdateVerbosity: "full"}, true, []string{"🔧 read", "✓ read", "🔧 bash", "✗ bash"}},
		{"full, no failure", &bridge.Config{ToolUpdatesEnabled: true, ToolUpdateVerbosity: "full"}, false, []string{"🔧 read", "✓ read", "🔧 bash", "✓ bash"}},
		{"tool updates off, failure", &bridge.Config{}, true, []string{"✗ bash"}},
		{"tool updates off, no failure", &bridge.Config{}, false, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			svc, ed, relay := newRelayTestSvc(t, tt.cfg)
			msgs := newLiveMessageSvc()
			ag := &scriptedAgent{script: func(int) (<-chan agentpkg.AgentEvent, error) {
				for _, part := range []message.ContentPart{
					message.ToolCall{ID: "toolu_01aaaaaa", Name: "read", Input: `{"path":"notes.txt"}`, Finished: true},
					message.ToolResult{ToolCallID: "toolu_01aaaaaa", Name: "read", Content: "ok"},
					message.ToolCall{ID: "toolu_02bbbbbb", Name: "bash", Input: `{"command":"cat /srv/data/list.txt"}`, Finished: true},
					message.ToolResult{ToolCallID: "toolu_02bbbbbb", Name: "bash", Content: rawError, IsError: tt.fails},
				} {
					msgs.broker.Publish(pubsub.UpdatedEvent, message.PartEvent{SessionID: "S1", Part: part, Time: time.Now().UnixMilli()})
				}
				ch := make(chan agentpkg.AgentEvent, 1)
				ch <- finalReply("M2", "Done.")
				close(ch)
				return ch, nil
			}}
			svc.app = &app.App{
				Messages:         msgs,
				PrimaryAgents:    map[config.AgentName]agentpkg.Service{config.AgentCoder: ag},
				PrimaryAgentKeys: []config.AgentName{config.AgentCoder},
			}
			d := newBareDispatch(svc, "S1")
			ctx, cancel := context.WithCancel(context.Background())
			var wg sync.WaitGroup
			wg.Add(1)
			go func() { defer wg.Done(); d.runParts(ctx) }()
			defer func() { cancel(); wg.Wait() }()

			d.handleInbound(context.Background(), testInbound("read the list"))

			waitFor(t, "the reply and the cards on Slack", func() bool { return len(ed.Sends()) == 1+len(tt.wantCards) })
			for _, prefix := range append([]string{"Done."}, tt.wantCards...) {
				if countTextPosts(ed.Sends(), prefix) != 1 {
					t.Errorf("slack sends = %q; want one starting %q", sendTexts(ed.Sends()), prefix)
				}
			}
			if posts := ed.Posts(); len(posts) != 0 {
				t.Errorf("slack progress cards = %q; want none", posts)
			}

			if got := sendTexts(relay.Sends()); len(got) != 1 || got[0] != "Done." {
				t.Errorf("relay text sends = %q; want the reply alone", got)
			}
			states, _ := relay.States()
			if !tt.fails {
				if len(states) != 0 {
					t.Errorf("relay states = %+v; want none in a run with no failure", states)
				}
				return
			}
			if len(states) == 0 {
				t.Fatal("the failure never reached the relay")
			}
			for i, s := range states {
				if s.Failed != 1 || s.LastFailedTool != "bash" {
					t.Errorf("state %d = %+v; want it to name the failed bash call", i, s)
				}
				if terminal := s.Status != bridge.RunProgressRunning; terminal != (i == len(states)-1) {
					t.Errorf("state %d status = %q; want exactly one terminal state, the last", i, s.Status)
				}
			}
			if last := states[len(states)-1]; last.Status != bridge.RunProgressOK || last.ToolsDone != 2 || last.Running != 0 {
				t.Errorf("terminal state = %+v; want ok with two calls done", last)
			}
		})
	}
}

// TestHandlePartEvent_LateFailureNotRelayed: a failure handled after the
// run's terminal state still gets its card on Slack, but no text and no
// progress state on the relay, where a state would reopen the turn.
func TestHandlePartEvent_LateFailureNotRelayed(t *testing.T) {
	svc, ed, relay := newRelayTestSvc(t, &bridge.Config{ToolUpdatesEnabled: true})
	d := newBareDispatch(svc, "S1")

	d.handlePartEvent(partEvent("S1", message.ToolResult{ToolCallID: "toolu_01aaaaaa", Name: "bash", Content: "exit 1", IsError: true}), nil)
	waitFor(t, "the ✗ card on Slack", func() bool { return len(ed.Sends()) == 1 })

	if got := ed.Sends()[0].Text; !strings.HasPrefix(got, "✗ bash") {
		t.Errorf("slack send = %q; want the ✗ bash card", got)
	}
	// The fan-out returns once every peer is served; run it again in line so
	// the relay's share is known to be over.
	hint, text := toolResultRender("bash", "#aaaaaa", true, "exit 1", 0, false)
	if _, err := svc.SendBySessionID(context.Background(), "S1", bridge.Outbound{Text: text, Render: hint}); err != nil {
		t.Fatalf("SendBySessionID: %v", err)
	}
	if got := relay.Sends(); len(got) != 0 {
		t.Errorf("relay text sends = %q; want none", sendTexts(got))
	}
	if states, _ := relay.States(); len(states) != 0 {
		t.Errorf("relay states = %+v; want none", states)
	}
}

// TestSendBySessionID_OnlyEnvelope: text that is empty once the echoed
// envelope is stripped is not sent, unless it carries attachments.
func TestSendBySessionID_OnlyEnvelope(t *testing.T) {
	file := []bridge.Attachment{{FileName: "report.txt", Content: []byte("x")}}
	tests := []struct {
		name      string
		out       bridge.Outbound
		wantSends int
	}{
		{"slack envelope", bridge.Outbound{Text: "[alice via slack]: "}, 0},
		{"external envelope", bridge.Outbound{Text: "[conversation-1 via external]: "}, 0},
		{"envelope under a tool header", bridge.Outbound{ToolHeader: "⌛ bash", Text: "[alice via slack]: "}, 0},
		{"envelope with a file", bridge.Outbound{Text: "[alice via slack]: ", Attachments: file}, 1},
		{"envelope with text", bridge.Outbound{Text: "[alice via slack]: hi"}, 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			svc, ed, relay := newRelayTestSvc(t, &bridge.Config{})
			if _, err := svc.SendBySessionID(context.Background(), "S1", tt.out); err != nil {
				t.Fatalf("SendBySessionID: %v", err)
			}
			if n := len(ed.Sends()); n != tt.wantSends {
				t.Errorf("slack sends = %d; want %d", n, tt.wantSends)
			}
			if n := len(relay.Sends()); n != tt.wantSends {
				t.Errorf("relay sends = %d; want %d", n, tt.wantSends)
			}
		})
	}
}

// startErrorAgent fails every Run before it starts.
type startErrorAgent struct {
	agentpkg.Service
	err error
}

func (a *startErrorAgent) Run(context.Context, string, string, int, ...message.Attachment) (<-chan agentpkg.AgentEvent, error) {
	return nil, a.err
}

// TestRelayGetsNoRunErrorText: a run that fails, cannot start, or is a failed
// heartbeat still gets its line on the relay, but with none of the error in
// the text or in a progress state. Slack's text keeps the error.
func TestRelayGetsNoRunErrorText(t *testing.T) {
	const (
		fixed  = "⚠️ The run failed. Resend your message to retry."
		reason = "open /srv/data/key.pem: denied for sk-[redacted]"
	)
	runErr := errors.New("open /srv/data/key.pem: denied for sk-test123456")
	slack := bridge.PeerRef{Channel: "slack", Identity: "default", PeerID: "D1"}
	external := bridge.PeerRef{Channel: "external", Identity: "relay", PeerID: "job-1"}
	failed := agentpkg.AgentEvent{Type: agentpkg.AgentEventTypeError, Error: runErr}
	hb := &bridge.HeartbeatTurn{At: time.Date(2026, 12, 24, 14, 0, 0, 0, time.UTC)}

	inbound := func(ag agentpkg.Service) func(*sessionDispatch, bridge.PeerRef) {
		return func(d *sessionDispatch, peer bridge.PeerRef) {
			if ta, ok := ag.(*terminalAgent); ok {
				ta.d = d
			}
			d.svc.app.PrimaryAgents = map[config.AgentName]agentpkg.Service{config.AgentCoder: ag}
			d.svc.app.PrimaryAgentKeys = []config.AgentName{config.AgentCoder}
			in := testInbound("do the thing")
			in.Peer = peer
			d.handleInbound(context.Background(), in)
		}
	}
	tests := []struct {
		name      string
		cfg       *bridge.Config
		do        func(*sessionDispatch, bridge.PeerRef)
		fansOut   bool // every bound peer gets the line, not only the sender
		wantSlack string
		wantRelay string
	}{
		{"failed run", &bridge.Config{}, inbound(&terminalAgent{ev: failed}), true,
			"⚠️ The run failed: " + reason + " — resend your message to retry.", fixed},
		{"failed run with a card", &bridge.Config{ToolUpdatesEnabled: true}, inbound(&terminalAgent{ev: failed}), true,
			"⚠️ The run failed: " + reason + " — resend your message to retry.", fixed},
		{"run that cannot start", &bridge.Config{}, inbound(&startErrorAgent{err: runErr}), false,
			"bridge: agent run failed (" + runErr.Error() + "). If this keeps happening, use /reset in chat to clear the session " +
				"or POST /session/S1/abort to release the busy lock.", fixed},
		{"failed heartbeat", &bridge.Config{}, func(d *sessionDispatch, peer bridge.PeerRef) {
			d.handleHeartbeatTerminal(context.Background(), peer, hb, failed)
		}, false, "Heartbeat started at 14:00Z and failed: " + reason, "Heartbeat started at 14:00Z and failed."},
	}
	for _, tt := range tests {
		for _, sender := range []bridge.PeerRef{slack, external} {
			t.Run(tt.name+" from "+sender.Channel, func(t *testing.T) {
				svc, ed, relay := newRelayTestSvc(t, tt.cfg)
				tt.do(newBareDispatch(svc, "S1"), sender)

				var wantSlack, wantRelay []string
				if tt.fansOut || sender == slack {
					wantSlack = []string{tt.wantSlack}
				}
				if tt.fansOut || sender == external {
					wantRelay = []string{tt.wantRelay}
				}
				if got := sendTexts(ed.Sends()); !slices.Equal(got, wantSlack) {
					t.Errorf("slack sends = %q; want %q", got, wantSlack)
				}
				if got := sendTexts(relay.Sends()); !slices.Equal(got, wantRelay) {
					t.Errorf("relay sends = %q; want %q", got, wantRelay)
				}
				states, _ := relay.States()
				if tt.cfg.ToolUpdatesEnabled && len(states) == 0 {
					t.Error("relay got no progress state for a run with a card")
				}
				for _, s := range states {
					if s.LastFailureReason != "" || s.LastFailedTool != "" || s.CurrentToolDescription != "" {
						t.Errorf("relay state = %+v; want nothing of the run's error", s)
					}
				}
			})
		}
	}
}
