package webread

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// publicIP stands for a server on the internet; the dial seam brings the
// connection to the test server.
var publicIP = netip.MustParseAddr("93.184.215.14")

func testReader(t *testing.T, names map[string]string, h http.Handler) (*Reader, *atomic.Int32) {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	var dials atomic.Int32
	return &Reader{
		Lookup: func(_ context.Context, host string) ([]netip.Addr, error) {
			var out []netip.Addr
			for _, a := range strings.Fields(names[host]) {
				out = append(out, netip.MustParseAddr(a))
			}
			if out == nil {
				return nil, errors.New("no such host")
			}
			return out, nil
		},
		Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
			dials.Add(1)
			return (&net.Dialer{}).DialContext(ctx, network, srv.Listener.Addr().String())
		},
		Local: func() []netip.Prefix { return prefixes("2606:4700:1::/64") },
	}, &dials
}

func reasonOf(t *testing.T, err error) string {
	t.Helper()
	var e *Error
	if !errors.As(err, &e) {
		t.Fatalf("want *Error, got %v", err)
	}
	return e.Reason
}

func TestPublicAddresses(t *testing.T) {
	local := prefixes("2606:4700:1::/64", "93.184.216.0/24")
	for addr, want := range map[string]bool{
		"93.184.215.14": true, "2606:4700::1111": true, "64:ff9b::5db8:d70e": true,
		"127.0.0.1": false, "127.9.9.9": false, "0.0.0.0": false, "10.1.2.3": false, "172.20.0.1": false,
		"192.168.1.20": false, "169.254.169.254": false, "100.100.100.100": false, "224.0.0.1": false,
		"255.255.255.255": false, "::": false, "::1": false, "fe80::1": false, "fd00::1": false, "ff02::1": false,
		"::ffff:127.0.0.1": false, "::ffff:192.168.1.1": false, "::7f00:1": false, "64:ff9b::7f00:1": false,
		"64:ff9b::a00:1": false, "2002:7f00:1::": false, "2001:0:1::1": false, "2001:db8::1": false,
		"2606:4700:1::5": false, "93.184.216.7": false, "93.184.217.7": true,
	} {
		if got := public(netip.MustParseAddr(addr), local); got != want {
			t.Errorf("public(%s) = %v, want %v", addr, got, want)
		}
	}
}

// The reader as the server uses it, without seams: a listening loopback
// server is never connected to, whatever names it.
func TestLoopbackIsNeverReached(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		fmt.Fprint(w, "private")
	}))
	defer srv.Close()
	_, port, _ := net.SplitHostPort(srv.Listener.Addr().String())
	r := &Reader{}
	for _, u := range []string{srv.URL, "http://127.0.0.1", "http://localhost:" + port, "http://localhost/",
		"http://[::1]/", "http://[::ffff:127.0.0.1]/", "http://10.0.0.1/", "http://169.254.169.254/latest/meta-data"} {
		_, err := r.Read(t.Context(), u, 1000)
		if got := reasonOf(t, err); got != ReasonPrivate {
			t.Errorf("%s: %s", u, got)
		}
		if strings.Contains(err.Error(), "meta-data") {
			t.Errorf("the refusal names more than the host: %v", err)
		}
	}
	if hits.Load() != 0 {
		t.Fatalf("loopback server reached %d times", hits.Load())
	}
}

func TestRefusedBeforeDialling(t *testing.T) {
	names := map[string]string{"rebind.example": "93.184.215.14 127.0.0.1", "inside.example": "192.168.1.10",
		"home.example": "2606:4700:1::99", "ok.example": publicIP.String()}
	r, dials := testReader(t, names, http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		http.Redirect(w, req, map[string]string{"/a": "http://inside.example/secret", "/b": "http://127.0.0.1:8789/api/tasks",
			"/c": "file:///etc/passwd", "/d": "http://user:pw@ok.example/", "/e": "/e"}[req.URL.Path], http.StatusFound)
	}))
	for u, want := range map[string]string{
		"http://rebind.example/": ReasonPrivate, "http://inside.example/": ReasonPrivate, "http://home.example/": ReasonPrivate,
		"ftp://ok.example/": ReasonURL, "file:///etc/passwd": ReasonURL, "http://ok.example:8080/": ReasonURL,
		"http://me:secret@ok.example/": ReasonURL, "javascript:alert(1)": ReasonURL, "http://gone.example/": ReasonUnreachable,
	} {
		if _, err := r.Read(t.Context(), u, 1000); reasonOf(t, err) != want {
			t.Errorf("%s: %v, want %s", u, err, want)
		}
	}
	if dials.Load() != 0 {
		t.Fatalf("%d connections for refused addresses", dials.Load())
	}
	// Offline mode holds at every connection.
	r.Offline = func() bool { return true }
	if _, err := r.Read(t.Context(), "http://ok.example/e", 1000); reasonOf(t, err) != ReasonUnreachable || dials.Load() != 0 {
		t.Errorf("offline: %v, %d connections", err, dials.Load())
	}
	r.Offline = nil
	// A redirect is checked like the first address: one connection each,
	// for the redirecting page only.
	for path, want := range map[string]string{"/a": ReasonPrivate, "/b": ReasonPrivate, "/c": ReasonURL, "/d": ReasonURL} {
		dials.Store(0)
		if _, err := r.Read(t.Context(), "http://ok.example"+path, 1000); reasonOf(t, err) != want {
			t.Errorf("redirect %s: %v, want %s", path, err, want)
		}
		if dials.Load() != 1 {
			t.Errorf("redirect %s: %d connections", path, dials.Load())
		}
	}
	if _, err := r.Read(t.Context(), "http://ok.example/e", 1000); reasonOf(t, err) != ReasonRedirects {
		t.Errorf("redirect loop: %v", err)
	}
}

func TestReadPages(t *testing.T) {
	r, _ := testReader(t, map[string]string{"ok.example": publicIP.String()}, http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		for _, h := range []string{"Cookie", "Referer", "Authorization"} {
			if req.Header.Get(h) != "" {
				t.Errorf("%s sent", h)
			}
		}
		switch req.URL.Path {
		case "/start":
			http.SetCookie(w, &http.Cookie{Name: "id", Value: "1"})
			http.Redirect(w, req, "/plain", http.StatusMovedPermanently)
		case "/plain":
			w.Header().Set("Content-Type", "text/plain")
			fmt.Fprint(w, "one\u202e\U000E0041 two\x00\nthree")
		case "/latin":
			w.Header().Set("Content-Type", "text/html; charset=iso-8859-1")
			fmt.Fprint(w, "<p>caf\xe9</p>")
		case "/big":
			w.Header().Set("Content-Type", "text/html")
			for range 400 {
				fmt.Fprint(w, "<p>", strings.Repeat("ünï ", 2000), "</p>")
			}
		case "/pdf":
			w.Header().Set("Content-Type", "application/pdf")
			fmt.Fprint(w, "%PDF")
		case "/script":
			w.Header().Set("Content-Type", "text/html")
			fmt.Fprint(w, "<div id=root></div><script>render('app')</script>")
		case "/slow":
			<-req.Context().Done()
		default:
			http.NotFound(w, req)
		}
	}))
	page, err := r.Read(t.Context(), "http://ok.example/start#part", 1000)
	if err != nil || page.URL != "http://ok.example/plain" || page.Text != "one two\nthree" || page.Truncated {
		t.Fatalf("%+v %v", page, err)
	}
	if page, err = r.Read(t.Context(), "http://ok.example/latin", 1000); err != nil || page.Text != "café" {
		t.Fatalf("%+v %v", page, err)
	}
	if page, err = r.Read(t.Context(), "http://ok.example/big", 1001); err != nil || !page.Truncated || len(page.Text) > 1001 || strings.ContainsRune(page.Text, '\uFFFD') {
		t.Fatalf("%d bytes, %v %v", len(page.Text), page.Truncated, err)
	}
	for path, want := range map[string]string{"/pdf": ReasonType, "/script": ReasonEmpty, "/missing": ReasonStatus} {
		if _, err := r.Read(t.Context(), "http://ok.example"+path, 1000); reasonOf(t, err) != want {
			t.Errorf("%s: %v", path, err)
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	if _, err := r.Read(ctx, "http://ok.example/slow", 1000); reasonOf(t, err) != ReasonTimeout {
		t.Errorf("slow: %v", err)
	}
}

func TestHTMLText(t *testing.T) {
	body := strings.Repeat("Plain words about the release. ", 10)
	title, text := htmlText([]byte(`<!doctype html><html><head><title> Release
 3.55 </title><style>p{}</style></head><body><nav><a href=/>Home</a></nav><main><h1>Changes</h1>
<p>` + body + `</p><ul><li><p>First <a href="https://x.example/?q=1">link</a>.</p></li><li>Second</li></ul>
<table><tr><th>A</th><th>B</th></tr><tr><td>1</td><td>2</td></tr></table>
<pre>x := 1
  y</pre><p hidden>HIDDEN</p><div style="display: none"><div>HIDDEN</div>HIDDEN</div><p style="font-size:0.9em">small</p>
<script>var HIDDEN = "<p>HIDDEN</p>"</script></main><footer>Imprint</footer></body></html>`))
	if title != "Release 3.55" {
		t.Errorf("title %q", title)
	}
	want := "# Changes\n\n" + strings.TrimSpace(body) + "\n\n- First link.\n- Second\nA | B\n1 | 2\nx := 1\n  y\n\nsmall"
	if text != want {
		t.Errorf("text:\n%s\nwant:\n%s", text, want)
	}
	// Without a usable main or enough else, the furniture is better than nothing.
	if _, text = htmlText([]byte(`<nav>Only navigation`)); text != "Only navigation" {
		t.Errorf("fallback %q", text)
	}
	// Broken and deeply nested markup stays cheap.
	start := time.Now()
	htmlText([]byte(strings.Repeat("<div hidden><b><nav>", 60_000) + "x"))
	if d := time.Since(start); d > 2*time.Second {
		t.Errorf("took %s", d)
	}
}
