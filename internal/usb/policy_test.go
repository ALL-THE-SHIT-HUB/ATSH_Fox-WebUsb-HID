package usb

import "testing"

func TestPolicyBlocklistVersions(t *testing.T) {
	p, err := parsePolicy("# versions\n1234:5678:0100 # comment\n")
	if err != nil {
		t.Fatal(err)
	}
	d := Descriptor{VendorID: 0x1234, ProductID: 0x5678, BCDDevice: 0x100, Configurations: []Configuration{{ConfigurationValue: 1, Interfaces: []Interface{{Alternates: []Alternate{{InterfaceClass: 255, Endpoints: []Endpoint{{EndpointNumber: 1, Direction: "in", Type: "bulk", PacketSize: 64}}}}}}}}}
	if p.Allows(d) {
		t.Fatal("maximum version not blocked")
	}
	d.BCDDevice++
	if !p.Allows(d) {
		t.Fatal("next device version blocked")
	}
	upstream, err := DefaultPolicy()
	if err != nil {
		t.Fatal(err)
	}
	d.VendorID, d.ProductID, d.BCDDevice = 0x24dc, 0x0101, 0xffff
	if upstream.Allows(d) {
		t.Fatal("unversioned entry must block every version")
	}
	if _, err = parsePolicy("1234:5678:+001"); err == nil {
		t.Fatal("accepted malformed hexadecimal field")
	}
}
