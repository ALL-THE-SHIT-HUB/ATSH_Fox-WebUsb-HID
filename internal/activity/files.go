//go:build windows || linux || darwin

package activity

import (
	"errors"
	"fmt"
	"os"
	"sync"
)

var createMu sync.Mutex

// SQLite opens its own files by name. These checks reject existing redirections
// in the application directory; they are not a sandbox for a writable directory.
func checkPaths(path string) error {
	for _, suffix := range [...]string{"", "-journal", "-wal", "-shm"} {
		filePath := path + suffix
		info, err := os.Lstat(filePath)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() || isReparsePoint(info) {
			return fmt.Errorf("activity database file %s is not a regular file", info.Name())
		}
	}
	return nil
}

func ensureDatabaseFile(path string) error {
	// Finish closing a newly created descriptor before SQLite can open the same
	// file in this process: on POSIX closing it could release SQLite's locks.
	createMu.Lock()
	defer createMu.Unlock()
	file, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0600)
	if errors.Is(err, os.ErrExist) {
		return nil
	}
	if err != nil {
		return err
	}
	return file.Close()
}
