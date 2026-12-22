package flow

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"

	_ "github.com/ncruces/go-sqlite3/driver"
	_ "github.com/ncruces/go-sqlite3/embed"

	"github.com/opencode-ai/opencode/internal/config"
	"github.com/opencode-ai/opencode/internal/db"
	"github.com/opencode-ai/opencode/internal/message"
	"github.com/opencode-ai/opencode/internal/session"
)

func newForkTestService(t *testing.T) (*service, session.Service, message.Service) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", home)
	config.Reset()
	t.Cleanup(config.Reset)
	if _, err := config.Load(home, false); err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	dsn := "file:" + filepath.Join(t.TempDir(), "fork.db") + "?_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)"
	conn, err := sql.Open("sqlite3", dsn)
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	conn.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = conn.Close() })
	migrate(t, conn, "sqlite3", "migrations/sqlite")
	q := db.NewQuerier(conn)
	sessions := session.NewService(q, "proj")
	messages := message.NewService(q, conn)
	return NewService(sessions, messages, q, &stubPermissions{}, &stubAgentFactory{agent: newStubAgent()}).(*service), sessions, messages
}

func addText(t *testing.T, messages message.Service, sessionID string, role message.MessageRole, text string) message.Message {
	t.Helper()
	msg, err := messages.Create(context.Background(), sessionID, message.CreateMessageParams{
		Role:  role,
		Parts: []message.ContentPart{message.TextContent{Text: text}},
	})
	if err != nil {
		t.Fatalf("create message: %v", err)
	}
	return msg
}

func forkStep(t *testing.T, svc *service, parentID, childID string) {
	t.Helper()
	step := Step{ID: "child", Session: StepSession{Fork: true}}
	if _, err := svc.resolveSession(context.Background(), step, childID, "root", &FlowState{SessionID: parentID}); err != nil {
		t.Fatalf("resolveSession: %v", err)
	}
}

func TestForkOfCompactedStepStartsFromTheSummary(t *testing.T) {
	ctx := context.Background()
	svc, sessions, messages := newForkTestService(t)
	if _, err := sessions.CreateFlowSession(ctx, "parent", "root", "parent"); err != nil {
		t.Fatalf("create parent: %v", err)
	}
	addText(t, messages, "parent", message.User, "read the catalog")
	addText(t, messages, "parent", message.Assistant, "a very long answer")
	summary := addText(t, messages, "parent", message.Assistant, "SUMMARY")
	addText(t, messages, "parent", message.User, "after the summary")
	if _, err := sessions.RecordCompaction(ctx, "parent", session.CompactionUpdate{
		SummaryMessageID: summary.ID,
		UsageUpdate:      session.UsageUpdate{PromptTokens: 700, CompletionTokens: 100, AddPromptTokens: 1300, AddCompletionTokens: 300, AddCost: 1.5},
	}); err != nil {
		t.Fatalf("record compaction: %v", err)
	}

	forkStep(t, svc, "parent", "child")

	child, err := sessions.Get(ctx, "child")
	if err != nil {
		t.Fatalf("get child: %v", err)
	}
	if child.SummaryMessageID == "" {
		t.Fatal("fork has no summary marker: its agent would send the full pre-compaction history")
	}
	if child.SummaryMessageID == summary.ID {
		t.Fatal("fork points at the parent's summary message, which is not in its own history")
	}
	copied, err := messages.List(ctx, "child")
	if err != nil {
		t.Fatalf("list child: %v", err)
	}
	if len(copied) != 4 {
		t.Fatalf("fork has %d messages, want all 4 of the parent's", len(copied))
	}
	if copied[2].ID != child.SummaryMessageID || copied[2].Content().Text != "SUMMARY" {
		t.Fatalf("fork's summary marker %s is not its copy of the summary (third message %s %q)", child.SummaryMessageID, copied[2].ID, copied[2].Content().Text)
	}
	if child.Cost != 0 || child.PromptTokens != 0 || child.CompletionTokens != 0 || child.TotalPromptTokens != 0 || child.TotalCompletionTokens != 0 {
		t.Fatalf("fork inherited parent usage: %+v", child)
	}
	forkStep(t, svc, "child", "grandchild")
	grandchild, err := sessions.Get(ctx, "grandchild")
	if err != nil {
		t.Fatal(err)
	}
	next, err := messages.List(ctx, grandchild.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(next) != 4 || next[2].ID != grandchild.SummaryMessageID || grandchild.SummaryMessageID == child.SummaryMessageID || next[3].Content().Text != "after the summary" {
		t.Fatalf("second fork lost its local summary or tail: marker %q, messages %d", grandchild.SummaryMessageID, len(next))
	}

}

func TestForkOfUncompactedStepHasNoSummary(t *testing.T) {
	ctx := context.Background()
	svc, sessions, messages := newForkTestService(t)
	if _, err := sessions.CreateFlowSession(ctx, "parent", "root", "parent"); err != nil {
		t.Fatalf("create parent: %v", err)
	}
	addText(t, messages, "parent", message.User, "question")
	addText(t, messages, "parent", message.Assistant, "answer")

	forkStep(t, svc, "parent", "child")

	child, err := sessions.Get(ctx, "child")
	if err != nil {
		t.Fatalf("get child: %v", err)
	}
	if child.SummaryMessageID != "" {
		t.Fatalf("fork of an uncompacted step has summary marker %s", child.SummaryMessageID)
	}
	copied, err := messages.List(ctx, "child")
	if err != nil {
		t.Fatalf("list child: %v", err)
	}
	if len(copied) != 2 {
		t.Fatalf("fork has %d messages, want 2", len(copied))
	}
}
