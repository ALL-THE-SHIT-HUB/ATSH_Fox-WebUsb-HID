package main

import (
	"fmt"
	"os"
	"sync"
	"time"

	"github.com/ALL-THE-SHIT-HUB/ATSH_Fox-WebUsb-HID/internal/activity"
	"github.com/ALL-THE-SHIT-HUB/ATSH_Fox-WebUsb-HID/internal/hid"
	"github.com/ALL-THE-SHIT-HUB/ATSH_Fox-WebUsb-HID/internal/protocol"
)

// Browser RPCs stay on stdio. Only completed metadata crosses to the SQLite
// writer; no request or response buffers are retained by the journal.
type journal struct {
	mu      sync.Mutex
	pending map[uint64]journalEntry
	closed  bool
	rows    chan journalEntry
	done    chan struct{}
}

type journalEntry struct {
	activity.Call
	extensionVersion string
}

func openJournal(dir string) *journal {
	store, err := activity.Open(dir)
	if err != nil {
		journalError(err)
		return nil
	}
	j := &journal{pending: make(map[uint64]journalEntry), rows: make(chan journalEntry, 64), done: make(chan struct{})}
	go j.run(store)
	return j
}

func journalError(err error) {
	if err != nil {
		fmt.Fprintln(os.Stderr, "Fox activity log:", err)
	}
}

func (j *journal) Received(r protocol.Request) {
	entry := journalEntry{Call: activity.Call{Started: time.Now(), Method: "invalid_request"}}
	// Op is caller input until protocol validation succeeds. Never persist
	// unknown operation names or invalid request fields.
	if r.V == 1 && r.Error == nil {
		entry.Method, entry.Detail = r.Op, requestDetail(r)
		entry.extensionVersion = r.Params.ExtensionVersion
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if !j.closed {
		j.pending[r.ID] = entry
	}
}

func (j *journal) Replied(r protocol.Response) {
	j.mu.Lock()
	defer j.mu.Unlock()
	entry, ok := j.pending[r.ID]
	if !ok {
		return
	}
	delete(j.pending, r.ID)
	entry.Duration = time.Since(entry.Started)
	entry.Result = "ok"
	if r.Error != nil {
		entry.Result = r.Error.Code
	}
	if r.OK {
		switch value := r.Result.(type) {
		case interface{ TransferOutcome() (string, int) }:
			status, count := value.TransferOutcome()
			entry.Result = status
			entry.Detail += fmt.Sprintf(", actual=%d", count)
		case *hid.Input:
			if value != nil {
				entry.Detail = fmt.Sprintf("reportId=%d, actual=%d", value.ReportID, len(value.Data))
			}
		case []byte:
			entry.Detail += fmt.Sprintf(", actual=%d", len(value))
		}
	}
	j.rows <- entry
}

func (j *journal) close() {
	j.mu.Lock()
	j.closed = true
	for _, entry := range j.pending {
		entry.Result, entry.Duration = "DISCONNECTED", time.Since(entry.Started)
		j.rows <- entry
	}
	clear(j.pending)
	close(j.rows)
	j.mu.Unlock()
	<-j.done
}

func (j *journal) run(store *activity.Store) {
	defer close(j.done)
	defer func() { journalError(store.Close()) }()
	var stop func() error
	defer func() {
		if stop != nil {
			journalError(stop())
		}
	}()
	var batch [64]activity.Call
	queued := 0
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	flush := func() {
		if queued != 0 {
			journalError(store.Append(batch[:queued]))
			clear(batch[:queued])
			queued = 0
		}
	}
	for {
		select {
		case entry, ok := <-j.rows:
			if !ok {
				flush()
				return
			}
			if entry.Method == "hello" && entry.Result == "ok" {
				var err error
				stop, err = store.StartConnection(entry.extensionVersion)
				journalError(err)
			}
			batch[queued] = entry.Call
			queued++
			if queued == len(batch) {
				flush()
			}
		case <-tick.C:
			flush()
		}
	}
}

func requestDetail(r protocol.Request) string {
	p := r.Params
	switch r.Op {
	case "select_configuration":
		return fmt.Sprintf("configuration=%d", p.ConfigurationValue)
	case "claim_interface", "release_interface":
		return fmt.Sprintf("interface=%d", p.InterfaceNumber)
	case "select_alternate":
		return fmt.Sprintf("interface=%d, alternate=%d", p.InterfaceNumber, p.AlternateSetting)
	case "clear_halt":
		return fmt.Sprintf("endpoint=%d, direction=%s", p.EndpointNumber, p.Direction)
	case "transfer_in", "transfer_out":
		return fmt.Sprintf("endpoint=%d, bytes=%d", p.EndpointNumber, p.Length+len(p.Data))
	case "control_in", "control_out":
		return fmt.Sprintf("%s/%s, request=0x%02x, value=0x%04x, index=0x%04x, bytes=%d", p.Setup.RequestType, p.Setup.Recipient, p.Setup.Request, p.Setup.Value, p.Setup.Index, p.Length+len(p.Data))
	case "hid_send", "hid_send_feature":
		return fmt.Sprintf("reportId=%d, bytes=%d", p.ReportID, len(p.Data))
	case "hid_receive_feature":
		return fmt.Sprintf("reportId=%d", p.ReportID)
	default:
		return ""
	}
}
