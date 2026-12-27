package host

import (
	"context"
	"errors"
	"io"
	"strings"
	"time"

	"github.com/ALL-THE-SHIT-HUB/ATSH_Fox-WebUsb-HID/internal/appversion"
	"github.com/ALL-THE-SHIT-HUB/ATSH_Fox-WebUsb-HID/internal/hid"
	"github.com/ALL-THE-SHIT-HUB/ATSH_Fox-WebUsb-HID/internal/protocol"
	"github.com/ALL-THE-SHIT-HUB/ATSH_Fox-WebUsb-HID/internal/usb"
)

const (
	maxSessions = 8
	maxGrants   = 32
	maxHandles  = 4
	maxQueue    = 8
	maxPending  = 32
)

var (
	access    = &protocol.Error{Name: "SecurityError", Code: "ACCESS_DENIED"}
	missing   = &protocol.Error{Name: "NotFoundError", Code: "NOT_FOUND"}
	state     = &protocol.Error{Name: "InvalidStateError", Code: "STATE"}
	limit     = &protocol.Error{Name: "NetworkError", Code: "RESOURCE_LIMIT"}
	invalid   = &protocol.Error{Name: "TypeError", Code: "INVALID_PARAMS"}
	cancelled = &protocol.Error{Name: "AbortError", Code: "CANCELLED"}
)

type device struct {
	info          usb.Device
	owner         string
	handle        usb.Handle
	configuration *uint8
	claims        map[uint8]uint8
	active        *transfer
	queue         []protocol.Request
	gone          bool
	discard       bool
	shutdowns     []protocol.Request
}

type transfer struct {
	request        protocol.Request
	cancel         context.CancelFunc
	iface          uint8
	interfaceBound bool
}

type completion struct {
	device *device
	value  any
	err    error
}

type manager struct {
	backend                 usb.Backend
	hidRequests             chan protocol.Request
	policy                  usb.Policy
	devices                 map[string]*device
	sessions                map[string]map[string]bool
	grants, opened, pending int
	replies                 chan protocol.Response
	writerDone              chan struct{}
	complete                chan completion
	sessionEnds             map[uint64]string
}

type receipt struct {
	req protocol.Request
	err error
}

// Observer sees decoded requests and successfully written responses. It runs
// on the dispatcher and writer respectively. They can overlap, and on a
// fatal connection error a writer callback can still be in flight at return.
type Observer interface {
	Received(protocol.Request)
	Replied(protocol.Response)
}

func Serve(in io.Reader, out io.Writer, backend usb.Backend, hidBackend hid.Backend, hidStalled func(), observer Observer) error {
	defer backend.Close()
	policy, err := usb.DefaultPolicy()
	if err != nil {
		return err
	}
	m := manager{backend: backend, policy: policy, devices: make(map[string]*device), sessions: make(map[string]map[string]bool), replies: make(chan protocol.Response, maxPending), writerDone: make(chan struct{}), complete: make(chan completion, maxHandles), sessionEnds: make(map[uint64]string)}
	ctxHID, cancelHID := context.WithCancel(context.Background())
	defer cancelHID()
	var hidDone chan struct{}
	if hidBackend != nil {
		m.hidRequests = make(chan protocol.Request, maxPending)
		hidDone = make(chan struct{})
		go func(done chan struct{}) {
			defer close(done)
			manager := newHIDManager(hidBackend)
			defer func() {
				guard := hidWatchdog(hidStalled)
				defer guard()
				manager.close()
				hidBackend.Close()
			}()
			for {
				select {
				case <-ctxHID.Done():
					return
				case r := <-m.hidRequests:
					if ctxHID.Err() != nil {
						return
					}
					result, failure := handleHID(manager, r, hidStalled)
					m.reply(r, result, failure)
				}
			}
		}(hidDone)
	}
	stopHID := func() {
		if hidDone != nil {
			cancelHID()
			<-hidDone
			hidDone = nil
		}
	}
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	defer m.cleanup()
	input := make(chan receipt)
	written := make(chan error, 1)
	go func() {
		for {
			req, err := protocol.Read(in)
			select {
			case input <- receipt{req, err}:
			case <-ctx.Done():
				return
			}
			if err != nil {
				return
			}
		}
	}()
	replies := m.replies
	go func() {
		defer close(m.writerDone)
		for r := range replies {
			if err := protocol.Write(out, r); err != nil {
				written <- err
				return
			}
			if observer != nil {
				observer.Replied(r)
			}
		}
		written <- nil
	}()
	var drained bool
	drain := func() error { stopHID(); close(m.replies); drained = true; return <-written }
	defer func() {
		stopHID()
		if !drained {
			close(m.replies)
		}
	}()
	var last uint64
	ready := false
	for {
		select {
		case err := <-written:
			return err
		case x := <-input:
			if errors.Is(x.err, io.EOF) {
				m.cleanup()
				return drain()
			}
			if x.err != nil {
				return x.err
			}
			r := x.req
			if r.ID <= last {
				return errors.New("non-increasing native request ID")
			}
			last = r.ID
			if observer != nil {
				observer.Received(r)
			}
			if r.V != 1 {
				m.reply(r, nil, &protocol.Error{Name: "NotSupportedError", Code: "VERSION"})
				m.cleanup()
				return drain()
			}
			if r.Error != nil {
				m.reply(r, nil, r.Error)
				continue
			}
			if !ready {
				if r.Op != "hello" {
					m.reply(r, nil, state)
					continue
				}
				ready = true
				m.reply(r, struct {
					Version     int    `json:"version"`
					HID         bool   `json:"hid,omitempty"`
					HostVersion string `json:"hostVersion"`
				}{1, m.hidRequests != nil, appversion.Current}, nil)
				continue
			}
			if r.Op == "hello" {
				m.reply(r, nil, state)
				continue
			}
			if strings.HasPrefix(r.Op, "hid_") {
				if m.hidRequests == nil {
					m.reply(r, nil, usbError(usb.ErrUnsupported))
				} else {
					select {
					case m.hidRequests <- r:
					default:
						m.reply(r, nil, limit)
					}
				}
				continue
			}
			m.accept(r)
		case c := <-m.complete:
			m.finish(c)
		}
	}
}

// HID class drivers own synchronous report I/O. A hung driver must not keep a
// dead browser connection alive, or allow callers to reuse in-flight buffers.
func hidWatchdog(stalled func()) func() {
	if stalled == nil {
		return func() {}
	}
	timer := time.AfterFunc(4*time.Second, stalled)
	return func() { timer.Stop() }
}

func handleHID(m *hidManager, r protocol.Request, stalled func()) (any, *protocol.Error) {
	stop := hidWatchdog(stalled)
	defer stop()
	if r.Op == "end_session" {
		m.endSession(r.Params.Session)
		return nil, nil
	}
	return m.accept(r)
}

func (m *manager) cleanup() {
	n := 0
	for _, d := range m.devices {
		if d.active != nil {
			d.active.cancel()
			n++
		}
	}
	for range n {
		c := <-m.complete
		c.device.active = nil
	}
	for _, d := range m.devices {
		m.close(d)
	}
}

func (m *manager) reply(r protocol.Request, v any, e *protocol.Error) {
	select {
	case m.replies <- protocol.Response{V: 1, ID: r.ID, OK: e == nil, Result: v, Error: e}:
	case <-m.writerDone:
	}
}

func usbError(err error) *protocol.Error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, usb.ErrNotFound):
		return missing
	case errors.Is(err, usb.ErrResourceLimit):
		return limit
	case errors.Is(err, usb.ErrUnsupported):
		return &protocol.Error{Name: "NotSupportedError", Code: "UNSUPPORTED"}
	case errors.Is(err, context.Canceled):
		return cancelled
	case errors.Is(err, context.DeadlineExceeded) || errors.Is(err, usb.ErrTimeout):
		return &protocol.Error{Name: "NetworkError", Code: "TIMEOUT"}
	default:
		return &protocol.Error{Name: "NetworkError", Code: "IO"}
	}
}

func (m *manager) accept(r protocol.Request) {
	p := r.Params
	switch r.Op {
	case "scan":
		m.scan(r)
		return
	case "authorize":
		d := m.devices[p.Device]
		if d == nil || d.gone || !m.policy.Allows(d.info.Descriptor) {
			m.reply(r, nil, missing)
			return
		}
		grants := m.sessions[p.Session]
		if grants[p.Device] {
			m.reply(r, nil, nil)
			return
		}
		if m.grants == maxGrants || grants == nil && len(m.sessions) == maxSessions {
			m.reply(r, nil, limit)
			return
		}
		if grants == nil {
			grants = make(map[string]bool)
			m.sessions[p.Session] = grants
		}
		grants[p.Device] = true
		m.grants++
		m.reply(r, nil, nil)
		return
	case "end_session":
		m.endSession(r)
		return
	}
	d := m.devices[p.Device]
	if r.Op == "revoke" {
		m.drop(p.Session, p.Device)
		if d == nil || d.owner != p.Session {
			m.reply(r, nil, nil)
			return
		}
		m.shutdown(d, r)
		return
	}
	if d == nil || d.gone {
		m.reply(r, nil, missing)
		return
	}
	if !m.sessions[p.Session][p.Device] || !m.policy.Allows(d.info.Descriptor) {
		m.reply(r, nil, access)
		return
	}
	if r.Op == "close" {
		if d.owner != p.Session {
			m.reply(r, nil, nil)
			return
		}
		m.shutdown(d, r)
		return
	}
	if d.owner != "" && d.owner != p.Session {
		m.reply(r, nil, access)
		return
	}
	if d.active != nil {
		if d.discard {
			m.reply(r, nil, cancelled)
			return
		}
		if m.pending >= maxPending || len(d.queue) == maxQueue {
			m.reply(r, nil, limit)
			return
		}
		a := d.active
		switch r.Op {
		case "select_configuration", "reset":
			a.cancel()
		case "release_interface", "select_alternate":
			if a.interfaceBound && a.iface == p.InterfaceNumber {
				a.cancel()
			}
		}
		d.queue = append(d.queue, r)
		m.pending++
		return
	}
	m.execute(d, r)
}

func (m *manager) drop(session, id string) {
	grants := m.sessions[session]
	if !grants[id] {
		return
	}
	delete(grants, id)
	m.grants--
	if len(grants) == 0 {
		delete(m.sessions, session)
	}
}

func (m *manager) cancelQueue(d *device, e *protocol.Error) {
	for _, r := range d.queue {
		m.pending--
		m.reply(r, nil, e)
	}
	d.queue = nil
}

func (m *manager) close(d *device) error {
	if d.handle == nil {
		return nil
	}
	e := d.handle.Close()
	d.handle = nil
	d.owner = ""
	d.claims = nil
	d.configuration = nil
	m.opened--
	return e
}

func (m *manager) shutdown(d *device, r protocol.Request) {
	if d.active == nil {
		m.reply(r, nil, usbError(m.close(d)))
		return
	}
	d.active.cancel()
	m.cancelQueue(d, cancelled)
	d.discard = true
	if m.pending >= maxPending {
		m.reply(r, nil, limit)
		return
	}
	d.shutdowns = append(d.shutdowns, r)
	m.pending++
}

func (m *manager) endSession(r protocol.Request) {
	s := r.Params.Session
	for id := range m.sessions[s] {
		m.drop(s, id)
	}
	for _, d := range m.devices {
		if d.owner != s {
			continue
		}
		if d.active == nil {
			m.close(d)
			continue
		}
		d.active.cancel()
		m.cancelQueue(d, cancelled)
		d.discard = true
	}
	if m.pending >= maxPending {
		m.reply(r, nil, limit)
		return
	}
	m.sessionEnds[r.ID] = s
	m.pending++
	m.finishSessions()
}

func (m *manager) finishSessions() {
	for id, s := range m.sessionEnds {
		waiting := false
		for _, d := range m.devices {
			if d.owner == s && d.discard {
				waiting = true
				break
			}
		}
		if !waiting {
			delete(m.sessionEnds, id)
			m.pending--
			r := protocol.Request{ID: id, Op: "end_session", Params: protocol.Params{Session: s}}
			if m.hidRequests == nil {
				m.reply(r, nil, nil)
			} else {
				select {
				case m.hidRequests <- r:
				default:
					m.reply(r, nil, limit)
				}
			}
		}
	}
}

func (m *manager) scan(r protocol.Request) {
	devices, err := m.backend.Scan()
	if err != nil {
		m.reply(r, nil, usbError(err))
		return
	}
	result := struct {
		Devices []usb.Device `json:"devices"`
	}{Devices: make([]usb.Device, 0, min(len(devices), maxGrants))}
	snapshot := make(map[string]usb.Device)
	for _, d := range devices {
		if d.ID == "" || !m.policy.Allows(d.Descriptor) {
			continue
		}
		if _, dup := snapshot[d.ID]; dup {
			m.reply(r, nil, usbError(usb.ErrIO))
			return
		}
		if len(snapshot) == maxGrants {
			m.reply(r, nil, limit)
			return
		}
		snapshot[d.ID] = d
		result.Devices = append(result.Devices, d)
	}
	if !protocol.Fits(protocol.Response{V: 1, ID: r.ID, OK: true, Result: result}) {
		m.reply(r, nil, limit)
		return
	}
	for id, d := range m.devices {
		if _, ok := snapshot[id]; !ok {
			m.detach(d)
		}
	}
	for id, info := range snapshot {
		if d := m.devices[id]; d != nil {
			d.info = info
		} else {
			m.devices[id] = &device{info: info}
		}
	}
	m.reply(r, result, nil)
}

func (m *manager) detach(d *device) {
	d.gone = true
	for session := range m.sessions {
		m.drop(session, d.info.ID)
	}
	m.cancelQueue(d, missing)
	if d.active != nil {
		d.active.cancel()
		return
	}
	m.close(d)
	m.finishShutdowns(d, nil)
	delete(m.devices, d.info.ID)
}

func (m *manager) finishShutdowns(d *device, e *protocol.Error) {
	for _, r := range d.shutdowns {
		m.pending--
		m.reply(r, nil, e)
	}
	d.shutdowns = nil
}

func (m *manager) finish(c completion) {
	d := c.device
	r := d.active.request
	d.active.cancel()
	d.active = nil
	m.pending--
	if d.gone || errors.Is(c.err, usb.ErrNotFound) {
		m.detach(d)
		m.reply(r, nil, missing)
		m.finishSessions()
		return
	}
	m.reply(r, c.value, usbError(c.err))
	if d.discard {
		d.discard = false
		m.cancelQueue(d, cancelled)
		m.finishShutdowns(d, usbError(m.close(d)))
		m.finishSessions()
		return
	}
	for len(d.queue) > 0 && d.active == nil {
		next := d.queue[0]
		d.queue[0] = protocol.Request{}
		d.queue = d.queue[1:]
		m.pending--
		m.accept(next)
	}
}
