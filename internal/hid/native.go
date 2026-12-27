//go:build windows || linux || darwin

package hid

/*
#cgo windows pkg-config: hidapi-winapi
#cgo windows CFLAGS: -DHID_API_NO_EXPORT_DEFINE
#cgo windows LDFLAGS: -l:libhidapi.a -lsetupapi -lcfgmgr32
#cgo linux pkg-config: hidapi-hidraw
#cgo darwin pkg-config: hidapi
#cgo darwin LDFLAGS: -framework IOKit -framework CoreFoundation
#include <hidapi.h>
#include <stdlib.h>
#include <stdint.h>
#include <string.h>
#include <wchar.h>

#if HID_API_VERSION < HID_API_MAKE_VERSION(0, 14, 0)
#error HIDAPI 0.14 or later is required
#endif

struct fox_hid_generation {
	uint64_t first, second, third;
	unsigned parent, siblings;
};
int fox_hid_generation(const char *path, struct fox_hid_generation *out);
void fox_hid_prepare(void);
void fox_hid_prepare_handle(hid_device *dev);

static int fox_hid_empty(void) {
	const wchar_t *error = hid_error(NULL);
	return error && (wcscmp(error, L"Success") == 0 || wcscmp(error, L"No HID devices found in the system.") == 0);
}

static int fox_hid_name(const wchar_t *src, uint32_t *out, int max) {
	int n = 0;
	while (src && *src && n < max) {
		uint32_t ch = (uint32_t)*src++;
		if (sizeof(wchar_t) == 2 && ch >= 0xd800 && ch <= 0xdbff) {
			uint32_t low = (uint32_t)*src;
			if (low < 0xdc00 || low > 0xdfff) return 0;
			++src;
			ch = 0x10000 + ((ch - 0xd800) << 10) + (low - 0xdc00);
		}
		if ((ch >= 0xd800 && ch <= 0xdfff) || ch > 0x10ffff) return 0;
		out[n++] = ch;
	}
	return n;
}
*/
import "C"

import (
	"bytes"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"unicode/utf8"
	"unsafe"

	"github.com/ALL-THE-SHIT-HUB/ATSH_Fox-WebUsb-HID/internal/usb"
)

const (
	maxHIDEntries = 128
	maxHIDChoices = 32
)

// HIDAPI initialization and enumeration modify library-global state. Darwin
// additionally schedules IOHIDManager on the thread's CFRunLoop.
var library struct {
	sync.Mutex
	users int
}

var darwinThread = sync.OnceValue(func() chan func() {
	jobs := make(chan func())
	go func() {
		runtime.LockOSThread()
		for job := range jobs {
			job()
		}
	}()
	return jobs
})

func onLibraryThread(job func()) {
	library.Lock()
	defer library.Unlock()
	if runtime.GOOS != "darwin" {
		job()
		return
	}
	done := make(chan struct{})
	darwinThread() <- func() {
		job()
		close(done)
	}
	<-done
}

type backend struct {
	mu      sync.Mutex
	active  bool
	closed  bool
	policy  usb.Policy
	nextKey uint64
	current map[string]Candidate // by private OS enumeration path
	handles map[*nativeHandle]struct{}
}

// New constructs a backend without initializing HIDAPI or opening a device.
func New() Backend { return &backend{} }

type generation struct {
	first, second, third uint64
	parent, siblings     uint32
}

type attachment struct {
	path       string
	generation generation
	vendor     uint16
	product    uint16
	release    uint16
	page       uint16
	usage      uint16
	descriptor []byte
	layout     reportLayout
}

func (b *backend) activate() error {
	if b.closed {
		return usb.ErrNotFound
	}
	if !b.active {
		policy, err := usb.DefaultPolicy()
		if err != nil {
			return usb.ErrIO
		}
		b.policy = policy
		if library.users == 0 {
			if C.hid_init() != 0 {
				return usb.ErrIO
			}
			C.fox_hid_prepare()
		}
		library.users++
		b.active = true
	}
	return nil
}

func (b *backend) Scan() (result []Candidate, err error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	onLibraryThread(func() {
		if err = b.activate(); err == nil {
			result, err = b.scan()
		}
	})
	return result, err
}

type scanEntry struct {
	info    *C.struct_hid_device_info
	meta    attachment
	allowed bool
}

type scanGroup struct {
	expected uint32
	seen     uint32
	allowed  bool
}

func (b *backend) scan() ([]Candidate, error) {
	entries := C.hid_enumerate(0, 0)
	if entries == nil && C.fox_hid_empty() == 0 {
		return nil, usb.ErrIO
	}
	defer C.hid_free_enumeration(entries)

	byPath := make(map[string]scanEntry)
	var order []string
	groups := make(map[uint32]scanGroup)
	for info, n := entries, 0; info != nil; info, n = info.next, n+1 {
		if n == maxHIDEntries {
			return nil, usb.ErrResourceLimit
		}
		if info.bus_type != C.HID_API_BUS_USB || info.path == nil {
			continue
		}
		path := C.GoString(info.path)
		if path == "" || len(path) > 4096 {
			continue
		}
		vendor, product, release := uint16(info.vendor_id), uint16(info.product_id), uint16(info.release_number)
		allowed := vendorPage(uint16(info.usage_page)) && info.usage != 0 && b.policy.AllowsDeviceID(vendor, product, release) && !additionalBlockedDevice(vendor, product)
		if existing, ok := byPath[path]; ok {
			// hidraw and IOKit may list nested collection usage pairs as
			// extra records for the same path. Parse the whole descriptor.
			if allowed && !existing.allowed {
				existing.meta.page, existing.meta.usage = uint16(info.usage_page), uint16(info.usage)
				existing.allowed = true
				byPath[path] = existing
			}
			continue
		}
		if !allowed && runtime.GOOS == "linux" {
			// Do not open or stat generic input devices for descriptor scans.
			continue
		}
		gen := probeGeneration(info.path)
		if gen.first == 0 && gen.second == 0 && gen.third == 0 {
			continue
		}
		byPath[path] = scanEntry{info: info, allowed: allowed, meta: attachment{
			path: path, generation: gen, vendor: vendor, product: product, release: release, page: uint16(info.usage_page), usage: uint16(info.usage),
		}}
		order = append(order, path)
		if gen.parent != 0 {
			group, seen := groups[gen.parent]
			group.allowed = allowed && (!seen || (group.allowed && group.expected == gen.siblings))
			group.expected = gen.siblings
			group.seen++
			groups[gen.parent] = group
		}
	}

	next := make(map[string]Candidate)
	for _, path := range order {
		e := byPath[path]
		if group, ok := groups[e.meta.generation.parent]; !e.allowed || (ok && (!group.allowed || group.expected != group.seen)) {
			continue
		}
		previous, found := b.current[path]
		if found && previous.identity.sameAttachment(e.meta) {
			next[path] = previous
			continue
		}
		var raw [maxDescriptorSize + 1]byte
		// Enumeration opens only metadata-filtered candidates and never reads or writes reports.
		// Never keep the probe handle; Open independently validates the actual handle it returns.
		dev := C.hid_open_path(e.info.path)
		if dev == nil {
			invalidateGroup(groups, e.meta.generation.parent)
			continue
		}
		n, ok := descriptorOf(dev, e.info.path, &e.meta, raw[:])
		C.hid_close(dev)
		if !ok {
			invalidateGroup(groups, e.meta.generation.parent)
			continue
		}
		collections, layout, err := parseDescriptor(raw[:n], e.meta.vendor)
		if err != nil || !matchesTopLevel(collections, e.meta.page, e.meta.usage) {
			invalidateGroup(groups, e.meta.generation.parent)
			continue
		}
		b.nextKey++
		e.meta.descriptor = bytes.Clone(raw[:n])
		e.meta.layout = layout
		next[path] = Candidate{Key: strconv.FormatUint(b.nextKey, 10), Descriptor: Descriptor{
			VendorID: e.meta.vendor, ProductID: e.meta.product, ProductName: productName(e.info.product_string), Collections: collections,
		}, identity: &e.meta}
	}
	result := make([]Candidate, 0, min(len(next), maxHIDChoices))
	for _, path := range order {
		candidate, ok := next[path]
		if !ok {
			continue
		}
		if group, exists := groups[candidate.identity.generation.parent]; exists && !group.allowed {
			delete(next, path)
			continue
		}
		if len(result) == maxHIDChoices {
			return nil, usb.ErrResourceLimit
		}
		result = append(result, candidate)
	}
	b.current = next
	return result, nil
}

func invalidateGroup(groups map[uint32]scanGroup, parent uint32) {
	if group, ok := groups[parent]; ok {
		group.allowed = false
		groups[parent] = group
	}
}

func (a *attachment) sameAttachment(other attachment) bool {
	return a.generation == other.generation && a.vendor == other.vendor && a.product == other.product && a.release == other.release && a.page == other.page && a.usage == other.usage
}

func matchesTopLevel(collections []Collection, page, usage uint16) bool {
	for _, c := range collections {
		if c.UsagePage == page && c.Usage == usage {
			return true
		}
	}
	return false
}

func probeGeneration(path *C.char) generation {
	var gen C.struct_fox_hid_generation
	if C.fox_hid_generation(path, &gen) == 0 {
		return generation{}
	}
	return generation{uint64(gen.first), uint64(gen.second), uint64(gen.third), uint32(gen.parent), uint32(gen.siblings)}
}

func descriptorOf(dev *C.hid_device, path *C.char, a *attachment, out []byte) (int, bool) {
	matches := false
	for info, n := C.hid_get_device_info(dev), 0; info != nil && n < maxHIDEntries; info, n = info.next, n+1 {
		if info.bus_type == C.HID_API_BUS_USB && uint16(info.vendor_id) == a.vendor && uint16(info.product_id) == a.product && uint16(info.release_number) == a.release && uint16(info.usage_page) == a.page && uint16(info.usage) == a.usage && info.path != nil && C.strcmp(info.path, path) == 0 {
			matches = true
			break
		}
	}
	if !matches {
		return 0, false
	}
	n := int(C.hid_get_report_descriptor(dev, nativeBytes(out), C.size_t(len(out))))
	return n, n > 0 && n <= maxDescriptorSize && probeGeneration(path) == a.generation
}

func productName(src *C.wchar_t) string {
	var runes [256]rune
	n := int(C.fox_hid_name(src, (*C.uint32_t)(unsafe.Pointer(&runes[0])), C.int(len(runes))))
	var name strings.Builder
	for _, r := range runes[:n] {
		if name.Len()+utf8.RuneLen(r) > 256 {
			break
		}
		name.WriteRune(r)
	}
	return name.String()
}

func (b *backend) Open(candidate Candidate) (handle Handle, err error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	a := candidate.identity
	if b.closed || a == nil || b.current[a.path].identity != a || b.current[a.path].Key != candidate.Key {
		return nil, usb.ErrNotFound
	}
	onLibraryThread(func() {
		path := C.CString(a.path)
		defer C.free(unsafe.Pointer(path))
		if probeGeneration(path) != a.generation {
			err = usb.ErrNotFound
			return
		}
		dev := C.hid_open_path(path)
		if dev == nil {
			err = usb.ErrIO
			if probeGeneration(path) != a.generation {
				err = usb.ErrNotFound
			}
			return
		}
		var raw [maxDescriptorSize + 1]byte
		n, matches := descriptorOf(dev, path, a, raw[:])
		if !matches || !bytes.Equal(raw[:n], a.descriptor) {
			C.hid_close(dev)
			err = usb.ErrNotFound
			return
		}
		// Only reuse the parsed limits after checking the exact descriptor
		// bytes from the newly opened handle.
		C.fox_hid_prepare_handle(dev)
		h := &nativeHandle{backend: b, dev: dev, attachment: a}
		if b.handles == nil {
			b.handles = make(map[*nativeHandle]struct{})
		}
		b.handles[h] = struct{}{}
		handle = h
	})
	return handle, err
}

func (b *backend) Close() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return
	}
	b.closed = true
	for h := range b.handles {
		h.close()
	}
	b.handles, b.current = nil, nil
	if b.active {
		onLibraryThread(func() {
			library.users--
			if library.users == 0 {
				C.hid_exit()
			}
		})
	}
}

type nativeHandle struct {
	backend    *backend
	mu         sync.Mutex
	dev        *C.hid_device
	attachment *attachment
	buffer     [maxReportSize + 2]byte // extra byte to detect oversized input
}

func nativeBytes(b []byte) *C.uchar { return (*C.uchar)(unsafe.Pointer(&b[0])) }

func (h *nativeHandle) Read() (*Input, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.dev == nil {
		return nil, usb.ErrNotFound
	}
	layout := &h.attachment.layout
	if layout.maximum[inputReport] == 0 {
		return nil, nil
	}
	limit := int(layout.maximum[inputReport]) + 2
	n, err := C.hid_read_timeout(h.dev, nativeBytes(h.buffer[:]), C.size_t(limit), 0)
	if n < 0 {
		return nil, h.reportError(err)
	}
	if n == 0 {
		return nil, nil
	}
	if int(n) > limit {
		return nil, usb.ErrIO
	}
	id, payload, frameErr := layout.inputFrame(h.buffer[:n], runtime.GOOS == "windows")
	if frameErr != nil {
		return nil, frameErr
	}
	return &Input{ReportID: id, Data: bytes.Clone(payload)}, nil
}

func (h *nativeHandle) Send(id uint8, data []byte, feature bool) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.dev == nil {
		return usb.ErrNotFound
	}
	dir := outputReport
	if feature {
		dir = featureReport
	}
	layout := &h.attachment.layout
	if err := layout.sendLength(dir, id, len(data)); err != nil {
		return err
	}
	h.buffer[0] = id
	copy(h.buffer[1:], data)
	n := len(data) + 1
	var sent C.int
	var err error
	if feature {
		sent, err = C.hid_send_feature_report(h.dev, nativeBytes(h.buffer[:]), C.size_t(n))
	} else {
		sent, err = C.hid_write(h.dev, nativeBytes(h.buffer[:]), C.size_t(n))
	}
	if sent < 0 {
		return h.reportError(err)
	}
	if int(sent) != n && !(runtime.GOOS == "windows" && !feature && int(sent) == 1+int(layout.maximum[dir])) {
		return usb.ErrIO
	}
	return nil
}

func (h *nativeHandle) Receive(id uint8) ([]byte, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.dev == nil {
		return nil, usb.ErrNotFound
	}
	layout := &h.attachment.layout
	size := int(layout.sizes[featureReport][id])
	if size == 0 {
		return nil, usb.ErrUnsupported
	}
	limit := size + 1
	if runtime.GOOS == "windows" {
		limit = int(layout.maximum[featureReport]) + 1
	}
	h.buffer[0] = id
	n, err := C.hid_get_feature_report(h.dev, nativeBytes(h.buffer[:]), C.size_t(limit))
	if n < 0 {
		return nil, h.reportError(err)
	}
	if int(n) > limit {
		return nil, usb.ErrIO
	}
	payload, frameErr := layout.featureFrame(id, h.buffer[:n], runtime.GOOS == "windows")
	if frameErr != nil {
		return nil, frameErr
	}
	return bytes.Clone(payload), nil
}

func (h *nativeHandle) reportError(err error) error {
	path := C.CString(h.attachment.path)
	defer C.free(unsafe.Pointer(path))
	if probeGeneration(path) != h.attachment.generation {
		return usb.ErrNotFound
	}
	// hidraw forwards the kernel's timeout and disconnection errors. Other
	// backends do not expose portable error codes; never forward driver text.
	if runtime.GOOS == "linux" {
		switch err {
		case syscall.ETIMEDOUT:
			return usb.ErrTimeout
		case syscall.ENODEV, syscall.ENXIO:
			return usb.ErrNotFound
		}
	}
	return usb.ErrIO
}

func (h *nativeHandle) Close() {
	h.backend.mu.Lock()
	defer h.backend.mu.Unlock()
	h.close()
	delete(h.backend.handles, h)
}

func (h *nativeHandle) close() {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.dev != nil {
		onLibraryThread(func() { C.hid_close(h.dev) })
		h.dev = nil
	}
}
