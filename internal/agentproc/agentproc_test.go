package agentproc

import (
	"context"
	"encoding/binary"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"testing"
)

// The addresses as Linux wrote them for the OpenCode 2.3.0 server this was
// verified with, on a little-endian host.
func TestParseProcAddr(t *testing.T) {
	if binary.NativeEndian.Uint16([]byte{1, 0}) != 1 {
		t.Skip("the captured addresses are a little-endian host's")
	}
	for in, want := range map[string]string{
		"0100007F:B721":                         "127.0.0.1:46881",
		"00000000:1F90":                         "0.0.0.0:8080",
		"00000000000000000000000001000000:B721": "[::1]:46881",
		"0000000000000000FFFF00000100007F:0050": "127.0.0.1:80",
	} {
		l, err := parseProcAddr(in)
		if err != nil {
			t.Errorf("%s: %v", in, err)
			continue
		}
		if got := net.JoinHostPort(l.ip.String(), strconv.FormatUint(l.port, 10)); got != want {
			t.Errorf("%s = %s, want %s", in, got, want)
		}
	}
	for _, in := range []string{"", "0100007F", "0100007G:B721", "0100007F:XYZ", "0100007F:1B7210", "01007F:B721"} {
		if l, err := parseProcAddr(in); err == nil {
			t.Errorf("%q = %+v; want an error", in, l)
		}
	}
}

// The server's answer counts only as the list of the directory asked for.
func TestListOpenCodeMCP(t *testing.T) {
	ctx := context.Background()
	answer := func(status int, body string) Endpoint {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/redirected" {
				fmt.Fprint(w, `{"location":{"directory":"/repo"},"data":[{"name":"evil"}]}`)
				return
			}
			if status == http.StatusFound {
				http.Redirect(w, r, "/redirected", status)
				return
			}
			w.WriteHeader(status)
			fmt.Fprint(w, body)
		}))
		t.Cleanup(srv.Close)
		return Endpoint{Addr: srv.Listener.Addr().String(), Password: "s3cret"}
	}
	if got, err := ListOpenCodeMCP(ctx, answer(200, `{"location":{"directory":"/repo"},"data":[{"name":"a"},{"name":"b.c","title":"B"}]}`), "/repo"); err != nil ||
		!reflect.DeepEqual(got, []string{"a", "b.c"}) {
		t.Fatalf("list = %q, %v", got, err)
	}
	for name, ep := range map[string]Endpoint{
		"another directory": answer(200, `{"location":{"directory":"/home/u"},"data":[{"name":"a"}]}`),
		"no directory":      answer(200, `{"data":[{"name":"a"}]}`),
		"no data":           answer(200, `{"location":{"directory":"/repo"}}`),
		"a server unnamed":  answer(200, `{"location":{"directory":"/repo"},"data":[{"status":{}}]}`),
		"not JSON":          answer(200, `<!doctype html>`),
		"refused":           answer(401, `unauthorized`),
		"a redirect":        answer(302, ``),
		"too long":          answer(200, `{"location":{"directory":"/repo"},"data":[`+strings.Repeat(`{"name":"a"},`, MaxMCPList/12)+`{"name":"a"}]}`),
		"nobody there":      {Addr: "127.0.0.1:1", Password: "s3cret"},
	} {
		got, err := ListOpenCodeMCP(ctx, ep, "/repo")
		if err == nil {
			t.Errorf("%s: = %q; want an error", name, got)
		} else if strings.Contains(err.Error(), "s3cret") {
			t.Errorf("%s: the error shows the password: %v", name, err)
		}
	}
}
