package host

import (
	"errors"

	"github.com/ALL-THE-SHIT-HUB/ATSH_Fox-WebUsb-HID/internal/hid"
	"github.com/ALL-THE-SHIT-HUB/ATSH_Fox-WebUsb-HID/internal/protocol"
	"github.com/ALL-THE-SHIT-HUB/ATSH_Fox-WebUsb-HID/internal/usb"
)

type hidGrant struct {
	owner  string
	handle hid.Handle
	opened bool
}

type hidManager struct {
	backend    hid.Backend
	candidates map[string]hid.Candidate
	grants     map[string]hidGrant
}

func newHIDManager(backend hid.Backend) *hidManager {
	return &hidManager{backend: backend, grants: make(map[string]hidGrant)}
}

func (m *hidManager) revoke(device string, grant hidGrant) {
	delete(m.grants, device)
	grant.handle.Close()
}

func (m *hidManager) close() {
	for id, grant := range m.grants {
		m.revoke(id, grant)
	}
}

func (m *hidManager) endSession(session string) {
	for id, grant := range m.grants {
		if grant.owner == session {
			m.revoke(id, grant)
		}
	}
}

func (m *hidManager) scan(r protocol.Request) (any, *protocol.Error) {
	devices, err := m.backend.Scan()
	if err != nil {
		return nil, usbError(err)
	}
	if len(devices) > maxGrants {
		return nil, limit
	}
	type candidate struct {
		Device     string         `json:"device"`
		Descriptor hid.Descriptor `json:"descriptor"`
	}
	fresh := make(map[string]hid.Candidate, len(devices))
	results := make([]candidate, 0, len(devices))
	for _, device := range devices {
		fresh[device.Key] = device
		results = append(results, candidate{device.Key, device.Descriptor})
	}
	result := struct {
		Devices []candidate `json:"devices"`
	}{results}
	if !protocol.Fits(protocol.Response{V: 1, ID: r.ID, OK: true, Result: result}) {
		return nil, limit
	}
	for id, grant := range m.grants {
		if _, ok := fresh[id]; !ok {
			m.revoke(id, grant)
		}
	}
	m.candidates = fresh
	return result, nil
}

func (m *hidManager) accept(r protocol.Request) (any, *protocol.Error) {
	if r.Op == "hid_scan" {
		return m.scan(r)
	}
	p := r.Params
	grant, exists := m.grants[p.Device]
	if r.Op == "hid_authorize" {
		if p.Session == "" {
			return nil, invalid
		}
		if exists {
			if grant.owner != p.Session {
				return nil, state
			}
			return nil, nil
		}
		candidate, found := m.candidates[p.Device]
		if !found {
			return nil, missing
		}
		if len(m.grants) == maxHandles {
			return nil, limit
		}
		handle, err := m.backend.Open(candidate)
		if err != nil {
			return nil, usbError(err)
		}
		// Keep the native attachment pinned even across a logical close. An authorization
		// never opens a later device that inherited the same OS path.
		m.grants[p.Device] = hidGrant{owner: p.Session, handle: handle}
		return nil, nil
	}
	if r.Op == "hid_revoke" && !exists {
		return nil, nil
	}
	if !exists || grant.owner != p.Session {
		return nil, access
	}
	switch r.Op {
	case "hid_revoke":
		m.revoke(p.Device, grant)
		return nil, nil
	case "hid_open", "hid_close":
		grant.opened = r.Op == "hid_open"
		m.grants[p.Device] = grant
		return nil, nil
	}
	if !grant.opened {
		return nil, state
	}
	var result any
	var err error
	switch r.Op {
	case "hid_read":
		result, err = grant.handle.Read()
	case "hid_send", "hid_send_feature":
		err = grant.handle.Send(p.ReportID, p.Data, r.Op == "hid_send_feature")
	case "hid_receive_feature":
		result, err = grant.handle.Receive(p.ReportID)
	default:
		return nil, usbError(usb.ErrUnsupported)
	}
	if errors.Is(err, usb.ErrNotFound) {
		m.revoke(p.Device, grant)
		delete(m.candidates, p.Device)
	}
	return result, usbError(err)
}
