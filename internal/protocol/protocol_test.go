package protocol

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
)

func frame(body string) []byte {
	return append(binary.NativeEndian.AppendUint32(nil, uint32(len(body))), body...)
}

func readJSON(body string) (Request, error) {
	return Read(bytes.NewReader(frame(body)))
}

func readParams(op, params string) (Request, error) {
	return readJSON(fmt.Sprintf(`{"v":1,"id":5,"op":%q,"params":%s}`, op, params))
}

func TestReadFrames(t *testing.T) {
	const hello = `{"v":1,"id":1,"op":"hello","params":{}}`
	const next = `{"v":1,"id":9007199254740991,"op":"scan","params":{}}`
	in := bytes.NewReader(append(frame(hello+strings.Repeat(" ", maxFrameSize-len(hello))), frame(next)...))
	for i, want := range []Request{{V: 1, ID: 1, Op: "hello"}, {V: 1, ID: 9007199254740991, Op: "scan"}} {
		got, err := Read(in)
		if err != nil || got.V != want.V || got.ID != want.ID || got.Op != want.Op || got.Error != nil {
			t.Fatalf("frame %d: got %+v, %v; want %+v", i, got, err, want)
		}
	}
	if _, err := Read(in); err != io.EOF {
		t.Fatalf("after last frame: got %v, want EOF", err)
	}
}

type splitReader struct{ io.Reader }

func (r splitReader) Read(p []byte) (int, error) {
	return r.Reader.Read(p[:min(2, len(p))])
}

func TestReadSplitHeaderAndBody(t *testing.T) {
	in := splitReader{bytes.NewReader(frame(`{"v":1,"id":1,"op":"hello","params":{}}`))}
	got, err := Read(in)
	if err != nil || got.ID != 1 || got.Op != "hello" || got.Error != nil {
		t.Fatalf("got %+v, %v; want complete hello request", got, err)
	}
}

func TestReadFatalFraming(t *testing.T) {
	for _, tt := range []struct {
		name string
		data []byte
		want error
	}{
		{"short header", []byte{1, 0, 0}, io.ErrUnexpectedEOF},
		{"empty body", binary.NativeEndian.AppendUint32(nil, 1), io.ErrUnexpectedEOF},
		{"short body", append(binary.NativeEndian.AppendUint32(nil, 2), '{'), io.ErrUnexpectedEOF},
		{"zero length", append(binary.NativeEndian.AppendUint32(nil, 0), '{'), errFrameSize},
		{"over limit", append(binary.NativeEndian.AppendUint32(nil, maxFrameSize+1), '{'), errFrameSize},
		{"max uint32", append(binary.NativeEndian.AppendUint32(nil, ^uint32(0)), '{'), errFrameSize},
	} {
		t.Run(tt.name, func(t *testing.T) {
			in := bytes.NewReader(tt.data)
			if _, err := Read(in); !errors.Is(err, tt.want) {
				t.Fatalf("got %v, want %v", err, tt.want)
			}
			if tt.want == errFrameSize && in.Len() != 1 {
				t.Fatal("invalid frame body was read")
			}
		})
	}
}

func TestReadFatalJSON(t *testing.T) {
	for _, body := range []string{
		`[]`, `null`, `{"id":1,"params":}`, `{"id":1,}`, `{"id":1} {}`,
		`{"id":1}junk`, "{\"id\":1,\"op\":\"\xff\"}", "{\"id\":1}\u00a0",
	} {
		if _, err := readJSON(body); !errors.Is(err, errJSON) {
			t.Errorf("%q: got %v, want invalid JSON", body, err)
		}
	}
}

func TestReadRejectsUnusableIDs(t *testing.T) {
	for _, fields := range []string{
		`"other":1`, `"id":null`, `"id":true`, `"id":"1"`, `"id":0`, `"id":-1`,
		`"id":1.0`, `"id":1e0`, `"id":9007199254740992`, `"id":18446744073709551616`,
		`"id":1,"id":2`, `"id":1,"\u0069d":1`,
	} {
		body := `{"v":1,"op":"hello","params":{},` + fields + `}`
		if _, err := readJSON(body); !errors.Is(err, errID) {
			t.Errorf("%s: got %v, want invalid ID", fields, err)
		}
	}
}

func TestReadRecoverableEnvelopeErrors(t *testing.T) {
	for _, body := range []string{
		`{"id":1,"op":"hello","params":{}}`,
		`{"id":1,"v":null,"op":"hello","params":{}}`,
		`{"id":1,"v":"1","op":"hello","params":{}}`,
		`{"id":1,"v":1.0,"op":"hello","params":{}}`,
		`{"id":1,"v":2,"\u0076":1,"op":"hello","params":{}}`,
		`{"id":1,"v":1,"op":null,"params":{}}`,
		`{"id":1,"v":1,"op":false,"params":{}}`,
		`{"id":1,"v":1,"op":"hello","op":"hello","params":{}}`,
		`{"id":1,"v":1,"params":{}}`,
		`{"id":1,"v":1,"op":"hello"}`,
		`{"id":1,"v":1,"op":"hello","params":{},"params":{}}`,
		`{"id":1,"v":1,"op":"hello","params":{},"extra":0}`,
	} {
		in := bytes.NewReader(append(frame(body), frame(`{"v":1,"id":2,"op":"hello","params":{}}`)...))
		got, err := Read(in)
		if err != nil || got.ID != 1 || got.V != 1 || got.Error == nil || *got.Error != (Error{Name: "TypeError", Code: "INVALID_PARAMS"}) {
			t.Fatalf("%s: got %+v, %v; want recoverable invalid params", body, got, err)
		}
		got, err = Read(in)
		if err != nil || got.ID != 2 || got.Error != nil {
			t.Fatalf("after %s: got %+v, %v; want next request", body, got, err)
		}
	}
}

func TestReadDefersUnsupportedVersionToHost(t *testing.T) {
	for _, v := range []uint64{0, 2, ^uint64(0)} {
		body := fmt.Sprintf(`{"v":%d,"id":8,"op":"future","params":{"new":true}}`, v)
		got, err := readJSON(body)
		if err != nil || got.V != v || got.ID != 8 || got.Error != nil {
			t.Errorf("version %d: got %+v, %v; want version preserved without v1 validation", v, got, err)
		}
	}
}

func TestHelloExtensionVersion(t *testing.T) {
	for _, tc := range []struct{ params, want string }{
		{`{"extensionVersion":"0.4.0"}`, "0.4.0"},
		{`{"extensionVersion":null}`, ""},
		{`{"extensionVersion":"4.0"}`, ""},
		{`{"extensionVersion":"04.0.0"}`, ""},
		{`{"extensionVersion":"0.4.0\n"}`, ""},
		{`{"extensionVersion":"0.4.0000000000"}`, ""},
		{`{"extensionVersion":"0.4.0","extensionVersion":"0.4.1"}`, ""},
		{`{"extensionVersion":"0.4.0","unknown":true}`, ""},
	} {
		r, err := readParams("hello", tc.params)
		if err != nil || r.Params.ExtensionVersion != tc.want || (r.Error == nil) != (tc.want != "") {
			t.Errorf("%s: got %+v, %v", tc.params, r, err)
		}
	}
	if r, err := readParams("scan", `{"extensionVersion":"0.4.0"}`); err != nil || r.Error == nil {
		t.Fatalf("scan accepted handshake metadata: %+v, %v", r, err)
	}
}

const target = `"session":"doc","device":"attachment"`

func TestHIDReportFrame(t *testing.T) {
	for _, tc := range []struct {
		op, fields string
		valid      bool
	}{
		{"hid_send_feature", `,"reportId":255,"data":"Rm94"`, true},
		{"hid_receive_feature", `,"reportId":0`, true},
		{"hid_send", `,"reportId":256,"data":"AA=="`, false},
		{"hid_send", `,"reportId":0,"reportId":1,"data":"AA=="`, false},
		{"hid_read", `,"reportId":1`, false},
		{"hid_send", `,"reportId":0,"data":"` + strings.Repeat("AAAA", 1366) + `"`, false},
	} {
		t.Run(tc.op+tc.fields[:min(20, len(tc.fields))], func(t *testing.T) {
			r, e := readParams(tc.op, "{"+target+tc.fields+"}")
			if e != nil || (r.Error == nil) != tc.valid {
				t.Fatalf("request error=%v, frame error=%v", r.Error, e)
			}
			if tc.op == "hid_send_feature" && (r.Params.ReportID != 255 || string(r.Params.Data) != "Fox") {
				t.Fatalf("report = %d/%x", r.Params.ReportID, r.Params.Data)
			}
		})
	}
}

const standardSetup = `"setup":{"requestType":"standard","recipient":"device","request":6,"value":65535,"index":0}`

func TestReadParams(t *testing.T) {
	for _, tt := range []struct {
		op, extra string
		check     func(Params) bool
	}{
		{"authorize", "", nil}, {"revoke", "", nil}, {"open", "", nil}, {"close", "", nil}, {"reset", "", nil},
		{"select_configuration", `"configurationValue":255`, func(p Params) bool { return p.ConfigurationValue == 255 }},
		{"claim_interface", `"interfaceNumber":255`, func(p Params) bool { return p.InterfaceNumber == 255 }},
		{"release_interface", `"interfaceNumber":254`, func(p Params) bool { return p.InterfaceNumber == 254 }},
		{"select_alternate", `"interfaceNumber":253,"alternateSetting":255`, func(p Params) bool { return p.InterfaceNumber == 253 && p.AlternateSetting == 255 }},
		{"clear_halt", `"endpointNumber":15,"direction":"out"`, func(p Params) bool { return p.EndpointNumber == 15 && p.Direction == "out" }},
		{"control_in", standardSetup + `,"length":4088`, func(p Params) bool {
			return p.Setup.Request == 6 && p.Setup.RequestType == "standard" && p.Setup.Recipient == "device" && p.Setup.Value == 65535 && p.Setup.Index == 0 && p.Length == 4088
		}},
		{"control_out", `"setup":{"requestType":"vendor","recipient":"endpoint","request":255,"value":0,"index":65535},"data":"Zg=="`, func(p Params) bool {
			return p.Setup.Request == 255 && p.Setup.RequestType == "vendor" && p.Setup.Recipient == "endpoint" && p.Setup.Index == 65535 && bytes.Equal(p.Data, []byte("f"))
		}},
		{"transfer_in", `"endpointNumber":1,"length":65536`, func(p Params) bool { return p.EndpointNumber == 1 && p.Length == 65536 }},
		{"transfer_in", `"endpointNumber":2,"length":0`, func(p Params) bool { return p.EndpointNumber == 2 && p.Length == 0 }},
		{"transfer_out", `"endpointNumber":2,"data":"AQI="`, func(p Params) bool { return p.EndpointNumber == 2 && bytes.Equal(p.Data, []byte{1, 2}) }},
	} {
		t.Run(tt.op, func(t *testing.T) {
			fields := target
			if tt.extra != "" {
				fields += "," + tt.extra
			}
			got, err := readParams(tt.op, "{"+fields+"}")
			if err != nil || got.Error != nil || got.Params.Session != "doc" || got.Params.Device != "attachment" || tt.check != nil && !tt.check(got.Params) {
				t.Fatalf("got %+v, %v", got, err)
			}
		})
	}
	got, err := readParams("end_session", `{"session":"doc"}`)
	if err != nil || got.Error != nil || got.Params.Session != "doc" {
		t.Fatalf("end_session: got %+v, %v", got, err)
	}
}

func TestReadRejectsInvalidParams(t *testing.T) {
	for _, tt := range []struct{ op, params string }{
		{"hello", `null`}, {"hello", `[]`}, {"hello", `{"session":"doc"}`},
		{"scan", `{"unexpected":true}`}, {"end_session", `{"device":"attachment"}`},
		{"future_operation", `null`}, {"future_operation", `{"unknown":true}`},
		{"open", `{"session":"doc"}`}, {"open", `{"session":null,"device":"attachment"}`},
		{"open", `{"session":1,"device":"attachment"}`}, {"open", `{"Session":"doc","device":"attachment"}`},
		{"open", `{` + target + `,"\u0064evice":"other"}`},
		{"close", `{` + target + `,"alternateSetting":0}`},
		{"select_configuration", `{` + target + `,"configurationValue":256}`},
		{"claim_interface", `{` + target + `,"interfaceNumber":null}`},
		{"release_interface", `{` + target + `,"interfaceNumber":-1}`},
		{"select_alternate", `{` + target + `,"interfaceNumber":0}`},
		{"clear_halt", `{` + target + `,"endpointNumber":1,"direction":"IN"}`},
		{"clear_halt", `{` + target + `,"endpointNumber":16,"direction":"in"}`},
		{"transfer_out", `{` + target + `,"endpointNumber":0,"data":""}`},
		{"transfer_out", `{` + target + `,"endpointNumber":1,"length":0}`},
		{"transfer_in", `{` + target + `,"endpointNumber":1,"length":65537}`},
		{"transfer_in", `{` + target + `,"endpointNumber":1,"length":-1}`},
		{"transfer_in", `{` + target + `,"endpointNumber":1,"length":1e0}`},
		{"control_in", `{` + target + `,` + standardSetup + `,"length":4089}`},
		{"control_in", `{` + target + `,"setup":[],"length":0}`},
		{"control_in", `{` + target + `,"setup":{"requestType":"reserved","recipient":"device","request":6,"value":0,"index":0},"length":0}`},
		{"control_in", `{` + target + `,"setup":{"requestType":"class","recipient":"reserved","request":1,"value":0,"index":0},"length":0}`},
		{"control_in", `{` + target + `,"setup":{"requestType":"class","recipient":"interface","request":256,"value":0,"index":0},"length":0}`},
		{"control_in", `{` + target + `,"setup":{"requestType":"class","recipient":"interface","request":1,"value":65536,"index":0},"length":0}`},
		{"control_in", `{` + target + `,"setup":{"requestType":"class","recipient":"interface","request":1,"value":0,"index":65536},"length":0}`},
		{"control_in", `{` + target + `,"setup":{"requestType":"class","recipient":"interface","request":1,"value":0},"length":0}`},
		{"control_in", `{` + target + `,"setup":{"requestType":"class","recipient":"interface","request":1,"value":0,"index":0,"index":1},"length":0}`},
		{"control_in", `{` + target + `,"setup":{"requestType":"class","recipient":"interface","request":1,"value":0,"index":0,"other":0},"length":0}`},
	} {
		got, err := readParams(tt.op, tt.params)
		if err != nil || got.ID != 5 || got.Error == nil || *got.Error != (Error{Name: "TypeError", Code: "INVALID_PARAMS"}) {
			t.Errorf("%s %s: got %+v, %v; want recoverable invalid params", tt.op, tt.params, got, err)
		}
	}
}

func TestReadUnknownOperation(t *testing.T) {
	got, err := readParams("attach_kernel_driver", `{}`)
	if err != nil || got.ID != 5 || got.Error == nil || *got.Error != (Error{Name: "NotSupportedError", Code: "UNSUPPORTED"}) {
		t.Fatalf("got %+v, %v; want recoverable unsupported operation", got, err)
	}
}

func TestReadTransferData(t *testing.T) {
	for _, tt := range []struct {
		op, fields string
		limit      int
	}{
		{"transfer_out", `"endpointNumber":1`, 65536},
		{"control_out", standardSetup, 4088},
	} {
		t.Run(tt.op, func(t *testing.T) {
			params := `{` + target + `,` + tt.fields + `,"data":%s}`
			for _, length := range []int{0, 1, tt.limit, tt.limit + 1} {
				want := bytes.Repeat([]byte{0xff}, length)
				got, err := readParams(tt.op, fmt.Sprintf(params, `"`+base64.StdEncoding.EncodeToString(want)+`"`))
				if err != nil {
					t.Fatalf("length %d: %v", length, err)
				}
				if length > tt.limit {
					if got.Error == nil || got.Error.Code != "INVALID_PARAMS" {
						t.Errorf("length %d: got %v, want invalid params", length, got.Error)
					}
				} else if got.Error != nil || !bytes.Equal(got.Params.Data, want) {
					t.Errorf("length %d: incorrect data, error %v", length, got.Error)
				}
			}
			for _, bad := range []string{`null`, `[]`, `"Zg"`, `"Zg="`, `"Zh=="`, `"Zg==\n"`, `" Zg=="`, `"Zg==="`, `"_w=="`, `"??=="`} {
				got, err := readParams(tt.op, fmt.Sprintf(params, bad))
				if err != nil || got.Error == nil || got.Error.Code != "INVALID_PARAMS" {
					t.Errorf("data %s: got %+v, %v; want recoverable invalid params", bad, got, err)
				}
			}
		})
	}
}

func TestWriteResponse(t *testing.T) {
	for _, tt := range []struct {
		resp Response
		body string
	}{
		{Response{V: 1, ID: 1, OK: true, Result: map[string]int{"version": 1}}, `{"v":1,"id":1,"ok":true,"result":{"version":1}}`},
		{Response{V: 1, ID: 2, OK: true}, `{"v":1,"id":2,"ok":true,"result":null}`},
		{Response{V: 1, ID: 3, Error: &Error{Name: "TypeError", Code: "INVALID_PARAMS"}}, `{"v":1,"id":3,"ok":false,"error":{"name":"TypeError","code":"INVALID_PARAMS"}}`},
		{Response{V: 1, ID: 4, OK: true, Result: map[string]any{"status": "ok", "data": []byte{1, 2}}}, `{"v":1,"id":4,"ok":true,"result":{"data":"AQI=","status":"ok"}}`},
	} {
		var out bytes.Buffer
		if err := Write(&out, tt.resp); err != nil || !bytes.Equal(out.Bytes(), frame(tt.body)) {
			t.Errorf("response %d: body %q, err %v; want %s", tt.resp.ID, out.Bytes(), err, tt.body)
		}
	}
}

type cappedWriter struct {
	out      bytes.Buffer
	capacity int
}

func (w *cappedWriter) Write(p []byte) (int, error) {
	return w.out.Write(p[:min(len(p), w.capacity-w.out.Len())])
}

func TestWriteDetectsShortWrites(t *testing.T) {
	resp := Response{V: 1, ID: 1, OK: true}
	for _, capacity := range []int{2, 7} {
		out := &cappedWriter{capacity: capacity}
		if err := Write(out, resp); !errors.Is(err, io.ErrShortWrite) {
			t.Errorf("capacity %d: got %v, want short write", capacity, err)
		}
	}
}

func TestFitsAndWriteSize(t *testing.T) {
	const overhead = len(`{"v":1,"id":9007199254740991,"ok":true,"result":""}`)
	// Marshal escapes '<' as six bytes, so the unescaped value is shorter.
	value := strings.Repeat("x", maxFrameSize-overhead-6) + "<"
	resp := Response{V: 1, ID: 9007199254740991, OK: true, Result: value}
	var out bytes.Buffer
	if err := Write(&out, resp); !Fits(resp) || err != nil || out.Len() != 4+maxFrameSize {
		t.Fatalf("exactly at limit: wrote %d bytes, err %v", out.Len(), err)
	}
	out.Reset()
	resp.Result = value + "x"
	if err := Write(&out, resp); Fits(resp) || !errors.Is(err, errFrameSize) || out.Len() != 0 {
		t.Fatalf("above limit: wrote %d bytes, err %v", out.Len(), err)
	}
}
