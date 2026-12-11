// Package ditadb reads the Python alert pipeline's database (dita.db)
// read-only: opened with mode=ro and query_only, so no statement can write it.
package ditadb

import (
	"context"
	"database/sql"
	"fmt"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"time"

	"github.com/mrdhira/camelot/services/camelot/internal/alertmodel"
	_ "modernc.org/sqlite" // registers the "sqlite" database/sql driver
)

// Source is dita.db, open read-only.
type Source struct {
	path string
	db   *sql.DB
}

// Open opens the existing file at path read-only; alertmodel.ErrReadOnly
// when it is ownDB, the database the import writes.
func Open(path, ownDB string) (*Source, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, fmt.Errorf("dita.db: %w", err)
	}
	info, err := os.Stat(abs)
	if err != nil {
		return nil, fmt.Errorf("dita.db: %w", err)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("dita.db: %s is not a file", abs)
	}
	if own, err := os.Stat(ownDB); err == nil && os.SameFile(info, own) {
		return nil, fmt.Errorf("%w: %s is Camelot's own database", alertmodel.ErrReadOnly, abs)
	}
	dsn := "file:" + (&url.URL{Path: abs}).EscapedPath() + "?mode=ro&_pragma=query_only(1)&_pragma=busy_timeout(5000)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("dita.db: open %s: %w", abs, err)
	}
	db.SetMaxOpenConns(1)
	return &Source{path: abs, db: db}, nil
}

// Path is the file read.
func (s *Source) Path() string { return s.path }

// Close releases the file.
func (s *Source) Close() error { return s.db.Close() }

// Snapshot reads the alerts, container updates and services in one read transaction.
func (s *Source) Snapshot(ctx context.Context) (*alertmodel.Snapshot, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, fmt.Errorf("dita.db: begin: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	snap := &alertmodel.Snapshot{}
	if snap.Alerts, err = alerts(ctx, tx); err != nil {
		return nil, err
	}
	if snap.Updates, err = updates(ctx, tx); err != nil {
		return nil, err
	}
	if snap.Services, err = services(ctx, tx); err != nil {
		return nil, err
	}
	return snap, nil
}

// unix reads a REAL unix time; zero when NULL.
func unix(v sql.NullFloat64) time.Time {
	if !v.Valid {
		return time.Time{}
	}
	sec, frac := math.Modf(v.Float64)
	return time.Unix(int64(sec), int64(frac*1e9)).UTC().Truncate(time.Microsecond)
}

// unixPtr reads a nullable REAL unix time.
func unixPtr(v sql.NullFloat64) *time.Time {
	if !v.Valid {
		return nil
	}
	t := unix(v)
	return &t
}

func alerts(ctx context.Context, tx *sql.Tx) ([]*alertmodel.Alert, error) {
	rows, err := tx.QueryContext(ctx, `SELECT id, COALESCE(source, ''), COALESCE(service, ''), COALESCE(severity, ''), COALESCE(title, ''), COALESCE(message, ''),
		COALESCE(dedupe_key, ''), COALESCE(count, 1), first_seen, last_seen, COALESCE(status, ''), COALESCE(reported, 0) FROM alerts ORDER BY id`)
	if err != nil {
		return nil, fmt.Errorf("dita.db alerts: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []*alertmodel.Alert
	for rows.Next() {
		a := &alertmodel.Alert{}
		var first, last sql.NullFloat64
		var reported int
		if err := rows.Scan(&a.OriginID, &a.Source, &a.Service, &a.Severity, &a.Title, &a.Message, &a.DedupeKey, &a.Count, &first, &last, &a.Status, &reported); err != nil {
			return nil, fmt.Errorf("dita.db alerts: %w", err)
		}
		a.FirstSeen, a.LastSeen, a.Reported = unix(first), unix(last), reported != 0
		out = append(out, a)
	}
	return out, rows.Err()
}

func updates(ctx context.Context, tx *sql.Tx) ([]*alertmodel.Update, error) {
	rows, err := tx.QueryContext(ctx, `SELECT container, COALESCE(image, ''), COALESCE(running_version, ''), COALESCE(latest_version, ''), COALESCE(status, ''),
		COALESCE(compose_dir, ''), COALESCE(service, ''), applied_at FROM container_updates ORDER BY container`)
	if err != nil {
		return nil, fmt.Errorf("dita.db container_updates: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []*alertmodel.Update
	for rows.Next() {
		u := &alertmodel.Update{}
		var applied sql.NullFloat64
		if err := rows.Scan(&u.Container, &u.Image, &u.RunningVersion, &u.LatestVersion, &u.Status, &u.ComposeDir, &u.ServiceName, &applied); err != nil {
			return nil, fmt.Errorf("dita.db container_updates: %w", err)
		}
		u.AppliedAt = unixPtr(applied)
		out = append(out, u)
	}
	return out, rows.Err()
}

func services(ctx context.Context, tx *sql.Tx) ([]*alertmodel.Service, error) {
	rows, err := tx.QueryContext(ctx, "SELECT name, COALESCE(url, ''), COALESCE(status, ''), last_check FROM services ORDER BY name")
	if err != nil {
		return nil, fmt.Errorf("dita.db services: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []*alertmodel.Service
	for rows.Next() {
		s := &alertmodel.Service{}
		var checked sql.NullFloat64
		if err := rows.Scan(&s.Name, &s.URL, &s.Health, &checked); err != nil {
			return nil, fmt.Errorf("dita.db services: %w", err)
		}
		s.CheckedAt = unixPtr(checked)
		out = append(out, s)
	}
	return out, rows.Err()
}
