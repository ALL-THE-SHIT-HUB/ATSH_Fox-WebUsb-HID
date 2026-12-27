package host

import (
	"bytes"
	"testing"

	"github.com/ALL-THE-SHIT-HUB/ATSH_Fox-WebUsb-HID/internal/hid"
)

type hidFixture struct {
	handles []*hidHandle
}

func (*hidFixture) Scan() ([]hid.Candidate, error) {
	return []hid.Candidate{{Key: "attachment", Descriptor: hid.Descriptor{VendorID: 0xcafe, ProductID: 0x4011}}}, nil
}
func (f *hidFixture) Open(hid.Candidate) (hid.Handle, error) {
	h := new(hidHandle)
	f.handles = append(f.handles, h)
	return h, nil
}
func (*hidFixture) Close() {}

type hidHandle struct {
	closed  bool
	feature []byte
}

func (*hidHandle) Read() (*hid.Input, error) { return nil, nil }
func (h *hidHandle) Send(_ uint8, data []byte, feature bool) error {
	if feature {
		h.feature = bytes.Clone(data)
	}
	return nil
}
func (h *hidHandle) Receive(id uint8) ([]byte, error) { return append([]byte{id}, h.feature...), nil }
func (h *hidHandle) Close()                           { h.closed = true }

func TestHIDGrantReportAndDocumentEnd(t *testing.T) {
	backend := new(hidFixture)
	w := connectWithHID(t, new(fixture), backend)
	first, second := args("first", "attachment"), args("second", "attachment")
	feature := args("first", "attachment", "reportId", 7, "data", "Rm94")
	w.call("hid_scan", nil, "")
	w.call("hid_open", first, "ACCESS_DENIED")
	w.call("hid_authorize", first, "")
	w.call("hid_authorize", second, "STATE")
	w.call("hid_revoke", second, "ACCESS_DENIED")
	w.call("hid_send_feature", feature, "STATE")
	w.call("hid_open", first, "")
	w.call("hid_send_feature", feature, "")
	w.call("hid_close", first, "")
	w.call("hid_open", first, "")
	if got := w.call("hid_receive_feature", args("first", "attachment", "reportId", 7), ""); string(got) != `"B0ZveA=="` {
		t.Fatalf("feature report returned %s", got)
	}
	w.call("end_session", map[string]any{"session": "first"}, "")
	w.call("hid_authorize", second, "")
	w.call("hid_open", first, "ACCESS_DENIED")
	w.call("hid_open", second, "")
	w.in.Close()
	if err := <-w.done; err != nil {
		t.Fatal(err)
	}
	if len(backend.handles) != 2 || !backend.handles[0].closed || !backend.handles[1].closed {
		t.Fatalf("expected first handle to survive close/open and both document handles to be released: %+v", backend.handles)
	}
}
