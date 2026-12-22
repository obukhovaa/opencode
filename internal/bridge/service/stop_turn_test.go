package service

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pressly/goose/v3"
	"github.com/spf13/viper"

	"github.com/opencode-ai/opencode/internal/app"
	"github.com/opencode-ai/opencode/internal/bridge"
	"github.com/opencode-ai/opencode/internal/bridge/store"
	"github.com/opencode-ai/opencode/internal/config"
	opencodedb "github.com/opencode-ai/opencode/internal/db"
	"github.com/opencode-ai/opencode/internal/inbox"
	agentpkg "github.com/opencode-ai/opencode/internal/llm/agent"
	"github.com/opencode-ai/opencode/internal/llm/models"
	"github.com/opencode-ai/opencode/internal/llm/provider"
	"github.com/opencode-ai/opencode/internal/llm/tools"
	"github.com/opencode-ai/opencode/internal/message"
	"github.com/opencode-ai/opencode/internal/permission"
	"github.com/opencode-ai/opencode/internal/question"
	"github.com/opencode-ai/opencode/internal/session"
)

// stopFrame is one frame a relay adapter received, in arrival order.
type stopFrame struct {
	kind      string // "progress", "stopped" or "delivered"
	status    string // progress
	failure   string // progress: LastFailureReason
	requestID string // stopped
	outcome   string // stopped
	ids       []string
	sessionID string
}

// stopRelay is an external-relay-like adapter: structured progress, stopped
// and delivered frames in one ordered log, text sends as the stub records them.
type stopRelay struct {
	*stubAdapter
	fmu    sync.Mutex
	frames []stopFrame
}

func (a *stopRelay) add(f stopFrame) {
	a.fmu.Lock()
	defer a.fmu.Unlock()
	a.frames = append(a.frames, f)
}

func (a *stopRelay) SendProgress(ctx context.Context, _ bridge.PeerRef, p bridge.RunProgress) error {
	sid, _ := bridge.SessionIDFromContext(ctx)
	a.add(stopFrame{kind: "progress", status: p.Status, failure: p.LastFailureReason, sessionID: sid})
	return nil
}

func (a *stopRelay) SendStopped(ctx context.Context, _ bridge.PeerRef, requestID, outcome string, ids []string) error {
	sid, _ := bridge.SessionIDFromContext(ctx)
	a.add(stopFrame{kind: "stopped", requestID: requestID, outcome: outcome, ids: ids, sessionID: sid})
	return nil
}

func (a *stopRelay) SendDelivered(_ context.Context, _ bridge.PeerRef, ids []string) error {
	a.add(stopFrame{kind: "delivered", ids: ids})
	return nil
}

func (a *stopRelay) log() []stopFrame {
	a.fmu.Lock()
	defer a.fmu.Unlock()
	return append([]stopFrame(nil), a.frames...)
}

func (a *stopRelay) count(kind string) int {
	n := 0
	for _, f := range a.log() {
		if f.kind == kind {
			n++
		}
	}
	return n
}

func (a *stopRelay) terminalProgress() (stopFrame, int, bool) {
	for i, f := range a.log() {
		if f.kind == "progress" && f.status != bridge.RunProgressRunning {
			return f, i, true
		}
	}
	return stopFrame{}, -1, false
}

func (a *stopRelay) stoppedFrame() (stopFrame, int, bool) {
	for i, f := range a.log() {
		if f.kind == "stopped" {
			return f, i, true
		}
	}
	return stopFrame{}, -1, false
}

// scriptProvider answers request n (from 1) with stream.
type scriptProvider struct {
	mu     sync.Mutex
	calls  int
	stream func(ctx context.Context, call int) <-chan provider.ProviderEvent
}

func (p *scriptProvider) StreamResponse(ctx context.Context, _ []message.Message, _ []tools.BaseTool) <-chan provider.ProviderEvent {
	p.mu.Lock()
	p.calls++
	n := p.calls
	p.mu.Unlock()
	return p.stream(ctx, n)
}

func (p *scriptProvider) callCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.calls
}

func (p *scriptProvider) SendMessages(context.Context, []message.Message, []tools.BaseTool) (*provider.ProviderResponse, error) {
	return nil, errors.New("scriptProvider: unexpected SendMessages call")
}
func (p *scriptProvider) Model() models.Model {
	return models.Model{ID: "script", ContextWindow: 200_000}
}
func (p *scriptProvider) CountTokens(context.Context, float64, []message.Message, []tools.BaseTool) (int64, bool) {
	return 100, false
}
func (p *scriptProvider) AdjustMaxTokens(estimated int64) int64 { return estimated }

func textStream(text string) <-chan provider.ProviderEvent {
	ch := make(chan provider.ProviderEvent, 2)
	ch <- provider.ProviderEvent{Type: provider.EventContentDelta, Content: text}
	ch <- provider.ProviderEvent{Type: provider.EventComplete, Response: &provider.ProviderResponse{Content: text, FinishReason: message.FinishReasonEndTurn}}
	close(ch)
	return ch
}

// heldStream emits a partial delta, announces itself on started and then holds
// the stream until release closes (honourCtx false) or until ctx ends too.
func heldStream(ctx context.Context, started chan<- struct{}, release <-chan struct{}, honourCtx bool) <-chan provider.ProviderEvent {
	ch := make(chan provider.ProviderEvent, 2)
	ch <- provider.ProviderEvent{Type: provider.EventContentDelta, Content: "partial reply"}
	go func() {
		defer close(ch)
		started <- struct{}{}
		if honourCtx {
			select {
			case <-ctx.Done():
			case <-release:
			}
		} else {
			<-release
		}
		ch <- provider.ProviderEvent{Type: provider.EventError, Error: ctx.Err()}
	}()
	return ch
}

// scriptedHold serves the first request as a held stream that ends with the
// run's ctx and every later one as a plain answer.
func scriptedHold(started chan<- struct{}) func(ctx context.Context, call int) <-chan provider.ProviderEvent {
	return func(ctx context.Context, call int) <-chan provider.ProviderEvent {
		if call == 1 {
			return heldStream(ctx, started, nil, true)
		}
		return textStream("answer")
	}
}

type blockingTool struct {
	name    string
	started chan struct{}
	runs    atomic.Int32
}

func (b *blockingTool) Info() tools.ToolInfo {
	return tools.ToolInfo{Name: b.name, Description: "blocks"}
}
func (b *blockingTool) Run(ctx context.Context, _ tools.ToolCall) (tools.ToolResponse, error) {
	b.runs.Add(1)
	if b.started != nil {
		b.started <- struct{}{}
	}
	<-ctx.Done()
	return tools.ToolResponse{}, ctx.Err()
}
func (b *blockingTool) AllowParallelism(tools.ToolCall, []tools.ToolCall) bool { return false }
func (b *blockingTool) IsBaseline() bool                                       { return true }

type stopFixture struct {
	svc      *Service
	ag       agentpkg.Service
	messages message.Service
	relay    *stopRelay
	peer     bridge.PeerRef
	prov     *scriptProvider
}

func (f *stopFixture) push(text string) {
	f.svc.dispatcherFor("S1").pushInbound(bridge.Inbound{Peer: f.peer, Text: text})
}

// newStopFixture wires a Service to a real agent loop over a scripted
// provider, real session and message stores on a SQLite file, and a relay
// adapter bound to session S1.
func newStopFixture(t *testing.T, stream func(ctx context.Context, call int) <-chan provider.ProviderEvent, ts ...tools.BaseTool) *stopFixture {
	t.Helper()
	old := progressMinInterval
	progressMinInterval = 10 * time.Millisecond
	t.Cleanup(func() { progressMinInterval = old })
	if config.Get() == nil {
		// The scripted provider needs no real profile or credentials. Isolate the
		// loader after other tests reset it, just like the HTTP fixture does.
		dir := t.TempDir()
		t.Setenv("HOME", dir)
		t.Setenv("XDG_CONFIG_HOME", filepath.Join(dir, "xdg"))
		t.Setenv(config.ProfileEnv, "")
		if err := writeFile(filepath.Join(dir, ".opencode.json"), []byte(`{"providers":{"anthropic":{"apiKey":"fixture","baseURL":"http://127.0.0.1:1"}}}`)); err != nil {
			t.Fatal(err)
		}
		viper.Reset()
		t.Cleanup(func() { config.Reset(); viper.Reset() })
		if _, err := config.Load(dir, false); err != nil {
			t.Fatalf("config.Load: %v", err)
		}
	}
	dsn := "file:" + filepath.ToSlash(filepath.Join(t.TempDir(), "stop.db")) +
		"?_pragma=busy_timeout(10000)&_pragma=journal_mode(wal)&_pragma=foreign_keys(1)"
	conn, err := sql.Open("sqlite3", dsn)
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	gooseSerialMu.Lock()
	goose.SetBaseFS(opencodedb.FS)
	if err := goose.SetDialect("sqlite3"); err != nil {
		gooseSerialMu.Unlock()
		t.Fatalf("set dialect: %v", err)
	}
	err = goose.Up(conn, "migrations/sqlite")
	gooseSerialMu.Unlock()
	if err != nil {
		t.Fatalf("goose up: %v", err)
	}
	q := opencodedb.NewQuerier(conn)
	sessions := session.NewService(q, "proj")
	messages := message.NewService(q, conn)
	t.Cleanup(messages.Shutdown)
	if _, err := sessions.CreateWithID(context.Background(), "S1", "chat"); err != nil {
		t.Fatalf("CreateWithID: %v", err)
	}

	prov := &scriptProvider{stream: stream}
	ag := agentpkg.NewForTest(prov, sessions, messages, ts)

	lockMgr, err := store.NewIdentityLockManager(config.ProviderSQLite, t.TempDir(), nil)
	if err != nil {
		t.Fatalf("lockMgr: %v", err)
	}
	cfg := &bridge.Config{ToolUpdatesEnabled: true}
	ctx, cancel := context.WithCancel(context.Background())
	svc := &Service{
		cfg:          cfg,
		store:        store.New(conn, config.ProviderSQLite),
		lockMgr:      lockMgr,
		projectID:    "proj",
		dataDir:      t.TempDir(),
		adapters:     make(map[string]bridge.Adapter),
		inboundCh:    make(chan bridge.Inbound, 64),
		dispatchers:  make(map[string]*sessionDispatch),
		adapterLocks: make(map[string]store.LockHandle),
		ctx:          ctx,
		cancel:       cancel,
	}
	svc.toolVerbosity.Store(cfg.ToolVerbosity())
	svc.app = &app.App{
		Sessions:         sessions,
		Messages:         messages,
		PrimaryAgents:    map[config.AgentName]agentpkg.Service{config.AgentCoder: ag},
		PrimaryAgentKeys: []config.AgentName{config.AgentCoder},
	}
	relay := &stopRelay{stubAdapter: newStubAdapter("external", "relay")}
	svc.adapters[adapterKey("external", "relay")] = relay
	peer := bridge.PeerRef{Channel: "external", Identity: "relay", PeerID: "job-1"}
	if _, err := svc.store.UpsertBinding(context.Background(), store.Binding{
		ProjectID: "proj", Channel: peer.Channel, IdentityID: peer.Identity, PeerID: peer.PeerID, SessionID: "S1",
	}); err != nil {
		t.Fatalf("UpsertBinding: %v", err)
	}
	t.Cleanup(func() { _ = svc.Stop() })
	return &stopFixture{svc: svc, ag: ag, messages: messages, relay: relay, peer: peer, prov: prov}
}

func (f *stopFixture) assertIdle(t *testing.T) {
	t.Helper()
	waitFor(t, "the session slot to be released", func() bool { return !agentpkg.SessionBusy("S1") })
}

func (f *stopFixture) lastAssistantFinish(t *testing.T) message.FinishReason {
	t.Helper()
	msgs, err := f.messages.List(context.Background(), "S1")
	if err != nil {
		t.Fatal(err)
	}
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].Role == message.Assistant {
			return msgs[i].FinishReason()
		}
	}
	t.Fatal("no assistant message stored")
	return ""
}

func recvStart(t *testing.T, started <-chan struct{}) {
	t.Helper()
	select {
	case <-started:
	case <-time.After(10 * time.Second):
		t.Fatal("the provider never started")
	}
}

// A stop mid-stream: the run ends as stopped, its progress card closes with
// status stopped and no failure, the stopped frame follows the card's last
// frame (never precedes it), nothing of the stopped turn is posted as text,
// and a message right after the stop starts a new run that is answered.
func TestStopTurn_MidStream(t *testing.T) {
	started := make(chan struct{}, 1)
	f := newStopFixture(t, func(ctx context.Context, call int) <-chan provider.ProviderEvent {
		if call == 1 {
			return heldStream(ctx, started, nil, true)
		}
		return textStream("second answer")
	})
	f.push("first question")
	recvStart(t, started)
	waitFor(t, "the Thinking card", func() bool { return f.relay.count("progress") >= 1 })
	if f.relay.count("stopped") != 0 {
		t.Fatal("a stopped frame arrived before the stop")
	}

	res, err := f.svc.StopTurn(context.Background(), f.peer, "req-1")
	if err != nil {
		t.Fatalf("StopTurn: %v", err)
	}
	if res.Outcome != bridge.StopOutcomeStopped || res.DroppedMessageIDs == nil || len(res.DroppedMessageIDs) != 0 {
		t.Fatalf("StopTurn = %+v, want stopped with an empty non-nil id list", res)
	}
	if agentpkg.SessionBusy("S1") {
		t.Fatal("the session is still busy after a stopped answer")
	}
	if got := f.lastAssistantFinish(t); got != message.FinishReasonCanceled {
		t.Fatalf("stored assistant message finish = %q, want canceled", got)
	}
	term, termAt, ok := f.relay.terminalProgress()
	if !ok || term.status != bridge.RunProgressStopped || term.failure != "" {
		t.Fatalf("terminal progress = %+v (found %v), want status stopped and no failure", term, ok)
	}
	stopped, stoppedAt, ok := f.relay.stoppedFrame()
	if !ok || stoppedAt <= termAt {
		t.Fatalf("stopped frame at %d (found %v), terminal progress at %d: it must follow the run's last frame", stoppedAt, ok, termAt)
	}
	if stoppedAt != len(f.relay.log())-1 {
		t.Fatalf("frames after the stopped frame: %+v", f.relay.log()[stoppedAt+1:])
	}
	if stopped.requestID != "req-1" || stopped.outcome != bridge.StopOutcomeStopped || stopped.ids == nil || len(stopped.ids) != 0 || stopped.sessionID != "S1" {
		t.Fatalf("stopped frame = %+v", stopped)
	}
	if f.relay.count("stopped") != 1 {
		t.Fatalf("stopped frames = %d, want exactly 1", f.relay.count("stopped"))
	}
	if sends := f.relay.Sends(); len(sends) != 0 {
		t.Fatalf("the stopped turn posted text: %+v", sends)
	}

	f.push("second question")
	waitFor(t, "the second run's answer", func() bool {
		for _, s := range f.relay.Sends() {
			if strings.Contains(s.Text, "second answer") {
				return true
			}
		}
		return false
	})
	if f.prov.callCount() != 2 {
		t.Fatalf("model calls = %d, want 2", f.prov.callCount())
	}
	waitFor(t, "the second card to close", func() bool {
		n := 0
		for _, fr := range f.relay.log() {
			if fr.kind == "progress" && fr.status == bridge.RunProgressOK {
				n++
			}
		}
		return n == 1
	})
}

// A stop during a tool call: the blocked call ends, no later tool runs, the
// card closes as stopped.
func TestStopTurn_DuringToolCall(t *testing.T) {
	first := &blockingTool{name: "blocker", started: make(chan struct{}, 1)}
	later := &blockingTool{name: "later"}
	f := newStopFixture(t, func(_ context.Context, call int) <-chan provider.ProviderEvent {
		if call == 1 {
			ch := make(chan provider.ProviderEvent, 1)
			ch <- provider.ProviderEvent{Type: provider.EventComplete, Response: &provider.ProviderResponse{
				ToolCalls: []message.ToolCall{
					{ID: "call-1", Name: "blocker", Input: "{}", Finished: true},
					{ID: "call-2", Name: "later", Input: "{}", Finished: true},
				},
				FinishReason: message.FinishReasonToolUse,
			}}
			close(ch)
			return ch
		}
		return textStream("after the stop")
	}, first, later)
	f.push("use the tools")
	recvStart(t, first.started)

	res, err := f.svc.StopTurn(context.Background(), f.peer, "req-tool")
	if err != nil || res.Outcome != bridge.StopOutcomeStopped {
		t.Fatalf("StopTurn = %+v, %v", res, err)
	}
	if later.runs.Load() != 0 {
		t.Fatal("a tool queued behind the stopped call ran")
	}
	if f.prov.callCount() != 1 {
		t.Fatalf("model calls = %d, want 1", f.prov.callCount())
	}
	if got := f.lastAssistantFinish(t); got != message.FinishReasonCanceled {
		t.Fatalf("stored assistant message finish = %q, want canceled", got)
	}
	term, termAt, ok := f.relay.terminalProgress()
	if !ok || term.status != bridge.RunProgressStopped {
		t.Fatalf("terminal progress = %+v (found %v), want stopped", term, ok)
	}
	if _, at, ok := f.relay.stoppedFrame(); !ok || at <= termAt {
		t.Fatalf("stopped frame at %d (found %v) must follow the terminal progress at %d", at, ok, termAt)
	}
	if sends := f.relay.Sends(); len(sends) != 0 {
		t.Fatalf("the stopped turn posted text: %+v", sends)
	}
	f.assertIdle(t)
}

// A run that does not end within stopWait (a model call that ignores its ctx):
// the answer is "stopping", the stopped frame comes when the run ends, with
// the outcome stopped, still after the card's last frame.
func TestStopTurn_RunThatIgnoresItsContextAnswersStopping(t *testing.T) {
	old := stopWait
	stopWait = 60 * time.Millisecond
	t.Cleanup(func() { stopWait = old })
	started := make(chan struct{}, 1)
	release := make(chan struct{})
	f := newStopFixture(t, func(ctx context.Context, call int) <-chan provider.ProviderEvent {
		if call == 1 {
			return heldStream(ctx, started, release, false)
		}
		return textStream("later answer")
	})
	f.push("first question")
	recvStart(t, started)

	res, err := f.svc.StopTurn(context.Background(), f.peer, "req-slow")
	if err != nil || res.Outcome != bridge.StopOutcomeStopping {
		t.Fatalf("StopTurn = %+v, %v; want stopping", res, err)
	}
	if f.relay.count("stopped") != 0 {
		t.Fatal("the stopped frame came before the run ended")
	}
	if !agentpkg.SessionBusy("S1") {
		t.Fatal("the run ended without being released")
	}

	close(release)
	waitFor(t, "the stopped frame", func() bool { return f.relay.count("stopped") == 1 })
	stopped, at, _ := f.relay.stoppedFrame()
	if stopped.requestID != "req-slow" || stopped.outcome != bridge.StopOutcomeStopped {
		t.Fatalf("stopped frame = %+v, want request req-slow with outcome stopped", stopped)
	}
	term, termAt, ok := f.relay.terminalProgress()
	if !ok || term.status != bridge.RunProgressStopped || at <= termAt {
		t.Fatalf("terminal progress %+v at %d (found %v), stopped frame at %d", term, termAt, ok, at)
	}
	f.assertIdle(t)
}

// Nothing running and nothing queued: the answer says so and one frame says
// the same.
func TestStopTurn_NothingRunning(t *testing.T) {
	f := newStopFixture(t, func(context.Context, int) <-chan provider.ProviderEvent { return textStream("x") })
	res, err := f.svc.StopTurn(context.Background(), f.peer, "req-idle")
	if err != nil || res.Outcome != bridge.StopOutcomeNothingRunning || res.DroppedMessageIDs == nil || len(res.DroppedMessageIDs) != 0 {
		t.Fatalf("StopTurn = %+v, %v; want nothing_running", res, err)
	}
	if stopped, _, ok := f.relay.stoppedFrame(); !ok || stopped.outcome != bridge.StopOutcomeNothingRunning || stopped.requestID != "req-idle" {
		t.Fatalf("stopped frame = %+v (found %v)", stopped, ok)
	}
	if f.prov.callCount() != 0 {
		t.Fatal("a stop on an idle session ran the model")
	}
}

func TestStopTurn_NoBinding(t *testing.T) {
	f := newStopFixture(t, func(context.Context, int) <-chan provider.ProviderEvent { return textStream("x") })
	_, err := f.svc.StopTurn(context.Background(), bridge.PeerRef{Channel: "external", Identity: "relay", PeerID: "nobody"}, "req")
	if !errors.Is(err, ErrNoBinding) {
		t.Fatalf("err = %v, want ErrNoBinding", err)
	}
	if f.relay.count("stopped") != 0 {
		t.Fatal("a stopped frame went out for an unbound peer")
	}
}

// The queues go first: input waiting in the dispatcher and in the session
// inbox is dropped and its ids returned, the run it would have started never
// starts, and the inbox keeps its delivery hook, so input pushed afterwards is
// acknowledged as before.
func TestStopTurn_DropsQueuedInputAndReturnsItsIDs(t *testing.T) {
	started := make(chan struct{}, 1)
	f := newStopFixture(t, func(ctx context.Context, call int) <-chan provider.ProviderEvent {
		if call == 1 {
			return heldStream(ctx, started, nil, true)
		}
		return textStream("should not run")
	})
	box := inbox.New(0)
	f.svc.questionRouter = &QuestionRouter{svc: f.svc, pending: map[string]*pendingQuestion{}, inbox: box}
	ctx := context.Background()

	f.push("running turn")
	recvStart(t, started)
	f.svc.dispatchBatch(ctx, "S1", bridge.Inbound{Peer: f.peer, Messages: []bridge.InboundMessage{{ID: "m1", Text: "one"}, {ID: "m2", Text: "two"}}})
	f.svc.questionRouter.EnqueueBatch(ctx, "S1", bridge.Inbound{Peer: f.peer, Messages: []bridge.InboundMessage{{ID: "m3", Text: "three"}}})
	if box.Len("S1") != 1 {
		t.Fatalf("inbox holds %d items, want 1", box.Len("S1"))
	}

	res, err := f.svc.StopTurn(ctx, f.peer, "req-drop")
	if err != nil || res.Outcome != bridge.StopOutcomeStopped {
		t.Fatalf("StopTurn = %+v, %v", res, err)
	}
	want := map[string]bool{"m1": true, "m2": true, "m3": true}
	if len(res.DroppedMessageIDs) != 3 {
		t.Fatalf("dropped ids = %v, want m1 m2 m3", res.DroppedMessageIDs)
	}
	for _, id := range res.DroppedMessageIDs {
		if !want[id] {
			t.Fatalf("unexpected dropped id %q in %v", id, res.DroppedMessageIDs)
		}
	}
	if stopped, _, ok := f.relay.stoppedFrame(); !ok || len(stopped.ids) != 3 {
		t.Fatalf("stopped frame = %+v (found %v), want the three ids", stopped, ok)
	}
	if box.Len("S1") != 0 {
		t.Fatal("the inbox still holds input after the stop")
	}
	time.Sleep(100 * time.Millisecond)
	if f.prov.callCount() != 1 {
		t.Fatalf("model calls = %d: a dropped message started a run", f.prov.callCount())
	}

	// The hook survived the drop: input pushed now is drained and acknowledged.
	f.svc.questionRouter.EnqueueBatch(ctx, "S1", bridge.Inbound{Peer: f.peer, Messages: []bridge.InboundMessage{{ID: "m4", Text: "four"}}})
	items := box.DrainAll("S1")
	if len(items) != 1 || items[0].ID != "m4" {
		t.Fatalf("drained %+v", items)
	}
	box.Delivered("S1", items)
	waitFor(t, "the acknowledgement of m4", func() bool {
		for _, fr := range f.relay.log() {
			if fr.kind == "delivered" && len(fr.ids) == 1 && fr.ids[0] == "m4" {
				return true
			}
		}
		return false
	})
}

// A pending question of the session is closed unanswered, before the cancel.
func TestStopTurn_ClosesAPendingQuestion(t *testing.T) {
	f := newStopFixture(t, func(context.Context, int) <-chan provider.ProviderEvent { return textStream("x") })
	qs := question.NewService()
	f.svc.app.Questions = qs
	f.svc.questionRouter = &QuestionRouter{svc: f.svc, pending: map[string]*pendingQuestion{}, inbox: inbox.New(0)}

	reqs := qs.Subscribe(context.Background())
	asked := make(chan error, 1)
	go func() {
		_, err := qs.Ask(context.Background(), "S1", []question.Prompt{{Question: "which?"}})
		asked <- err
	}()
	var req question.Request
	select {
	case ev := <-reqs:
		req = ev.Payload
	case <-time.After(5 * time.Second):
		t.Fatal("the question was never published")
	}
	f.svc.questionRouter.pending["S1"] = &pendingQuestion{requestID: req.ID}

	res, err := f.svc.StopTurn(context.Background(), f.peer, "req-q")
	if err != nil || res.Outcome != bridge.StopOutcomeStopped {
		t.Fatalf("StopTurn = %+v, %v; want stopped (a question was open)", res, err)
	}
	select {
	case err := <-asked:
		var unanswered *question.UnansweredError
		if !errors.As(err, &unanswered) || !strings.Contains(unanswered.Note, "stopped") {
			t.Fatalf("Ask returned %v, want an unanswered close naming the stop", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the question stayed open")
	}
	if _, still := f.svc.questionRouter.pending["S1"]; still {
		t.Fatal("the router still holds the question")
	}
}

// The order of cancelSession is kept: the queues are empty by the time the
// run is cancelled, so a waiting message cannot start a run in the window the
// cancel opens. A stub agent without cause support falls back to a plain cancel.
func TestStopTurn_DrainsQueuesBeforeTheCancel(t *testing.T) {
	ag := &cancelStubAgent{busy: map[string]bool{"S1": true}}
	svc, d := newCancelTestService(t, ag)
	if _, err := svc.store.UpsertBinding(context.Background(), store.Binding{
		ProjectID: "proj", Channel: "slack", IdentityID: "default", PeerID: "D1", SessionID: "S1",
	}); err != nil {
		t.Fatal(err)
	}
	d.pushInbound(bridge.Inbound{Peer: peerD1(), Text: "queued", MessageIDs: []string{"q1"}})
	box := inbox.New(0)
	svc.questionRouter = &QuestionRouter{svc: svc, pending: map[string]*pendingQuestion{}, inbox: box}
	box.Push("S1", nil, inbox.Item{ID: "i1", Text: "waiting"})

	var queuedAtCancel, inboxAtCancel int
	ag.onCancel = func(string) {
		queuedAtCancel = len(d.inbound)
		inboxAtCancel = box.Len("S1")
	}
	res, err := svc.StopTurn(context.Background(), peerD1(), "req-order")
	if err != nil {
		t.Fatal(err)
	}
	if queuedAtCancel != 0 || inboxAtCancel != 0 {
		t.Fatalf("at the cancel: dispatcher %d, inbox %d queued; want both drained", queuedAtCancel, inboxAtCancel)
	}
	if len(ag.cancelled) == 0 {
		t.Fatal("the run was never cancelled")
	}
	if res.Outcome != bridge.StopOutcomeStopped || len(res.DroppedMessageIDs) != 2 {
		t.Fatalf("StopTurn = %+v, want stopped with q1 and i1", res)
	}
}

// Plain /stop keeps today's behaviour: the run is cancelled without the stop's
// cause, its card closes as an error and the reply is the old text.
func TestPlainStopCommandIsUnchanged(t *testing.T) {
	started := make(chan struct{}, 1)
	f := newStopFixture(t, func(ctx context.Context, call int) <-chan provider.ProviderEvent {
		return heldStream(ctx, started, nil, true)
	})
	f.push("first question")
	recvStart(t, started)

	reply := f.svc.cmdAbort(context.Background(), bridge.Inbound{Peer: f.peer, Command: "stop"})
	if !strings.HasPrefix(reply.Text, "Aborted in-flight run on session ") || !strings.HasSuffix(reply.Text, "Send another message to continue.") {
		t.Fatalf("/stop reply = %q", reply.Text)
	}
	waitFor(t, "the card to close", func() bool { _, _, ok := f.relay.terminalProgress(); return ok })
	term, _, _ := f.relay.terminalProgress()
	if term.status != bridge.RunProgressError {
		t.Fatalf("terminal progress after /stop = %q, want error (unchanged)", term.status)
	}
	if f.relay.count("stopped") != 0 {
		t.Fatal("/stop sent a stopped frame")
	}
	f.assertIdle(t)
}

// The stopped end of a card is a normal end: its header says so, the
// structured state carries status stopped, nothing is in flight and no error
// is named.
func TestRunProgress_StoppedTerminalState(t *testing.T) {
	p := newRunProgress()
	p.toolStarted("c1", "bash", "build")
	p.toolDone("c1", "bash", "", false, "")
	p.toolStarted("c2", "grep", "")
	p.finish(progressStatusStopped)
	f := p.snapshot()
	if !f.final {
		t.Fatal("a stopped card is not final")
	}
	if !strings.HasPrefix(f.text, "■ Stopped · 1 tool call") || strings.Contains(f.text, "failed") {
		t.Fatalf("stopped card text = %q", f.text)
	}
	s := f.state
	if s.Status != bridge.RunProgressStopped || s.Running != 0 || s.CurrentTool != "" || s.ToolsDone != 1 || s.Failed != 0 || s.LastFailureReason != "" {
		t.Fatalf("stopped state = %+v", s)
	}
}

type reboundStore struct {
	store.Store
	reads int
}

func (s *reboundStore) GetBinding(context.Context, string, string, string, string) (store.Binding, error) {
	s.reads++
	if s.reads == 1 {
		return store.Binding{SessionID: "old"}, nil
	}
	return store.Binding{SessionID: "new"}, nil
}

func TestStopTurn_PoolChecksTheSessionItStops(t *testing.T) {
	f := newStopFixture(t, scriptedHold(make(chan struct{}, 1)))
	f.svc.poolMode = true
	f.svc.app.Permissions = permission.NewPermissionService()
	f.svc.app.Permissions.MarkInteractiveSession("new")
	f.svc.store = &reboundStore{Store: f.svc.store}
	box := inbox.New(0)
	f.svc.questionRouter = &QuestionRouter{svc: f.svc, inbox: box}
	box.Push("old", nil, inbox.Item{Text: "keep me"})
	_, err := f.svc.StopTurn(context.Background(), f.peer, "rebind")
	if !errors.Is(err, ErrNoBinding) || box.Len("old") != 1 {
		t.Fatalf("stop touched unowned session, err=%v, remaining=%d", err, box.Len("old"))
	}
}

func TestStoppedProgressDoesNotPublishPendingFailure(t *testing.T) {
	p := newRunProgress()
	p.toolStarted("c1", "bash", "build")
	p.toolDone("c1", "bash", "", true, "failed earlier")
	p.finish(progressStatusStopped)
	f := p.snapshot()
	if f.state.LastFailedTool != "" || f.state.LastFailureReason != "" || len(f.failureTexts) != 0 || strings.Contains(f.text, "failed") {
		t.Fatalf("stopped card leaked a failure: %+v", f)
	}
}

func TestStopTurn_ReleasesAttachmentBudgetOnStillBoundSession(t *testing.T) {
	started := make(chan struct{}, 1)
	f := newStopFixture(t, func(ctx context.Context, call int) <-chan provider.ProviderEvent {
		return heldStream(ctx, started, nil, true)
	})
	box := inbox.New(0)
	f.svc.questionRouter = &QuestionRouter{svc: f.svc, pending: map[string]*pendingQuestion{}, inbox: box}
	f.push("running")
	recvStart(t, started)
	files := []bridge.Attachment{{FileName: "file.pdf", MimeType: "application/pdf", Content: make([]byte, 32<<20)}}
	var reservations []*attachmentReservation
	for i := 0; i < 4; i++ {
		r, ok := f.svc.reserveAttachments(files)
		if !ok {
			t.Fatal("reservation refused")
		}
		reservations = append(reservations, r)
		in := bridge.Inbound{Peer: f.peer, Attachments: files, AttachmentReservation: r}
		if i < 2 {
			f.svc.dispatcherFor("S1").pushInbound(in)
		} else {
			f.svc.questionRouter.BufferInbound(context.Background(), "S1", in)
		}
	}
	if _, ok := f.svc.reserveAttachments(files); ok {
		t.Fatal("over budget admitted")
	}
	if _, err := f.svc.StopTurn(context.Background(), f.peer, "stop-files"); err != nil {
		t.Fatal(err)
	}
	if n := f.svc.attachmentBytes.Load(); n != 0 {
		t.Fatalf("budget still reserved: %d", n)
	}
	if _, err := f.svc.store.GetBinding(context.Background(), "proj", f.peer.Channel, f.peer.Identity, f.peer.PeerID); err != nil {
		t.Fatal("binding removed", err)
	}
	var next []*attachmentReservation
	for i := 0; i < 4; i++ {
		r, ok := f.svc.reserveAttachments(files)
		if !ok {
			t.Fatal("same volume refused after stop")
		}
		next = append(next, r)
	}
	for _, r := range reservations {
		r.Release()
	}
	if n := f.svc.attachmentBytes.Load(); n != 128<<20 {
		t.Fatalf("old releases affected new reservations: %d", n)
	}
	for _, r := range next {
		r.Release()
	}
	if f.relay.count("delivered") != 0 {
		t.Fatal("dropped files acknowledged")
	}
}
