package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"sync"
	"testing"

	"github.com/go-sql-driver/mysql"

	mysqldb "github.com/opencode-ai/opencode/internal/db/mysql"
)

// failingDBTX is a mysqldb.DBTX whose ExecContext (the upsert) fails with
// execErrs in order, then delegates to the in-memory SQLite connection. It
// stands in for MySQL, which cannot be reached from a plain unit test.
type failingDBTX struct {
	mysqldb.DBTX
	mu       sync.Mutex
	execErrs []error
	execN    int
}

func (f *failingDBTX) ExecContext(ctx context.Context, q string, args ...interface{}) (sql.Result, error) {
	f.mu.Lock()
	f.execN++
	var err error
	if len(f.execErrs) > 0 {
		err, f.execErrs = f.execErrs[0], f.execErrs[1:]
	}
	f.mu.Unlock()
	if err != nil {
		return nil, err
	}
	return f.DBTX.ExecContext(ctx, q, args...)
}

// TestMySQLUpsertBindingRetry drives mysqlStore.UpsertBinding through an
// injected MySQL error. The SQL itself runs on SQLite, so the upsert text is
// swapped for an equivalent statement via a thin wrapper below.
func TestMySQLUpsertBindingRetry(t *testing.T) {
	deadlock := &mysql.MySQLError{Number: 1213, Message: "Deadlock found when trying to get lock; try restarting transaction"}
	lockWait := &mysql.MySQLError{Number: 1205, Message: "Lock wait timeout exceeded; try restarting transaction"}
	fatal := &mysql.MySQLError{Number: 1064, Message: "You have an error in your SQL syntax"}

	cases := []struct {
		name      string
		errs      []error
		wantExecs int
		wantErr   bool
	}{
		{"deadlock then success", []error{deadlock}, 2, false},
		{"lock wait timeout then success", []error{lockWait}, 2, false},
		{"non-retryable is not retried", []error{fatal}, 1, true},
		{"retry budget exhausted", []error{deadlock, deadlock, deadlock, deadlock, deadlock}, 5, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, conn := newTestStore(t)
			f := &failingDBTX{DBTX: sqliteUpsertShim{conn}, execErrs: tc.errs}
			s := &mysqlStore{queries: mysqldb.New(f), db: conn}

			got, err := s.UpsertBinding(context.Background(), Binding{
				ProjectID: "p", Channel: "slack", IdentityID: "i", PeerID: "peer",
			})
			if f.execN != tc.wantExecs {
				t.Fatalf("upsert attempts = %d, want %d", f.execN, tc.wantExecs)
			}
			if tc.wantErr {
				if err == nil {
					t.Fatal("expected error")
				}
				var me *mysql.MySQLError
				if !errors.As(err, &me) {
					t.Fatalf("error lost its MySQLError cause: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("UpsertBinding: %v", err)
			}
			if got.PeerID != "peer" || got.ProjectID != "p" {
				t.Fatalf("unexpected binding: %+v", got)
			}
		})
	}
}

// sqliteUpsertShim lets the MySQL-generated queries run on SQLite: it rewrites
// the MySQL-only upsert syntax into SQLite's, and passes everything else
// through unchanged.
type sqliteUpsertShim struct{ *sql.DB }

func (s sqliteUpsertShim) ExecContext(ctx context.Context, q string, args ...interface{}) (sql.Result, error) {
	return s.DB.ExecContext(ctx, `INSERT INTO bridge_sessions (project_id, channel, identity_id, peer_id, session_id, mention_handle, mention_consumed_at, created_at, updated_at)
VALUES (?, ?, ?, ?, ?, ?, NULL, strftime('%s','now'), strftime('%s','now'))
ON CONFLICT (project_id, channel, identity_id, peer_id) DO UPDATE SET
  session_id = excluded.session_id, mention_handle = excluded.mention_handle,
  mention_consumed_at = NULL, updated_at = strftime('%s','now')`, args...)
}

// A failing query parameter lets database/sql return a *sql.Row carrying a
// retryable read error after the autocommit write has already succeeded.
type readTimeout struct{}

func (readTimeout) Value() (driver.Value, error) {
	return nil, &mysql.MySQLError{Number: 1205, Message: "read timeout"}
}

type failedReadback struct{ sqliteUpsertShim }

func (s failedReadback) QueryRowContext(ctx context.Context, _ string, _ ...any) *sql.Row {
	return s.DB.QueryRowContext(ctx, "SELECT ?", readTimeout{})
}

func TestMySQLUpsertBindingNeverReplaysCommittedWrite(t *testing.T) {
	_, conn := newTestStore(t)
	f := &failingDBTX{DBTX: failedReadback{sqliteUpsertShim{conn}}}
	store := &mysqlStore{queries: mysqldb.New(f), db: conn}
	_, err := store.UpsertBinding(context.Background(), Binding{
		ProjectID: "p", Channel: "slack", IdentityID: "i", PeerID: "peer",
	})
	var me *mysql.MySQLError
	if !errors.As(err, &me) || me.Number != 1205 || f.execN != 1 {
		t.Fatalf("want read timeout after one write, got %v after %d writes", err, f.execN)
	}
}
