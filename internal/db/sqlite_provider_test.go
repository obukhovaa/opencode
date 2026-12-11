package db

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// TestSQLiteDSN_PathSafety is table-driven over data directory names that
// contain characters a naive "file:" + path concatenation would mishandle:
// a space, and the three URI metacharacters SQLite's "file:" scheme parses
// specially (%, ?, #). sqliteDSN must percent-encode the path so these
// characters stay part of the path, and the resulting DSN must actually open
// a working database — this test proves it end to end by writing a row,
// closing, and reopening the same directory.
func TestSQLiteDSN_PathSafety(t *testing.T) {
	cases := []struct {
		name       string
		dirSeg     string
		skipOnGOOS string // "?" is not a legal character in an NTFS path at all
	}{
		{"space", "data dir", ""},
		{"percent", "data%dir", ""},
		{"question mark", "data?dir", "windows"},
		{"hash", "data#dir", ""},
		{"all of them", "da ta%?#dir", "windows"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.skipOnGOOS == runtime.GOOS {
				t.Skipf("%q is not a legal character in a %s path", "?", runtime.GOOS)
			}
			dataDir := filepath.Join(t.TempDir(), tc.dirSeg)
			if err := os.MkdirAll(dataDir, 0o700); err != nil {
				t.Fatalf("mkdir %q: %v", dataDir, err)
			}

			provider := NewSQLiteProvider(dataDir)
			conn, err := provider.Connect()
			if err != nil {
				t.Fatalf("Connect: %v", err)
			}
			if _, err := conn.Exec(`CREATE TABLE IF NOT EXISTS probe (id INTEGER PRIMARY KEY, val TEXT)`); err != nil {
				conn.Close()
				t.Fatalf("create table: %v", err)
			}
			if _, err := conn.Exec(`INSERT INTO probe (val) VALUES (?)`, "hello"); err != nil {
				conn.Close()
				t.Fatalf("insert: %v", err)
			}
			if err := conn.Close(); err != nil {
				t.Fatalf("close: %v", err)
			}

			// Reopen the same directory and confirm the row survived — this
			// fails if the first Connect actually wrote somewhere else (a
			// misparsed DSN silently opening the wrong, or an in-memory, file).
			reopened, err := NewSQLiteProvider(dataDir).Connect()
			if err != nil {
				t.Fatalf("reconnect: %v", err)
			}
			defer reopened.Close()

			var val string
			if err := reopened.QueryRow(`SELECT val FROM probe LIMIT 1`).Scan(&val); err != nil {
				t.Fatalf("select after reopen: %v", err)
			}
			if val != "hello" {
				t.Errorf("val = %q, want %q", val, "hello")
			}

			if _, err := os.Stat(filepath.Join(dataDir, "opencode.db")); err != nil {
				t.Errorf("expected opencode.db in %q: %v", dataDir, err)
			}
		})
	}
}

// TestSQLiteDSN_HasImmediateTxLockNoPragma checks the DSN shape directly:
// "_txlock=immediate" must be present (that is the fix), and "_pragma" must
// be absent, because github.com/ncruces/go-sqlite3's driver only keeps its
// default one-minute busy_timeout when the DSN carries no "_pragma" param.
func TestSQLiteDSN_HasImmediateTxLockNoPragma(t *testing.T) {
	dsn, err := sqliteDSN(filepath.Join(t.TempDir(), "opencode.db"))
	if err != nil {
		t.Fatalf("sqliteDSN: %v", err)
	}
	if !strings.HasPrefix(dsn, "file:") {
		t.Fatalf("dsn = %q, want a file: URI", dsn)
	}
	if !strings.Contains(dsn, "_txlock=immediate") {
		t.Errorf("dsn = %q, want _txlock=immediate", dsn)
	}
	if strings.Contains(dsn, "_pragma") {
		t.Errorf("dsn = %q, must not set _pragma (would disable the driver's default busy_timeout)", dsn)
	}
}

// TestSQLiteProvider_PragmasStillApply guards against the DSN change
// silently breaking the PRAGMA statements Connect runs after opening: WAL
// mode and foreign keys must still be in effect on the resulting connection.
func TestSQLiteProvider_PragmasStillApply(t *testing.T) {
	conn, err := NewSQLiteProvider(t.TempDir()).Connect()
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	defer conn.Close()

	var journalMode string
	if err := conn.QueryRow(`PRAGMA journal_mode`).Scan(&journalMode); err != nil {
		t.Fatalf("PRAGMA journal_mode: %v", err)
	}
	if !strings.EqualFold(journalMode, "wal") {
		t.Errorf("journal_mode = %q, want wal", journalMode)
	}

	var foreignKeys int
	if err := conn.QueryRow(`PRAGMA foreign_keys`).Scan(&foreignKeys); err != nil {
		t.Fatalf("PRAGMA foreign_keys: %v", err)
	}
	if foreignKeys != 1 {
		t.Errorf("foreign_keys = %d, want 1", foreignKeys)
	}
}
