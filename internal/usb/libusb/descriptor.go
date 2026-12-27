package libusb

/*
#include <libusb.h>

static const struct libusb_interface *fox_interfaces(const struct libusb_config_descriptor *config) {
	return config->interface;
}
*/
import "C"

import (
	"encoding/binary"
	"time"
	"unicode/utf16"
	"unicode/utf8"
	"unsafe"

	"github.com/ALL-THE-SHIT-HUB/ATSH_Fox-WebUsb-HID/internal/usb"
)

// A lower bound on the serialized descriptor, before string I/O and JSON
// encoding. Count fixed keys only so no descriptor that could fit is rejected.
const (
	configCost = len(`"configurationValue","configurationName","interfaces"`)
	ifaceCost  = len(`"interfaceNumber","alternates"`)
	altCost    = len(`"alternateSetting","interfaceClass","interfaceSubclass","interfaceProtocol","interfaceName","endpoints"`)
	endCost    = len(`"endpointNumber","direction","type","packetSize"`)
)

type scanBudget struct{ deadline time.Time }

func (b scanBudget) millis() C.uint {
	remaining := time.Until(b.deadline)
	if remaining <= 0 {
		return 0
	}
	return C.uint(min((remaining+time.Millisecond-1)/time.Millisecond, 100))
}

func readDescriptor(dev *C.libusb_device, policy usb.Policy, budget scanBudget) (usb.Descriptor, bool, error) {
	var raw C.struct_libusb_device_descriptor
	if rc := C.libusb_get_device_descriptor(dev, &raw); rc != 0 {
		if rc == C.LIBUSB_ERROR_NO_MEM {
			return usb.Descriptor{}, false, usb.ErrResourceLimit
		}
		return usb.Descriptor{}, false, nil
	}
	if raw.bLength != C.LIBUSB_DT_DEVICE_SIZE || raw.bDescriptorType != C.LIBUSB_DT_DEVICE || raw.bNumConfigurations == 0 {
		return usb.Descriptor{}, false, nil
	}
	d := usb.Descriptor{
		VendorID: uint16(raw.idVendor), ProductID: uint16(raw.idProduct),
		BCDUSB: uint16(raw.bcdUSB), BCDDevice: uint16(raw.bcdDevice),
		DeviceClass: uint8(raw.bDeviceClass), DeviceSubclass: uint8(raw.bDeviceSubClass), DeviceProtocol: uint8(raw.bDeviceProtocol),
		Configurations: make([]usb.Configuration, raw.bNumConfigurations),
	}
	var values [256]bool
	var configNames [256]uint8
	var altNames [256][][]uint8
	var lengths [256]int
	var minimumWireSize int
	for i := range d.Configurations {
		var cfg *C.struct_libusb_config_descriptor
		if rc := C.libusb_get_config_descriptor(dev, C.uint8_t(i), &cfg); rc != 0 {
			if rc == C.LIBUSB_ERROR_NO_MEM {
				return usb.Descriptor{}, false, usb.ErrResourceLimit
			}
			return usb.Descriptor{}, false, nil
		}
		parsed, name, names, ok := readConfig(cfg, &minimumWireSize)
		lengths[i] = int(cfg.wTotalLength)
		C.libusb_free_config_descriptor(cfg)
		if minimumWireSize > maxFrameSize {
			return usb.Descriptor{}, false, usb.ErrResourceLimit
		}
		if !ok || lengths[i] < C.LIBUSB_DT_CONFIG_SIZE || values[parsed.ConfigurationValue] {
			return usb.Descriptor{}, false, nil
		}
		d.Configurations[i], configNames[i], altNames[i] = parsed, name, names
		values[parsed.ConfigurationValue] = true
	}
	if !policy.Allows(d) {
		return usb.Descriptor{}, false, nil
	}
	if budget.millis() == 0 {
		return usb.Descriptor{}, false, usb.ErrTimeout
	}
	var handle *C.libusb_device_handle
	if rc := C.libusb_open(dev, &handle); rc != 0 {
		if rc == C.LIBUSB_ERROR_NO_MEM {
			return usb.Descriptor{}, false, usb.ErrResourceLimit
		}
		return usb.Descriptor{}, false, nil
	}
	defer C.libusb_close(handle)

	// libusb's cached parser may shorten counts or ignore trailing bytes on
	// incomplete configurations. Check the declared structure independently.
	for i := range d.Configurations {
		timeout := budget.millis()
		if timeout == 0 {
			return usb.Descriptor{}, false, usb.ErrTimeout
		}
		bytes := make([]byte, lengths[i])
		n := int(C.libusb_control_transfer(handle, C.LIBUSB_ENDPOINT_IN, C.LIBUSB_REQUEST_GET_DESCRIPTOR,
			C.uint16_t(C.LIBUSB_DT_CONFIG<<8|i), 0, (*C.uchar)(unsafe.SliceData(bytes)), C.uint16_t(len(bytes)), timeout))
		if n == C.LIBUSB_ERROR_NO_MEM {
			return usb.Descriptor{}, false, usb.ErrResourceLimit
		}
		if n != len(bytes) || !matchesRawConfig(bytes, d.Configurations[i], configNames[i], altNames[i]) {
			return usb.Descriptor{}, false, nil
		}
	}

	strings := stringReader{handle: handle, budget: budget}
	d.ManufacturerName = strings.read(uint8(raw.iManufacturer))
	d.ProductName = strings.read(uint8(raw.iProduct))
	d.SerialNumber = strings.read(uint8(raw.iSerialNumber))
	for i := range d.Configurations {
		cfg := &d.Configurations[i]
		cfg.ConfigurationName = strings.read(configNames[i])
		for j := range cfg.Interfaces {
			iface := &cfg.Interfaces[j]
			for k := range iface.Alternates {
				iface.Alternates[k].InterfaceName = strings.read(altNames[i][j][k])
			}
		}
	}
	return d, true, nil
}

func readConfig(raw *C.struct_libusb_config_descriptor, minimumWireSize *int) (usb.Configuration, uint8, [][]uint8, bool) {
	bad := usb.Configuration{}
	if raw.bLength != C.LIBUSB_DT_CONFIG_SIZE || raw.bDescriptorType != C.LIBUSB_DT_CONFIG || raw.bConfigurationValue == 0 ||
		raw.bNumInterfaces == 0 || C.fox_interfaces(raw) == nil {
		return bad, 0, nil, false
	}
	*minimumWireSize += configCost + ifaceCost*int(raw.bNumInterfaces)
	if *minimumWireSize > maxFrameSize {
		return bad, 0, nil, false
	}
	cfg := usb.Configuration{ConfigurationValue: uint8(raw.bConfigurationValue), Interfaces: make([]usb.Interface, raw.bNumInterfaces)}
	names := make([][]uint8, raw.bNumInterfaces)
	used := [256]bool{}
	addresses := [256]bool{}
	for i, group := range unsafe.Slice(C.fox_interfaces(raw), int(raw.bNumInterfaces)) {
		if group.num_altsetting <= 0 || group.num_altsetting > 256 || group.altsetting == nil {
			return bad, 0, nil, false
		}
		alts := unsafe.Slice(group.altsetting, int(group.num_altsetting))
		*minimumWireSize += altCost * len(alts)
		if *minimumWireSize > maxFrameSize {
			return bad, 0, nil, false
		}
		number := alts[0].bInterfaceNumber
		if used[number] {
			return bad, 0, nil, false
		}
		used[number] = true
		iface := usb.Interface{InterfaceNumber: uint8(number), Alternates: make([]usb.Alternate, len(alts))}
		names[i] = make([]uint8, len(alts))
		altUsed := [256]bool{}
		within := [256]bool{}
		for j, item := range alts {
			if item.bLength != C.LIBUSB_DT_INTERFACE_SIZE || item.bDescriptorType != C.LIBUSB_DT_INTERFACE ||
				item.bInterfaceNumber != number || altUsed[item.bAlternateSetting] || item.bNumEndpoints > 30 ||
				(item.bNumEndpoints != 0 && item.endpoint == nil) {
				return bad, 0, nil, false
			}
			altUsed[item.bAlternateSetting] = true
			*minimumWireSize += endCost * int(item.bNumEndpoints)
			if *minimumWireSize > maxFrameSize {
				return bad, 0, nil, false
			}
			alt := usb.Alternate{
				AlternateSetting: uint8(item.bAlternateSetting), InterfaceClass: uint8(item.bInterfaceClass),
				InterfaceSubclass: uint8(item.bInterfaceSubClass), InterfaceProtocol: uint8(item.bInterfaceProtocol),
				Endpoints: make([]usb.Endpoint, item.bNumEndpoints),
			}
			epUsed := [256]bool{}
			for k, ep := range unsafe.Slice(item.endpoint, int(item.bNumEndpoints)) {
				address := uint8(ep.bEndpointAddress)
				if address&0x0f == 0 || address&0x70 != 0 || epUsed[address] || addresses[address] ||
					ep.bLength < C.LIBUSB_DT_ENDPOINT_SIZE || ep.bDescriptorType != C.LIBUSB_DT_ENDPOINT || ep.wMaxPacketSize&0x7ff == 0 {
					return bad, 0, nil, false
				}
				epUsed[address], within[address] = true, true
				e := usb.Endpoint{EndpointNumber: address & 0x0f, Direction: "out", PacketSize: uint16(ep.wMaxPacketSize) & 0x7ff}
				if address&0x80 != 0 {
					e.Direction = "in"
				}
				switch ep.bmAttributes & 3 {
				case C.LIBUSB_TRANSFER_TYPE_ISOCHRONOUS:
					e.Type = "isochronous"
				case C.LIBUSB_TRANSFER_TYPE_BULK:
					e.Type = "bulk"
				case C.LIBUSB_TRANSFER_TYPE_INTERRUPT:
					e.Type = "interrupt"
				default:
					return bad, 0, nil, false
				}
				alt.Endpoints[k] = e
			}
			iface.Alternates[j], names[i][j] = alt, uint8(item.iInterface)
		}
		if !altUsed[0] {
			return bad, 0, nil, false
		}
		for addr, present := range within {
			addresses[addr] = addresses[addr] || present
		}
		cfg.Interfaces[i] = iface
	}
	return cfg, uint8(raw.iConfiguration), names, true
}

func matchesRawConfig(raw []byte, cfg usb.Configuration, configName uint8, altNames [][]uint8) bool {
	if len(raw) < 9 || raw[0] != 9 || raw[1] != C.LIBUSB_DT_CONFIG || int(binary.LittleEndian.Uint16(raw[2:4])) != len(raw) ||
		int(raw[4]) != len(cfg.Interfaces) || raw[5] != cfg.ConfigurationValue || raw[6] != configName {
		return false
	}
	i, j, k := 0, 0, 0
	var endpoints []usb.Endpoint
	for raw = raw[9:]; len(raw) != 0; {
		if len(raw) < 2 || raw[0] < 2 || int(raw[0]) > len(raw) {
			return false
		}
		part := raw[:raw[0]]
		raw = raw[len(part):]
		switch part[1] {
		case C.LIBUSB_DT_INTERFACE:
			if k != len(endpoints) || len(part) != 9 || i >= len(cfg.Interfaces) {
				return false
			}
			iface := cfg.Interfaces[i]
			alt := iface.Alternates[j]
			if part[2] != iface.InterfaceNumber || part[3] != alt.AlternateSetting || int(part[4]) != len(alt.Endpoints) ||
				part[5] != alt.InterfaceClass || part[6] != alt.InterfaceSubclass || part[7] != alt.InterfaceProtocol || part[8] != altNames[i][j] {
				return false
			}
			endpoints, k = alt.Endpoints, 0
			j++
			if j == len(iface.Alternates) {
				i, j = i+1, 0
			}
		case C.LIBUSB_DT_ENDPOINT:
			if len(part) < 7 || k >= len(endpoints) {
				return false
			}
			ep := endpoints[k]
			address := ep.EndpointNumber
			if ep.Direction == "in" {
				address |= 0x80
			}
			if part[2] != address || binary.LittleEndian.Uint16(part[4:6])&0x7ff != ep.PacketSize {
				return false
			}
			switch part[3] & 3 {
			case C.LIBUSB_TRANSFER_TYPE_ISOCHRONOUS:
				if ep.Type != "isochronous" {
					return false
				}
			case C.LIBUSB_TRANSFER_TYPE_BULK:
				if ep.Type != "bulk" {
					return false
				}
			case C.LIBUSB_TRANSFER_TYPE_INTERRUPT:
				if ep.Type != "interrupt" {
					return false
				}
			default:
				return false
			}
			k++
		case C.LIBUSB_DT_DEVICE, C.LIBUSB_DT_CONFIG:
			return false
		}
	}
	return i == len(cfg.Interfaces) && j == 0 && k == len(endpoints)
}

func activeConfiguration(dev *C.libusb_device, d usb.Descriptor) (*uint8, error) {
	var cfg *C.struct_libusb_config_descriptor
	switch C.libusb_get_active_config_descriptor(dev, &cfg) {
	case C.LIBUSB_SUCCESS:
		value := uint8(cfg.bConfigurationValue)
		C.libusb_free_config_descriptor(cfg)
		if configurationExists(d, value) {
			return &value, nil
		}
	case C.LIBUSB_ERROR_NO_MEM:
		return nil, usb.ErrResourceLimit
	case C.LIBUSB_ERROR_NO_DEVICE:
		return nil, usb.ErrNotFound
	}
	return nil, nil
}

func configurationExists(d usb.Descriptor, value uint8) bool {
	for _, cfg := range d.Configurations {
		if cfg.ConfigurationValue == value {
			return true
		}
	}
	return false
}

type stringReader struct {
	handle *C.libusb_device_handle
	budget scanBudget
	loaded [256]bool
	cache  [256]*string
	lang   uint16
}

func (r *stringReader) descriptor(index uint8, data *[255]byte) []byte {
	timeout := r.budget.millis()
	if timeout == 0 {
		return nil
	}
	n := int(C.libusb_control_transfer(r.handle, C.LIBUSB_ENDPOINT_IN, C.LIBUSB_REQUEST_GET_DESCRIPTOR,
		C.uint16_t(C.LIBUSB_DT_STRING<<8|int(index)), C.uint16_t(r.lang), (*C.uchar)(unsafe.Pointer(data)), C.uint16_t(len(data)), timeout))
	if n < 2 || n > len(data) || n%2 != 0 || int(data[0]) != n || data[1] != C.LIBUSB_DT_STRING {
		return nil
	}
	return data[2:n]
}

func (r *stringReader) read(index uint8) *string {
	if index == 0 || r.loaded[index] {
		return r.cache[index]
	}
	var data [255]byte
	if !r.loaded[0] {
		r.loaded[0] = true
		if languages := r.descriptor(0, &data); len(languages) >= 2 {
			r.lang = binary.LittleEndian.Uint16(languages)
		}
	}
	r.loaded[index] = true
	if r.lang == 0 {
		return nil
	}
	if value := r.descriptor(index, &data); value != nil {
		r.cache[index] = decodeString(value)
	}
	return r.cache[index]
}

func decodeString(data []byte) *string {
	var out [256]byte
	n := 0
	truncated := false
	for len(data) >= 2 {
		r := rune(binary.LittleEndian.Uint16(data))
		data = data[2:]
		if utf16.IsSurrogate(r) {
			if len(data) < 2 {
				return nil
			}
			r = utf16.DecodeRune(r, rune(binary.LittleEndian.Uint16(data)))
			if r == utf8.RuneError {
				return nil
			}
			data = data[2:]
		}
		if n+utf8.RuneLen(r) > len(out) {
			truncated = true
		}
		if !truncated {
			n += utf8.EncodeRune(out[n:], r)
		}
	}
	if len(data) != 0 {
		return nil
	}
	s := string(out[:n])
	return &s
}
