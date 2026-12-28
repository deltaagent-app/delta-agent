// Package webread reads one public web page as plain text, for the web
// research of a private Agent turn (internal/orchestrator/thread_research.go).
//
// The address may come from a person, a search result or a redirect, so the
// reader decides itself where it connects: http and https on their default
// ports, and only to public addresses. The name is resolved here, every
// address it gives is checked, and the connection goes to a checked address,
// so neither a redirect nor a name that resolves differently a moment later
// reaches this machine or its networks. No proxy is used: one would resolve
// the name itself. Nothing of the person goes along: no cookie, referrer or
// credential.
package webread

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/net/html/charset"
)

const (
	// maxBody bounds what is read of one page, after decompression.
	maxBody      = 2 << 20
	maxRedirects = 5
	maxTitle     = 200
	dialTimeout  = 5 * time.Second
	userAgent    = "delta-agent-research/1"
)

// Why a page was not read. Refused addresses were never connected to.
const (
	ReasonPrivate     = "private_address"
	ReasonURL         = "unsupported_url"
	ReasonUnreachable = "unreachable"
	ReasonTimeout     = "timeout"
	ReasonStatus      = "http_status"
	ReasonType        = "unsupported_type"
	ReasonRedirects   = "too_many_redirects"
	ReasonEmpty       = "no_text"
)

// Error says why a page was not read. It never carries page content.
type Error struct {
	Reason string
	// Host is the host the reason is about: a redirect's, when that is what
	// was refused.
	Host string
	// Status is the answer's HTTP status for ReasonStatus.
	Status int
}

func (e *Error) Error() string {
	if e.Status != 0 {
		return fmt.Sprintf("%s: %s %d", e.Host, e.Reason, e.Status)
	}
	return e.Host + ": " + e.Reason
}

// Refused reports whether the address itself was turned down, before any
// connection to it.
func (e *Error) Refused() bool { return e.Reason == ReasonPrivate || e.Reason == ReasonURL }

// Page is a page's readable text.
type Page struct {
	// URL is where the text came from, after redirects.
	URL   string
	Title string
	Text  string
	// Truncated is set when the page held more than was kept.
	Truncated bool
}

// Reader reads pages. The zero value is ready.
type Reader struct {
	// Offline, when set, is asked before every connection, a redirect's too.
	Offline func() bool

	// Seams for tests.
	Lookup func(ctx context.Context, host string) ([]netip.Addr, error)
	Dial   func(ctx context.Context, network, addr string) (net.Conn, error)
	// Local lists the networks this machine is on.
	Local func() []netip.Prefix
	TLS   *tls.Config
}

// Read fetches rawURL and returns its text, at most maxText bytes. Every
// failure is an *Error.
func (r *Reader) Read(ctx context.Context, rawURL string, maxText int) (Page, error) {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return Page{}, &Error{Reason: ReasonURL}
	}
	if err := checkURL(u); err != nil {
		return Page{}, err
	}
	u.Fragment = ""
	transport := &http.Transport{
		Proxy:                  nil,
		DialContext:            r.dial,
		TLSClientConfig:        r.TLS,
		TLSHandshakeTimeout:    dialTimeout,
		ForceAttemptHTTP2:      true,
		DisableKeepAlives:      true,
		MaxResponseHeaderBytes: 64 << 10,
	}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) > maxRedirects {
			return &Error{Reason: ReasonRedirects, Host: req.URL.Hostname()}
		}
		// The client adds the page it came from.
		req.Header.Del("Referer")
		return checkURL(req.URL)
	}}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return Page{}, &Error{Reason: ReasonURL, Host: u.Hostname()}
	}
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("Accept", "text/html,application/xhtml+xml,text/plain;q=0.9,*/*;q=0.1")
	res, err := client.Do(req)
	if err != nil {
		return Page{}, readError(ctx, err, u.Hostname())
	}
	defer res.Body.Close()
	final := res.Request.URL
	if res.StatusCode != http.StatusOK {
		return Page{}, &Error{Reason: ReasonStatus, Host: final.Hostname(), Status: res.StatusCode}
	}
	body, err := io.ReadAll(io.LimitReader(res.Body, maxBody+1))
	if err != nil {
		return Page{}, readError(ctx, err, final.Hostname())
	}
	page := Page{URL: final.String()}
	if len(body) > maxBody {
		body, page.Truncated = body[:maxBody], true
	}
	contentType := res.Header.Get("Content-Type")
	if contentType == "" {
		contentType = http.DetectContentType(body)
	}
	markup, ok := readable(contentType)
	if !ok {
		return Page{}, &Error{Reason: ReasonType, Host: final.Hostname()}
	}
	decoded, err := charset.NewReader(bytes.NewReader(body), contentType)
	if err != nil {
		return Page{}, &Error{Reason: ReasonType, Host: final.Hostname()}
	}
	text, err := io.ReadAll(decoded)
	if err != nil {
		return Page{}, &Error{Reason: ReasonType, Host: final.Hostname()}
	}
	if markup {
		page.Title, page.Text = htmlText(text)
	} else {
		page.Text = strings.TrimSpace(string(text))
	}
	page.Title, _ = cut(clean(page.Title), maxTitle)
	var short bool
	page.Text, short = cut(clean(page.Text), maxText)
	page.Truncated = page.Truncated || short
	if page.Text == "" {
		return Page{}, &Error{Reason: ReasonEmpty, Host: final.Hostname()}
	}
	return page, nil
}

// checkURL refuses an address whose form alone rules it out.
func checkURL(u *url.URL) error {
	port := u.Port()
	if (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil {
		return &Error{Reason: ReasonURL, Host: u.Hostname()}
	}
	if port == "" || (u.Scheme == "http" && port == "80") || (u.Scheme == "https" && port == "443") {
		return nil
	}
	// Another port on a private address is refused as what it is.
	if a, err := netip.ParseAddr(u.Hostname()); (err == nil && !public(a, nil)) || strings.EqualFold(u.Hostname(), "localhost") {
		return &Error{Reason: ReasonPrivate, Host: u.Hostname()}
	}
	return &Error{Reason: ReasonURL, Host: u.Hostname()}
}

// dial connects to host only when every address it resolves to is public,
// and to one of those addresses rather than to the name.
func (r *Reader) dial(ctx context.Context, network, addr string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, &Error{Reason: ReasonURL}
	}
	if r.Offline != nil && r.Offline() {
		return nil, &Error{Reason: ReasonUnreachable, Host: host}
	}
	lookup, dial, local := r.Lookup, r.Dial, r.Local
	if lookup == nil {
		lookup = func(ctx context.Context, host string) ([]netip.Addr, error) {
			return net.DefaultResolver.LookupNetIP(ctx, "ip", host)
		}
	}
	if dial == nil {
		dial = (&net.Dialer{Timeout: dialTimeout}).DialContext
	}
	if local == nil {
		local = interfacePrefixes
	}
	var addrs []netip.Addr
	if a, err := netip.ParseAddr(host); err == nil {
		addrs = []netip.Addr{a}
	} else if addrs, err = lookup(ctx, host); err != nil || len(addrs) == 0 {
		return nil, &Error{Reason: ReasonUnreachable, Host: host}
	}
	// IPv4 first: a host with a broken IPv6 route would wait it out.
	var v4, v6 []netip.Addr
	networks := local()
	for _, a := range addrs {
		a = a.Unmap()
		if !public(a, networks) {
			return nil, &Error{Reason: ReasonPrivate, Host: host}
		}
		if a.Is4() {
			v4 = append(v4, a)
		} else {
			v6 = append(v6, a)
		}
	}
	for _, a := range append(v4, v6...) {
		var conn net.Conn
		if conn, err = dial(ctx, network, net.JoinHostPort(a.String(), port)); err == nil {
			return conn, nil
		}
		if ctx.Err() != nil {
			break
		}
	}
	return nil, err
}

func readError(ctx context.Context, err error, host string) error {
	var known *Error
	if errors.As(err, &known) {
		return known
	}
	var timeout net.Error
	if ctx.Err() != nil || errors.As(err, &timeout) && timeout.Timeout() {
		return &Error{Reason: ReasonTimeout, Host: host}
	}
	return &Error{Reason: ReasonUnreachable, Host: host}
}

// readable reports whether a content type is text this package can read,
// and whether it is markup.
func readable(contentType string) (markup, ok bool) {
	t, _, err := mime.ParseMediaType(contentType)
	if err != nil {
		t, _, _ = strings.Cut(contentType, ";")
		t = strings.ToLower(strings.TrimSpace(t))
	}
	switch {
	case t == "text/html", t == "application/xhtml+xml":
		return true, true
	case strings.HasPrefix(t, "text/"), t == "application/json", t == "application/xml",
		strings.HasSuffix(t, "+json"), strings.HasSuffix(t, "+xml") && t != "image/svg+xml":
		return false, true
	}
	return false, false
}

// clean drops what a reader would not see: control characters and invisible
// format characters (direction overrides, tag characters), which can hide
// text from the person who opens the page. The two joiners some scripts
// need stay.
func clean(s string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\n', r == '\t', r == '\u200c', r == '\u200d':
			return r
		case r == utf8.RuneError, unicode.IsControl(r), unicode.Is(unicode.Cf, r):
			return -1
		}
		return r
	}, s)
}

// cut shortens s to at most limit bytes at a rune boundary.
func cut(s string, limit int) (string, bool) {
	if len(s) <= limit {
		return s, false
	}
	for limit > 0 && !utf8.RuneStart(s[limit]) {
		limit--
	}
	return strings.TrimSpace(s[:limit]), true
}
