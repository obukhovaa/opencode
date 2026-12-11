package message

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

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
// db.QuerierWithTx and *sql.DB, exactly as internal/app wires them. It also
// returns that *sql.DB so a test can open its own transaction against it
// (for example to hold the write lock out from under messages.Create).
func newConcurrentCreateServices(t *testing.T) (Service, session.Service, *sql.DB, func()) {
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
	return messages, sessions, sqlDB, cleanup
}

// TestConcurrentCreateUnderParallelSessionStart reproduces a parent agent
// starting several subagent sessions within a few milliseconds of each
// other. Each goroutine owns its own session and, released together by a
// start gate, creates that session row and writes a handful of Seq==0 user
// messages; the session-row INSERT is gated too, to keep the race window
// tight so a small n reproduces the failure reliably.
//
// (*service).Create's seq-allocation path is BEGIN DEFERRED: it takes a read
// snapshot at the GetMaxSeqBySession SELECT, and if another connection's
// write commits before this one's own INSERT, SQLite refuses to upgrade the
// stale snapshot and returns SQLITE_BUSY. db.WithTxRetry's budget (5
// attempts, up to ~30ms of jittered backoff) is sized for a MySQL deadlock
// that clears almost instantly, not for this, so concurrent session starts
// can exhaust it and surface "database is locked".
func TestConcurrentCreateUnderParallelSessionStart(t *testing.T) {
	const messagesPerSession = 5
	for _, n := range []int{4, 8, 16, 32} {
		n := n
		t.Run(fmt.Sprintf("goroutines=%d", n), func(t *testing.T) {
			messages, sessions, _, cleanup := newConcurrentCreateServices(t)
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

// TestCreateCancelsOnContextDeadline holds the write lock out from under
// messages.Create on the same *sql.DB and checks that a context with a short
// deadline cuts the wait at BEGIN short instead of sitting out the driver's
// one-minute busy_timeout: _txlock=immediate takes the write lock at BEGIN,
// so Create's BeginTx(ctx, nil) must return once ctx is done. Run against
// the unmodified s.db.Begin() this hangs until the busy_timeout expires.
func TestCreateCancelsOnContextDeadline(t *testing.T) {
	messages, sessions, sqlDB, cleanup := newConcurrentCreateServices(t)
	defer cleanup()

	sess, err := sessions.Create(context.Background(), "lock-holder")
	if err != nil {
		t.Fatalf("create session: %v", err)
	}

	holder, err := sqlDB.Conn(context.Background())
	if err != nil {
		t.Fatalf("conn: %v", err)
	}
	defer holder.Close()
	if _, err := holder.ExecContext(context.Background(), "BEGIN IMMEDIATE"); err != nil {
		t.Fatalf("hold write lock: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 250*time.Millisecond)
	defer cancel()

	start := time.Now()
	_, err = messages.Create(ctx, sess.ID, CreateMessageParams{
		Role:  User,
		Parts: []ContentPart{TextContent{Text: "hello"}},
	})
	elapsed := time.Since(start)

	if err == nil {
		t.Fatal("Create: expected an error while the write lock is held, got nil")
	}
	if elapsed > 5*time.Second {
		t.Errorf("Create took %s to return, want well under the 60s busy_timeout", elapsed)
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("Create err = %v, want errors.Is(err, context.DeadlineExceeded)", err)
	}

	if _, err := holder.ExecContext(context.Background(), "ROLLBACK"); err != nil {
		t.Fatalf("release write lock: %v", err)
	}

	if _, err := messages.Create(context.Background(), sess.ID, CreateMessageParams{
		Role:  User,
		Parts: []ContentPart{TextContent{Text: "hello again"}},
	}); err != nil {
		t.Errorf("Create after lock release: %v", err)
	}
}
