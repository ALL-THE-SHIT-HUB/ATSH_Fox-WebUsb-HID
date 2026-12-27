// Package protocol defines the native-messaging frame and the v1 USB RPCs.
package protocol

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"unicode/utf8"

	"github.com/ALL-THE-SHIT-HUB/ATSH_Fox-WebUsb-HID/internal/appversion"
	"github.com/ALL-THE-SHIT-HUB/ATSH_Fox-WebUsb-HID/internal/usb"
)

const (
	maxFrameSize    = 256 * 1024
	maxID           = 1<<53 - 1
	maxControlData  = 4088
	maxEndpointData = 64 * 1024
	jsonSpace       = " \t\r\n"
)

var (
	errFrameSize = errors.New("invalid native message size")
	errJSON      = errors.New("invalid native message JSON")
	errID        = errors.New("invalid native message ID")
)

type Request struct {
	V      uint64
	ID     uint64
	Op     string
	Params Params
	Error  *Error
}

type Params struct {
	ExtensionVersion   string
	Session            string
	Device             string
	Direction          string
	ConfigurationValue uint8
	InterfaceNumber    uint8
	AlternateSetting   uint8
	EndpointNumber     uint8
	ReportID           uint8
	Setup              usb.ControlSetup
	Length             int
	Data               []byte
}

type Response struct {
	V      uint64
	ID     uint64
	OK     bool
	Result any
	Error  *Error
}

type Error struct {
	Name string `json:"name"`
	Code string `json:"code"`
}

// Read reads one request. A non-nil error is fatal except for io.EOF before a
// new frame header. Request.Error instead rejects only this request's safe ID.
func Read(in io.Reader) (Request, error) {
	var header [4]byte
	if _, err := io.ReadFull(in, header[:]); err != nil {
		return Request{}, err
	}
	size := binary.NativeEndian.Uint32(header[:])
	if size == 0 || size > maxFrameSize {
		return Request{}, errFrameSize
	}
	body := make([]byte, int(size))
	if _, err := io.ReadFull(in, body); err != nil {
		if err == io.EOF {
			err = io.ErrUnexpectedEOF
		}
		return Request{}, err
	}
	if !utf8.Valid(body) {
		return Request{}, errJSON
	}
	return decodeRequest(body)
}

func decodeRequest(body []byte) (Request, error) {
	const (
		idField = 1 << iota
		versionField
		opField
		paramsField
	)
	const required = idField | versionField | opField | paramsField

	req := Request{V: 1}
	var params json.RawMessage
	var seen int
	var invalid, unusableID bool
	if !visitObject(body, func(key string, value json.RawMessage) {
		switch key {
		case "id":
			if seen&idField != 0 || !scalar(value, &req.ID) || req.ID == 0 || req.ID > maxID {
				unusableID = true
			}
			seen |= idField
		case "v":
			if seen&versionField != 0 || !scalar(value, &req.V) {
				// A malformed version is a parameter error, not a version negotiation.
				req.V = 1
				invalid = true
			}
			seen |= versionField
		case "op":
			if seen&opField != 0 || !scalar(value, &req.Op) {
				invalid = true
			}
			seen |= opField
		case "params":
			if seen&paramsField != 0 {
				invalid = true
			} else {
				params = value
			}
			seen |= paramsField
		default:
			invalid = true
		}
	}) {
		return Request{}, errJSON
	}
	if unusableID || seen&idField == 0 {
		return Request{}, errID
	}
	if invalid || seen != required {
		req.Error = invalidParams()
		return req, nil
	}
	if req.V == 1 {
		req.Params, req.Error = decodeParams(req.Op, params)
	}
	return req, nil
}

const (
	sessionField = 1 << iota
	deviceField
	directionField
	configurationField
	interfaceField
	alternateField
	endpointField
	setupField
	lengthField
	dataField
	reportIDField
	extensionVersionField
)

const deviceFields = sessionField | deviceField

func decodeParams(op string, body []byte) (Params, *Error) {
	var expected, optional, limit int
	var unsupported bool
	switch op {
	case "hello":
		optional = extensionVersionField
	case "scan", "hid_scan":
	case "end_session":
		expected = sessionField
	case "authorize", "revoke", "open", "close", "reset", "hid_authorize", "hid_revoke", "hid_open", "hid_close", "hid_read":
		expected = deviceFields
	case "hid_send", "hid_send_feature":
		expected, limit = deviceFields|reportIDField|dataField, 4096
	case "hid_receive_feature":
		expected = deviceFields | reportIDField
	case "select_configuration":
		expected = deviceFields | configurationField
	case "claim_interface", "release_interface":
		expected = deviceFields | interfaceField
	case "select_alternate":
		expected = deviceFields | interfaceField | alternateField
	case "clear_halt":
		expected = deviceFields | directionField | endpointField
	case "control_in":
		expected, limit = deviceFields|setupField|lengthField, maxControlData
	case "control_out":
		expected, limit = deviceFields|setupField|dataField, maxControlData
	case "transfer_in":
		expected, limit = deviceFields|endpointField|lengthField, maxEndpointData
	case "transfer_out":
		expected, limit = deviceFields|endpointField|dataField, maxEndpointData
	default:
		unsupported = true
	}

	var p Params
	var seen int
	var invalid bool
	if !visitObject(body, func(key string, value json.RawMessage) {
		if invalid {
			return
		}
		var field int
		var valid bool
		switch key {
		case "extensionVersion":
			field = extensionVersionField
			if optional&field != 0 && scalar(value, &p.ExtensionVersion) {
				_, valid = appversion.Parse(p.ExtensionVersion)
			}
		case "session":
			field, valid = sessionField, scalar(value, &p.Session)
		case "device":
			field, valid = deviceField, scalar(value, &p.Device)
		case "direction":
			field, valid = directionField, scalar(value, &p.Direction) && (p.Direction == "in" || p.Direction == "out")
		case "configurationValue":
			field, valid = configurationField, scalar(value, &p.ConfigurationValue)
		case "interfaceNumber":
			field, valid = interfaceField, scalar(value, &p.InterfaceNumber)
		case "alternateSetting":
			field, valid = alternateField, scalar(value, &p.AlternateSetting)
		case "endpointNumber":
			field, valid = endpointField, scalar(value, &p.EndpointNumber) && p.EndpointNumber >= 1 && p.EndpointNumber <= 15
		case "reportId":
			field, valid = reportIDField, scalar(value, &p.ReportID)
		case "setup":
			field, valid = setupField, decodeSetup(value, &p.Setup)
		case "length":
			var length uint64
			field, valid = lengthField, scalar(value, &length) && length <= uint64(limit)
			if valid {
				p.Length = int(length)
			}
		case "data":
			field = dataField
			if expected&field != 0 && seen&field == 0 {
				p.Data, valid = decodeData(value, limit)
			}
		}
		if !valid || (expected|optional)&field == 0 || seen&field != 0 {
			invalid = true
		}
		seen |= field
	}) || invalid || seen&expected != expected {
		return Params{}, invalidParams()
	}
	if unsupported {
		return Params{}, &Error{Name: "NotSupportedError", Code: "UNSUPPORTED"}
	}
	return p, nil
}

func decodeSetup(body []byte, setup *usb.ControlSetup) bool {
	const (
		requestTypeField = 1 << iota
		recipientField
		requestField
		valueField
		indexField
	)
	const required = requestTypeField | recipientField | requestField | valueField | indexField

	var seen int
	var invalid bool
	return visitObject(body, func(key string, value json.RawMessage) {
		if invalid {
			return
		}
		var field int
		var valid bool
		switch key {
		case "requestType":
			field = requestTypeField
			valid = scalar(value, &setup.RequestType) && (setup.RequestType == "standard" || setup.RequestType == "class" || setup.RequestType == "vendor")
		case "recipient":
			field = recipientField
			valid = scalar(value, &setup.Recipient) && (setup.Recipient == "device" || setup.Recipient == "interface" || setup.Recipient == "endpoint" || setup.Recipient == "other")
		case "request":
			field, valid = requestField, scalar(value, &setup.Request)
		case "value":
			field, valid = valueField, scalar(value, &setup.Value)
		case "index":
			field, valid = indexField, scalar(value, &setup.Index)
		}
		if !valid || seen&field != 0 {
			invalid = true
		}
		seen |= field
	}) && !invalid && seen == required
}

func decodeData(body []byte, limit int) ([]byte, bool) {
	var encoded string
	encoding := base64.StdEncoding.Strict()
	if !scalar(body, &encoded) || len(encoded) > encoding.EncodedLen(limit) ||
		len(encoded)%4 != 0 || strings.ContainsAny(encoded, "\r\n") {
		return nil, false
	}
	data, err := encoding.DecodeString(encoded)
	return data, err == nil && len(data) <= limit
}

func invalidParams() *Error {
	return &Error{Name: "TypeError", Code: "INVALID_PARAMS"}
}

// visitObject visits decoded field names in wire order so callers can reject
// duplicates rather than accepting encoding/json's last value wins.
func visitObject(body []byte, visit func(string, json.RawMessage)) bool {
	d := json.NewDecoder(bytes.NewReader(body))
	if open, err := d.Token(); err != nil || open != json.Delim('{') {
		return false
	}
	for d.More() {
		key, err := d.Token()
		if err != nil {
			return false
		}
		name, ok := key.(string)
		if !ok {
			return false
		}
		var value json.RawMessage
		if err := d.Decode(&value); err != nil {
			return false
		}
		visit(name, value)
	}
	end, err := d.Token()
	return err == nil && end == json.Delim('}') && len(bytes.Trim(body[d.InputOffset():], jsonSpace)) == 0
}

func scalar[T string | uint8 | uint16 | uint64](data []byte, dst *T) bool {
	return !bytes.Equal(data, []byte("null")) && json.Unmarshal(data, dst) == nil
}

type responseHeader struct {
	V  uint64 `json:"v"`
	ID uint64 `json:"id"`
	OK bool   `json:"ok"`
}

func marshalResponse(resp Response) ([]byte, error) {
	header := responseHeader{V: resp.V, ID: resp.ID, OK: resp.OK}
	if resp.OK {
		return json.Marshal(struct {
			responseHeader
			Result any `json:"result"`
		}{header, resp.Result})
	}
	return json.Marshal(struct {
		responseHeader
		Error *Error `json:"error"`
	}{header, resp.Error})
}

// Fits reports whether the exact JSON that Write would emit fits in one frame.
func Fits(resp Response) bool {
	body, err := marshalResponse(resp)
	return err == nil && len(body) <= maxFrameSize
}

// Write emits one complete native-messaging frame. Writes on a shared output
// stream must be serialized by the caller.
func Write(out io.Writer, resp Response) error {
	body, err := marshalResponse(resp)
	if err != nil {
		return err
	}
	if len(body) > maxFrameSize {
		return errFrameSize
	}
	var header [4]byte
	binary.NativeEndian.PutUint32(header[:], uint32(len(body)))
	if err := writePart(out, header[:]); err != nil {
		return err
	}
	return writePart(out, body)
}

func writePart(out io.Writer, data []byte) error {
	n, err := out.Write(data)
	if err == nil && n != len(data) {
		return io.ErrShortWrite
	}
	return err
}
