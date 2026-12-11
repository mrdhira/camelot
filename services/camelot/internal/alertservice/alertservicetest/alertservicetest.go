// Package alertservicetest builds the real alert service on an in-memory
// database, for the tests of the service, the handlers and the MCP server.
package alertservicetest

import (
	"context"
	"database/sql"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	"github.com/mrdhira/camelot/services/camelot/internal/alertrepository"
	"github.com/mrdhira/camelot/services/camelot/internal/alertservice"
	"github.com/mrdhira/camelot/services/camelot/internal/pkg/sqlitedb"
)

// New returns the service on a fresh in-memory database.
func New(t testing.TB, config alertservice.Config) alertservice.Service {
	t.Helper()
	db, err := sqlitedb.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := sqlitedb.Migrate(context.Background(), slog.New(slog.NewTextHandler(io.Discard, nil)), db, alertrepository.Migrations); err != nil {
		t.Fatal(err)
	}
	return alertservice.New(config, alertrepository.NewSQLite(db))
}

// DitaSchema is the Python pipeline's tables the import reads, as dita.db declares them.
const DitaSchema = `CREATE TABLE alerts (id INTEGER PRIMARY KEY AUTOINCREMENT, source TEXT, service TEXT, severity TEXT DEFAULT 'warning', title TEXT, message TEXT,
	dedupe_key TEXT UNIQUE, count INTEGER DEFAULT 1, first_seen REAL, last_seen REAL, status TEXT DEFAULT 'open', reported INTEGER DEFAULT 0);
CREATE TABLE container_updates (container TEXT PRIMARY KEY, image TEXT, compose_dir TEXT, service TEXT, running_version TEXT, latest_version TEXT,
	running_id TEXT, latest_id TEXT, source TEXT DEFAULT 'scan', note TEXT, status TEXT DEFAULT 'pending', first_seen REAL, last_seen REAL, applied_at REAL);
CREATE TABLE services (name TEXT PRIMARY KEY, kind TEXT, url TEXT, container TEXT, last_check REAL, status TEXT, note TEXT);`

// DitaDB writes a fictional dita.db in a temporary directory: the schema,
// then each statement; it returns the file's path.
func DitaDB(t testing.TB, statements ...string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "dita.db")
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	for _, q := range append([]string{DitaSchema}, statements...) {
		if _, err := db.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatal(err)
	}
	return path
}
