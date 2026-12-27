package hid

import (
	"bytes"
	"errors"
	"testing"

	"github.com/ALL-THE-SHIT-HUB/ATSH_Fox-WebUsb-HID/internal/usb"
)

func descriptor(body ...byte) []byte {
	raw := []byte{0x06, 0x00, 0xff, 0x09, 0x01, 0xa1, 0x01}
	return append(append(raw, body...), 0xc0)
}

func TestDescriptorPolicy(t *testing.T) {
	valid := descriptor(0x75, 8, 0x95, 2, 0x81, 2)
	for _, tc := range []struct {
		name   string
		raw    []byte
		vendor uint16
		err    error
	}{
		{"vendor application", valid, 0, nil},
		{"mixed top-level keyboard", append(bytes.Clone(valid), 0x05, 0x01, 0x09, 0x06, 0xa1, 0x01, 0x81, 0x02, 0xc0), 0, usb.ErrUnsupported},
		{"mixed top-level application", append(bytes.Clone(valid), 0x05, 0x0c, 0x09, 0x01, 0xa1, 0x01, 0x81, 0x02, 0xc0), 0, usb.ErrUnsupported},
		{"nested FIDO usage", descriptor(0x06, 0xd0, 0xf1, 0x09, 1, 0xa1, 0, 0xc0), 0, usb.ErrUnsupported},
		{"extended mouse usage on report", descriptor(0x75, 8, 0x95, 2, 0x0b, 2, 0, 1, 0, 0x81, 2), 0, usb.ErrUnsupported},
		{"range crossing system control", descriptor(0x75, 8, 0x95, 2, 0x1b, 0x7f, 0, 1, 0, 0x2b, 0x90, 0, 1, 0, 0x81, 2), 0, usb.ErrUnsupported},
		{"system dock usage on feature", descriptor(0x75, 8, 0x95, 2, 0x0b, 0xa0, 0, 1, 0, 0xb1, 2), 0, usb.ErrUnsupported},
		{"shared Jabra output refused", descriptor(0x85, 5, 0x75, 8, 0x95, 2, 0x91, 2), 0x0b0e, usb.ErrUnsupported},
		{"Jabra input unaffected", descriptor(0x85, 5, 0x75, 8, 0x95, 2, 0x81, 2), 0x0b0e, nil},
		{"truncated collection", valid[:len(valid)-1], 0, usb.ErrUnsupported},
		{"unknown item", descriptor(0xfd, 1, 0x75, 8, 0x95, 2, 0x81, 2), 0, usb.ErrUnsupported},
		{"mixed numbered and unnumbered", descriptor(0x75, 8, 0x95, 2, 0x81, 2, 0x85, 1, 0x91, 2), 0, usb.ErrUnsupported},
		{"zero report ID declaration", descriptor(0x85, 0, 0x75, 8, 0x95, 2, 0x81, 2), 0, usb.ErrUnsupported},
		{"oversized aggregate", descriptor(0x75, 8, 0x96, 0, 0x10, 0x81, 2, 0x95, 1, 0x81, 2), 0, usb.ErrResourceLimit},
		{"oversized product", descriptor(0x77, 0xff, 0xff, 0xff, 0xff, 0x97, 0xff, 0xff, 0xff, 0xff, 0x81, 2), 0, usb.ErrResourceLimit},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, _, got := parseDescriptor(tc.raw, tc.vendor); !errors.Is(got, tc.err) {
				t.Fatalf("parseDescriptor: got %v, want %v", got, tc.err)
			}
		})
	}
}

func TestReportDirectionsAndLengths(t *testing.T) {
	collections, layout, err := parseDescriptor(descriptor(
		0x85, 1, 0x75, 8, 0x95, 3, 0x81, 2,
		0x85, 2, 0x95, 6, 0x81, 2,
		0x85, 4, 0x75, 3, 0x95, 3, 0x91, 2,
		0x09, 2, 0xa1, 0x02, 0x95, 2, 0x91, 2, 0xc0,
		0x85, 5, 0x75, 8, 0x95, 2, 0xb1, 2,
	), 0)
	if err != nil {
		t.Fatal(err)
	}
	out := collections[0].OutputReports[0]
	if out.ReportID != 4 || len(out.Items) != 2 || out.Items[0].ReportSize != 3 || out.Items[1].ReportCount != 2 || len(collections[0].Children[0].OutputReports[0].Items) != 1 {
		t.Fatalf("nested fields were not represented in report order: %+v", collections)
	}
	for _, tc := range []struct {
		dir direction
		id  uint8
		n   int
		err error
	}{
		{outputReport, 4, 2, nil},
		{outputReport, 4, 1, usb.ErrUnsupported},
		{outputReport, 4, 3, usb.ErrUnsupported},
		{outputReport, 1, 3, usb.ErrUnsupported},
		{outputReport, 5, 2, usb.ErrUnsupported},
		{featureReport, 4, 2, usb.ErrUnsupported},
		{featureReport, 5, 2, nil},
		{featureReport, 5, maxReportSize + 1, usb.ErrResourceLimit},
	} {
		if got := layout.sendLength(tc.dir, tc.id, tc.n); !errors.Is(got, tc.err) {
			t.Errorf("dir=%d id=%d n=%d: got %v, want %v", tc.dir, tc.id, tc.n, got, tc.err)
		}
	}
	if id, data, err := layout.inputFrame([]byte{1, 0, 8, 9, 0, 0, 0}, true); err != nil || id != 1 || !bytes.Equal(data, []byte{0, 8, 9}) {
		t.Fatalf("numbered/padded input: id=%d data=%v err=%v", id, data, err)
	}
	for _, data := range [][]byte{{1, 2}, {1, 0, 8, 9, 0}, {4, 7, 8}, {0, 7, 8}, {}} {
		if _, _, err := layout.inputFrame(data, true); !errors.Is(err, usb.ErrIO) {
			t.Errorf("accepted invalid input frame %v", data)
		}
	}
	feature := []byte{0x99, 7, 8} // Bytes returned in place of the ID remain observable.
	if data, err := layout.featureFrame(5, feature, false); err != nil || !bytes.Equal(data, feature) {
		t.Fatalf("numbered feature: data=%v err=%v", data, err)
	}
	if _, err := layout.featureFrame(4, feature, false); !errors.Is(err, usb.ErrIO) {
		t.Fatalf("accepted undeclared feature ID")
	}
}

func TestUnnumberedReportPayloadStartsAtByteZero(t *testing.T) {
	_, layout, err := parseDescriptor(descriptor(0x75, 8, 0x95, 2, 0x81, 2, 0xb1, 2), 0)
	if err != nil {
		t.Fatal(err)
	}
	if id, data, err := layout.inputFrame([]byte{0x3f, 0}, false); err != nil || id != 0 || !bytes.Equal(data, []byte{0x3f, 0}) {
		t.Fatalf("unnumbered input: id=%d data=%v err=%v", id, data, err)
	}
	if data, err := layout.featureFrame(0, []byte{0, 0x3f, 0}, false); err != nil || !bytes.Equal(data, []byte{0x3f, 0}) {
		t.Fatalf("unnumbered feature: data=%v err=%v", data, err)
	}
}
