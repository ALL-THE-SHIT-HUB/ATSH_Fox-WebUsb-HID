package libusb

/*
#include <libusb.h>
#include <stdint.h>
#include <stdlib.h>

extern void foxTransferComplete(uintptr_t token, int status, int count);

static void *fox_alloc(size_t size) {
	return malloc(size);
}

static void LIBUSB_CALL fox_complete(struct libusb_transfer *transfer) {
	foxTransferComplete((uintptr_t)transfer->user_data, transfer->status, transfer->actual_length);
}

static void fox_fill_transfer(struct libusb_transfer *transfer, libusb_device_handle *handle,
		unsigned char *buffer, int length, int type, uint8_t address, uint8_t request_type,
		uint8_t request, uint16_t value, uint16_t index, uintptr_t token) {
	const unsigned int timeout = 2000;
	void *user_data = (void *)token;
	switch (type) {
	case LIBUSB_TRANSFER_TYPE_CONTROL:
		libusb_fill_control_setup(buffer, request_type, request, value, index, (uint16_t)length);
		libusb_fill_control_transfer(transfer, handle, buffer, fox_complete, user_data, timeout);
		break;
	case LIBUSB_TRANSFER_TYPE_BULK:
		libusb_fill_bulk_transfer(transfer, handle, address, buffer, length, fox_complete, user_data, timeout);
		break;
	case LIBUSB_TRANSFER_TYPE_INTERRUPT:
		libusb_fill_interrupt_transfer(transfer, handle, address, buffer, length, fox_complete, user_data, timeout);
		break;
	}
}
*/
import "C"

import (
	"context"
	"runtime/cgo"
	"unsafe"

	"github.com/ALL-THE-SHIT-HUB/ATSH_Fox-WebUsb-HID/internal/usb"
)

type completion struct {
	status C.int
	count  int
}

//export foxTransferComplete
func foxTransferComplete(token C.uintptr_t, status, count C.int) {
	cgo.Handle(token).Value().(chan completion) <- completion{status, int(count)}
}

func (h *handle) Transfer(ctx context.Context, req usb.TransferRequest) (usb.TransferResult, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if err := h.statusLocked(); err != nil {
		return usb.TransferResult{}, err
	}
	if err := ctx.Err(); err != nil {
		return usb.TransferResult{}, err
	}

	var offset int
	var kind C.int
	var bm, request C.uint8_t
	var value, index C.uint16_t
	if req.Setup != nil {
		kind = C.LIBUSB_TRANSFER_TYPE_CONTROL
		offset = C.LIBUSB_CONTROL_SETUP_SIZE
		switch req.Setup.RequestType {
		case "standard":
		case "class":
			bm |= C.LIBUSB_REQUEST_TYPE_CLASS
		case "vendor":
			bm |= C.LIBUSB_REQUEST_TYPE_VENDOR
		default:
			return usb.TransferResult{}, usb.ErrUnsupported
		}
		switch req.Setup.Recipient {
		case "device":
		case "interface":
			bm |= C.LIBUSB_RECIPIENT_INTERFACE
		case "endpoint":
			bm |= C.LIBUSB_RECIPIENT_ENDPOINT
		default:
			return usb.TransferResult{}, usb.ErrUnsupported
		}
		if req.In {
			bm |= C.LIBUSB_ENDPOINT_IN
		}
		request, value, index = C.uint8_t(req.Setup.Request), C.uint16_t(req.Setup.Value), C.uint16_t(req.Setup.Index)
	} else {
		switch req.Type {
		case "bulk":
			kind = C.LIBUSB_TRANSFER_TYPE_BULK
		case "interrupt":
			kind = C.LIBUSB_TRANSFER_TYPE_INTERRUPT
		default:
			return usb.TransferResult{}, usb.ErrUnsupported
		}
	}

	buf := C.fox_alloc(C.size_t(max(1, offset+len(req.Data))))
	if buf == nil {
		return usb.TransferResult{}, usb.ErrResourceLimit
	}
	defer C.free(buf)
	data := unsafe.Slice((*byte)(unsafe.Add(buf, offset)), len(req.Data))
	if !req.In {
		copy(data, req.Data)
	}
	transfer := C.libusb_alloc_transfer(0)
	if transfer == nil {
		return usb.TransferResult{}, usb.ErrResourceLimit
	}
	defer C.libusb_free_transfer(transfer)
	done := make(chan completion, 1)
	token := cgo.NewHandle(done)
	defer token.Delete()
	C.fox_fill_transfer(transfer, h.raw, (*C.uchar)(buf), C.int(len(data)), kind, C.uint8_t(req.Address), bm, request, value, index, C.uintptr_t(token))
	if err := ctx.Err(); err != nil {
		return usb.TransferResult{}, err
	}
	if rc := C.libusb_submit_transfer(transfer); rc != 0 {
		return usb.TransferResult{}, h.translateLocked(rc)
	}
	h.b.startTransfer()
	defer h.b.endTransfer()

	var result completion
	var canceled error
	select {
	case result = <-done:
	case <-ctx.Done():
		canceled = ctx.Err()
	case <-h.b.stopping:
		canceled = context.Canceled
	case <-h.b.eventFail:
		canceled = usb.ErrIO
	}
	if canceled != nil {
		// NOT_FOUND here can mean completion is concurrently being dispatched.
		// In all cases the callback, not cancel's return, ends ownership.
		C.libusb_cancel_transfer(transfer)
		result = <-done
	}
	// Sync descriptor reads can also dispatch transfers. Synchronize with the
	// native event lock before freeing a transfer the callback has signaled.
	C.libusb_interrupt_event_handler(h.b.ctx)
	C.libusb_lock_events(h.b.ctx)
	C.libusb_unlock_events(h.b.ctx)

	if result.status == C.LIBUSB_TRANSFER_NO_DEVICE {
		return usb.TransferResult{}, h.detachLocked()
	}
	if canceled != nil {
		return usb.TransferResult{}, canceled
	}
	if h.item.gone.Load() {
		return usb.TransferResult{}, h.detachLocked()
	}
	var status string
	switch result.status {
	case C.LIBUSB_TRANSFER_COMPLETED:
		status = "ok"
	case C.LIBUSB_TRANSFER_STALL:
		if req.In {
			return usb.TransferResult{Status: "stall"}, nil
		}
		status = "stall"
	case C.LIBUSB_TRANSFER_OVERFLOW:
		if !req.In {
			return usb.TransferResult{}, usb.ErrIO
		}
		// libusb does not guarantee that any payload or actual_length is
		// valid after an overflow; report the status without exposing data.
		return usb.TransferResult{Status: "babble"}, nil
	case C.LIBUSB_TRANSFER_TIMED_OUT:
		return usb.TransferResult{}, usb.ErrTimeout
	case C.LIBUSB_TRANSFER_CANCELLED:
		return usb.TransferResult{}, context.Canceled
	default:
		return usb.TransferResult{}, usb.ErrIO
	}
	if result.count < 0 || result.count > len(data) {
		return usb.TransferResult{}, usb.ErrIO
	}
	if req.In && status == "ok" {
		copy(req.Data, data[:result.count])
	}
	return usb.TransferResult{Status: status, Count: result.count}, nil
}
