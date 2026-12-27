package host

import (
	"context"
	"errors"
	"time"

	"github.com/ALL-THE-SHIT-HUB/ATSH_Fox-WebUsb-HID/internal/protocol"
	"github.com/ALL-THE-SHIT-HUB/ATSH_Fox-WebUsb-HID/internal/usb"
)

type configResult struct {
	ConfigurationValue *uint8 `json:"configurationValue"`
}

type transferInResult struct {
	Status string `json:"status"`
	Data   []byte `json:"data"`
}

func (r transferInResult) TransferOutcome() (string, int) { return r.Status, len(r.Data) }

type transferOutResult struct {
	Status       string `json:"status"`
	BytesWritten int    `json:"bytesWritten"`
}

func (r transferOutResult) TransferOutcome() (string, int) { return r.Status, r.BytesWritten }

func config(d *device, v uint8) *usb.Configuration {
	for i := range d.info.Descriptor.Configurations {
		c := &d.info.Descriptor.Configurations[i]
		if c.ConfigurationValue == v {
			return c
		}
	}
	return nil
}

func iface(d *device, number uint8) *usb.Interface {
	if d.configuration == nil {
		return nil
	}
	c := config(d, *d.configuration)
	if c == nil {
		return nil
	}
	for i := range c.Interfaces {
		if c.Interfaces[i].InterfaceNumber == number {
			return &c.Interfaces[i]
		}
	}
	return nil
}

func alt(i *usb.Interface, value uint8) *usb.Alternate {
	if i != nil {
		for j := range i.Alternates {
			if i.Alternates[j].AlternateSetting == value {
				return &i.Alternates[j]
			}
		}
	}
	return nil
}

func address(number uint8, direction string) uint8 {
	if direction == "in" {
		return number | 0x80
	}
	return number
}

func endpoint(d *device, addr uint8) (*usb.Endpoint, uint8, *protocol.Error) {
	if addr&0x70 != 0 || addr&15 == 0 {
		return nil, 0, missing
	}
	if d.configuration == nil {
		return nil, 0, state
	}
	c := config(d, *d.configuration)
	if c == nil {
		return nil, 0, state
	}
	var found *usb.Endpoint
	var owner uint8
	unclaimed := false
	for i := range c.Interfaces {
		face := &c.Interfaces[i]
		n := face.InterfaceNumber
		setting, claimed := d.claims[n]
		a := alt(face, setting)
		if a == nil {
			continue
		}
		for j := range a.Endpoints {
			e := &a.Endpoints[j]
			if address(e.EndpointNumber, e.Direction) != addr {
				continue
			}
			if !claimed {
				unclaimed = true
				continue
			}
			if found != nil {
				return nil, 0, missing
			}
			found, owner = e, n
		}
	}
	if found != nil {
		return found, owner, nil
	}
	if unclaimed {
		return nil, 0, state
	}
	return nil, 0, missing
}

func (m *manager) execute(d *device, r protocol.Request) {
	p := r.Params
	if r.Op == "open" {
		if d.handle != nil {
			m.reply(r, configResult{d.configuration}, nil)
			return
		}
		if m.opened == maxHandles {
			m.reply(r, nil, limit)
			return
		}
		h, e := m.backend.Open(p.Device)
		if e != nil {
			m.deviceReply(d, r, nil, e, false)
			return
		}
		value, e := h.Configuration()
		if e != nil || value != nil && config(d, *value) == nil {
			h.Close()
			if e == nil {
				e = usb.ErrIO
			}
			m.deviceReply(d, r, nil, e, false)
			return
		}
		d.handle = h
		d.owner = p.Session
		d.configuration = value
		d.claims = make(map[uint8]uint8)
		m.opened++
		m.reply(r, configResult{value}, nil)
		return
	}
	if d.handle == nil {
		m.reply(r, nil, state)
		return
	}
	var err error
	var result any
	mutation := false
	switch r.Op {
	case "select_configuration":
		if config(d, p.ConfigurationValue) == nil {
			m.reply(r, nil, missing)
			return
		}
		if d.configuration == nil || *d.configuration != p.ConfigurationValue {
			if len(d.claims) != 0 {
				m.reply(r, nil, state)
				return
			}
			mutation = true
			err = d.handle.SelectConfiguration(p.ConfigurationValue)
			if err == nil {
				d.configuration = &p.ConfigurationValue
			}
		}
	case "claim_interface":
		if d.configuration == nil {
			m.reply(r, nil, state)
			return
		}
		if iface(d, p.InterfaceNumber) == nil {
			m.reply(r, nil, missing)
			return
		}
		if _, ok := d.claims[p.InterfaceNumber]; !ok {
			mutation = true
			err = d.handle.Claim(p.InterfaceNumber)
			if err == nil {
				d.claims[p.InterfaceNumber] = 0
			}
		}
	case "release_interface":
		if _, ok := d.claims[p.InterfaceNumber]; ok {
			mutation = true
			err = d.handle.Release(p.InterfaceNumber)
			if err == nil {
				delete(d.claims, p.InterfaceNumber)
			}
		}
	case "select_alternate":
		face := iface(d, p.InterfaceNumber)
		if d.configuration == nil {
			m.reply(r, nil, state)
			return
		}
		if alt(face, p.AlternateSetting) == nil {
			m.reply(r, nil, missing)
			return
		}
		if _, ok := d.claims[p.InterfaceNumber]; !ok {
			m.reply(r, nil, state)
			return
		}
		mutation = true
		err = d.handle.SelectAlternate(p.InterfaceNumber, p.AlternateSetting)
		if err == nil {
			d.claims[p.InterfaceNumber] = p.AlternateSetting
		}
	case "reset":
		mutation = true
		err = d.handle.Reset()
		if err == nil {
			var value *uint8
			value, err = d.handle.Configuration()
			if err == nil {
				m.setConfiguration(d, value)
				result = configResult{value}
			}
		}
	case "clear_halt":
		addr := address(p.EndpointNumber, p.Direction)
		ep, _, e := endpoint(d, addr)
		if e != nil {
			m.reply(r, nil, e)
			return
		}
		if ep.Type != "bulk" && ep.Type != "interrupt" {
			m.reply(r, nil, &protocol.Error{Name: "NotSupportedError", Code: "UNSUPPORTED"})
			return
		}
		err = d.handle.ClearHalt(addr)
	case "control_in", "control_out", "transfer_in", "transfer_out":
		m.start(d, r)
		return
	default:
		m.reply(r, nil, invalid)
		return
	}
	m.deviceReply(d, r, result, err, mutation)
}

func (m *manager) setConfiguration(d *device, value *uint8) {
	if (value == nil) != (d.configuration == nil) || value != nil && *value != *d.configuration {
		clear(d.claims)
	}
	d.configuration = value
}

func (m *manager) deviceReply(d *device, r protocol.Request, result any, err error, mutation bool) {
	if err != nil && mutation && !errors.Is(err, usb.ErrNotFound) {
		value, e := d.handle.Configuration()
		if e != nil || value != nil && config(d, *value) == nil {
			if errors.Is(e, usb.ErrNotFound) {
				m.detach(d)
				m.reply(r, nil, missing)
				return
			}
			m.close(d)
			m.reply(r, nil, &protocol.Error{Name: "NetworkError", Code: "HOST_UNAVAILABLE"})
			return
		} else {
			m.setConfiguration(d, value)
		}
	}
	if errors.Is(err, usb.ErrNotFound) {
		m.detach(d)
	}
	m.reply(r, result, usbError(err))
}

func control(d *device, s usb.ControlSetup, in bool) (uint8, bool, *protocol.Error) {
	if s.Recipient == "other" {
		return 0, false, access
	}
	if s.RequestType == "standard" {
		if !in {
			return 0, false, access
		}
		switch s.Request {
		case 0:
			if s.Value != 0 {
				return 0, false, access
			}
		case 6:
			if s.Recipient != "device" && s.Recipient != "interface" {
				return 0, false, access
			}
		case 8:
			if s.Recipient != "device" || s.Value != 0 || s.Index != 0 {
				return 0, false, access
			}
		case 10:
			if s.Recipient != "interface" || s.Value != 0 {
				return 0, false, access
			}
		default:
			return 0, false, access
		}
	}
	n := uint8(s.Index)
	switch s.Recipient {
	case "device":
		return 0, false, nil
	case "interface":
		if d.configuration == nil {
			return 0, false, state
		}
		if iface(d, n) == nil {
			return 0, false, missing
		}
		if _, ok := d.claims[n]; !ok {
			return 0, false, state
		}
		return n, true, nil
	case "endpoint":
		ep, n, e := endpoint(d, n)
		if e != nil {
			return 0, false, e
		}
		if (ep.Direction == "in") != in {
			return 0, false, access
		}
		return n, true, nil
	default:
		return 0, false, access
	}
}

func (m *manager) start(d *device, r protocol.Request) {
	if m.pending >= maxPending {
		m.reply(r, nil, limit)
		return
	}
	p := r.Params
	in := r.Op == "control_in" || r.Op == "transfer_in"
	tr := usb.TransferRequest{In: in, Data: p.Data}
	var number uint8
	var bound bool
	if r.Op == "control_in" || r.Op == "control_out" {
		var e *protocol.Error
		number, bound, e = control(d, p.Setup, in)
		if e != nil {
			m.reply(r, nil, e)
			return
		}
		tr.Setup = &p.Setup
	} else {
		direction := "out"
		if in {
			direction = "in"
		}
		tr.Address = address(p.EndpointNumber, direction)
		ep, n, e := endpoint(d, tr.Address)
		if e != nil {
			m.reply(r, nil, e)
			return
		}
		if ep.Type != "bulk" && ep.Type != "interrupt" {
			m.reply(r, nil, &protocol.Error{Name: "NotSupportedError", Code: "UNSUPPORTED"})
			return
		}
		tr.Type = ep.Type
		number, bound = n, true
	}
	if in {
		tr.Data = make([]byte, p.Length)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	d.active = &transfer{request: r, cancel: cancel, iface: number, interfaceBound: bound}
	m.pending++
	h := d.handle
	go func() {
		result, err := h.Transfer(ctx, tr)
		if err == nil && ctx.Err() != nil {
			err = ctx.Err()
		}
		var value any
		if err == nil {
			if result.Count < 0 || result.Count > len(tr.Data) || result.Status != "ok" && result.Status != "stall" && !(in && result.Status == "babble") {
				err = usb.ErrIO
			} else if in {
				var data []byte
				if result.Status == "ok" || result.Count > 0 {
					data = tr.Data[:result.Count]
				}
				value = transferInResult{result.Status, data}
			} else {
				value = transferOutResult{result.Status, result.Count}
			}
		}
		m.complete <- completion{d, value, err}
	}()
}
