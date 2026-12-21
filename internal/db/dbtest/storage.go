// Package dbtest provides isolated persistence fixtures for the E2E drivers.
package dbtest

import (
	"database/sql"
	"os"
	"testing"

	"github.com/pressly/goose/v3"

	"github.com/opencode-ai/opencode/internal/config"
	"github.com/opencode-ai/opencode/internal/db"
)

// Open uses a fresh SQLite file unless the runner also supplied a disposable
// test DSN. Never migrate an ambient developer database during go test.
func Open(t *testing.T) (db.Provider, *sql.DB) {
	t.Helper()
	var provider db.Provider = db.NewSQLiteProvider(t.TempDir())
	cfg := config.Get()
	if cfg != nil && cfg.SessionProvider.Type == config.ProviderMySQL {
		if dsn := os.Getenv("TEST_MYSQL_DSN"); dsn == "" || dsn != cfg.SessionProvider.MySQL.DSN {
			t.Fatal("MySQL fixture requires a matching TEST_MYSQL_DSN")
		}
		provider = db.NewMySQLProvider(cfg.SessionProvider.MySQL)
	}
	conn, err := provider.Connect()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	goose.SetBaseFS(db.FS)
	if err := goose.SetDialect(provider.Dialect()); err != nil {
		t.Fatal(err)
	}
	if err := goose.Up(conn, "migrations/"+string(provider.Type())); err != nil {
		t.Fatal(err)
	}
	return provider, conn
}
