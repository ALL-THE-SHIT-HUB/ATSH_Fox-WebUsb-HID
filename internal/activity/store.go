//go:build windows || linux || darwin

package activity

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"strings"
	"time"

	"github.com/mattn/go-sqlite3"
)

const (
	databaseName = "fox-webusb.sqlite3"
	busyTimeout  = 500 * time.Millisecond
)

// Snapshot contains the live connections and the last reported version.
type Snapshot struct {
	Active                  int64
	ExtensionVersions       []string
	UnknownExtensionVersion bool
	LastExtensionVersion    string
}

// Store shares native connection status across processes.
type Store struct {
	db *sql.DB
}

const schema = `
CREATE TABLE IF NOT EXISTS connections (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    pid INTEGER NOT NULL,
    born INTEGER NOT NULL,
    boot TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS connections_process ON connections (pid, born, boot);
CREATE TABLE IF NOT EXISTS extension_versions (
    connection_id INTEGER PRIMARY KEY,
    version TEXT NOT NULL
);`

// Open opens the connection database beside the executable (in dir).
func Open(dir string) (*Store, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	path := filepath.Join(abs, databaseName)
	if err := checkPaths(path); err != nil {
		return nil, err
	}
	if err := ensureDatabaseFile(path); err != nil {
		return nil, err
	}
	uriPath := filepath.ToSlash(path)
	if !strings.HasPrefix(uriPath, "/") {
		uriPath = "/" + uriPath // Windows file URIs use /C:/... for drive paths.
	}
	u := url.URL{Scheme: "file", Path: uriPath, RawQuery: fmt.Sprintf("mode=rw&_busy_timeout=%d&_secure_delete=on", busyTimeout.Milliseconds())}
	db := sql.OpenDB(&connector{path: path, dsn: u.String()})
	db.SetMaxOpenConns(2)
	if err := initialize(db); err != nil {
		db.Close()
		return nil, fmt.Errorf("initialize connection database: %w", err)
	}
	return &Store{db: db}, nil
}

func initialize(db *sql.DB) error {
	// On simultaneous first opens, switching journal modes can fail immediately
	// because both connections read the original mode before trying to write it.
	deadline := time.Now().Add(busyTimeout)
	for {
		var mode string
		err := db.QueryRow(`PRAGMA journal_mode = WAL`).Scan(&mode)
		if err == nil {
			if mode != "wal" {
				return fmt.Errorf("expected WAL journal mode, got %q", mode)
			}
			break
		}
		var sqliteErr sqlite3.Error
		if !errors.As(err, &sqliteErr) || sqliteErr.Code != sqlite3.ErrBusy || !time.Now().Before(deadline) {
			return err
		}
		time.Sleep(10 * time.Millisecond)
	}
	// Existing databases keep their legacy tables. Leave user_version alone
	// so a rolled-back host can initialize its own tables in a new database.
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(schema); err != nil {
		return err
	}
	return tx.Commit()
}

// Close releases the database connections. A host stops its registration first.
func (s *Store) Close() error { return s.db.Close() }

// Read returns a consistent snapshot of live connections and the last version.
func (s *Store) Read() (Snapshot, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return Snapshot{}, err
	}
	defer tx.Rollback()
	var snapshot Snapshot
	if err := tx.QueryRow(`SELECT coalesce((SELECT version FROM extension_versions WHERE connection_id = 0), '')`).Scan(&snapshot.LastExtensionVersion); err != nil {
		return Snapshot{}, err
	}
	if err := readConnections(tx, &snapshot); err != nil {
		return Snapshot{}, err
	}
	if err := tx.Commit(); err != nil {
		return Snapshot{}, err
	}
	return snapshot, nil
}

type connector struct {
	path, dsn string
}

var activityDriver = sqlite3.SQLiteDriver{ConnectHook: func(conn *sqlite3.SQLiteConn) error {
	if _, err := conn.Exec(`PRAGMA temp_store = MEMORY; PRAGMA trusted_schema = OFF`, nil); err != nil {
		return err
	}
	return conn.RegisterFunc("activity_process_status", processStatus, false)
}}

func (c *connector) Connect(context.Context) (driver.Conn, error) {
	if err := checkPaths(c.path); err != nil {
		return nil, err
	}
	return activityDriver.Open(c.dsn)
}

func (*connector) Driver() driver.Driver { return &activityDriver }
