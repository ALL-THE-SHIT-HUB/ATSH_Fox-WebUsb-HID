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

func readTestStore(t *testing.T, s *Store, before int64, limit int) Snapshot {
	t.Helper()
	got, err := s.Read(before, limit)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func TestPaginationAcrossStores(t *testing.T) {
	dir := t.TempDir()
	writer := openTestStore(t, dir)
	reader := openTestStore(t, dir)
	started := time.Now().UTC()
	entries := make([]Call, maxPageSize+1)
	for i := range entries {
		entries[i] = Call{ID: 10000, Started: started, Method: "transfer_in", Result: "ok", Detail: fmt.Sprint(i), Duration: time.Millisecond}
	}
	entries[0].Result = "TIMEOUT"
	if err := writer.Append(entries); err != nil {
		t.Fatal(err)
	}
	latest := readTestStore(t, reader, 0, len(entries))
	if latest.Total != int64(len(entries)) || latest.Succeeded != int64(len(entries)-1) || len(latest.Calls) != maxPageSize {
		t.Fatalf("latest totals = %d/%d, page length = %d", latest.Succeeded, latest.Total, len(latest.Calls))
	}
	for i, call := range latest.Calls {
		want := entries[len(entries)-i-1]
		if call.ID <= 0 || call.ID == want.ID || i > 0 && call.ID >= latest.Calls[i-1].ID ||
			call.Detail != want.Detail || call.Method != want.Method || call.Result != want.Result || !call.Started.Equal(want.Started) || call.Duration != want.Duration {
			t.Fatalf("page item %d = %+v, want original metadata %+v and a descending database ID", i, call, want)
		}
	}
	// Later inserts must not shift the continuation page or its global counts.
	if err := writer.Append(entries[1:2]); err != nil {
		t.Fatal(err)
	}
	older := readTestStore(t, reader, latest.Calls[len(latest.Calls)-1].ID, 2)
	if older.Total != latest.Total+1 || older.Succeeded != latest.Succeeded+1 || len(older.Calls) != 1 || older.Calls[0].Detail != "0" || older.Calls[0].Result != "TIMEOUT" {
		t.Fatalf("continuation = %+v", older)
	}
}

func TestClearWithInflightCalls(t *testing.T) {
	dir := t.TempDir()
	writer := openTestStore(t, dir)
	reader := openTestStore(t, dir)
	old := Call{Started: time.Now().Add(-time.Second), Method: "scan", Result: "ok"}
	if err := writer.Append([]Call{old}); err != nil {
		t.Fatal(err)
	}
	original := readTestStore(t, reader, 0, 1)
	if len(original.Calls) != 1 {
		t.Fatalf("before clear = %+v", original)
	}
	beforeClear := time.Now().UnixNano()
	if err := reader.Clear(); err != nil {
		t.Fatal(err)
	}
	afterClear := time.Now().UnixNano()
	var cutoff int64
	if err := reader.db.QueryRow(`SELECT cleared_at FROM activity_state WHERE id = 1`).Scan(&cutoff); err != nil {
		t.Fatal(err)
	}
	if cutoff < beforeClear || cutoff > afterClear {
		t.Fatalf("clear cutoff %d is outside [%d, %d]", cutoff, beforeClear, afterClear)
	}
	cleared := readTestStore(t, reader, 0, 10)
	if cleared.Total != 0 || cleared.Succeeded != 0 || len(cleared.Calls) != 0 {
		t.Fatalf("immediately after clear = %+v", cleared)
	}
	if err := writer.Append([]Call{
		{Started: time.Unix(0, cutoff-1), Method: "before", Result: "ok"},
		{Started: time.Unix(0, cutoff), Method: "equal", Result: "ok"},
		{Started: time.Unix(0, cutoff+1), Method: "after", Result: "TIMEOUT"},
	}); err != nil {
		t.Fatal(err)
	}
	got := readTestStore(t, reader, 0, 10)
	if got.Total != 2 || got.Succeeded != 1 || len(got.Calls) != 2 || got.Calls[0].Method != "after" || got.Calls[1].Method != "equal" || got.Calls[1].ID <= original.Calls[0].ID {
		t.Fatalf("post-clear writes = %+v", got)
	}
}

func TestWriterDoesNotInvalidateReadSnapshot(t *testing.T) {
	dir := t.TempDir()
	writer := openTestStore(t, dir)
	reader := openTestStore(t, dir)
	first := Call{Started: time.Now().Add(-time.Second), Method: "scan", Result: "ok"}
	if err := writer.Append([]Call{first}); err != nil {
		t.Fatal(err)
	}
	tx, err := reader.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	var total int64
	if err := tx.QueryRow(`SELECT total FROM activity_state WHERE id = 1`).Scan(&total); err != nil {
		t.Fatal(err)
	}
	if err := writer.Clear(); err != nil {
		t.Fatal(err)
	}
	calls, err := readCalls(tx, 0, 10)
	if err != nil || total != 1 || len(calls) != 1 || calls[0].Method != first.Method {
		t.Fatalf("snapshot after concurrent clear: total %d, calls %+v, err %v", total, calls, err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if got := readTestStore(t, reader, 0, 10); got.Total != 0 || len(got.Calls) != 0 {
		t.Fatalf("next snapshot = %+v", got)
	}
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
		if err := opened.store.Append([]Call{{Started: time.Now(), Method: "scan", Result: "ok"}}); err != nil {
			t.Error(err)
		}
	}
	if got := readTestStore(t, openTestStore(t, dir), 0, 0); got.Total != 2 || got.Succeeded != 2 || len(got.Calls) != 0 {
		t.Fatalf("combined counts = %+v", got)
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
	if got := readTestStore(t, monitor, 0, 0); got.Active != 2 || got.UnknownExtensionVersion ||
		!slices.Equal(got.ExtensionVersions, []string{"0.10.0", "0.4.0"}) || got.LastExtensionVersion != "0.10.0" {
		t.Fatalf("snapshot with two connections and reused PID = %+v", got)
	}
	if err := monitor.Clear(); err != nil {
		t.Fatal(err)
	}
	if got := readTestStore(t, monitor, 0, 0); got.Active != 2 || len(got.ExtensionVersions) != 2 {
		t.Fatalf("snapshot after clearing history = %+v", got)
	}
	if err := stopFirst(); err != nil {
		t.Fatal(err)
	}
	if err := stopFirst(); err != nil {
		t.Fatal(err)
	}
	if got := readTestStore(t, monitor, 0, 0); got.Active != 1 {
		t.Fatalf("active after stopping first connection = %d", got.Active)
	}
	if err := stopSecond(); err != nil {
		t.Fatal(err)
	}
	if got := readTestStore(t, monitor, 0, 0); got.Active != 0 || len(got.ExtensionVersions) != 0 || got.LastExtensionVersion != "0.10.0" {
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
	if err := initialize(legacy); err != nil {
		t.Fatal(err)
	}
	if _, err := legacy.Exec(`UPDATE activity_state SET total = 5 WHERE id = 1`); err != nil {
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
	got := readTestStore(t, monitor, 0, 0)
	if got.Total != 5 || got.Active != 2 || !got.UnknownExtensionVersion || !slices.Equal(got.ExtensionVersions, []string{"0.4.0"}) {
		t.Fatalf("snapshot shared with a legacy writer = %+v", got)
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
	if got := readTestStore(t, monitor, 0, 0); got.Active != 1 {
		t.Fatalf("active while child is alive = %d", got.Active)
	}
	if err := child.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	if err := child.Wait(); err == nil {
		t.Fatal("expected child to terminate without normal cleanup")
	}
	if got := readTestStore(t, monitor, 0, 0); got.Active != 0 {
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
