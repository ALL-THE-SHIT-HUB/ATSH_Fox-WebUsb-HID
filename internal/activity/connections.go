//go:build windows || linux || darwin

package activity

import (
	"database/sql"
	"os"
)

type processIdentity struct {
	born int64
	boot string // Distinguishes Linux start ticks across system boots.
}

// StartConnection records one successfully handshaken native connection and
// returns the function that removes its registration on normal shutdown.
func (s *Store) StartConnection(extensionVersion string) (func() error, error) {
	pid := os.Getpid()
	identity, err := inspectProcess(pid)
	if err != nil {
		return nil, err
	}
	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	// Prune rows left behind by abnormal exits. Read never takes a write lock.
	if _, err := tx.Exec(`DELETE FROM connections WHERE activity_process_status(pid, born, boot) = 0`); err != nil {
		return nil, err
	}
	if _, err := tx.Exec(`DELETE FROM extension_versions WHERE connection_id != 0
		AND connection_id NOT IN (SELECT id FROM connections)`); err != nil {
		return nil, err
	}
	result, err := tx.Exec(`INSERT INTO connections (pid, born, boot) VALUES (?, ?, ?)`, pid, identity.born, identity.boot)
	if err != nil {
		return nil, err
	}
	id, err := result.LastInsertId()
	if err != nil {
		return nil, err
	}
	// Row zero keeps the latest reported version after its live connection ends.
	if extensionVersion != "" {
		if _, err := tx.Exec(`INSERT OR REPLACE INTO extension_versions (connection_id, version)
			VALUES (0, ?), (?, ?)`, extensionVersion, id, extensionVersion); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return func() error {
		tx, err := s.db.Begin()
		if err != nil {
			return err
		}
		defer tx.Rollback()
		if _, err := tx.Exec(`DELETE FROM connections WHERE id = ?`, id); err != nil {
			return err
		}
		if extensionVersion != "" {
			if _, err := tx.Exec(`DELETE FROM extension_versions WHERE connection_id = ?`, id); err != nil {
				return err
			}
		}
		return tx.Commit()
	}, nil
}

func readConnections(tx *sql.Tx, snapshot *Snapshot) error {
	rows, err := tx.Query(`SELECT coalesce(v.version, ''), count(*)
		FROM connections c LEFT JOIN extension_versions v ON v.connection_id = c.id
		WHERE activity_process_status(c.pid, c.born, c.boot) = 1
		GROUP BY coalesce(v.version, '') ORDER BY 1`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var version string
		var count int64
		if err := rows.Scan(&version, &count); err != nil {
			return err
		}
		snapshot.Active += count
		if version == "" {
			snapshot.UnknownExtensionVersion = true
		} else {
			snapshot.ExtensionVersions = append(snapshot.ExtensionVersions, version)
		}
	}
	return rows.Err()
}

// A process whose identity cannot be verified isn't counted, but may still
// be alive (e.g. access denied), so don't remove its registration.
func processStatus(pid int64, born int64, boot string) int64 {
	if pid <= 0 || int64(int(pid)) != pid {
		return 0
	}
	identity, err := inspectProcess(int(pid))
	if os.IsNotExist(err) {
		return 0
	}
	if err != nil {
		return -1
	}
	if identity.born == born && identity.boot == boot {
		return 1
	}
	return 0
}
