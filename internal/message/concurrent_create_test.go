package message

import (
	"context"
	"database/sql"
	"fmt"
	"sync"
	"testing"

	"github.com/pressly/goose/v3"

	"github.com/opencode-ai/opencode/internal/db"
	"github.com/opencode-ai/opencode/internal/session"
)

// sqliteQuerier adapts *db.Queries to db.QuerierWithTx without going through
// db.NewQuerier, which reads the global config singleton (nil in a package
// test binary that never calls config.Load) — the same local pattern as
// db's own unexported queriesWrapper.
type sqliteQuerier struct{ *db.Queries }

func (q *sqliteQuerier) WithTx(tx *sql.Tx) db.QuerierWithTx {
	return &sqliteQuerier{Queries: q.Queries.WithTx(tx)}
}

// newConcurrentCreateServices builds a message.Service and a session.Service
// backed by a real, migrated SQLite database in a temp dir, mirroring an
// agent start: session.NewService and message.NewService share the same
// db.QuerierWithTx and *sql.DB, exactly as internal/app wires them.
func newConcurrentCreateServices(t *testing.T) (Service, session.Service, func()) {
	t.Helper()
	provider := db.NewSQLiteProvider(t.TempDir())
	sqlDB, err := provider.Connect()
	if err != nil {
		t.Fatalf("connect sqlite: %v", err)
	}
	goose.SetBaseFS(db.FS)
	if err := goose.SetDialect("sqlite3"); err != nil {
		t.Fatalf("goose dialect: %v", err)
	}
	if err := goose.Up(sqlDB, "migrations/sqlite"); err != nil {
		t.Fatalf("goose up: %v", err)
	}
	q := &sqliteQuerier{Queries: db.New(sqlDB)}
	sessions := session.NewService(q, "concurrent-create-test")
	messages := NewService(q, sqlDB)
	cleanup := func() {
		messages.Shutdown()
		_ = sqlDB.Close()
	}
	return messages, sessions, cleanup
}

// TestConcurrentCreateUnderParallelSessionStart reproduces a parent agent
// starting several subagent sessions within a few milliseconds of each
// other. Each goroutine owns its own session and, released together by a
// start gate, creates that session row and then writes a handful of Seq==0
// user messages — the session-row INSERT is gated too, because production
// showed the failure at just four concurrent starts, and the tighter the
// race window the more reliably a small n reproduces it here.
//
// On SQLite, (*service).Create's seq-allocation path is BEGIN DEFERRED: it
// takes its read snapshot at the GetMaxSeqBySession SELECT, and if another
// connection's session-creation or message-creation write commits before
// this one reaches its own INSERT, SQLite refuses to upgrade the now-stale
// snapshot and returns SQLITE_BUSY (confirmed by inspecting the extended
// error code under this exact test: BUSY_SNAPSHOT and plain BUSY, observed
// 80-200ms after the start gate opened — never BUSY_TIMEOUT, so the
// driver's one-minute busy timeout is never in play here). db.WithTxRetry's
// whole budget (5 attempts, up to ~30ms of jittered backoff, plus the work
// itself) is tuned for a MySQL deadlock that clears almost instantly, not
// for this; concurrent session starts can exhaust it and surface "database
// is locked" to the caller, matching the production log line verbatim.
//
// Measured on this machine (go test -count=20, unmodified tree): goroutines=4
// failed 2/20 runs, goroutines=8 failed 14/20, and goroutines=16 and
// goroutines=32 failed all 20/20 — all with the exact "database is locked"
// text production logged.
func TestConcurrentCreateUnderParallelSessionStart(t *testing.T) {
	const messagesPerSession = 5
	for _, n := range []int{4, 8, 16, 32} {
		n := n
		t.Run(fmt.Sprintf("goroutines=%d", n), func(t *testing.T) {
			messages, sessions, cleanup := newConcurrentCreateServices(t)
			defer cleanup()
			ctx := context.Background()

			var start sync.WaitGroup
			start.Add(1)
			var wg sync.WaitGroup
			errs := make([]error, n)
			for i := 0; i < n; i++ {
				i := i
				wg.Add(1)
				go func() {
					defer wg.Done()
					start.Wait() // released together, like subagent sessions starting within ~10ms
					sess, err := sessions.Create(ctx, fmt.Sprintf("subagent-%d", i))
					if err != nil {
						errs[i] = fmt.Errorf("create session: %w", err)
						return
					}
					for j := 0; j < messagesPerSession; j++ {
						if _, err := messages.Create(ctx, sess.ID, CreateMessageParams{
							Role:  User,
							Parts: []ContentPart{TextContent{Text: "hello"}},
						}); err != nil {
							errs[i] = fmt.Errorf("create message %d: %w", j, err)
							return
						}
					}
				}()
			}
			start.Done()
			wg.Wait()

			for i, err := range errs {
				if err != nil {
					t.Errorf("goroutine %d: %v", i, err)
				}
			}
		})
	}
}
