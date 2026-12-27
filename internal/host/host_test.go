package host

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"io"
	"slices"
	"strconv"
	"testing"

	"github.com/ALL-THE-SHIT-HUB/ATSH_Fox-WebUsb-HID/internal/appversion"
	"github.com/ALL-THE-SHIT-HUB/ATSH_Fox-WebUsb-HID/internal/hid"
	"github.com/ALL-THE-SHIT-HUB/ATSH_Fox-WebUsb-HID/internal/usb"
)

type fixture struct {
	devices []usb.Device
	handles []*fixtureHandle
	closed  bool
	started chan struct{}
	wait    bool
}

func (f *fixture) Scan() ([]usb.Device, error) { return f.devices, nil }
func (f *fixture) Close() error                { f.closed = true; return nil }
func (f *fixture) Open(string) (usb.Handle, error) {
	h := &fixtureHandle{value: 1, f: f}
	f.handles = append(f.handles, h)
	return h, nil
}

type fixtureHandle struct {
	value     uint8
	f         *fixture
	closed    bool
	transfers int
}

func (h *fixtureHandle) Configuration() (*uint8, error)    { v := h.value; return &v, nil }
func (h *fixtureHandle) SelectConfiguration(v uint8) error { h.value = v; return nil }
func (*fixtureHandle) Claim(uint8) error                   { return nil }
func (*fixtureHandle) Release(uint8) error                 { return nil }
func (*fixtureHandle) SelectAlternate(uint8, uint8) error  { return nil }
func (*fixtureHandle) ClearHalt(uint8) error               { return nil }
func (*fixtureHandle) Reset() error                        { return nil }
func (h *fixtureHandle) Close() error                      { h.closed = true; return nil }
func (h *fixtureHandle) Transfer(ctx context.Context, r usb.TransferRequest) (usb.TransferResult, error) {
	h.transfers++
	if h.f.wait {
		h.f.started <- struct{}{}
		<-ctx.Done()
		return usb.TransferResult{}, ctx.Err()
	}
	if r.In {
		n := copy(r.Data, []byte{42})
		return usb.TransferResult{Status: "ok", Count: n}, nil
	}
	return usb.TransferResult{Status: "stall"}, nil
}

func descriptor() usb.Descriptor {
	alt0 := usb.Alternate{InterfaceClass: 255, Endpoints: []usb.Endpoint{{EndpointNumber: 1, Direction: "in", Type: "bulk", PacketSize: 64}, {EndpointNumber: 1, Direction: "out", Type: "interrupt", PacketSize: 64}}}
	alt1 := usb.Alternate{AlternateSetting: 1, InterfaceClass: 255, Endpoints: []usb.Endpoint{{EndpointNumber: 2, Direction: "in", Type: "bulk", PacketSize: 64}}}
	return usb.Descriptor{VendorID: 0xcafe, ProductID: 0x4011, Configurations: []usb.Configuration{{ConfigurationValue: 1, Interfaces: []usb.Interface{{InterfaceNumber: 2, Alternates: []usb.Alternate{alt0, alt1}}}}, {ConfigurationValue: 2, Interfaces: []usb.Interface{{InterfaceNumber: 3, Alternates: []usb.Alternate{alt0}}}}}}
}

type wire struct {
	t    *testing.T
	in   *io.PipeWriter
	out  *io.PipeReader
	done chan error
	seq  int
}

func connect(t *testing.T, f *fixture) *wire {
	return connectWithHID(t, f, nil)
}

func connectWithHID(t *testing.T, f *fixture, backend hid.Backend) *wire {
	in, w := io.Pipe()
	r, out := io.Pipe()
	done := make(chan error, 1)
	go func() { done <- Serve(in, out, f, backend, nil, nil); out.Close(); in.Close() }()
	t.Cleanup(func() { w.Close(); r.Close() })
	c := &wire{t, w, r, done, 0}
	var hello struct {
		Version     int    `json:"version"`
		HostVersion string `json:"hostVersion"`
	}
	if err := json.Unmarshal(c.call("hello", nil, ""), &hello); err != nil || hello.Version != 1 || hello.HostVersion != appversion.Current {
		t.Fatalf("old extension handshake got %+v, %v", hello, err)
	}
	return c
}
func (w *wire) send(op string, p map[string]any) int {
	w.t.Helper()
	w.seq++
	if p == nil {
		p = map[string]any{}
	}
	data, _ := json.Marshal(map[string]any{"v": 1, "id": w.seq, "op": op, "params": p})
	if err := binary.Write(w.in, binary.NativeEndian, uint32(len(data))); err != nil {
		w.t.Fatal(err)
	}
	if _, err := w.in.Write(data); err != nil {
		w.t.Fatal(err)
	}
	return w.seq
}
func (w *wire) read(id int, code string) json.RawMessage {
	w.t.Helper()
	var n uint32
	if e := binary.Read(w.out, binary.NativeEndian, &n); e != nil {
		w.t.Fatal(e)
	}
	b := make([]byte, n)
	if _, e := io.ReadFull(w.out, b); e != nil {
		w.t.Fatal(e)
	}
	var resp struct {
		ID     int
		OK     bool
		Result json.RawMessage
		Error  struct{ Code string }
	}
	if e := json.Unmarshal(b, &resp); e != nil || resp.ID != id || resp.OK != (code == "") || resp.Error.Code != code {
		w.t.Fatalf("%s: want ID=%d, code=%q; decode=%v", b, id, code, e)
	}
	return resp.Result
}
func (w *wire) call(op string, p map[string]any, code string) json.RawMessage {
	w.t.Helper()
	return w.read(w.send(op, p), code)
}
func args(s, id string, fields ...any) map[string]any {
	p := map[string]any{"session": s, "device": id}
	for i := 0; i < len(fields); i += 2 {
		p[fields[i].(string)] = fields[i+1]
	}
	return p
}
func openFixture(w *wire) {
	w.call("scan", nil, "")
	w.call("authorize", args("s", "1"), "")
	w.call("open", args("s", "1"), "")
	w.call("claim_interface", args("s", "1", "interfaceNumber", 2), "")
}
func TestHostTransfersAndProtectedAttachment(t *testing.T) {
	protected := descriptor()
	protected.Configurations[1].Interfaces[0].Alternates = append(slices.Clone(protected.Configurations[1].Interfaces[0].Alternates), usb.Alternate{AlternateSetting: 1, InterfaceClass: 3})
	f := &fixture{devices: []usb.Device{{ID: "1", Descriptor: descriptor()}, {ID: "protected", Descriptor: protected}}}
	w := connect(t, f)
	var scan struct{ Devices []usb.Device }
	if e := json.Unmarshal(w.call("scan", nil, ""), &scan); e != nil || len(scan.Devices) != 1 || scan.Devices[0].ID != "1" {
		t.Fatalf("unexpected scan: %+v, %v", scan, e)
	}
	w.call("authorize", args("s", "protected"), "NOT_FOUND")
	w.call("claim_interface", args("s", "protected", "interfaceNumber", 3), "NOT_FOUND")
	w.call("control_out", args("s", "protected", "setup", map[string]any{"requestType": "vendor", "recipient": "device", "request": 0, "value": 0, "index": 0}, "data", ""), "NOT_FOUND")
	w.call("reset", args("s", "protected"), "NOT_FOUND")
	w.call("open", args("s", "1"), "ACCESS_DENIED")
	openFixture(w)
	for _, tc := range []struct {
		length int
		want   string
	}{{64, `{"status":"ok","data":"Kg=="}`}, {0, `{"status":"ok","data":""}`}, {65536, `{"status":"ok","data":"Kg=="}`}} {
		if got := string(w.call("transfer_in", args("s", "1", "endpointNumber", 1, "length", tc.length), "")); got != tc.want {
			t.Fatalf("length %d: %s", tc.length, got)
		}
	}
	w.call("transfer_in", args("s", "1", "endpointNumber", 1, "length", 65537), "INVALID_PARAMS")
	if got := string(w.call("transfer_out", args("s", "1", "endpointNumber", 1, "data", "AQ=="), "")); got != `{"status":"stall","bytesWritten":0}` {
		t.Fatal(got)
	}
	w.call("select_alternate", args("s", "1", "interfaceNumber", 2, "alternateSetting", 1), "")
	w.call("transfer_in", args("s", "1", "endpointNumber", 1, "length", 1), "NOT_FOUND")
	w.call("transfer_in", args("s", "1", "endpointNumber", 2, "length", 1), "")
	w.call("release_interface", args("s", "1", "interfaceNumber", 2), "")
	w.call("select_configuration", args("s", "1", "configurationValue", 2), "")
	w.call("claim_interface", args("s", "1", "interfaceNumber", 3), "")
	w.call("transfer_in", args("s", "1", "endpointNumber", 2, "length", 1), "NOT_FOUND")
	w.in.Close()
	if e := <-w.done; e != nil || !f.closed || len(f.handles) != 1 || !f.handles[0].closed || f.handles[0].transfers != 5 {
		t.Fatalf("cleanup/transfer count: %v, %+v", e, f)
	}
}

func TestHostOwnershipAndHandleLimit(t *testing.T) {
	f := &fixture{}
	for i := 1; i <= 5; i++ {
		f.devices = append(f.devices, usb.Device{ID: strconv.Itoa(i), Descriptor: descriptor()})
	}
	w := connect(t, f)
	w.call("scan", nil, "")
	for i := 1; i <= 5; i++ {
		id := strconv.Itoa(i)
		w.call("authorize", args("s", id), "")
		code := ""
		if i == 5 {
			code = "RESOURCE_LIMIT"
		}
		w.call("open", args("s", id), code)
	}
	w.call("authorize", args("t", "1"), "")
	w.call("open", args("t", "1"), "ACCESS_DENIED")
	w.call("close", args("s", "1"), "")
	w.call("open", args("t", "1"), "")
	w.in.Close()
	if e := <-w.done; e != nil {
		t.Fatal(e)
	}
}

func TestHostCancellationAndTimeout(t *testing.T) {
	for _, op := range []string{"revoke", "end_session", "EOF", "timeout"} {
		t.Run(op, func(t *testing.T) {
			f := &fixture{devices: []usb.Device{{ID: "1", Descriptor: descriptor()}}, wait: true, started: make(chan struct{})}
			w := connect(t, f)
			openFixture(w)
			id := w.send("transfer_in", args("s", "1", "endpointNumber", 1, "length", 1))
			<-f.started
			switch op {
			case "revoke", "end_session":
				p := map[string]any{"session": "s"}
				if op == "revoke" {
					p["device"] = "1"
				}
				end := w.send(op, p)
				w.read(id, "CANCELLED")
				w.read(end, "")
				w.call("open", args("s", "1"), "ACCESS_DENIED")
			case "timeout":
				w.read(id, "TIMEOUT")
			}
			w.in.Close()
			if e := <-w.done; e != nil || !f.closed || !f.handles[0].closed {
				t.Fatalf("resources not released: %v", e)
			}
		})
	}
}
