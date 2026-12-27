package hid

import "github.com/ALL-THE-SHIT-HUB/ATSH_Fox-WebUsb-HID/internal/usb"

type direction uint8

const (
	inputReport direction = iota
	outputReport
	featureReport
)

type reportLayout struct {
	sizes    [3][256]uint16 // padded payload bytes; zero means undeclared
	maximum  [3]uint16
	numbered bool
}

func (l *reportLayout) sendLength(dir direction, id uint8, n int) error {
	if n > maxReportSize {
		return usb.ErrResourceLimit
	}
	if size := l.sizes[dir][id]; size == 0 || n != int(size) {
		return usb.ErrUnsupported
	}
	return nil
}

func (l *reportLayout) inputFrame(frame []byte, padded bool) (uint8, []byte, error) {
	if len(frame) == 0 {
		return 0, nil, usb.ErrIO
	}
	var id uint8
	if l.numbered {
		id, frame = frame[0], frame[1:]
	}
	size := int(l.sizes[inputReport][id])
	if size == 0 || !validFrameLength(len(frame), size, int(l.maximum[inputReport]), padded) {
		return 0, nil, usb.ErrIO
	}
	return id, frame[:size], nil
}

func (l *reportLayout) featureFrame(id uint8, frame []byte, padded bool) ([]byte, error) {
	size := int(l.sizes[featureReport][id])
	if size == 0 || len(frame) == 0 || (id == 0 && frame[0] != 0) || !validFrameLength(len(frame)-1, size, int(l.maximum[featureReport]), padded) {
		return nil, usb.ErrIO
	}
	// WebHID exposes numbered feature responses as returned, even when the
	// device substitutes another byte for the report ID. Strip only the
	// synthetic zero slot of an unnumbered feature response.
	if id == 0 {
		return frame[1 : 1+size], nil
	}
	return frame[:1+size], nil
}

func validFrameLength(actual, size, largest int, padded bool) bool {
	return actual == size || (padded && actual == largest)
}

func vendorPage(page uint16) bool { return page >= 0xff00 }

// In addition to requiring vendor-defined application collections, disallow
// protected usages deeper in the tree or attached directly to report fields.
func permittedUsageRange(first, last uint32) bool {
	if first > last || first>>16 != last>>16 || first>>16 == 0 {
		return false
	}
	switch uint16(first >> 16) {
	case 0x07, 0xf1d0:
		return false // Keyboard/Keypad, FIDO
	case 0x01:
		lo, hi := uint16(first), uint16(last)
		for _, usage := range [...]uint16{1, 2, 6, 7, 0x80} { // Pointer, Mouse, Keyboard, Keypad, System Control
			if lo <= usage && usage <= hi {
				return false
			}
		}
		if (lo <= 0x8f && hi >= 0x81) || (lo <= 0xb6 && hi >= 0xa0) { // System Control commands
			return false
		}
	}
	return true
}

// Chromium's static device entries not covered by the existing WebUSB list.
// https://source.chromium.org/chromium/chromium/src/+/main:services/device/public/cpp/hid/hid_blocklist.cc
func additionalBlockedDevice(vid, pid uint16) bool {
	return (vid == 0x1209 && (pid == 0x4321 || pid == 0x4322 || pid == 0xf1d2)) || (vid == 0x1d50 && pid == 0x60fc)
}

type globalState struct {
	page                                             uint16
	id                                               uint8
	size, count                                      uint32
	logicalMin, logicalMax, physicalMin, physicalMax int32
	unit                                             uint32
	exponent                                         int8
}

type localState struct {
	usages           []uint32
	minimum, maximum *uint32
	hasOther         bool
}

func (s localState) usageRangeValid() bool {
	if s.minimum == nil && s.maximum == nil {
		return true
	}
	return s.minimum != nil && s.maximum != nil && len(s.usages) == 0 && permittedUsageRange(*s.minimum, *s.maximum)
}

func parseDescriptor(raw []byte, vendor uint16) ([]Collection, reportLayout, error) {
	var layout reportLayout
	if len(raw) > maxDescriptorSize {
		return nil, layout, usb.ErrResourceLimit
	}
	var bits [3][256]uint16
	var g globalState
	var local localState
	var stack []globalState
	var roots []Collection
	var ancestors []*Collection
	var unnumbered bool
	var entries int
	for len(raw) != 0 {
		prefix := raw[0]
		n := int(prefix & 3)
		if n == 3 {
			n = 4
		}
		if prefix == 0xfe || len(raw) < n+1 { // unrecognized long item or truncated short item
			return nil, layout, usb.ErrUnsupported
		}
		var value uint32
		for i := range n {
			value |= uint32(raw[i+1]) << (8 * i)
		}
		raw = raw[n+1:]
		switch prefix & 0xfc {
		case 0xa4: // Push
			if n != 0 || len(stack) == 16 {
				return nil, layout, usb.ErrUnsupported
			}
			stack = append(stack, g)
			continue
		case 0xb4: // Pop
			if n != 0 || len(stack) == 0 {
				return nil, layout, usb.ErrUnsupported
			}
			g, stack = stack[len(stack)-1], stack[:len(stack)-1]
			continue
		case 0xc0: // End Collection
			if n != 0 || len(ancestors) == 0 || len(local.usages) != 0 || local.minimum != nil || local.maximum != nil || local.hasOther {
				return nil, layout, usb.ErrUnsupported
			}
			ancestors = ancestors[:len(ancestors)-1]
			continue
		}
		if n == 0 {
			return nil, layout, usb.ErrUnsupported
		}
		switch prefix & 0xfc {
		case 0x04: // Usage Page
			if value == 0 || value > 0xffff {
				return nil, layout, usb.ErrUnsupported
			}
			g.page = uint16(value)
		case 0x14:
			g.logicalMin = signed(value, n)
		case 0x24:
			g.logicalMax = maximum(value, n, g.logicalMin)
		case 0x34:
			g.physicalMin = signed(value, n)
		case 0x44:
			g.physicalMax = maximum(value, n, g.physicalMin)
		case 0x54:
			g.exponent = nibble(value)
		case 0x64:
			g.unit = value
		case 0x74:
			g.size = value
		case 0x84:
			if n != 1 || value == 0 || unnumbered {
				return nil, layout, usb.ErrUnsupported
			}
			g.id = uint8(value)
			layout.numbered = true
		case 0x94:
			g.count = value
		case 0x08, 0x18, 0x28: // Usage / Minimum / Maximum
			if n < 4 {
				value |= uint32(g.page) << 16
			}
			if !permittedUsageRange(value, value) {
				return nil, layout, usb.ErrUnsupported
			}
			switch prefix & 0xfc {
			case 0x08:
				local.usages = append(local.usages, value)
			case 0x18:
				if local.minimum != nil {
					return nil, layout, usb.ErrUnsupported
				}
				local.minimum = &value
			case 0x28:
				if local.maximum != nil {
					return nil, layout, usb.ErrUnsupported
				}
				local.maximum = &value
			}
		case 0x38, 0x48, 0x58, 0x78, 0x88, 0x98: // Designator and string indices do not affect report framing.
			local.hasOther = true
		case 0xa0: // Collection
			if n != 1 || len(local.usages) != 1 || local.minimum != nil || local.maximum != nil || (value > 6 && value < 0x80) {
				return nil, layout, usb.ErrUnsupported
			}
			usage := local.usages[0]
			page, id := uint16(usage>>16), uint16(usage)
			if id == 0 || (len(ancestors) == 0 && value != 1) || (value == 1 && !vendorPage(page)) {
				return nil, layout, usb.ErrUnsupported
			}
			entries++
			if len(ancestors) == 16 || entries > 512 {
				return nil, layout, usb.ErrResourceLimit
			}
			group := &roots
			if len(ancestors) > 0 {
				group = &ancestors[len(ancestors)-1].Children
			}
			*group = append(*group, Collection{UsagePage: page, Usage: id, Type: uint8(value), Children: []Collection{}, InputReports: []Report{}, OutputReports: []Report{}, FeatureReports: []Report{}})
			ancestors = append(ancestors, &(*group)[len(*group)-1])
			local = localState{}
		case 0x80, 0x90, 0xb0: // Input / Output / Feature
			if len(ancestors) == 0 || value > 0x1ff || g.size == 0 || g.count == 0 || !local.usageRangeValid() || (layout.numbered && g.id == 0) {
				return nil, layout, usb.ErrUnsupported
			}
			unnumbered = g.id == 0
			dir := inputReport
			if prefix&0xfc == 0x90 {
				dir = outputReport
			} else if prefix&0xfc == 0xb0 {
				dir = featureReport
			}
			// Reject the interface, not just one view of a report shared among collections.
			// https://hid.spec.whatwg.org/blocklist.txt
			if vendor == 0x0b0e && dir == outputReport && g.id == 0x05 {
				for _, c := range ancestors {
					if c.UsagePage == 0xff00 {
						return nil, layout, usb.ErrUnsupported
					}
				}
			}
			total := uint64(bits[dir][g.id]) + uint64(g.size)*uint64(g.count)
			entries += len(ancestors) * (1 + len(local.usages)/8)
			if total > maxReportSize*8 || entries > 512 {
				return nil, layout, usb.ErrResourceLimit
			}
			bits[dir][g.id] = uint16(total)
			item := makeReportItem(value, dir, g, local)
			for _, c := range ancestors {
				reports := &c.InputReports
				if dir == outputReport {
					reports = &c.OutputReports
				} else if dir == featureReport {
					reports = &c.FeatureReports
				}
				appendReportItem(reports, g.id, item)
			}
			local = localState{}
		default:
			// Includes delimiter aliases and reserved items whose effect cannot be verified.
			return nil, layout, usb.ErrUnsupported
		}
	}
	if len(roots) == 0 || len(ancestors) != 0 || len(stack) != 0 || len(local.usages) != 0 || local.minimum != nil || local.maximum != nil || local.hasOther {
		return nil, layout, usb.ErrUnsupported
	}
	for _, c := range roots {
		if len(c.InputReports)+len(c.OutputReports)+len(c.FeatureReports) == 0 {
			return nil, layout, usb.ErrUnsupported
		}
	}
	for dir, lengths := range bits {
		for id, size := range lengths {
			layout.sizes[dir][id] = (size + 7) / 8
			layout.maximum[dir] = max(layout.maximum[dir], layout.sizes[dir][id])
		}
	}
	return roots, layout, nil
}

func appendReportItem(reports *[]Report, id uint8, item ReportItem) {
	for i := range *reports {
		r := &(*reports)[i]
		if r.ReportID == id {
			r.Items = append(r.Items, item)
			return
		}
	}
	*reports = append(*reports, Report{ReportID: id, Items: []ReportItem{item}})
}

func signed(value uint32, n int) int32 {
	shift := 32 - n*8
	return int32(value<<shift) >> shift
}

func maximum(value uint32, n int, minimum int32) int32 {
	if minimum < 0 {
		return signed(value, n)
	}
	return int32(value)
}

func nibble(v uint32) int8 { return int8(v<<4) >> 4 }

func makeReportItem(flags uint32, dir direction, g globalState, l localState) ReportItem {
	systems := [...]string{"none", "si-linear", "si-rotation", "english-linear", "english-rotation"}
	system := "reserved"
	if u := g.unit & 0xf; u < uint32(len(systems)) {
		system = systems[u]
	} else if u == 0xf {
		system = "vendor-defined"
	}
	return ReportItem{
		IsConstant: flags&1 != 0, IsArray: flags&2 == 0, IsAbsolute: flags&4 == 0,
		Wrap: flags&8 != 0, IsLinear: flags&16 == 0, HasPreferredState: flags&32 == 0,
		HasNull: flags&64 != 0, IsVolatile: dir != inputReport && flags&128 != 0, IsBufferedBytes: flags&256 != 0,
		IsRange: l.minimum != nil, UsageMinimum: l.minimum, UsageMaximum: l.maximum, Usages: l.usages,
		ReportSize: uint16(g.size), ReportCount: uint16(g.count), UnitExponent: g.exponent, UnitSystem: system,
		LengthExponent: nibble(g.unit >> 4), MassExponent: nibble(g.unit >> 8), TimeExponent: nibble(g.unit >> 12),
		TemperatureExponent: nibble(g.unit >> 16), CurrentExponent: nibble(g.unit >> 20), LuminousIntensityExponent: nibble(g.unit >> 24),
		LogicalMinimum: g.logicalMin, LogicalMaximum: g.logicalMax, PhysicalMinimum: g.physicalMin, PhysicalMaximum: g.physicalMax,
		Strings: []string{}, // Native HID backends do not consistently provide indexed strings.
	}
}
