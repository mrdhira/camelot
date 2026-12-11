// Package alertrepository stores the homelab alert ledger and reads the
// Python pipeline's dita.db, read-only.
package alertrepository

import (
	"context"
	"database/sql"
	"embed"
	"time"

	"github.com/mrdhira/camelot/services/camelot/internal/alertmodel"
	"github.com/mrdhira/camelot/services/camelot/internal/alertrepository/ditadb"
	"github.com/mrdhira/camelot/services/camelot/internal/alertrepository/sqlite"
	"github.com/mrdhira/camelot/services/camelot/internal/pkg/sqlitedb"
)

//go:embed sqlite/migrations/*.sql
var migrations embed.FS

// Migrations is the repository's migration set.
var Migrations = sqlitedb.MigrationSet{Name: "alert", FS: migrations, Dir: "sqlite/migrations"}

// Upsert outcomes.
const (
	Inserted  = sqlite.Inserted
	Updated   = sqlite.Updated
	Unchanged = sqlite.Unchanged
)

// Repository is the ledger.
type Repository interface {
	// AlertInsert stores a and its events in one transaction and sets the IDs;
	// alertmodel.ErrActiveKey when an active row holds a's dedupe key and a is active.
	AlertInsert(ctx context.Context, a *alertmodel.Alert, events []*alertmodel.Event) error
	// AlertUpdate replaces a's mutable fields and appends events in one transaction when
	// its stored updated_at equals readAt; alertmodel.ErrStale when it changed meanwhile,
	// alertmodel.ErrActiveKey when reopening it would make a second active row of its key.
	AlertUpdate(ctx context.Context, a *alertmodel.Alert, readAt time.Time, events []*alertmodel.Event) error
	// AlertGet returns one alert; alertmodel.ErrNotFound when missing.
	AlertGet(ctx context.Context, id int64) (*alertmodel.Alert, error)
	// AlertGetByOrigin returns the alert imported from dita.db row originID; nil when none.
	AlertGetByOrigin(ctx context.Context, originID int64) (*alertmodel.Alert, error)
	// AlertSelect returns the alerts matching filter, newest last_seen first.
	AlertSelect(ctx context.Context, filter *alertmodel.Filter) ([]*alertmodel.Alert, error)
	// AlertCount counts the alerts per status and source.
	AlertCount(ctx context.Context) ([]Count, error)
	// AlertEventSelect returns an alert's events, oldest first.
	AlertEventSelect(ctx context.Context, alertID int64) ([]*alertmodel.Event, error)
	// UpdateUpsert stores u by container; Inserted, Updated or Unchanged.
	UpdateUpsert(ctx context.Context, u *alertmodel.Update) (string, error)
	// UpdateSelect returns every container update, by container.
	UpdateSelect(ctx context.Context) ([]*alertmodel.Update, error)
	// ServiceUpsert stores s by name; Inserted, Updated or Unchanged.
	ServiceUpsert(ctx context.Context, s *alertmodel.Service) (string, error)
	// ServiceSelect returns every service, by name.
	ServiceSelect(ctx context.Context) ([]*alertmodel.Service, error)
}

// Count is the number of alerts of one status and source.
type Count = sqlite.Count

// Source reads the Python pipeline's database.
type Source interface {
	// Snapshot reads its alerts, container updates and services.
	Snapshot(ctx context.Context) (*alertmodel.Snapshot, error)
	// Path is the file read.
	Path() string
	// Close releases it.
	Close() error
}

// NewSQLite returns the Repository on db.
func NewSQLite(db *sql.DB) Repository {
	return sqlite.New(db)
}

// OpenDitaDB opens dita.db at path read-only; alertmodel.ErrReadOnly when
// path is the ledger's own database (ownDB), which the import writes.
func OpenDitaDB(path, ownDB string) (Source, error) {
	return ditadb.Open(path, ownDB)
}
