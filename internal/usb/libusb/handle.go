package libusb

/*
#include <libusb.h>
*/
import "C"

import (
	"runtime"
	"sync"

	"github.com/ALL-THE-SHIT-HUB/ATSH_Fox-WebUsb-HID/internal/usb"
)

// Each handle is called serially by the host. Its mutex also keeps the native
// handle alive while attachment/connection cleanup races a running operation.
type handle struct {
	mu      sync.Mutex
	b       *backend
	item    *attachment
	raw     *C.libusb_device_handle
	config  uint8
	claimed uint32 // libusb supports interface numbers 0–31
}

func (h *handle) statusLocked() error {
	if h.item.gone.Load() {
		h.closeLocked()
		return usb.ErrNotFound
	}
	select {
	case <-h.b.stopping:
		return usb.ErrIO
	case <-h.b.eventFail:
		return usb.ErrIO
	default:
	}
	if h.raw == nil {
		return usb.ErrIO
	}
	return nil
}

func (h *handle) Configuration() (*uint8, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if err := h.statusLocked(); err != nil {
		return nil, err
	}
	return h.configurationLocked()
}

func (h *handle) currentLocked() (uint8, error) {
	var active C.int
	if rc := C.libusb_get_configuration(h.raw, &active); rc != 0 {
		return 0, h.translateLocked(rc)
	}
	if active < 0 || active > 255 || (active != 0 && !configurationExists(h.item.device.Descriptor, uint8(active))) {
		return 0, usb.ErrIO
	}
	return uint8(active), nil
}

func (h *handle) configurationLocked() (*uint8, error) {
	active, err := h.currentLocked()
	if err != nil {
		return nil, err
	}
	if h.claimed != 0 && active != h.config {
		h.closeLocked()
		return nil, usb.ErrIO
	}
	h.config = active
	if active == 0 {
		return nil, nil
	}
	return &active, nil
}

func (h *handle) SelectConfiguration(value uint8) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if err := h.statusLocked(); err != nil {
		return err
	}
	if !configurationExists(h.item.device.Descriptor, value) {
		return usb.ErrNotFound
	}
	if _, err := h.configurationLocked(); err != nil {
		h.closeLocked()
		return err
	}
	if runtime.GOOS == "windows" && value != h.config {
		return usb.ErrUnsupported
	}
	changed := false
	for i := uint8(0); h.claimed != 0 && i < 32; i++ {
		bit := uint32(1) << i
		if h.claimed&bit == 0 {
			continue
		}
		if rc := C.libusb_release_interface(h.raw, C.int(i)); rc != 0 {
			return h.mutationFailedLocked(rc, changed || rc != C.LIBUSB_ERROR_NOT_SUPPORTED)
		}
		h.claimed &^= bit
		changed = true
	}
	if runtime.GOOS != "windows" {
		if rc := C.libusb_set_configuration(h.raw, C.int(value)); rc != 0 {
			return h.mutationFailedLocked(rc, changed)
		}
		active, err := h.currentLocked()
		if err != nil || active != value {
			h.closeLocked()
			if err != nil {
				return err
			}
			return usb.ErrIO
		}
	}
	h.config = value
	return nil
}

func (h *handle) Claim(number uint8) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if err := h.statusLocked(); err != nil {
		return err
	}
	if number >= 32 {
		return usb.ErrUnsupported
	}
	if h.claimed&(uint32(1)<<number) != 0 {
		return nil
	}
	// Claim prevents concurrent changes to the active configuration on the
	// platforms where it can change. Verify it before trusting the claim.
	if rc := C.libusb_claim_interface(h.raw, C.int(number)); rc != 0 {
		return h.mutationFailedLocked(rc, false)
	}
	h.claimed |= uint32(1) << number
	active, err := h.currentLocked()
	if err != nil || active != h.config {
		h.closeLocked()
		if err != nil {
			return err
		}
		return usb.ErrIO
	}
	for _, cfg := range h.item.device.Descriptor.Configurations {
		if cfg.ConfigurationValue != active {
			continue
		}
		for _, iface := range cfg.Interfaces {
			if iface.InterfaceNumber != number {
				continue
			}
			if len(iface.Alternates) > 1 {
				if rc := C.libusb_set_interface_alt_setting(h.raw, C.int(number), 0); rc != 0 {
					return h.mutationFailedLocked(rc, true)
				}
			}
			return nil
		}
	}
	h.closeLocked()
	return usb.ErrIO
}

func (h *handle) Release(number uint8) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if err := h.statusLocked(); err != nil {
		return err
	}
	bit := uint32(1) << number
	if h.claimed&bit == 0 {
		return nil
	}
	if rc := C.libusb_release_interface(h.raw, C.int(number)); rc != 0 {
		return h.mutationFailedLocked(rc, rc != C.LIBUSB_ERROR_NOT_SUPPORTED)
	}
	h.claimed &^= bit
	return nil
}

func (h *handle) SelectAlternate(number, alternate uint8) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if err := h.statusLocked(); err != nil {
		return err
	}
	if rc := C.libusb_set_interface_alt_setting(h.raw, C.int(number), C.int(alternate)); rc != 0 {
		return h.mutationFailedLocked(rc, rc != C.LIBUSB_ERROR_NOT_SUPPORTED)
	}
	return nil
}

func (h *handle) ClearHalt(address uint8) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if err := h.statusLocked(); err != nil {
		return err
	}
	return h.translateLocked(C.libusb_clear_halt(h.raw, C.uchar(address)))
}

func (h *handle) Reset() error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if err := h.statusLocked(); err != nil {
		return err
	}
	// Linux libusb forcibly detaches any kernel driver which binds to a
	// previously claimed interface during reset, even with auto-detach off.
	if runtime.GOOS == "windows" || (runtime.GOOS == "linux" && h.claimed != 0) {
		return usb.ErrUnsupported
	}
	switch rc := C.libusb_reset_device(h.raw); rc {
	case 0:
		// macOS re-enumerates uncaptured devices on reset. libusb may retain
		// the object, but user consent does not survive the attachment change.
		if runtime.GOOS == "darwin" {
			h.closeLocked()
			return h.detachLocked()
		}
		if _, err := h.configurationLocked(); err != nil {
			h.closeLocked()
			return err
		}
		return nil
	case C.LIBUSB_ERROR_NOT_FOUND, C.LIBUSB_ERROR_NO_DEVICE:
		return h.detachLocked()
	default:
		return h.mutationFailedLocked(rc, rc != C.LIBUSB_ERROR_NOT_SUPPORTED)
	}
}

func (h *handle) mutationFailedLocked(rc C.int, uncertain bool) error {
	err := h.translateLocked(rc)
	if h.raw == nil {
		return err
	}
	active, readErr := h.currentLocked()
	if readErr != nil || active != h.config || uncertain {
		h.closeLocked()
		if h.item.gone.Load() {
			return usb.ErrNotFound
		}
	}
	return err
}

func (h *handle) translateLocked(rc C.int) error {
	switch rc {
	case C.LIBUSB_ERROR_NO_DEVICE:
		return h.detachLocked()
	case C.LIBUSB_ERROR_NOT_FOUND:
		// Interface and endpoint errors use this too; they do not prove unplug.
		return usb.ErrIO
	default:
		return usbError(rc)
	}
}

func (h *handle) detachLocked() error {
	h.item.gone.Store(true)
	h.closeLocked()
	return usb.ErrNotFound
}

func (h *handle) closeLocked() {
	if h.raw == nil {
		return
	}
	if !h.item.gone.Load() {
		for i := uint8(0); h.claimed != 0 && i < 32; i++ {
			bit := uint32(1) << i
			if h.claimed&bit != 0 {
				if C.libusb_release_interface(h.raw, C.int(i)) == C.LIBUSB_ERROR_NO_DEVICE {
					h.item.gone.Store(true)
					break
				}
				h.claimed &^= bit
			}
		}
	}
	C.libusb_close(h.raw)
	h.raw = nil
	h.claimed = 0
}

func (h *handle) Close() error {
	h.b.mu.Lock()
	defer h.b.mu.Unlock()
	h.mu.Lock()
	defer h.mu.Unlock()
	h.closeLocked()
	delete(h.b.handles, h)
	return nil
}
