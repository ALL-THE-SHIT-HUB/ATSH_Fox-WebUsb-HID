package release

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ALL-THE-SHIT-HUB/ATSH_Fox-WebUsb-HID/internal/appversion"
)

func TestCheckRelease(t *testing.T) {
	const prefix = "https://github.com/ALL-THE-SHIT-HUB/ATSH_Fox-WebUsb-HID/releases/tag/"
	for _, tc := range []struct {
		name string
		code int
		body string
		want Result
		fail bool
	}{
		{"newer numeric minor", 200, `{"tag_name":"v0.10.0","html_url":"https://example.invalid"}`, Result{"0.10.0", prefix + "v0.10.0"}, false},
		{"unprefixed", 200, `{"tag_name":"0.10.0"}`, Result{"0.10.0", prefix + "0.10.0"}, false},
		{"current", 200, `{"tag_name":"v` + appversion.Current + `"}`, Result{Version: appversion.Current}, false},
		{"older", 200, `{"tag_name":"v0.3.99"}`, Result{Version: "0.3.99"}, false},
		{"none", 404, `{}`, Result{}, false},
		{"rate limit", 403, `{}`, Result{}, true},
		{"redirect", 302, ``, Result{}, true},
		{"invalid tag", 200, `{"tag_name":"v0.10.0/other"}`, Result{}, true},
		{"draft", 200, `{"tag_name":"v0.10.0","draft":true}`, Result{}, true},
		{"prerelease", 200, `{"tag_name":"v0.10.0","prerelease":true}`, Result{}, true},
		{"trailing object", 200, `{"tag_name":"v0.10.0"}{}`, Result{}, true},
		{"oversize", 200, `{"tag_name":"v0.10.0"}` + strings.Repeat(" ", 1<<20), Result{}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if tc.code == http.StatusFound {
					w.Header().Set("Location", "/elsewhere")
				}
				w.WriteHeader(tc.code)
				w.Write([]byte(tc.body))
			}))
			defer srv.Close()
			req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL, nil)
			if err != nil {
				t.Fatal(err)
			}
			isolated := *srv.Client()
			isolated.CheckRedirect = client.CheckRedirect
			got, err := check(&isolated, req)
			if got != tc.want || (err != nil) != tc.fail {
				t.Fatalf("check() = %+v, %v; want %+v, failure %t", got, err, tc.want, tc.fail)
			}
		})
	}
}
