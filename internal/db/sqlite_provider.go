package db

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	_ "github.com/ncruces/go-sqlite3/driver"
	_ "github.com/ncruces/go-sqlite3/embed"

	"github.com/opencode-ai/opencode/internal/config"
	"github.com/opencode-ai/opencode/internal/logging"
)

// SQLiteProvider implements the Provider interface for SQLite databases.
type SQLiteProvider struct {
	dataDir string
}

// NewSQLiteProvider creates a new SQLite provider instance.
func NewSQLiteProvider(dataDir string) *SQLiteProvider {
	return &SQLiteProvider{
		dataDir: dataDir,
	}
}

// Connect establishes a connection to the SQLite database.
func (p *SQLiteProvider) Connect() (*sql.DB, error) {
	if p.dataDir == "" {
		return nil, fmt.Errorf("data directory is not set")
	}

	if err := os.MkdirAll(p.dataDir, 0o700); err != nil {
		return nil, fmt.Errorf("failed to create data directory: %w", err)
	}

	dbPath := filepath.Join(p.dataDir, "opencode.db")

	dsn, err := sqliteDSN(dbPath)
	if err != nil {
		return nil, fmt.Errorf("failed to build database DSN: %w", err)
	}

	// Open the SQLite database
	db, err := sql.Open("sqlite3", dsn)
	if err != nil {
		return nil, fmt.Errorf("failed to open database: %w", err)
	}

	// Verify connection
	if err = db.Ping(); err != nil {
		db.Close()
		return nil, fmt.Errorf("failed to connect to database: %w", err)
	}

	// Set pragmas for better performance
	pragmas := []string{
		"PRAGMA foreign_keys = ON;",
		"PRAGMA journal_mode = WAL;",
		"PRAGMA page_size = 4096;",
		"PRAGMA cache_size = -8000;",
		"PRAGMA synchronous = NORMAL;",
	}

	for _, pragma := range pragmas {
		if _, err = db.Exec(pragma); err != nil {
			logging.Error("Failed to set pragma", pragma, err)
		} else {
			logging.Debug("Set pragma", "pragma", pragma)
		}
	}

	return db, nil
}

// sqliteDSN builds a "file:" URI DSN for dbPath with "_txlock=immediate".
//
// By default the driver opens every transaction BEGIN DEFERRED: it takes a
// read snapshot at the first SELECT and upgrades to a write lock at the first
// INSERT. If another connection commits in between, SQLite refuses to upgrade
// the stale snapshot and returns SQLITE_BUSY at once; the busy handler, and so
// the driver's busy_timeout, is never consulted. message.Create's
// SELECT MAX(seq) then INSERT has exactly this shape, so sessions that start
// within milliseconds of each other (several task subagents launched in one
// step) exhaust WithTxRetry and fail with "database is locked" (see
// internal/message/concurrent_create_test.go). "_txlock=immediate" takes the
// write lock at BEGIN, where busy_timeout does apply, so writers queue. A
// transaction opened with sql.TxOptions{ReadOnly: true} stays deferred.
//
// The driver reads "_txlock" only from a "file:" URI, so the path is
// percent-encoded rather than concatenated: a data directory may contain a
// space, %, ? or #. No "_pragma" is set, which keeps the driver's default
// one-minute busy_timeout. A Windows path is written "file:C:/...": the
// driver's SQLite is a WASM build and does not strip the leading slash of
// "file:///C:/...". A UNC data directory (filepath.Abs("\\\\host\\share\\x")
// slash-formed to "//host/share/x") instead needs four slashes,
// "file:////host/share/x": with only two, SQLite's "file:" parser reads
// "host" as a URI authority and refuses to open it. A writer that cannot
// take the write lock at BEGIN now waits up to the busy timeout instead of
// failing immediately (see the transaction sites, which pass their caller's
// context to BeginTx so that wait can be cancelled).
func sqliteDSN(dbPath string) (string, error) {
	abs, err := filepath.Abs(dbPath)
	if err != nil {
		return "", fmt.Errorf("failed to resolve absolute path for %q: %w", dbPath, err)
	}
	return slashPathToDSN(filepath.ToSlash(abs)), nil
}

// slashPathToDSN turns an already-absolute, slash-form path into the "file:"
// URI DSN described above. Split out from sqliteDSN so the UNC and
// percent-encoding cases can be tested as plain strings on any OS, without
// filepath.Abs resolving against a real filesystem.
func slashPathToDSN(urlPath string) string {
	scheme := "file:"
	if strings.HasPrefix(urlPath, "//") {
		// A UNC path ("//host/share/x"): "file://host/share/x" would be
		// parsed as authority "host", so an extra slash is needed to keep
		// "host" part of the path instead.
		scheme = "file://"
	}
	return scheme + encodeURIPathChars(urlPath) + "?_txlock=immediate"
}

// encodeURIPathChars percent-encodes exactly the characters that would
// otherwise be misread by a "file:" URI parser — %, which must be escaped
// first so it is never read back as the start of another escape; ? and #,
// which else end the path early (query string / fragment); and space, which
// a bare (non-percent-encoded) URI must not contain. "/" and ":" (the
// Windows drive-letter separator) are left alone: they are path structure,
// not data to hide from the parser.
func encodeURIPathChars(path string) string {
	replacer := strings.NewReplacer(
		"%", "%25",
		"?", "%3F",
		"#", "%23",
		" ", "%20",
	)
	return replacer.Replace(path)
}

// Type returns the provider type.
func (p *SQLiteProvider) Type() config.ProviderType {
	return config.ProviderSQLite
}

// Dialect returns the SQL dialect name for migrations.
func (p *SQLiteProvider) Dialect() string {
	return "sqlite3"
}
