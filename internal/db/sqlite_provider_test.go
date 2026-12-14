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

// TestSlashPathToDSN is table-driven over already-absolute, slash-form paths
// and checks the DSN string slashPathToDSN builds from each, without going
// through filepath.Abs — so a UNC case ("//host/share/...") can be checked on
// any OS without touching a real share.
func TestSlashPathToDSN(t *testing.T) {
	cases := []struct {
		name string
		path string
		want string
	}{
		{"posix", "/tmp/data/opencode.db", "file:/tmp/data/opencode.db?_txlock=immediate"},
		{"windows drive", "C:/Users/alex/data/opencode.db", "file:C:/Users/alex/data/opencode.db?_txlock=immediate"},
		{"unc share", "//host/share/data/opencode.db", "file:////host/share/data/opencode.db?_txlock=immediate"},
		{"metacharacters", "/tmp/da ta%?#dir/opencode.db", "file:/tmp/da%20ta%25%3F%23dir/opencode.db?_txlock=immediate"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := slashPathToDSN(tc.path); got != tc.want {
				t.Errorf("slashPathToDSN(%q) = %q, want %q", tc.path, got, tc.want)
			}
		})
	}
}
