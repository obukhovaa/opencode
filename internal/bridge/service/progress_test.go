package service

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/opencode-ai/opencode/internal/app"
	"github.com/opencode-ai/opencode/internal/bridge"
	"github.com/opencode-ai/opencode/internal/bridge/store"
	"github.com/opencode-ai/opencode/internal/config"
	agentpkg "github.com/opencode-ai/opencode/internal/llm/agent"
	"github.com/opencode-ai/opencode/internal/message"
	"github.com/opencode-ai/opencode/internal/pubsub"
)

// fixedClock returns a runProgress whose clock is pinned so header text
// is deterministic.
func fixedClock(elapsed time.Duration) *runProgress {
	p := newRunProgress()
	start := time.Date(2026, 9, 10, 12, 0, 0, 0, time.UTC)
	p.startedAt = start
	p.now = func() time.Time { return start.Add(elapsed) }
	return p
}

// TestRunProgress_HeaderStates pins the card text at each stage of a run:
// the reporter asked for "Thinking..." first and the real tool-call
// count after that, with a terminal line when the run ends.
func TestRunProgress_HeaderStates(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		setup func(p *runProgress)
		want  string
	}{
		{
			name:  "fresh run is thinking",
			setup: func(p *runProgress) {},
			want:  "⏳ Thinking...",
		},
		{
			name: "first call in flight",
			setup: func(p *runProgress) {
				p.toolStarted("toolu_1", "bash", "")
			},
			want: "⏳ 0 tool calls done · running bash · 1m12s",
		},
		{
			name: "one call done",
			setup: func(p *runProgress) {
				p.toolStarted("toolu_1", "bash", "")
				p.toolDone("toolu_1", "bash", "#toolu_1", false, "")
			},
			want: "⏳ 1 tool call done · 1m12s",
		},
		{
			name: "several done, two in flight",
			setup: func(p *runProgress) {
				for i := 0; i < 5; i++ {
					id := "toolu_" + string(rune('a'+i))
					p.toolStarted(id, "read", "")
					p.toolDone(id, "read", "#"+id, false, "")
				}
				p.toolStarted("toolu_x", "bash", "")
				p.toolStarted("toolu_y", "grep", "")
			},
			want: "⏳ 5 tool calls done · 2 running · 1m12s",
		},
		{
			name: "failure adds a count",
			setup: func(p *runProgress) {
				p.toolDone("toolu_1", "read", "#a1b2c3", false, "")
				p.toolDone("toolu_2", "bash", "#d4e5f6", true, "permission denied exit 1")
			},
			want: "⏳ 2 tool calls done · 1 failed · 1m12s",
		},
		{
			name: "finished ok",
			setup: func(p *runProgress) {
				for i := 0; i < 8; i++ {
					p.toolDone("id", "read", "#id", false, "")
				}
				p.finish(progressStatusOK)
			},
			want: "✓ Done · 8 tool calls · 1m12s",
		},
		{
			name: "finished with agent error",
			setup: func(p *runProgress) {
				p.toolDone("id", "read", "#id", false, "")
				p.toolDone("id2", "bash", "#id2", true, "boom")
				p.finish(progressStatusError)
			},
			want: "✗ Run failed · 2 tool calls · 1 failed · 1m12s",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := fixedClock(72 * time.Second)
			tt.setup(p)
			f := p.snapshot()
			header := strings.SplitN(f.text, "\n", 2)[0]
			if header != tt.want {
				t.Errorf("header = %q; want %q", header, tt.want)
			}
		})
	}
}

// TestRunProgress_FailureLineAndFallback: a failure appears as the card's
// second line, and exactly one flush carries it as plain text for peers
// that cannot edit messages.
func TestRunProgress_FailureLineAndFallback(t *testing.T) {
	t.Parallel()
	p := fixedClock(3 * time.Second)
	p.toolDone("toolu_1", "bash", "#a1b2c3", true, "permission denied exit 1")

	f := p.snapshot()
	wantLine := "✗ bash#a1b2c3 · permission denied exit 1"
	if !strings.HasSuffix(f.text, "\n"+wantLine) {
		t.Errorf("card text = %q; want second line %q", f.text, wantLine)
	}
	if len(f.failureTexts) != 1 || f.failureTexts[0] != wantLine {
		t.Errorf("failureTexts = %q; want exactly [%q] (first flush after a failure carries it)", f.failureTexts, wantLine)
	}

	// The next flush still shows the failure on the card but does not
	// re-send it as text.
	p.toolDone("toolu_2", "read", "#z", false, "")
	f2 := p.snapshot()
	if !strings.Contains(f2.text, wantLine) {
		t.Errorf("second flush lost the failure line: %q", f2.text)
	}
	if len(f2.failureTexts) != 0 {
		t.Errorf("failureTexts on second flush = %q; want empty", f2.failureTexts)
	}
}

// TestRunProgress_AllFailuresInOneIntervalSurface: two calls failing between
// two flushes collapse into ONE card edit (the card names only the most
// recent reason, by spec) but BOTH lines must be handed to the flush, so a
// text-only peer — one that can neither edit a message nor relay the
// structured state — still sees every failure. Regression: a single
// lastFailure slot dropped the first one silently.
func TestRunProgress_AllFailuresInOneIntervalSurface(t *testing.T) {
	t.Parallel()
	p := fixedClock(5 * time.Second)
	p.toolDone("toolu_1", "curl", "#aaa", true, "connection refused")
	p.toolDone("toolu_2", "bash", "#bbb", true, "exit status 2")

	f := p.snapshot()
	want := []string{
		"✗ curl#aaa · connection refused",
		"✗ bash#bbb · exit status 2",
	}
	if len(f.failureTexts) != len(want) {
		t.Fatalf("failureTexts = %q; want both failures %q", f.failureTexts, want)
	}
	for i, w := range want {
		if f.failureTexts[i] != w {
			t.Errorf("failureTexts[%d] = %q; want %q (oldest first)", i, f.failureTexts[i], w)
		}
	}
	// The card itself still names only the most recent failure.
	if !strings.HasSuffix(f.text, "\n"+want[1]) {
		t.Errorf("card text = %q; want it to end with the most recent failure %q", f.text, want[1])
	}
	if strings.Contains(f.text, want[0]) {
		t.Errorf("card text = %q; should not carry the superseded failure %q", f.text, want[0])
	}
	// Drained: a later flush re-sends nothing.
	if f2 := p.snapshot(); len(f2.failureTexts) != 0 {
		t.Errorf("failureTexts on second flush = %q; want empty", f2.failureTexts)
	}
}

// TestRunProgress_IgnoresUpdatesAfterFinish: once the terminal snapshot is
// taken, trailing part events cannot flip the card back to pending.
func TestRunProgress_IgnoresUpdatesAfterFinish(t *testing.T) {
	t.Parallel()
	p := fixedClock(time.Second)
	p.toolDone("a", "read", "#a", false, "")
	p.finish(progressStatusOK)
	final := p.snapshot()
	if !final.final {
		t.Fatal("snapshot after finish should be final")
	}
	p.toolDone("b", "read", "#b", false, "")
	p.toolStarted("c", "bash", "")
	again := p.snapshot()
	if again.text != final.text {
		t.Errorf("post-finish update changed the card: %q → %q", final.text, again.text)
	}
}

// TestRunProgress_WorkerOrdersAndCoalesces: the flush worker delivers
// counts in non-decreasing order, collapses a burst into fewer edits than
// events, and ends on the terminal state.
func TestRunProgress_WorkerOrdersAndCoalesces(t *testing.T) {
	t.Parallel()
	p := newRunProgress()
	p.interval = 20 * time.Millisecond

	var mu sync.Mutex
	var flushes []progressFlush
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go p.run(ctx, func(f progressFlush) {
		mu.Lock()
		flushes = append(flushes, f)
		mu.Unlock()
	})

	// Wait for the "Thinking..." flush to actually land before the burst.
	// A bare sleep would race: if the worker is not scheduled in time the
	// 30 completions and finish() all land first, the single snapshot is
	// terminal, and the first-flush assertion below fails on a loaded box.
	p.signal() // "Thinking..."
	waitFor(t, "the Thinking... flush", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(flushes) > 0
	})
	const n = 30
	for i := 0; i < n; i++ {
		p.toolDone("id", "read", "#id", false, "")
	}
	p.finish(progressStatusOK)
	select {
	case <-p.done:
	case <-time.After(2 * time.Second):
		t.Fatal("worker did not finish")
	}

	mu.Lock()
	defer mu.Unlock()
	if len(flushes) == 0 {
		t.Fatal("no flushes")
	}
	if len(flushes) >= n {
		t.Errorf("flushes = %d; want fewer than the %d events (coalescing)", len(flushes), n)
	}
	if got := flushes[0].text; got != "⏳ Thinking..." {
		t.Errorf("first flush = %q; want Thinking...", got)
	}
	last := flushes[len(flushes)-1]
	if !last.final || !strings.HasPrefix(last.text, "✓ Done · 30 tool calls · ") {
		t.Errorf("last flush = %+v; want final ✓ Done · 30 tool calls", last)
	}
	prev := -1
	for _, f := range flushes {
		c := countIn(t, f.text)
		if c < prev {
			t.Errorf("count went backwards: %d after %d (%q)", c, prev, f.text)
		}
		prev = c
	}
}

// countIn extracts the tool-call count from a card header.
func countIn(t *testing.T, text string) int {
	t.Helper()
	header := strings.SplitN(text, "\n", 2)[0]
	fields := strings.Fields(header)
	for i, f := range fields {
		if f == "tool" && i > 0 {
			n := 0
			for _, r := range fields[i-1] {
				if r < '0' || r > '9' {
					return 0
				}
				n = n*10 + int(r-'0')
			}
			return n
		}
	}
	return 0
}

func TestFormatElapsed(t *testing.T) {
	t.Parallel()
	tests := []struct {
		d    time.Duration
		want string
	}{
		{0, "0s"},
		{12 * time.Second, "12s"},
		{72 * time.Second, "1m12s"},
		{3723 * time.Second, "1h02m"},
	}
	for _, tt := range tests {
		if got := formatElapsed(tt.d); got != tt.want {
			t.Errorf("formatElapsed(%v) = %q; want %q", tt.d, got, tt.want)
		}
	}
}

// TestShouldEmitToolCards is the gate table behind compact vs full: only
// full posts per-call cards; compact posts nothing per call except a
// failure that has no progress card to fold into.
func TestShouldEmitToolCards(t *testing.T) {
	t.Parallel()
	if shouldEmitToolCallCard(bridge.ToolUpdateVerbosityCompact) {
		t.Error("compact must not post per-call pending cards")
	}
	if !shouldEmitToolCallCard(bridge.ToolUpdateVerbosityFull) {
		t.Error("full must post per-call pending cards")
	}
	tests := []struct {
		mode    string
		hasCard bool
		isError bool
		hadCard bool
		want    bool
	}{
		{bridge.ToolUpdateVerbosityFull, true, false, false, true},
		{bridge.ToolUpdateVerbosityFull, false, true, false, true},
		{bridge.ToolUpdateVerbosityCompact, true, false, false, false},
		{bridge.ToolUpdateVerbosityCompact, true, true, false, false},
		{bridge.ToolUpdateVerbosityCompact, false, false, false, false},
		{bridge.ToolUpdateVerbosityCompact, false, true, false, true},
		// A pending per-call card posted before a mid-run switch to
		// compact must always be closed, success or failure, card or no
		// card — otherwise it reads as a tool still running forever.
		{bridge.ToolUpdateVerbosityCompact, false, false, true, true},
		{bridge.ToolUpdateVerbosityCompact, true, false, true, true},
		{bridge.ToolUpdateVerbosityCompact, true, true, true, true},
	}
	for _, tt := range tests {
		if got := shouldEmitToolResultCard(tt.mode, tt.hasCard, tt.isError, tt.hadCard); got != tt.want {
			t.Errorf("shouldEmitToolResultCard(%q, card=%v, err=%v, hadCard=%v) = %v; want %v",
				tt.mode, tt.hasCard, tt.isError, tt.hadCard, got, tt.want)
		}
	}
}

// ---------------------------------------------------------------------------
// Dispatcher-level: the card reaches peers through MessageEditor
// ---------------------------------------------------------------------------

// editorStubAdapter is a stubAdapter that also edits messages in place.
type editorStubAdapter struct {
	stubAdapter

	emu        sync.Mutex
	posts      []string
	edits      []string
	editTokens []string
	// editErr, when set, is returned by the next EditMessage call and
	// then cleared — for exercising the fresh-post recovery path.
	editErr error
	// postToken is handed back by SendEditable; incremented per post so
	// a test can tell one peer's card from another's.
	postToken int
}

// failNextEdit makes the next EditMessage return err.
func (a *editorStubAdapter) failNextEdit(err error) {
	a.emu.Lock()
	defer a.emu.Unlock()
	a.editErr = err
}

// Tokens returns the token handed out for each post, in order.
func (a *editorStubAdapter) Tokens() []string {
	a.emu.Lock()
	defer a.emu.Unlock()
	out := make([]string, 0, a.postToken)
	for i := 1; i <= a.postToken; i++ {
		out = append(out, "tok-"+strconv.Itoa(i))
	}
	return out
}

func newEditorStubAdapter(channel, identity string) *editorStubAdapter {
	return &editorStubAdapter{stubAdapter: *newStubAdapter(channel, identity)}
}

func (a *editorStubAdapter) SendEditable(_ context.Context, _ bridge.PeerRef, text string) (bridge.EditableMessageToken, error) {
	a.emu.Lock()
	defer a.emu.Unlock()
	a.posts = append(a.posts, text)
	a.postToken++
	return bridge.EditableMessageToken("tok-" + strconv.Itoa(a.postToken)), nil
}

func (a *editorStubAdapter) EditMessage(_ context.Context, _ bridge.PeerRef, token bridge.EditableMessageToken, text string) error {
	a.emu.Lock()
	defer a.emu.Unlock()
	if err := a.editErr; err != nil {
		a.editErr = nil
		return err
	}
	a.edits = append(a.edits, text)
	a.editTokens = append(a.editTokens, string(token))
	return nil
}

// EditTokens returns the token each successful edit targeted, in order.
func (a *editorStubAdapter) EditTokens() []string {
	a.emu.Lock()
	defer a.emu.Unlock()
	return append([]string(nil), a.editTokens...)
}

func (a *editorStubAdapter) Posts() []string {
	a.emu.Lock()
	defer a.emu.Unlock()
	return append([]string(nil), a.posts...)
}

func (a *editorStubAdapter) Edits() []string {
	a.emu.Lock()
	defer a.emu.Unlock()
	return append([]string(nil), a.edits...)
}

// newProgressTestSvc wires a service with two peers bound to session S1:
// a Slack-like adapter that edits in place and a relay-like adapter that
// only has Send.
func newProgressTestSvc(t *testing.T, cfg *bridge.Config) (*Service, *editorStubAdapter, *stubAdapter) {
	t.Helper()
	svc, conn := newOrchestratorForTest(t)
	svc.cfg = cfg
	// emitToolRender fans out on the service context; Start is not
	// called here, so give it one.
	svc.ctx = context.Background()
	// The fixture's database is a shared-cache in-memory SQLite that, in
	// this build, is only visible through the connection that created
	// it: a second pooled connection sees an empty database ("no such
	// table: bridge_sessions"). Tests that only ever query from one
	// goroutine never open a second connection; these tests fan out
	// from the progress worker and emitToolRender concurrently with the
	// test goroutine, so serialise the pool on the one connection.
	conn.SetMaxOpenConns(1)
	svc.app = &app.App{Messages: &stubMessageSvc{}}
	svc.toolVerbosity.Store(cfg.ToolVerbosity())
	ed := newEditorStubAdapter("slack", "default")
	relay := newStubAdapter("external", "relay")
	svc.adapters[adapterKey("slack", "default")] = ed
	svc.adapters[adapterKey("external", "relay")] = relay
	for _, b := range []store.Binding{
		{ProjectID: "proj", Channel: "slack", IdentityID: "default", PeerID: "D1", SessionID: "S1"},
		{ProjectID: "proj", Channel: "external", IdentityID: "relay", PeerID: "job-1", SessionID: "S1"},
	} {
		if _, err := svc.store.UpsertBinding(context.Background(), b); err != nil {
			t.Fatalf("UpsertBinding: %v", err)
		}
	}
	return svc, ed, relay
}

func partEvent(sessionID string, part message.ContentPart) pubsub.Event[message.PartEvent] {
	return pubsub.Event[message.PartEvent]{
		Type:    pubsub.CreatedEvent,
		Payload: message.PartEvent{SessionID: sessionID, Part: part},
	}
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

// TestDispatch_ProgressCard_Compact is the change's end-to-end contract at
// compact verbosity: one message posted, edited as calls complete, no
// per-call messages, a failure folded into the card and relayed once as
// text to the peer that cannot edit, and a terminal edit at the end.
func TestDispatch_ProgressCard_Compact(t *testing.T) {
	old := progressMinInterval
	progressMinInterval = 10 * time.Millisecond
	t.Cleanup(func() { progressMinInterval = old })

	svc, ed, relay := newProgressTestSvc(t, &bridge.Config{ToolUpdatesEnabled: true})
	d := newBareDispatch(svc, "S1")
	ctx := context.Background()

	prog := d.progressStart(ctx)
	if prog == nil {
		t.Fatal("progressStart returned nil at compact with tool updates on")
	}
	waitFor(t, "Thinking... post", func() bool { return len(ed.Posts()) == 1 })
	if got := ed.Posts()[0]; got != "⏳ Thinking..." {
		t.Errorf("first post = %q; want ⏳ Thinking...", got)
	}

	// Three calls: two succeed, one fails.
	calls := []struct {
		id, name string
		fail     bool
	}{
		{"toolu_01aaaaaa", "read", false},
		{"toolu_02bbbbbb", "bash", true},
		{"toolu_03cccccc", "grep", false},
	}
	for _, c := range calls {
		d.handlePartEvent(partEvent("S1", message.ToolCall{ID: c.id, Name: c.name, Input: "{}", Finished: true}), nil)
		content := "ok"
		if c.fail {
			content = "permission denied\nexit 1"
		}
		d.handlePartEvent(partEvent("S1", message.ToolResult{ToolCallID: c.id, Name: c.name, Content: content, IsError: c.fail}), nil)
	}
	d.progressFinish(prog, progressStatusOK, "")

	// One post, then edits only.
	if got := ed.Posts(); len(got) != 1 {
		t.Errorf("posts = %v; want exactly one (the card)", got)
	}
	edits := ed.Edits()
	if len(edits) == 0 {
		t.Fatal("card was never edited")
	}
	last := edits[len(edits)-1]
	if !strings.HasPrefix(last, "✓ Done · 3 tool calls · 1 failed · ") {
		t.Errorf("terminal edit = %q; want ✓ Done · 3 tool calls · 1 failed · <elapsed>", last)
	}
	if !strings.Contains(last, "\n✗ bash#bbbbbb · permission denied exit 1") {
		t.Errorf("terminal edit lacks the failure line: %q", last)
	}

	// No per-call messages reached the Slack-like peer.
	if sends := ed.Sends(); len(sends) != 0 {
		t.Errorf("per-call Send calls at compact = %d; want 0: %+v", len(sends), sends)
	}
	// The relay peer got the failure as text, once, and nothing else.
	rs := relay.Sends()
	if len(rs) != 1 {
		t.Fatalf("relay sends = %d; want exactly 1 (the failure line): %+v", len(rs), rs)
	}
	if rs[0].Text != "✗ bash#bbbbbb · permission denied exit 1" {
		t.Errorf("relay text = %q; want the failure line", rs[0].Text)
	}
	if d.progress.Load() != nil {
		t.Error("progress pointer should be cleared after finish")
	}
}

// TestDispatch_ProgressCard_FullPostsPerCall: at full verbosity no card is
// opened and each call is its own message, as before.
func TestDispatch_ProgressCard_FullPostsPerCall(t *testing.T) {
	svc, ed, _ := newProgressTestSvc(t, &bridge.Config{ToolUpdatesEnabled: true, ToolUpdateVerbosity: "full"})
	d := newBareDispatch(svc, "S1")

	if prog := d.progressStart(context.Background()); prog != nil {
		t.Fatal("progressStart opened a card at full verbosity")
	}
	d.handlePartEvent(partEvent("S1", message.ToolCall{ID: "toolu_01", Name: "read", Input: `{"path":"x"}`, Finished: true}), nil)
	d.handlePartEvent(partEvent("S1", message.ToolResult{ToolCallID: "toolu_01", Name: "read", Content: "12 lines"}), nil)
	waitFor(t, "two per-call sends", func() bool { return len(ed.Sends()) == 2 })
	if got := ed.Posts(); len(got) != 0 {
		t.Errorf("SendEditable called at full: %v", got)
	}
}

// TestDispatch_ProgressCard_DisabledKeepsFailureLine: with tool updates
// off there is no card, successes are silent and a failure still posts
// as a fresh ✗ line.
func TestDispatch_ProgressCard_DisabledKeepsFailureLine(t *testing.T) {
	svc, ed, _ := newProgressTestSvc(t, &bridge.Config{ToolUpdatesEnabled: false})
	d := newBareDispatch(svc, "S1")

	if prog := d.progressStart(context.Background()); prog != nil {
		t.Fatal("progressStart opened a card with tool updates disabled")
	}
	d.handlePartEvent(partEvent("S1", message.ToolCall{ID: "toolu_01", Name: "read", Input: "{}", Finished: true}), nil)
	d.handlePartEvent(partEvent("S1", message.ToolResult{ToolCallID: "toolu_01", Name: "read", Content: "fine"}), nil)
	d.handlePartEvent(partEvent("S1", message.ToolResult{ToolCallID: "toolu_02", Name: "bash", Content: "nope", IsError: true}), nil)
	waitFor(t, "failure send", func() bool { return len(ed.Sends()) == 1 })
	if got := ed.Sends()[0].Text; !strings.HasPrefix(got, "✗ bash") {
		t.Errorf("send = %q; want a ✗ bash line", got)
	}
	time.Sleep(20 * time.Millisecond)
	if n := len(ed.Sends()); n != 1 {
		t.Errorf("sends = %d; want 1 (successes stay silent)", n)
	}
}

// TestDeliverProgress_FollowsPeerIDMutation: sendToOnePeer rewrites a
// channel-form binding's peer_id to "<channel>|<thread>" on the first
// outbound that resolves a thread — and the agent's own reply does that
// before this run's terminal flush. The card's token must follow the
// rewrite, or the terminal edit posts a SECOND message and strands the
// "⏳ Thinking..." one. Reachable on every Mattermost binding and on any
// non-DM Slack channel.
func TestDeliverProgress_FollowsPeerIDMutation(t *testing.T) {
	svc, ed, _ := newProgressTestSvc(t, &bridge.Config{ToolUpdatesEnabled: true})
	d := newBareDispatch(svc, "S1")
	ctx := context.Background()

	// Re-point the editor binding at a bare channel (the pre-thread form
	// a router-initiated Mattermost/Slack channel binding starts in).
	if err := svc.store.UpdateBindingPeerID(ctx, "proj", "slack", "default", "D1", "C1"); err != nil {
		t.Fatalf("UpdateBindingPeerID (setup): %v", err)
	}

	p := newRunProgress()
	d.deliverProgress(ctx, p, progressFlush{text: "⏳ Thinking..."})
	if got := ed.Posts(); len(got) != 1 {
		t.Fatalf("posts after first flush = %v; want exactly one", got)
	}

	// The agent's reply resolves the thread; the binding is rewritten.
	if err := svc.store.UpdateBindingPeerID(ctx, "proj", "slack", "default", "C1", "C1|1700000000.5"); err != nil {
		t.Fatalf("UpdateBindingPeerID (mutation): %v", err)
	}

	want := "✓ Done · 1 tool call · 2s"
	d.deliverProgress(ctx, p, progressFlush{text: want, final: true})

	if got := ed.Posts(); len(got) != 1 {
		t.Errorf("posts = %v; want still exactly one — the card was re-posted after the peer_id gained its thread suffix", got)
	}
	edits := ed.Edits()
	if len(edits) != 1 || edits[0] != want {
		t.Errorf("edits = %v; want exactly [%q] (terminal edit applied to the original card)", edits, want)
	}
}

// TestDeliverProgress_SkipsIdenticalEdit: a flush whose text matches what
// the card already shows must not issue an edit. formatElapsed drops to
// minute granularity past 1h, so a wake that changes no counter renders
// byte-identical text; Telegram answers that with 400 "message is not
// modified", and deliverProgress treats any edit error as a stale token
// and posts a duplicate card.
func TestDeliverProgress_SkipsIdenticalEdit(t *testing.T) {
	svc, ed, _ := newProgressTestSvc(t, &bridge.Config{ToolUpdatesEnabled: true})
	d := newBareDispatch(svc, "S1")
	ctx := context.Background()

	same := "⏳ 42 tool calls done · running bash · 1h05m"
	p := newRunProgress()
	d.deliverProgress(ctx, p, progressFlush{text: same})
	d.deliverProgress(ctx, p, progressFlush{text: same})

	if got := ed.Posts(); len(got) != 1 {
		t.Errorf("posts = %v; want exactly one", got)
	}
	if got := ed.Edits(); len(got) != 0 {
		t.Errorf("edits = %v; want none — the text did not change", got)
	}

	// A real change still edits.
	changed := "⏳ 43 tool calls done · 1h05m"
	d.deliverProgress(ctx, p, progressFlush{text: changed})
	if got := ed.Edits(); len(got) != 1 || got[0] != changed {
		t.Errorf("edits after a real change = %v; want [%q]", got, changed)
	}
}

// TestDeliverProgress_EditFailureRepostsAndContinues covers the spec
// scenario "Edit failure recovers with a fresh post" (chat-bridge delta),
// which had no test: when the card's message is gone and the edit fails,
// the card is posted fresh and every later flush edits the NEW message
// rather than retrying the dead token.
func TestDeliverProgress_EditFailureRepostsAndContinues(t *testing.T) {
	svc, ed, _ := newProgressTestSvc(t, &bridge.Config{ToolUpdatesEnabled: true})
	d := newBareDispatch(svc, "S1")
	ctx := context.Background()
	p := newRunProgress()

	d.deliverProgress(ctx, p, progressFlush{text: "⏳ Thinking..."})
	if got := ed.Posts(); len(got) != 1 {
		t.Fatalf("posts after first flush = %v; want one", got)
	}

	// The message was deleted out from under us.
	ed.failNextEdit(errors.New("message_not_found"))
	d.deliverProgress(ctx, p, progressFlush{text: "⏳ 1 tool call done · 1s"})

	if got := ed.Posts(); len(got) != 2 || got[1] != "⏳ 1 tool call done · 1s" {
		t.Fatalf("posts = %v; want the card re-posted with the current text", got)
	}
	if got := ed.Edits(); len(got) != 0 {
		t.Errorf("edits = %v; want none — the only edit attempt failed", got)
	}

	// The chain continues from the NEW message, not the dead one.
	d.deliverProgress(ctx, p, progressFlush{text: "✓ Done · 2 tool calls · 3s", final: true})
	if got := ed.Posts(); len(got) != 2 {
		t.Errorf("posts = %v; want no third post — the new token should be reused", got)
	}
	edits, tokens := ed.Edits(), ed.EditTokens()
	if len(edits) != 1 || edits[0] != "✓ Done · 2 tool calls · 3s" {
		t.Fatalf("edits = %v; want the terminal edit", edits)
	}
	if len(tokens) != 1 || tokens[0] != "tok-2" {
		t.Errorf("edit targeted token %v; want tok-2 (the re-posted message), not the stale tok-1", tokens)
	}
}

// errorAgent is an agent.Service whose Run yields a single terminal
// AgentEventTypeError, so handleInbound takes the failed-run path.
type errorAgent struct{ agentpkg.Service }

func (a *errorAgent) Run(
	_ context.Context, _, _ string, _ int, _ ...message.Attachment,
) (<-chan agentpkg.AgentEvent, error) {
	ch := make(chan agentpkg.AgentEvent, 1)
	ch <- agentpkg.AgentEvent{Type: agentpkg.AgentEventTypeError, Error: errors.New("boom")}
	close(ch)
	return ch, nil
}

// TestHandleInbound_AgentErrorClosesCardAsFailed wires the dispatcher's
// terminal-event handling to the card: an AgentEventTypeError must close
// the card as "✗ Run failed", not "✓ Done". Covers the spec scenario
// "Agent error ends the card as failed" end-to-end — the mapping at
// handleInbound's `ev.Type == AgentEventTypeError` had no test.
func TestHandleInbound_AgentErrorClosesCardAsFailed(t *testing.T) {
	old := progressMinInterval
	progressMinInterval = 10 * time.Millisecond
	t.Cleanup(func() { progressMinInterval = old })

	svc, ed, _ := newProgressTestSvc(t, &bridge.Config{ToolUpdatesEnabled: true})
	svc.app.PrimaryAgents = map[config.AgentName]agentpkg.Service{config.AgentCoder: &errorAgent{}}
	svc.app.PrimaryAgentKeys = []config.AgentName{config.AgentCoder}

	d := newBareDispatch(svc, "S1")
	d.handleInbound(context.Background(), testInbound("do the thing"))

	edits := ed.Edits()
	if len(edits) == 0 {
		t.Fatal("card was never edited to a terminal state")
	}
	last := edits[len(edits)-1]
	if !strings.HasPrefix(last, "✗ Run failed · ") {
		t.Errorf("terminal edit = %q; want it to start with ✗ Run failed", last)
	}
	if strings.HasPrefix(last, "✓ Done") {
		t.Errorf("terminal edit = %q; a failed run must not close as Done", last)
	}
}

// TestDeliverProgress_PerPeerTokensAndNoSteal covers the per-peer token
// fan-out with more than one editor peer, which the single-editor fixture
// never exercised, and pins the guard on base-key migration: a
// "<channel>|<thread>" peer must NOT adopt the card of a bare
// "<channel>" peer that is still bound to the same session.
func TestDeliverProgress_PerPeerTokensAndNoSteal(t *testing.T) {
	svc, ed, _ := newProgressTestSvc(t, &bridge.Config{ToolUpdatesEnabled: true})
	d := newBareDispatch(svc, "S1")
	ctx := context.Background()

	// Two editor peers in the same channel+identity: the channel itself
	// and a thread inside it. Both bound to S1.
	if err := svc.store.UpdateBindingPeerID(ctx, "proj", "slack", "default", "D1", "C1"); err != nil {
		t.Fatalf("UpdateBindingPeerID: %v", err)
	}
	if _, err := svc.store.UpsertBinding(ctx, store.Binding{
		ProjectID: "proj", Channel: "slack", IdentityID: "default",
		PeerID: "C1|999.1", SessionID: "S1",
	}); err != nil {
		t.Fatalf("UpsertBinding: %v", err)
	}

	p := newRunProgress()
	d.deliverProgress(ctx, p, progressFlush{text: "⏳ Thinking..."})

	// Each editor peer got its own card, so its own token.
	if got := ed.Posts(); len(got) != 2 {
		t.Fatalf("posts = %v; want one card per editor peer", got)
	}
	if len(p.tokens) != 2 {
		t.Fatalf("tokens = %v; want one per editor peer", p.tokens)
	}
	if p.tokens["slack:default:C1"].token == p.tokens["slack:default:C1|999.1"].token {
		t.Errorf("both peers share token %q; each peer's card must be tracked separately",
			p.tokens["slack:default:C1"].token)
	}

	// Second flush: both are edited, neither re-posted, and the thread
	// peer did not adopt the channel peer's card.
	d.deliverProgress(ctx, p, progressFlush{text: "✓ Done · 1 tool call · 1s", final: true})
	if got := ed.Posts(); len(got) != 2 {
		t.Errorf("posts = %v; want no new post — a live base key must not be migrated away", got)
	}
	if got := ed.Edits(); len(got) != 2 {
		t.Errorf("edits = %v; want one per peer", got)
	}
}

// TestDispatch_FullToCompactMidRun_ResolvesPendingCards: a run that starts
// at full and is switched to compact mid-run must still close the per-call
// cards it already posted. Adapters pair a result to its call card by
// tool-call ID and edit it in place, so a suppressed result leaves a "🔧"
// card that reads as a tool running forever.
func TestDispatch_FullToCompactMidRun_ResolvesPendingCards(t *testing.T) {
	svc, ed, _ := newProgressTestSvc(t, &bridge.Config{
		ToolUpdatesEnabled: true, ToolUpdateVerbosity: bridge.ToolUpdateVerbosityFull,
	})
	d := newBareDispatch(svc, "S1")

	// Run starts at full: no progress card, per-call cards instead.
	if prog := d.progressStart(context.Background()); prog != nil {
		t.Fatal("progressStart must return nil at full verbosity")
	}
	d.handlePartEvent(partEvent("S1", message.ToolCall{
		ID: "toolu_01aaaaaa", Name: "bash", Input: `{"cmd":"make"}`, Finished: true,
	}), nil)
	waitFor(t, "the pending call card", func() bool { return len(ed.Sends()) == 1 })

	// The reviewer asks for less noise while the call is still running.
	if _, err := svc.SetToolVerbosity(bridge.ToolUpdateVerbosityCompact); err != nil {
		t.Fatalf("SetToolVerbosity: %v", err)
	}

	d.handlePartEvent(partEvent("S1", message.ToolResult{
		ToolCallID: "toolu_01aaaaaa", Name: "bash", Content: "done",
	}), nil)
	waitFor(t, "the completion that closes the pending card", func() bool {
		return len(ed.Sends()) == 2
	})
	if got := ed.Sends()[1].Text; !strings.HasPrefix(got, "✓ bash#aaaaaa") {
		t.Errorf("completion = %q; want the ✓ that resolves the pending 🔧 card", got)
	}

	// A call STARTED after the switch stays silent: nothing was narrated,
	// so there is nothing to close.
	d.handlePartEvent(partEvent("S1", message.ToolCall{
		ID: "toolu_02bbbbbb", Name: "read", Input: "{}", Finished: true,
	}), nil)
	d.handlePartEvent(partEvent("S1", message.ToolResult{
		ToolCallID: "toolu_02bbbbbb", Name: "read", Content: "ok",
	}), nil)
	time.Sleep(50 * time.Millisecond)
	if got := ed.Sends(); len(got) != 2 {
		t.Errorf("sends = %d (%+v); want still 2 — a call started after the switch must stay silent", len(got), got)
	}

	// The tracking map is consumed on every path.
	n := 0
	d.pendingToolCards.Range(func(_, _ any) bool { n++; return true })
	if n != 0 {
		t.Errorf("pendingToolCards still holds %d entries; it must be consumed on every result path", n)
	}
}

// relayerStubAdapter is a relay-like stubAdapter that also takes the
// card as structured state (bridge.ProgressRelayer), as the external
// relay adapter does.
type relayerStubAdapter struct {
	stubAdapter

	pmu        sync.Mutex
	states     []bridge.RunProgress
	sessionIDs []string
	// progressErr, when set, is returned by every SendProgress call.
	progressErr error
}

func (a *relayerStubAdapter) SendProgress(ctx context.Context, _ bridge.PeerRef, p bridge.RunProgress) error {
	sid, _ := bridge.SessionIDFromContext(ctx)
	a.pmu.Lock()
	defer a.pmu.Unlock()
	a.states = append(a.states, p)
	a.sessionIDs = append(a.sessionIDs, sid)
	return a.progressErr
}

func (a *relayerStubAdapter) States() ([]bridge.RunProgress, []string) {
	a.pmu.Lock()
	defer a.pmu.Unlock()
	return append([]bridge.RunProgress(nil), a.states...), append([]string(nil), a.sessionIDs...)
}

// TestDispatch_ProgressCard_RelayGetsStructuredState: a peer that cannot
// edit but implements ProgressRelayer receives every paced card state as
// a RunProgress stamped with the session, from "Thinking..." to one
// terminal state, while the editing peer's card is unchanged. The
// failure travels in the state, so no failure line is sent as text.
func TestDispatch_ProgressCard_RelayGetsStructuredState(t *testing.T) {
	old := progressMinInterval
	progressMinInterval = 10 * time.Millisecond
	t.Cleanup(func() { progressMinInterval = old })

	svc, ed, _ := newProgressTestSvc(t, &bridge.Config{ToolUpdatesEnabled: true})
	relay := &relayerStubAdapter{stubAdapter: *newStubAdapter("external", "relay")}
	svc.adapters[adapterKey("external", "relay")] = relay
	d := newBareDispatch(svc, "S1")
	ctx := context.Background()

	prog := d.progressStart(ctx)
	if prog == nil {
		t.Fatal("progressStart returned nil at compact with tool updates on")
	}
	waitFor(t, "first relayed state", func() bool { s, _ := relay.States(); return len(s) >= 1 })
	if s, _ := relay.States(); s[0].Status != bridge.RunProgressRunning || s[0].ToolsDone != 0 || s[0].Running != 0 {
		t.Errorf("first state = %+v; want running with nothing done or in flight", s[0])
	}

	d.handlePartEvent(partEvent("S1", message.ToolCall{ID: "toolu_01aaaaaa", Name: "read", Input: "{}", Finished: true}), nil)
	waitFor(t, "in-flight state", func() bool {
		s, _ := relay.States()
		last := s[len(s)-1]
		return last.Running == 1 && last.CurrentTool == "read"
	})
	d.handlePartEvent(partEvent("S1", message.ToolResult{ToolCallID: "toolu_01aaaaaa", Name: "read", Content: "ok"}), nil)
	d.handlePartEvent(partEvent("S1", message.ToolCall{ID: "toolu_02bbbbbb", Name: "bash", Input: "{}", Finished: true}), nil)
	d.handlePartEvent(partEvent("S1", message.ToolResult{ToolCallID: "toolu_02bbbbbb", Name: "bash", Content: "permission denied\nexit 1", IsError: true}), nil)
	d.progressFinish(prog, progressStatusOK, "")

	states, sids := relay.States()
	for i, sid := range sids {
		if sid != "S1" {
			t.Errorf("state %d session = %q; want S1", i, sid)
		}
	}
	terminal := 0
	for _, s := range states {
		if s.Status != bridge.RunProgressRunning {
			terminal++
		}
	}
	if terminal != 1 {
		t.Errorf("terminal states = %d; want exactly 1: %+v", terminal, states)
	}
	last := states[len(states)-1]
	want := bridge.RunProgress{
		Status:            bridge.RunProgressOK,
		ToolsDone:         2,
		Failed:            1,
		LastFailedTool:    "bash",
		LastFailureReason: "permission denied exit 1",
	}
	last.Elapsed = 0
	if last != want {
		t.Errorf("terminal state = %+v; want %+v", last, want)
	}

	// The editing peer still gets the rendered card, nothing structured.
	if got := ed.Posts(); len(got) != 1 {
		t.Errorf("editor posts = %v; want exactly one (the card)", got)
	}
	// The failure travels in the state; no text line reaches the relay.
	if rs := relay.Sends(); len(rs) != 0 {
		t.Errorf("relay text sends = %+v; want none — the progress state carries the failure", rs)
	}
}

// TestDeliverProgress_RelayFailureFallsBackToFailureLines: when the relay
// rejects a progress state, that flush's failures still reach it as text,
// so a failed call surfaces even on a relay that cannot take progress.
func TestDeliverProgress_RelayFailureFallsBackToFailureLines(t *testing.T) {
	svc, _, _ := newProgressTestSvc(t, &bridge.Config{ToolUpdatesEnabled: true})
	relay := &relayerStubAdapter{stubAdapter: *newStubAdapter("external", "relay"), progressErr: errors.New("400")}
	svc.adapters[adapterKey("external", "relay")] = relay
	d := newBareDispatch(svc, "S1")

	line := "✗ bash#bbbbbb · permission denied"
	d.deliverProgress(context.Background(), newRunProgress(), progressFlush{
		text:         "⏳ 1 tool call done · 1 failed · 3s\n" + line,
		failureTexts: []string{line},
		state:        bridge.RunProgress{Status: bridge.RunProgressRunning, ToolsDone: 1, Failed: 1},
	})

	if states, sids := relay.States(); len(states) != 1 || sids[0] != "S1" {
		t.Errorf("relay states = %+v (sessions %v); want the one rejected state for S1", states, sids)
	}
	if rs := relay.Sends(); len(rs) != 1 || rs[0].Text != line {
		t.Errorf("relay text sends = %+v; want exactly [%q]", rs, line)
	}
}

// TestDeliverProgress_RelayAcceptsCoalescedFailures pins the trade-off of
// an accepted state: two failures coalesced into one flush reach the relay
// as a count of two naming only the last, as on the card, and no text
// line; a text-only peer bound to the same session still gets both lines.
func TestDeliverProgress_RelayAcceptsCoalescedFailures(t *testing.T) {
	svc, ed, _ := newProgressTestSvc(t, &bridge.Config{ToolUpdatesEnabled: true})
	relay := &relayerStubAdapter{stubAdapter: *newStubAdapter("external", "relay")}
	svc.adapters[adapterKey("external", "relay")] = relay
	plain := newStubAdapter("external", "plain")
	svc.adapters[adapterKey("external", "plain")] = plain
	if _, err := svc.store.UpsertBinding(context.Background(), store.Binding{
		ProjectID: "proj", Channel: "external", IdentityID: "plain", PeerID: "job-2", SessionID: "S1",
	}); err != nil {
		t.Fatalf("UpsertBinding: %v", err)
	}
	d := newBareDispatch(svc, "S1")

	p := fixedClock(3 * time.Second)
	p.toolDone("toolu_1", "curl", "#aaa", true, "connection refused")
	p.toolDone("toolu_2", "bash", "#bbb", true, "exit status 2")
	d.deliverProgress(context.Background(), p, p.snapshot())

	states, _ := relay.States()
	if len(states) != 1 || states[0].Failed != 2 || states[0].LastFailedTool != "bash" || states[0].LastFailureReason != "exit status 2" {
		t.Errorf("relay states = %+v; want one state counting 2 failures and naming bash's", states)
	}
	if rs := relay.Sends(); len(rs) != 0 {
		t.Errorf("relay text sends = %+v; want none", rs)
	}
	want := []string{"✗ curl#aaa · connection refused", "✗ bash#bbb · exit status 2"}
	rs := plain.Sends()
	if len(rs) != len(want) {
		t.Fatalf("text-only peer sends = %+v; want %q", rs, want)
	}
	for i, w := range want {
		if rs[i].Text != w {
			t.Errorf("text-only peer send %d = %q; want %q", i, rs[i].Text, w)
		}
	}
	if got := ed.Posts(); len(got) != 1 {
		t.Errorf("editor posts = %v; want exactly one (the card)", got)
	}
}

// TestRunProgress_TerminalStateNamesNothingInFlight: a call still open
// when the run ends (an async subagent's, or a result not yet drained)
// shows in the running state but not in the terminal one, matching the
// card's "✓ Done" line.
func TestRunProgress_TerminalStateNamesNothingInFlight(t *testing.T) {
	t.Parallel()
	p := fixedClock(3 * time.Second)
	p.toolStarted("toolu_1", "bash", "")
	if s := p.snapshot().state; s.Running != 1 || s.CurrentTool != "bash" {
		t.Errorf("running state = %+v; want bash in flight", s)
	}
	p.finish(progressStatusOK)
	s := p.snapshot().state
	if s.Status != bridge.RunProgressOK || s.Running != 0 || s.CurrentTool != "" {
		t.Errorf("terminal state = %+v; want ok with nothing in flight", s)
	}
}

func TestToolCallDescription(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		input string
		want  string
	}{
		{name: "present", input: `{"description":"Pricing Monthly Digital"}`, want: "Pricing Monthly Digital"},
		{name: "absent", input: `{"command":"ls"}`, want: ""},
		{name: "empty object", input: `{}`, want: ""},
		{name: "number", input: `{"description":42}`, want: ""},
		{name: "object", input: `{"description":{"text":"hi"}}`, want: ""},
		{name: "null", input: `{"description":null}`, want: ""},
		{name: "invalid JSON", input: `{"description":"Pricing`, want: ""},
		{name: "not an object", input: `["description"]`, want: ""},
		{name: "empty string", input: `{"description":""}`, want: ""},
		{name: "whitespace only", input: `{"description":"  \n\t "}`, want: ""},
		{name: "trimmed", input: `{"description":"  Pricing  "}`, want: "Pricing"},
		{name: "bare CR and line separator", input: `{"description":"first\rsecond\u2028third"}`, want: "first second third"},
		{name: "only exact key", input: `{"description":"summary","Description":"sk-secret-123"}`, want: "summary"},
		{name: "CRLF and LF flattened", input: `{"description":"Pricing\r\nMonthly\nDigital"}`, want: "Pricing Monthly Digital"},
		{
			name:  "capped at 120 runes",
			input: `{"description":"` + strings.Repeat("é", 130) + `"}`,
			want:  strings.Repeat("é", toolDescriptionRunes) + "…",
		},
		{
			name:  "other args never leak",
			input: `{"token":"sk-secret-123","description":"Fetch offers","x":1}`,
			want:  "Fetch offers",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := toolCallDescription(tt.input)
			if got != tt.want {
				t.Errorf("toolCallDescription(%q) = %q; want %q", tt.input, got, tt.want)
			}
			if strings.Contains(got, "sk-secret") {
				t.Errorf("toolCallDescription(%q) = %q; leaked another argument", tt.input, got)
			}
		})
	}
}

// TestRunProgress_CurrentToolDescription: the description always belongs
// to the call CurrentTool names, and a terminal state names neither.
func TestRunProgress_CurrentToolDescription(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		setup    func(p *runProgress)
		wantTool string
		wantDesc string
	}{
		{
			name:     "single call with description",
			setup:    func(p *runProgress) { p.toolStarted("c1", "c3_get_offer", "Pricing Monthly Digital") },
			wantTool: "c3_get_offer",
			wantDesc: "Pricing Monthly Digital",
		},
		{
			name: "follows the most recently started call",
			setup: func(p *runProgress) {
				p.toolStarted("c1", "c3_get_offer", "first")
				p.toolStarted("c2", "c3_update_offer", "second")
			},
			wantTool: "c3_update_offer",
			wantDesc: "second",
		},
		{
			name: "falls back to the earlier call when the newest finishes",
			setup: func(p *runProgress) {
				p.toolStarted("c1", "c3_get_offer", "first")
				p.toolStarted("c2", "c3_update_offer", "second")
				p.toolDone("c2", "c3_update_offer", "#c2", false, "")
			},
			wantTool: "c3_get_offer",
			wantDesc: "first",
		},
		{
			name: "newest call without a description shows none",
			setup: func(p *runProgress) {
				p.toolStarted("c1", "c3_get_offer", "first")
				p.toolStarted("c2", "bash", "")
			},
			wantTool: "bash",
			wantDesc: "",
		},
		{
			name: "repeated ID overwrites the description",
			setup: func(p *runProgress) {
				p.toolStarted("c1", "c3_get_offer", "")
				p.toolStarted("c1", "c3_get_offer", "later")
			},
			wantTool: "c3_get_offer",
			wantDesc: "later",
		},
		{
			name: "nothing in flight",
			setup: func(p *runProgress) {
				p.toolStarted("c1", "c3_get_offer", "first")
				p.toolDone("c1", "c3_get_offer", "#c1", false, "")
			},
		},
		{
			name: "cleared on ok",
			setup: func(p *runProgress) {
				p.toolStarted("c1", "c3_get_offer", "first")
				p.finish(progressStatusOK)
			},
		},
		{
			name: "cleared on error",
			setup: func(p *runProgress) {
				p.toolStarted("c1", "c3_get_offer", "first")
				p.finishWithReason(progressStatusError, "boom")
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			p := fixedClock(3 * time.Second)
			tt.setup(p)
			s := p.snapshot().state
			if s.CurrentTool != tt.wantTool || s.CurrentToolDescription != tt.wantDesc {
				t.Errorf("state tool/description = %q/%q; want %q/%q", s.CurrentTool, s.CurrentToolDescription, tt.wantTool, tt.wantDesc)
			}
		})
	}
}

// TestRunProgress_DescriptionLeavesCardUnchanged: the chat card shows the
// tool name only; a description changes nothing a Slack, Telegram or
// Mattermost peer sees.
func TestRunProgress_DescriptionLeavesCardUnchanged(t *testing.T) {
	t.Parallel()
	with := fixedClock(72 * time.Second)
	with.toolStarted("c1", "c3_get_offer", "Pricing Monthly Digital")
	without := fixedClock(72 * time.Second)
	without.toolStarted("c1", "c3_get_offer", "")
	got, want := with.snapshot().text, without.snapshot().text
	if got != want {
		t.Errorf("card with description = %q; want %q", got, want)
	}
	if want != "⏳ 0 tool calls done · running c3_get_offer · 1m12s" {
		t.Errorf("card = %q; want the unchanged running line", want)
	}
}

// TestDispatch_ProgressCard_RelayGetsToolDescription: a ToolCall's
// `description` argument reaches the relay on the in-flight state, and
// no other argument does.
func TestDispatch_ProgressCard_RelayGetsToolDescription(t *testing.T) {
	old := progressMinInterval
	progressMinInterval = 10 * time.Millisecond
	t.Cleanup(func() { progressMinInterval = old })

	svc, _, _ := newProgressTestSvc(t, &bridge.Config{ToolUpdatesEnabled: true})
	relay := &relayerStubAdapter{stubAdapter: *newStubAdapter("external", "relay")}
	svc.adapters[adapterKey("external", "relay")] = relay
	d := newBareDispatch(svc, "S1")

	prog := d.progressStart(context.Background())
	if prog == nil {
		t.Fatal("progressStart returned nil at compact with tool updates on")
	}
	d.handlePartEvent(partEvent("S1", message.ToolCall{
		ID: "toolu_01cccccc", Name: "c3_get_offer",
		Input: `{"description":"Pricing Monthly Digital","x":1}`, Finished: true,
	}), nil)
	var inflight bridge.RunProgress
	waitFor(t, "in-flight state", func() bool {
		s, _ := relay.States()
		if len(s) == 0 {
			return false
		}
		inflight = s[len(s)-1]
		return inflight.Running == 1
	})
	d.progressFinish(prog, progressStatusOK, "")

	inflight.Elapsed = 0
	want := bridge.RunProgress{
		Status:                 bridge.RunProgressRunning,
		Running:                1,
		CurrentTool:            "c3_get_offer",
		CurrentToolDescription: "Pricing Monthly Digital",
	}
	if inflight != want {
		t.Errorf("in-flight state = %+v; want %+v", inflight, want)
	}
	states, _ := relay.States()
	if last := states[len(states)-1]; last.Status != bridge.RunProgressOK || last.CurrentToolDescription != "" {
		t.Errorf("terminal state = %+v; want ok with no description", last)
	}
}
