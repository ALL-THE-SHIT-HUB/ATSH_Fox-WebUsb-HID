//go:build windows || linux || darwin

package activity

import (
	"bufio"
	"context"
	"database/sql"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func openTestStore(t *testing.T, dir string) *Store {
	t.Helper()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	})
	return s
}

func readTestStore(t *testing.T, s *Store) Snapshot {
	t.Helper()
	got, err := s.Read()
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func TestConcurrentInitialOpen(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "devices # 1%")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	type result struct {
		store *Store
		err   error
	}
	start := make(chan struct{})
	results := make(chan result, 2)
	for range 2 {
		go func() {
			<-start
			s, err := Open(dir)
			results <- result{s, err}
		}()
	}
	close(start)
	for range 2 {
		opened := <-results
		if opened.err != nil {
			t.Error(opened.err)
			continue
		}
		t.Cleanup(func() {
			if err := opened.store.Close(); err != nil {
				t.Error(err)
			}
		})
		if _, err := opened.store.StartConnection("0.4.0"); err != nil {
			t.Error(err)
		}
	}
	if got := readTestStore(t, openTestStore(t, dir)); got.Active != 2 || got.LastExtensionVersion != "0.4.0" {
		t.Fatalf("combined connections = %+v", got)
	}
}

func TestRejectsDatabaseSymlinks(t *testing.T) {
	target := filepath.Join(t.TempDir(), "untouched")
	if err := os.WriteFile(target, []byte("untouched"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, suffix := range []string{"", "-journal", "-wal", "-shm"} {
		t.Run(databaseName+suffix, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.Symlink(target, filepath.Join(dir, databaseName+suffix)); err != nil {
				t.Skipf("cannot create symlink: %v", err)
			}
			store, err := Open(dir)
			if err == nil {
				store.Close()
				t.Fatal("activity store opened past a symlink")
			}
			if data, err := os.ReadFile(target); err != nil || string(data) != "untouched" {
				t.Fatalf("symlink target = %q, %v", data, err)
			}
		})
	}
}

func TestConnectionLifetime(t *testing.T) {
	dir := t.TempDir()
	store := openTestStore(t, dir)
	monitor := openTestStore(t, dir)
	stopFirst, err := store.StartConnection("0.4.0")
	if err != nil {
		t.Fatal(err)
	}
	stopSecond, err := store.StartConnection("0.10.0")
	if err != nil {
		t.Fatal(err)
	}
	// An otherwise valid PID must not keep a connection from a former process alive.
	self, err := inspectProcess(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.Exec(`INSERT INTO connections (pid, born, boot) VALUES (?, ?, ?)`, os.Getpid(), self.born+1, self.boot); err != nil {
		t.Fatal(err)
	}
	if got := readTestStore(t, monitor); got.Active != 2 || got.UnknownExtensionVersion ||
		!slices.Equal(got.ExtensionVersions, []string{"0.10.0", "0.4.0"}) || got.LastExtensionVersion != "0.10.0" {
		t.Fatalf("snapshot with two connections and reused PID = %+v", got)
	}
	if err := stopFirst(); err != nil {
		t.Fatal(err)
	}
	if err := stopFirst(); err != nil {
		t.Fatal(err)
	}
	if got := readTestStore(t, monitor); got.Active != 1 {
		t.Fatalf("active after stopping first connection = %d", got.Active)
	}
	if err := stopSecond(); err != nil {
		t.Fatal(err)
	}
	if got := readTestStore(t, monitor); got.Active != 0 || len(got.ExtensionVersions) != 0 || got.LastExtensionVersion != "0.10.0" {
		t.Fatalf("snapshot after stopping both connections = %+v", got)
	}
}

func TestVersionMetadataKeepsLegacyDatabaseUsable(t *testing.T) {
	dir := t.TempDir()
	legacy, err := sql.Open("sqlite3", filepath.Join(dir, databaseName))
	if err != nil {
		t.Fatal(err)
	}
	defer legacy.Close()
	if _, err := legacy.Exec(`
		CREATE TABLE activity_state (id INTEGER PRIMARY KEY CHECK (id = 1), cleared_at INTEGER NOT NULL, total INTEGER NOT NULL, succeeded INTEGER NOT NULL);
		INSERT INTO activity_state VALUES (1, -9223372036854775808, 5, 4);
		CREATE TABLE connections (id INTEGER PRIMARY KEY AUTOINCREMENT, pid INTEGER NOT NULL, born INTEGER NOT NULL, boot TEXT NOT NULL);
		CREATE INDEX connections_process ON connections (pid, born, boot);
		PRAGMA user_version = 1;`); err != nil {
		t.Fatal(err)
	}
	monitor := openTestStore(t, dir)
	self, err := inspectProcess(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := legacy.Exec(`INSERT INTO connections (pid, born, boot) VALUES (?, ?, ?)`, os.Getpid(), self.born, self.boot); err != nil {
		t.Fatal(err)
	}
	stop, err := monitor.StartConnection("0.4.0")
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	got := readTestStore(t, monitor)
	if got.Active != 2 || !got.UnknownExtensionVersion || !slices.Equal(got.ExtensionVersions, []string{"0.4.0"}) {
		t.Fatalf("snapshot shared with a legacy writer = %+v", got)
	}
	var total int
	if err := legacy.QueryRow(`SELECT total FROM activity_state WHERE id = 1`).Scan(&total); err != nil || total != 5 {
		t.Fatalf("legacy totals = %d, %v", total, err)
	}
	var userVersion int
	if err := legacy.QueryRow(`PRAGMA user_version`).Scan(&userVersion); err != nil || userVersion != 1 {
		t.Fatalf("legacy schema version = %d, %v", userVersion, err)
	}
}

func TestConnectionProcessExit(t *testing.T) {
	dir := t.TempDir()
	monitor := openTestStore(t, dir)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	child := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestConnectionProcessHelper$")
	child.Env = append(os.Environ(), "FOX_WEBUSB_ACTIVITY_TEST_DIR="+dir)
	in, err := child.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := child.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		in.Close()
		if child.ProcessState == nil {
			child.Process.Kill()
			child.Wait()
		}
	}()
	line, err := bufio.NewReader(stdout).ReadString('\n')
	if err != nil || strings.TrimSpace(line) != "ready" {
		t.Fatalf("child readiness = %q, %v", line, err)
	}
	if got := readTestStore(t, monitor); got.Active != 1 {
		t.Fatalf("active while child is alive = %d", got.Active)
	}
	if err := child.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	if err := child.Wait(); err == nil {
		t.Fatal("expected child to terminate without normal cleanup")
	}
	if got := readTestStore(t, monitor); got.Active != 0 {
		t.Fatalf("active after child exit = %d", got.Active)
	}
	stop, err := monitor.StartConnection("")
	if err != nil {
		t.Fatal(err)
	}
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	var registered int
	if err := monitor.db.QueryRow(`SELECT count(*) FROM connections`).Scan(&registered); err != nil || registered != 0 {
		t.Fatalf("registrations remaining after next start/stop = %d, %v", registered, err)
	}
}

func TestConnectionProcessHelper(t *testing.T) {
	dir := os.Getenv("FOX_WEBUSB_ACTIVITY_TEST_DIR")
	if dir == "" {
		return
	}
	s := openTestStore(t, dir)
	stop, err := s.StartConnection("0.4.0")
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	fmt.Println("ready")
	if _, err := io.Copy(io.Discard, os.Stdin); err != nil {
		t.Fatal(err)
	}
}
