package agent

import (
	"context"
	"database/sql"
	"github.com/opencode-ai/opencode/internal/config"
	"github.com/opencode-ai/opencode/internal/inbox"
	"github.com/opencode-ai/opencode/internal/langfuse"
	"github.com/opencode-ai/opencode/internal/llm/provider"
	"github.com/opencode-ai/opencode/internal/llm/tools"
	"github.com/opencode-ai/opencode/internal/message"
	"github.com/opencode-ai/opencode/internal/question"
	"github.com/stretchr/testify/require"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestAttachmentInboxPersistsFilesOnlyAndReleases(t *testing.T) {
	sid := t.Name()
	box := inbox.Default()
	t.Cleanup(func() { box.Clear(sid) })
	var releases atomic.Int32
	var once sync.Once
	box.Push(sid, nil, inbox.Item{Attachments: []inbox.Attachment{{Name: "report.pdf", MIMEType: "application/pdf", Data: []byte("pdf")}}, Release: func() { once.Do(func() { releases.Add(1) }) }})
	a := &agent{messages: newMemMessages()}
	msgs := a.drainInbox(context.Background(), sid)
	require.Len(t, msgs, 1)
	require.EqualValues(t, 1, releases.Load())
	require.Len(t, msgs[0].Parts, 2)
	require.Contains(t, msgs[0].Parts[0].(message.TextContent).Text, "report.pdf")
	require.Equal(t, []byte("pdf"), msgs[0].Parts[1].(message.BinaryContent).Data)
	require.Empty(t, a.drainInbox(context.Background(), sid))
	require.EqualValues(t, 1, releases.Load())
}

type attachmentFollowupTool struct {
	tools.BaseTool
	followup *question.FollowUp
	session  string
}

func (t *attachmentFollowupTool) Run(context.Context, tools.ToolCall) (tools.ToolResponse, error) {
	inbox.Default().Push(t.session, nil, inbox.Item{Text: "later queued input"})
	r := tools.NewTextResponse("answer recorded")
	r.FollowUp = t.followup
	return r, nil
}
func TestAttachmentFollowUpStoredAfterToolBeforeInbox(t *testing.T) {
	withFreshTaskRegistry(t)
	sid := t.Name()
	t.Cleanup(func() { inbox.Default().Clear(sid) })
	p := &recordingProvider{scriptedProvider: &scriptedProvider{respond: func(call int, _ bool) *provider.ProviderResponse {
		if call == 1 {
			return countToolTurn("question-call")
		}
		return endTurn()
	}}}
	a := newInboxLoopAgent(t, p, func() {})
	var releases atomic.Int32
	f := &question.FollowUp{Text: "The user sent these files with their answer.", Attachments: []inbox.Attachment{{Name: "book.pdf", MIMEType: "application/pdf", Data: []byte("pdf")}}, Release: func() { releases.Add(1) }}
	ch := make(chan tools.BaseTool, 1)
	ch <- &attachmentFollowupTool{BaseTool: &countingTool{run: func() {}}, followup: f, session: sid}
	close(ch)
	a.toolsCh = ch
	result := a.processGeneration(context.Background(), sid, "start", 0, nil, RunOptions{NonInteractive: true})
	require.NoError(t, result.Error)
	req := p.request(2)
	require.GreaterOrEqual(t, len(req), 3)
	last := req[len(req)-3:]
	require.Equal(t, message.Tool, last[0].Role)
	require.Equal(t, message.User, last[1].Role)
	require.Contains(t, last[1].Content().String(), "The user sent these files")
	require.Len(t, last[1].BinaryContent(), 1)
	require.Equal(t, "later queued input", last[2].Content().String())
	require.EqualValues(t, 1, releases.Load())
}

type deliveryTestMessages struct{ *memMessages }

func (m deliveryTestMessages) Get(_ context.Context, id string) (message.Message, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	v, ok := m.byID[id]
	if !ok {
		return message.Message{}, sql.ErrNoRows
	}
	return v, nil
}
func (m deliveryTestMessages) Create(ctx context.Context, sid string, p message.CreateMessageParams) (message.Message, error) {
	v, e := m.memMessages.Create(ctx, sid, p)
	if e != nil || p.ID == "" {
		return v, e
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.byID, v.ID)
	v.ID = p.ID
	m.byID[v.ID] = v
	ids := m.bySession[sid]
	ids[len(ids)-1] = v.ID
	return v, nil
}
func TestAttachmentDurableInputCallbackAndReplay(t *testing.T) {
	withFreshTaskRegistry(t)
	sid := t.Name()
	p := &recordingProvider{scriptedProvider: &scriptedProvider{respond: func(int, bool) *provider.ProviderResponse { return endTurn() }}}
	a := newInboxLoopAgent(t, p, func() {})
	store := deliveryTestMessages{newMemMessages()}
	a.messages = store
	var callbacks atomic.Int32
	options := RunOptions{DeliveryMessageID: "frozen-delivery", InputStored: func() {
		v, e := store.Get(context.Background(), "frozen-delivery")
		require.NoError(t, e)
		require.Len(t, v.BinaryContent(), 1)
		callbacks.Add(1)
	}}
	parts := message.AttachmentParts(message.Attachment{FileName: "a.pdf", MimeType: "application/pdf", Content: []byte("pdf")})
	result := a.processGeneration(context.Background(), sid, "input", 0, parts, options)
	require.NoError(t, result.Error)
	result = a.processGeneration(context.Background(), sid, "input", 0, parts, options)
	require.NoError(t, result.Error)
	msgs, e := store.List(context.Background(), sid)
	require.NoError(t, e)
	count := 0
	for _, m := range msgs {
		count += len(m.BinaryContent())
	}
	require.Equal(t, 1, count)
	require.EqualValues(t, 2, callbacks.Load())
}

func TestAttachmentMediaEnsuredAtActualModelBoundaries(t *testing.T) {
	withFreshTaskRegistry(t)
	loadConfigIn(t, t.TempDir())
	sid := t.Name()
	t.Cleanup(func() { inbox.Default().Clear(sid) })
	config.Get().Telemetry = &config.TelemetryConfig{Media: &config.MediaTelemetryConfig{Enabled: true, Agents: []string{"coder"}}, Generations: &config.GenerationTelemetryConfig{Enabled: true, LogInput: []string{"*"}}}
	var registrations atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/public/media" {
			registrations.Add(1)
			io.WriteString(w, `{"mediaId":"media","uploadUrl":null}`)
			return
		}
		w.WriteHeader(200)
	}))
	defer server.Close()
	langfuse.Init("fixture-public", "fixture-secret", server.URL, "")
	defer func() { langfuse.ShutdownGlobal(); langfuse.Init("", "", "", "") }()
	p := &recordingProvider{scriptedProvider: &scriptedProvider{respond: func(call int, _ bool) *provider.ProviderResponse {
		require.EqualValues(t, call, registrations.Load())
		if call == 1 {
			return countToolTurn("enqueue")
		}
		return endTurn()
	}}}
	a := newInboxLoopAgent(t, p, func() {
		inbox.Default().Push(sid, nil, inbox.Item{Attachments: []inbox.Attachment{{Name: "later.csv", MIMEType: "text/csv", Data: []byte("later")}}})
	})
	parts := message.AttachmentParts(message.Attachment{FileName: "first.pdf", MimeType: "application/pdf", Content: []byte("first")})
	res := a.processGeneration(context.Background(), sid, "caption", 0, parts, RunOptions{NonInteractive: true})
	require.NoError(t, res.Error)
	require.EqualValues(t, 2, registrations.Load())
	require.Equal(t, []byte("first"), p.request(1)[0].BinaryContent()[0].Data)
}

func TestAttachmentMediaFailureRetriesOnNextRunOnly(t *testing.T) {
	withFreshTaskRegistry(t)
	loadConfigIn(t, t.TempDir())
	sid := t.Name()
	config.Get().Telemetry = &config.TelemetryConfig{Media: &config.MediaTelemetryConfig{Enabled: true, Agents: []string{"coder"}}, Generations: &config.GenerationTelemetryConfig{Enabled: true, LogInput: []string{"*"}}}
	var registrations atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/public/media" {
			registrations.Add(1)
			w.WriteHeader(503)
			return
		}
		w.WriteHeader(200)
	}))
	defer server.Close()
	langfuse.Init("fixture-public", "fixture-secret", server.URL, "")
	defer func() { langfuse.ShutdownGlobal(); langfuse.Init("", "", "", "") }()
	p := &recordingProvider{scriptedProvider: &scriptedProvider{respond: func(call int, _ bool) *provider.ProviderResponse {
		if call <= 2 {
			require.EqualValues(t, 1, registrations.Load())
		} else {
			require.EqualValues(t, 2, registrations.Load())
		}
		if call == 1 {
			return countToolTurn("work")
		}
		return endTurn()
	}}}
	a := newInboxLoopAgent(t, p, func() {})
	parts := message.AttachmentParts(message.Attachment{FileName: "first.pdf", MimeType: "application/pdf", Content: []byte("first")})
	res := a.processGeneration(context.Background(), sid, "caption", 0, parts, RunOptions{NonInteractive: true})
	require.NoError(t, res.Error)
	require.EqualValues(t, 1, registrations.Load())
	res = a.processGeneration(context.Background(), sid, "next turn", 0, nil, RunOptions{NonInteractive: true})
	require.NoError(t, res.Error)
	require.EqualValues(t, 2, registrations.Load())
}

func TestAttachmentMediaBudgetIncludesNewlyDrainedFiles(t *testing.T) {
	withFreshTaskRegistry(t)
	loadConfigIn(t, t.TempDir())
	sid := t.Name()
	t.Cleanup(func() { inbox.Default().Clear(sid) })
	config.Get().Telemetry = &config.TelemetryConfig{Media: &config.MediaTelemetryConfig{Enabled: true, Agents: []string{"coder"}, UploadTimeoutSeconds: 1}, Generations: &config.GenerationTelemetryConfig{Enabled: true, LogInput: []string{"*"}}}
	var registrations atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/public/media" {
			registrations.Add(1)
			select {
			case <-time.After(750 * time.Millisecond):
				w.WriteHeader(503)
			case <-r.Context().Done():
			}
			return
		}
		w.WriteHeader(200)
	}))
	defer server.Close()
	langfuse.Init("fixture-public", "fixture-secret", server.URL, "")
	defer func() { langfuse.ShutdownGlobal(); langfuse.Init("", "", "", "") }()
	p := &recordingProvider{scriptedProvider: &scriptedProvider{respond: func(call int, _ bool) *provider.ProviderResponse {
		if call == 1 {
			return countToolTurn("new-file")
		}
		return endTurn()
	}}}
	a := newInboxLoopAgent(t, p, func() {
		inbox.Default().Push(sid, nil, inbox.Item{Attachments: []inbox.Attachment{{Name: "later.csv", MIMEType: "text/csv", Data: []byte("later")}}})
	})
	parts := message.AttachmentParts(message.Attachment{FileName: "first.pdf", MimeType: "application/pdf", Content: []byte("first")})
	started := time.Now()
	res := a.processGeneration(context.Background(), sid, "caption", 0, parts, RunOptions{NonInteractive: true})
	elapsed := time.Since(started)
	require.NoError(t, res.Error)
	require.EqualValues(t, 2, registrations.Load())
	require.Less(t, elapsed, 1350*time.Millisecond, "new input must share the first upload's remaining allowance")
}
