package libusb

import (
	"strings"
	"testing"

	"github.com/ALL-THE-SHIT-HUB/ATSH_Fox-WebUsb-HID/internal/usb"
)

func TestRawConfigRequiresCompleteDescriptorTree(t *testing.T) {
	cfg := usb.Configuration{ConfigurationValue: 1, Interfaces: []usb.Interface{{
		InterfaceNumber: 2,
		Alternates: []usb.Alternate{{InterfaceClass: 0xff, Endpoints: []usb.Endpoint{{
			EndpointNumber: 3, Direction: "in", Type: "bulk", PacketSize: 64,
		}}}},
	}}}
	valid := []byte{
		9, 2, 25, 0, 1, 1, 0, 0x80, 50,
		9, 4, 2, 0, 1, 0xff, 0, 0, 0,
		7, 5, 0x83, 2, 64, 0, 0,
	}
	if !matchesRawConfig(valid, cfg, 0, [][]uint8{{0}}) {
		t.Fatal("complete configuration rejected")
	}
	for name, mutate := range map[string]func([]byte) []byte{
		"truncated alternate tree": func(raw []byte) []byte { raw[4] = 2; return raw },
		"truncated endpoint list":  func(raw []byte) []byte { raw[13] = 2; return raw },
		"contradictory class":      func(raw []byte) []byte { raw[14] = 3; return raw },
		"extra alternate group": func(raw []byte) []byte {
			raw = append(raw, 9, 4, 2, 1, 0, 3, 0, 0, 0)
			raw[2] = byte(len(raw))
			return raw
		},
	} {
		t.Run(name, func(t *testing.T) {
			if matchesRawConfig(mutate(append([]byte(nil), valid...)), cfg, 0, [][]uint8{{0}}) {
				t.Fatal("incomplete or contradictory configuration accepted")
			}
		})
	}
}

func TestDecodeStringValidatesPastUTF8Limit(t *testing.T) {
	wide := strings.Repeat("\x00\x08", 86) // U+0800: three UTF-8 bytes
	valid := decodeString([]byte(wide))
	if valid == nil || *valid != strings.Repeat("\u0800", 85) {
		t.Fatalf("string was not truncated on a UTF-8 boundary: %v", valid)
	}
	if invalid := decodeString([]byte(wide + "\x00\xd8")); invalid != nil {
		t.Fatal("unpaired trailing UTF-16 surrogate was accepted")
	}
}
