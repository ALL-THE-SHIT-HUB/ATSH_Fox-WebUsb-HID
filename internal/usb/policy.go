package usb

import (
	_ "embed"
	"fmt"
	"strconv"
	"strings"
)

//go:embed blocklist.txt
var blocklist string

type Policy struct{ maximum map[uint32]uint16 }

func DefaultPolicy() (Policy, error) { return parsePolicy(blocklist) }

func parsePolicy(table string) (Policy, error) {
	p := Policy{maximum: make(map[uint32]uint16)}
	lineNo := 0
	for line := range strings.SplitSeq(table, "\n") {
		lineNo++
		line, _, _ = strings.Cut(line, "#")
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		fields := strings.Split(line, ":")
		if len(fields) < 2 || len(fields) > 3 {
			return Policy{}, fmt.Errorf("invalid blocklist line %d", lineNo)
		}
		values := [3]uint16{2: 0xffff}
		for i, field := range fields {
			v, err := strconv.ParseUint(field, 16, 16)
			if len(field) != 4 || strings.HasPrefix(field, "+") || err != nil {
				return Policy{}, fmt.Errorf("invalid blocklist line %d", lineNo)
			}
			values[i] = uint16(v)
		}
		key := uint32(values[0])<<16 | uint32(values[1])
		if prev, ok := p.maximum[key]; !ok || values[2] > prev {
			p.maximum[key] = values[2]
		}
	}
	return p, nil
}

func protected(class uint8) bool {
	switch class {
	case 0x01, 0x03, 0x08, 0x09, 0x0b, 0x0e, 0x10, 0xe0:
		return true
	}
	return false
}

// AllowsDeviceID applies the device blocklist independently of interface class.
func (p Policy) AllowsDeviceID(vendor, product, release uint16) bool {
	max, blocked := p.maximum[uint32(vendor)<<16|uint32(product)]
	return p.maximum != nil && (!blocked || release > max)
}

func (p Policy) Allows(d Descriptor) bool {
	if !p.AllowsDeviceID(d.VendorID, d.ProductID, d.BCDDevice) || protected(d.DeviceClass) {
		return false
	}
	var configs [256]bool
	usable := false
	for _, c := range d.Configurations {
		if c.ConfigurationValue == 0 || configs[c.ConfigurationValue] || len(c.Interfaces) == 0 {
			return false
		}
		configs[c.ConfigurationValue] = true
		var interfaces [256]bool
		var active [32]bool
		for _, i := range c.Interfaces {
			if interfaces[i.InterfaceNumber] {
				return false
			}
			interfaces[i.InterfaceNumber] = true
			var alternates [256]bool
			for _, a := range i.Alternates {
				if alternates[a.AlternateSetting] || protected(a.InterfaceClass) {
					return false
				}
				alternates[a.AlternateSetting] = true
				var endpoints [32]bool
				for _, e := range a.Endpoints {
					if e.EndpointNumber == 0 || e.EndpointNumber > 15 || (e.Direction != "in" && e.Direction != "out") {
						return false
					}
					address := e.EndpointNumber
					if e.Direction == "in" {
						address += 16
					}
					if endpoints[address] {
						return false
					}
					endpoints[address] = true
					if a.AlternateSetting == 0 {
						if active[address] {
							return false
						}
						active[address] = true
					}
					if e.Type == "bulk" || e.Type == "interrupt" {
						usable = true
					}
				}
			}
			if !alternates[0] {
				return false
			}
		}
	}
	return usable
}
