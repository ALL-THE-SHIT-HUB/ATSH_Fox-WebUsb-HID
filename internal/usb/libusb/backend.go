// Package libusb implements the native USB backend using the system libusb.
package libusb

/*
#cgo pkg-config: libusb-1.0
#include <libusb.h>

static void LIBUSB_CALL fox_discard_log(libusb_context *ctx, enum libusb_log_level level, const char *message) {
	(void)ctx;
	(void)level;
	(void)message;
}

static int fox_init(libusb_context **ctx) {
	libusb_set_log_cb(NULL, fox_discard_log, LIBUSB_LOG_CB_GLOBAL);
#if LIBUSB_API_VERSION >= 0x0100010A
	const struct libusb_init_option silent = {
		.option = LIBUSB_OPTION_LOG_LEVEL, .value.ival = LIBUSB_LOG_LEVEL_NONE,
	};
	return libusb_init_context(ctx, &silent, 1);
#else
	return libusb_init(ctx);
#endif
}

static int fox_events(libusb_context *ctx) {
	struct timeval wait = { 0, 100000 };
	return libusb_handle_events_timeout_completed(ctx, &wait, NULL);
}
*/
import "C"

import (
	"encoding/json"
	"math"
	"strconv"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"github.com/ALL-THE-SHIT-HUB/ATSH_Fox-WebUsb-HID/internal/usb"
)

const (
	maxEnumerated = 128
	maxCandidates = 32
	maxFrameSize  = 256 * 1024
	// Allow the largest v1 request ID, regardless of who triggered this scan.
	scanEnvelope = `{"v":1,"id":9007199254740991,"ok":true,"result":{"devices":[]}}`
)

type attachment struct {
	device   usb.Device
	wireSize int // serialized with configurationValue:null
	gone     atomic.Bool
}

type backend struct {
	mu        sync.Mutex
	ctx       *C.libusb_context
	stopping  chan struct{}
	stop      chan struct{}
	done      chan struct{}
	eventFail chan struct{}
	policy    usb.Policy
	nextID    uint64
	devices   map[*C.libusb_device]*attachment
	handles   map[*handle]struct{}
}

// New initializes a private libusb context with no driver-detach behavior.
func New() (usb.Backend, error) {
	policy, err := usb.DefaultPolicy()
	if err != nil {
		return nil, err
	}
	b := &backend{
		policy:    policy,
		stopping:  make(chan struct{}),
		stop:      make(chan struct{}),
		done:      make(chan struct{}),
		eventFail: make(chan struct{}),
		devices:   make(map[*C.libusb_device]*attachment),
		handles:   make(map[*handle]struct{}),
	}
	if rc := C.fox_init(&b.ctx); rc != 0 {
		return nil, usbError(rc)
	}
	go b.events()
	return b, nil
}

func (b *backend) events() {
	defer close(b.done)
	failed := false
	for {
		select {
		case <-b.stop:
			return
		default:
		}
		if rc := C.fox_events(b.ctx); rc < 0 && rc != C.LIBUSB_ERROR_INTERRUPTED {
			if !failed {
				failed = true
				close(b.eventFail)
			}
			// An event error is fatal to subsequent work, but pending native
			// cancellations still need the event loop to reap completions.
			time.Sleep(100 * time.Millisecond)
		}
	}
}

func (b *backend) Scan() ([]usb.Device, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := b.ready(); err != nil {
		return nil, err
	}
	var list **C.libusb_device
	count := C.libusb_get_device_list(b.ctx, &list)
	if count < 0 {
		return nil, usbError(C.int(count))
	}
	defer C.libusb_free_device_list(list, 1)
	if count > maxEnumerated {
		return nil, usb.ErrResourceLimit
	}

	nextID := b.nextID
	var next [maxCandidates]*attachment
	var refs [maxCandidates]*C.libusb_device
	devices := make([]usb.Device, 0, min(int(count), maxCandidates))
	budget := scanBudget{deadline: time.Now().Add(2 * time.Second)}
	responseSize := len(scanEnvelope)
	for _, dev := range unsafe.Slice(list, int(count)) {
		item := b.devices[dev]
		if item == nil || item.gone.Load() {
			d, eligible, err := readDescriptor(dev, b.policy, budget)
			if err != nil {
				return nil, err
			}
			if !eligible {
				continue
			}
			if nextID == math.MaxUint64 {
				return nil, usb.ErrResourceLimit
			}
			nextID++
			device := usb.Device{ID: strconv.FormatUint(nextID, 10), Descriptor: d}
			encoded, err := json.Marshal(device)
			if err != nil {
				return nil, usb.ErrIO
			}
			item = &attachment{device: device, wireSize: len(encoded)}
		}
		index := len(devices)
		if index == maxCandidates {
			return nil, usb.ErrResourceLimit
		}
		entry := item.device
		cfg, err := activeConfiguration(dev, entry.Descriptor)
		if err == usb.ErrNotFound || item.gone.Load() {
			continue
		}
		if err != nil {
			return nil, err
		}
		entry.ConfigurationValue = cfg
		responseSize += item.wireSize
		if cfg != nil {
			responseSize -= len("null") - decimalSize(*cfg)
		}
		if index != 0 {
			responseSize++ // comma between array entries
		}
		if responseSize > maxFrameSize {
			return nil, usb.ErrResourceLimit
		}
		next[index], refs[index] = item, dev
		devices = append(devices, entry)
	}

	// Hold old refs until the candidate list and its response are known to fit.
	// In particular a failed scan never masquerades as an unplug.
	for dev, item := range b.devices {
		present := false
		for i, ref := range refs[:len(devices)] {
			if ref == dev && next[i] == item {
				present = true
				break
			}
		}
		if !present {
			item.gone.Store(true)
			C.libusb_unref_device(dev)
			delete(b.devices, dev)
		}
	}
	for i, dev := range refs[:len(devices)] {
		if b.devices[dev] == nil {
			C.libusb_ref_device(dev)
			b.devices[dev] = next[i]
		}
	}
	b.nextID = nextID
	return devices, nil
}

func decimalSize(value uint8) int {
	switch {
	case value >= 100:
		return 3
	case value >= 10:
		return 2
	default:
		return 1
	}
}

func (b *backend) Open(id string) (usb.Handle, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := b.ready(); err != nil {
		return nil, err
	}
	for dev, item := range b.devices {
		if item.device.ID != id || item.gone.Load() {
			continue
		}
		var raw *C.libusb_device_handle
		if rc := C.libusb_open(dev, &raw); rc != 0 {
			if rc == C.LIBUSB_ERROR_NO_DEVICE {
				item.gone.Store(true)
			}
			return nil, usbError(rc)
		}
		h := &handle{b: b, item: item, raw: raw}
		if _, err := h.configurationLocked(); err != nil {
			h.closeLocked()
			return nil, err
		}
		b.handles[h] = struct{}{}
		return h, nil
	}
	return nil, usb.ErrNotFound
}

func (b *backend) ready() error {
	if b.ctx == nil {
		return usb.ErrIO
	}
	select {
	case <-b.eventFail:
		return usb.ErrIO
	default:
		return nil
	}
}

func (b *backend) Close() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.ctx == nil {
		return nil
	}
	close(b.stopping)
	for h := range b.handles {
		h.mu.Lock()
		h.closeLocked()
		h.mu.Unlock()
	}
	clear(b.handles)
	for dev, item := range b.devices {
		item.gone.Store(true)
		C.libusb_unref_device(dev)
	}
	clear(b.devices)
	close(b.stop)
	C.libusb_interrupt_event_handler(b.ctx)
	<-b.done
	C.libusb_exit(b.ctx)
	b.ctx = nil
	return nil
}

func usbError(rc C.int) error {
	switch rc {
	case 0:
		return nil
	case C.LIBUSB_ERROR_NO_DEVICE, C.LIBUSB_ERROR_NOT_FOUND:
		return usb.ErrNotFound
	case C.LIBUSB_ERROR_NOT_SUPPORTED:
		return usb.ErrUnsupported
	case C.LIBUSB_ERROR_TIMEOUT:
		return usb.ErrTimeout
	case C.LIBUSB_ERROR_NO_MEM:
		return usb.ErrResourceLimit
	default:
		return usb.ErrIO
	}
}
