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
	databaseName   = "fox-webusb.sqlite3"
	busyTimeout    = 500 * time.Millisecond
	maxPageSize    = 200
	maxLabelBytes  = 64
	maxDetailBytes = 256
)

// Call is the metadata recorded for a completed native request.
type Call struct {
	ID       int64
	Started  time.Time
	Method   string
	Result   string
	Detail   string
	Duration time.Duration
}

// Snapshot contains global counts and one page of calls, ordered by descending ID.
type Snapshot struct {
	Total, Succeeded, Active int64
	ExtensionVersions        []string
	UnknownExtensionVersion  bool
	LastExtensionVersion     string
	Calls                    []Call
}

// Store is a concurrent activity history and native connection database.
type Store struct {
	db *sql.DB
}

const schema = `
CREATE TABLE IF NOT EXISTS activity_state (
    id INTEGER PRIMARY KEY CHECK (id = 1),
    cleared_at INTEGER NOT NULL,
    total INTEGER NOT NULL,
    succeeded INTEGER NOT NULL
);
INSERT OR IGNORE INTO activity_state VALUES (1, -9223372036854775808, 0, 0);
CREATE TABLE IF NOT EXISTS calls (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    started INTEGER NOT NULL,
    method TEXT NOT NULL,
    result TEXT NOT NULL,
    detail TEXT NOT NULL,
    duration INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS connections (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    pid INTEGER NOT NULL,
    born INTEGER NOT NULL,
    boot TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS connections_process ON connections (pid, born, boot);
PRAGMA user_version = 1;`

// Open opens the activity database beside the executable (in dir).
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
		return nil, fmt.Errorf("initialize activity database: %w", err)
	}
	// Keep the v1 tables and user_version readable by pre-version hosts.
	// Row zero holds the most recently reported version after its port closes.
	if _, err := db.Exec(`CREATE TABLE IF NOT EXISTS extension_versions (
		connection_id INTEGER PRIMARY KEY,
		version TEXT NOT NULL
	)`); err != nil {
		db.Close()
		return nil, fmt.Errorf("initialize extension versions: %w", err)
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
	var version int
	if err := db.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil {
		return err
	}
	switch version {
	case 1:
		return nil
	case 0:
		tx, err := db.Begin()
		if err != nil {
			return err
		}
		defer tx.Rollback()
		if _, err := tx.Exec(schema); err != nil {
			return err
		}
		return tx.Commit()
	default:
		return fmt.Errorf("unsupported activity database version %d", version)
	}
}

// Close releases the database connections. A host stops its registration first.
func (s *Store) Close() error { return s.db.Close() }

// Append records a batch atomically, discarding calls that started before the last Clear.
// IDs are assigned by the database, independently of the supplied IDs.
func (s *Store) Append(entries []Call) error {
	if len(entries) == 0 {
		return nil
	}
	for _, entry := range entries {
		if len(entry.Method) > maxLabelBytes || len(entry.Result) > maxLabelBytes || len(entry.Detail) > maxDetailBytes {
			return errors.New("activity metadata exceeds its size limit")
		}
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	stmt, err := tx.Prepare(`
INSERT INTO calls (started, method, result, detail, duration)
SELECT ?1, ?2, ?3, ?4, ?5 FROM activity_state WHERE id = 1 AND ?1 >= cleared_at`)
	if err != nil {
		return err
	}
	defer stmt.Close()
	var total, succeeded int64
	for _, entry := range entries {
		result, err := stmt.Exec(entry.Started.UnixNano(), entry.Method, entry.Result, entry.Detail, int64(entry.Duration))
		if err != nil {
			return err
		}
		n, err := result.RowsAffected()
		if err != nil {
			return err
		}
		total += n
		if entry.Result == "ok" {
			succeeded += n
		}
	}
	if total != 0 {
		if _, err := tx.Exec(`UPDATE activity_state SET total = total + ?, succeeded = succeeded + ? WHERE id = 1`, total, succeeded); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// Clear removes the history and advances its cutoff without changing live connections.
func (s *Store) Clear() error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// SQLite evaluates this clock only after the transaction owns the write lock.
	if _, err := tx.Exec(`UPDATE activity_state SET cleared_at = activity_now_ns(), total = 0, succeeded = 0 WHERE id = 1`); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM calls`); err != nil {
		return err
	}
	return tx.Commit()
}

// Read returns counts and up to limit calls from one read transaction.
// before is exclusive; zero starts at the newest entry. A nonpositive limit reads
// counts only; a limit above 200 is capped at 200.
func (s *Store) Read(before int64, limit int) (Snapshot, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return Snapshot{}, err
	}
	defer tx.Rollback()
	var snapshot Snapshot
	if err := tx.QueryRow(`SELECT total, succeeded,
		coalesce((SELECT version FROM extension_versions WHERE connection_id = 0), '')
		FROM activity_state WHERE id = 1`).Scan(&snapshot.Total, &snapshot.Succeeded, &snapshot.LastExtensionVersion); err != nil {
		return Snapshot{}, err
	}
	if err := readConnections(tx, &snapshot); err != nil {
		return Snapshot{}, err
	}
	if limit > 0 {
		snapshot.Calls, err = readCalls(tx, before, min(limit, maxPageSize))
		if err != nil {
			return Snapshot{}, err
		}
	}
	if err := tx.Commit(); err != nil {
		return Snapshot{}, err
	}
	return snapshot, nil
}

func readCalls(tx *sql.Tx, before int64, limit int) ([]Call, error) {
	const selectCalls = `SELECT id, started, method, result, detail, duration FROM calls`
	var rows *sql.Rows
	var err error
	if before == 0 {
		rows, err = tx.Query(selectCalls+` ORDER BY id DESC LIMIT ?`, limit)
	} else {
		rows, err = tx.Query(selectCalls+` WHERE id < ? ORDER BY id DESC LIMIT ?`, before, limit)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var calls []Call
	for rows.Next() {
		var call Call
		var started, duration int64
		if err := rows.Scan(&call.ID, &started, &call.Method, &call.Result, &call.Detail, &duration); err != nil {
			return nil, err
		}
		call.Started = time.Unix(0, started).UTC()
		call.Duration = time.Duration(duration)
		calls = append(calls, call)
	}
	return calls, rows.Err()
}

type connector struct {
	path, dsn string
}

var activityDriver = sqlite3.SQLiteDriver{ConnectHook: func(conn *sqlite3.SQLiteConn) error {
	if _, err := conn.Exec(`PRAGMA temp_store = MEMORY; PRAGMA trusted_schema = OFF`, nil); err != nil {
		return err
	}
	if err := conn.RegisterFunc("activity_now_ns", func() int64 { return time.Now().UTC().UnixNano() }, false); err != nil {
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
