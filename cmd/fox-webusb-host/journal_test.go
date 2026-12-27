package main

import (
	"testing"

	"github.com/ALL-THE-SHIT-HUB/ATSH_Fox-WebUsb-HID/internal/activity"
	"github.com/ALL-THE-SHIT-HUB/ATSH_Fox-WebUsb-HID/internal/protocol"
)

type stalledResult struct{}

func (stalledResult) TransferOutcome() (string, int) { return "stall", 0 }

func TestJournalPreservesOutcomesWithoutRecordingPayloads(t *testing.T) {
	dir := t.TempDir()
	j := openJournal(dir)
	if j == nil {
		t.Fatal("open journal failed")
	}
	j.Received(protocol.Request{V: 1, ID: 1, Op: "hello", Params: protocol.Params{ExtensionVersion: "0.4.0"}})
	j.Replied(protocol.Response{ID: 1, OK: true})
	j.Received(protocol.Request{V: 1, ID: 2, Op: "transfer_out", Params: protocol.Params{
		Session: "sensitive-session", Device: "sensitive-device", EndpointNumber: 2, Data: []byte("sensitive-payload"),
	}})
	j.Replied(protocol.Response{ID: 2, OK: true, Result: stalledResult{}})
	invalid := &protocol.Error{Name: "TypeError", Code: "INVALID_PARAMS"}
	j.Received(protocol.Request{V: 1, ID: 3, Op: "untrusted-operation", Error: invalid})
	j.Replied(protocol.Response{ID: 3, Error: invalid})
	j.Received(protocol.Request{V: 1, ID: 4, Op: "scan"})
	j.close()

	store, err := activity.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	got, err := store.Read(0, 10)
	if err != nil {
		t.Fatal(err)
	}
	if got.Total != 4 || got.Succeeded != 1 || got.Active != 0 || len(got.Calls) != 4 || got.LastExtensionVersion != "0.4.0" {
		t.Fatalf("unexpected snapshot: %+v", got)
	}
	for i, want := range []struct{ method, result, detail string }{
		{"scan", "DISCONNECTED", ""},
		{"invalid_request", "INVALID_PARAMS", ""},
		{"transfer_out", "stall", "endpoint=2, bytes=17, actual=0"},
		{"hello", "ok", ""},
	} {
		c := got.Calls[i]
		if c.Method != want.method || c.Result != want.result || c.Detail != want.detail {
			t.Fatalf("call %d = %+v; want %+v", i, c, want)
		}
	}
}
