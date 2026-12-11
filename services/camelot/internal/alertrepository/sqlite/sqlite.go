// Package sqlite stores the homelab alert ledger.
package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/mrdhira/camelot/services/camelot/internal/alertmodel"
	"github.com/mrdhira/camelot/services/camelot/internal/pkg/sqlitedb"
)

// Store is the ledger on one database.
type Store struct {
	db *sql.DB
}

// New returns the store on db.
func New(db *sql.DB) *Store {
	return &Store{db: db}
}

// Upsert outcomes.
const (
	Inserted  = "inserted"
	Updated   = "updated"
	Unchanged = "unchanged"
)

// Count is the number of alerts of one status and source.
type Count struct {
	Status alertmodel.Status
	Source string
	N      int
}

const alertColumns = "id, source, service, severity, title, message, dedupe_key, count, first_seen, last_seen, status, reported, COALESCE(origin_id, 0), updated_at"

// scanner is a row or rows.
type scanner interface {
	Scan(dest ...any) error
}

func scanAlert(row scanner) (*alertmodel.Alert, error) {
	a := &alertmodel.Alert{}
	err := row.Scan(&a.ID, &a.Source, &a.Service, &a.Severity, &a.Title, &a.Message, &a.DedupeKey, &a.Count,
		&a.FirstSeen, &a.LastSeen, &a.Status, &a.Reported, &a.OriginID, &a.UpdatedAt)
	return a, err
}

// originArg is a's origin as a column value: NULL when received here.
func originArg(id int64) any {
	if id == 0 {
		return nil
	}
	return id
}

// refuseActiveKey fails when another active row holds key.
func refuseActiveKey(ctx context.Context, tx *sql.Tx, key string, self int64) error {
	var n int
	if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM alerts WHERE dedupe_key = ? AND status IN ('open', 'acked') AND id != ?", key, self).Scan(&n); err != nil {
		return fmt.Errorf("alert key check: %w", err)
	}
	if n > 0 {
		return fmt.Errorf("%w: %s", alertmodel.ErrActiveKey, key)
	}
	return nil
}

// AlertInsert stores a and its events.
func (s *Store) AlertInsert(ctx context.Context, a *alertmodel.Alert, events []*alertmodel.Event) error {
	return sqlitedb.WithTx(ctx, s.db, func(tx *sql.Tx) error {
		if a.Status.Active() {
			if err := refuseActiveKey(ctx, tx, a.DedupeKey, 0); err != nil {
				return err
			}
		}
		res, err := tx.ExecContext(ctx,
			"INSERT INTO alerts (source, service, severity, title, message, dedupe_key, count, first_seen, last_seen, status, reported, origin_id, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)",
			a.Source, a.Service, a.Severity, a.Title, a.Message, a.DedupeKey, a.Count, a.FirstSeen, a.LastSeen, a.Status, a.Reported, originArg(a.OriginID), a.UpdatedAt)
		if err != nil {
			return fmt.Errorf("alert insert: %w", err)
		}
		if a.ID, err = res.LastInsertId(); err != nil {
			return fmt.Errorf("alert insert: %w", err)
		}
		return insertEvents(ctx, tx, a.ID, events)
	})
}

// AlertUpdate replaces a's mutable fields when unchanged since readAt.
func (s *Store) AlertUpdate(ctx context.Context, a *alertmodel.Alert, readAt time.Time, events []*alertmodel.Event) error {
	return sqlitedb.WithTx(ctx, s.db, func(tx *sql.Tx) error {
		if a.Status.Active() {
			if err := refuseActiveKey(ctx, tx, a.DedupeKey, a.ID); err != nil {
				return err
			}
		}
		res, err := tx.ExecContext(ctx,
			`UPDATE alerts SET service = ?, severity = ?, title = ?, message = ?, count = ?, first_seen = ?, last_seen = ?, status = ?, reported = ?, updated_at = ?
			WHERE id = ? AND updated_at = ?`,
			a.Service, a.Severity, a.Title, a.Message, a.Count, a.FirstSeen, a.LastSeen, a.Status, a.Reported, a.UpdatedAt, a.ID, readAt)
		if err != nil {
			return fmt.Errorf("alert update: %w", err)
		}
		n, err := res.RowsAffected()
		if err != nil {
			return fmt.Errorf("alert update: %w", err)
		}
		if n == 0 {
			return fmt.Errorf("%w: %d", alertmodel.ErrStale, a.ID)
		}
		return insertEvents(ctx, tx, a.ID, events)
	})
}

// insertEvents appends events to alert id.
func insertEvents(ctx context.Context, tx *sql.Tx, id int64, events []*alertmodel.Event) error {
	for _, e := range events {
		e.AlertID = id
		res, err := tx.ExecContext(ctx, "INSERT INTO alert_events (alert_id, kind, at, actor, note) VALUES (?, ?, ?, ?, ?)", e.AlertID, e.Kind, e.At, e.Actor, e.Note)
		if err != nil {
			return fmt.Errorf("alert event insert: %w", err)
		}
		if e.ID, err = res.LastInsertId(); err != nil {
			return fmt.Errorf("alert event insert: %w", err)
		}
	}
	return nil
}

// AlertGet returns one alert.
func (s *Store) AlertGet(ctx context.Context, id int64) (*alertmodel.Alert, error) {
	a, err := scanAlert(s.db.QueryRowContext(ctx, "SELECT "+alertColumns+" FROM alerts WHERE id = ?", id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: %d", alertmodel.ErrNotFound, id)
	}
	if err != nil {
		return nil, fmt.Errorf("alert get: %w", err)
	}
	return a, nil
}

// AlertGetByOrigin returns the alert imported from originID; nil when none.
func (s *Store) AlertGetByOrigin(ctx context.Context, originID int64) (*alertmodel.Alert, error) {
	a, err := scanAlert(s.db.QueryRowContext(ctx, "SELECT "+alertColumns+" FROM alerts WHERE origin_id = ?", originID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("alert get by origin: %w", err)
	}
	return a, nil
}

// AlertSelect returns the alerts matching filter.
func (s *Store) AlertSelect(ctx context.Context, filter *alertmodel.Filter) ([]*alertmodel.Alert, error) {
	var where []string
	var args []any
	if filter.Status != "" {
		where, args = append(where, "status = ?"), append(args, filter.Status)
	}
	if filter.ActiveOnly {
		where = append(where, "status IN ('open', 'acked')")
	}
	if filter.Source != "" {
		where, args = append(where, "source = ?"), append(args, filter.Source)
	}
	if filter.DedupeKey != "" {
		where, args = append(where, "dedupe_key = ?"), append(args, filter.DedupeKey)
	}
	query := "SELECT " + alertColumns + " FROM alerts"
	if len(where) > 0 {
		query += " WHERE " + strings.Join(where, " AND ")
	}
	query += " ORDER BY last_seen DESC, id DESC"
	if filter.Limit > 0 {
		query, args = query+" LIMIT ?", append(args, filter.Limit)
	}
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("alert select: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := []*alertmodel.Alert{}
	for rows.Next() {
		a, err := scanAlert(rows)
		if err != nil {
			return nil, fmt.Errorf("alert select: %w", err)
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// AlertCount counts the alerts per status and source.
func (s *Store) AlertCount(ctx context.Context) ([]Count, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT status, source, COUNT(*) FROM alerts GROUP BY status, source ORDER BY status, source")
	if err != nil {
		return nil, fmt.Errorf("alert count: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []Count
	for rows.Next() {
		var c Count
		if err := rows.Scan(&c.Status, &c.Source, &c.N); err != nil {
			return nil, fmt.Errorf("alert count: %w", err)
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// AlertEventSelect returns an alert's events, oldest first.
func (s *Store) AlertEventSelect(ctx context.Context, alertID int64) ([]*alertmodel.Event, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT id, alert_id, kind, at, actor, note FROM alert_events WHERE alert_id = ? ORDER BY id", alertID)
	if err != nil {
		return nil, fmt.Errorf("alert event select: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := []*alertmodel.Event{}
	for rows.Next() {
		e := &alertmodel.Event{}
		if err := rows.Scan(&e.ID, &e.AlertID, &e.Kind, &e.At, &e.Actor, &e.Note); err != nil {
			return nil, fmt.Errorf("alert event select: %w", err)
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// upsert runs insert when no row matches key, else update when a column differs.
func (s *Store) upsert(ctx context.Context, table, key string, keyValue any, columns []string, values []any) (string, error) {
	outcome := Unchanged
	err := sqlitedb.WithTx(ctx, s.db, func(tx *sql.Tx) error {
		var exists, same int
		eq := make([]string, len(columns))
		for i, c := range columns {
			eq[i] = c + " IS ?"
		}
		//nolint:gosec // table and column names are this package's constants
		q := "SELECT COUNT(*), COALESCE(SUM(" + strings.Join(eq, " AND ") + "), 0) FROM " + table + " WHERE " + key + " = ?"
		if err := tx.QueryRowContext(ctx, q, append(append([]any{}, values...), keyValue)...).Scan(&exists, &same); err != nil {
			return fmt.Errorf("%s upsert: %w", table, err)
		}
		switch {
		case exists == 0:
			marks := strings.TrimSuffix(strings.Repeat("?, ", len(columns)+1), ", ")
			//nolint:gosec // table and column names are this package's constants
			q = "INSERT INTO " + table + " (" + key + ", " + strings.Join(columns, ", ") + ") VALUES (" + marks + ")"
			if _, err := tx.ExecContext(ctx, q, append([]any{keyValue}, values...)...); err != nil {
				return fmt.Errorf("%s upsert: %w", table, err)
			}
			outcome = Inserted
		case same == 0:
			set := make([]string, len(columns))
			for i, c := range columns {
				set[i] = c + " = ?"
			}
			//nolint:gosec // table and column names are this package's constants
			q = "UPDATE " + table + " SET " + strings.Join(set, ", ") + " WHERE " + key + " = ?"
			if _, err := tx.ExecContext(ctx, q, append(append([]any{}, values...), keyValue)...); err != nil {
				return fmt.Errorf("%s upsert: %w", table, err)
			}
			outcome = Updated
		}
		return nil
	})
	return outcome, err
}

// UpdateUpsert stores u by container.
func (s *Store) UpdateUpsert(ctx context.Context, u *alertmodel.Update) (string, error) {
	return s.upsert(ctx, "container_updates", "container", u.Container,
		[]string{"image", "running_version", "latest_version", "status", "compose_dir", "service_name", "applied_at"},
		[]any{u.Image, u.RunningVersion, u.LatestVersion, u.Status, u.ComposeDir, u.ServiceName, u.AppliedAt})
}

// UpdateSelect returns every container update.
func (s *Store) UpdateSelect(ctx context.Context) ([]*alertmodel.Update, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT container, image, running_version, latest_version, status, compose_dir, service_name, applied_at FROM container_updates ORDER BY container")
	if err != nil {
		return nil, fmt.Errorf("container update select: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := []*alertmodel.Update{}
	for rows.Next() {
		u := &alertmodel.Update{}
		var applied sql.NullTime
		if err := rows.Scan(&u.Container, &u.Image, &u.RunningVersion, &u.LatestVersion, &u.Status, &u.ComposeDir, &u.ServiceName, &applied); err != nil {
			return nil, fmt.Errorf("container update select: %w", err)
		}
		if applied.Valid {
			u.AppliedAt = &applied.Time
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

// ServiceUpsert stores svc by name.
func (s *Store) ServiceUpsert(ctx context.Context, svc *alertmodel.Service) (string, error) {
	return s.upsert(ctx, "homelab_services", "name", svc.Name, []string{"url", "health", "checked_at"}, []any{svc.URL, svc.Health, svc.CheckedAt})
}

// ServiceSelect returns every service.
func (s *Store) ServiceSelect(ctx context.Context) ([]*alertmodel.Service, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT name, url, health, checked_at FROM homelab_services ORDER BY name")
	if err != nil {
		return nil, fmt.Errorf("service select: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := []*alertmodel.Service{}
	for rows.Next() {
		svc := &alertmodel.Service{}
		var checked sql.NullTime
		if err := rows.Scan(&svc.Name, &svc.URL, &svc.Health, &checked); err != nil {
			return nil, fmt.Errorf("service select: %w", err)
		}
		if checked.Valid {
			svc.CheckedAt = &checked.Time
		}
		out = append(out, svc)
	}
	return out, rows.Err()
}
