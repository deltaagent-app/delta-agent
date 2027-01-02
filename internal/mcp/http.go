package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Remote is an MCP server at an address.
type Remote struct {
	URL     string
	Headers map[string]string
	// Transport makes the connections; nil is http.DefaultTransport.
	Transport http.RoundTripper
}

// client follows no redirect: the next address would get the headers, and the
// token in them.
func (r Remote) client() *http.Client {
	return &http.Client{Transport: r.Transport, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
}

// request is a request to address with the connection's headers, which win
// over nothing the protocol needs.
func (r Remote) request(ctx context.Context, method, address string, body []byte) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, method, address, bytes.NewReader(body))
	if err != nil {
		// The error repeats the address, which can hold a key.
		return nil, errors.New("the MCP server's address cannot be used")
	}
	for k, v := range r.Headers {
		req.Header.Set(k, v)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	return req, nil
}

// do sends req. Its errors name no address and no header.
func do(c *http.Client, req *http.Request) (*http.Response, error) {
	resp, err := c.Do(req)
	if err != nil {
		if ctxErr := req.Context().Err(); ctxErr != nil {
			return nil, ctxErr
		}
		var wrapped *url.Error
		if errors.As(err, &wrapped) {
			err = wrapped.Err
		}
		return nil, fmt.Errorf("the MCP server cannot be reached: %w", err)
	}
	switch {
	case resp.StatusCode >= 300 && resp.StatusCode < 400:
		err = ErrRedirect
	case resp.StatusCode == http.StatusUnauthorized:
		err = ErrSignIn
	case resp.StatusCode >= 400:
		err = &statusError{resp.StatusCode}
	default:
		return resp, nil
	}
	_, _ = io.CopyN(io.Discard, resp.Body, 4<<10)
	_ = resp.Body.Close()
	return nil, err
}

type statusError struct{ code int }

func (e *statusError) Error() string {
	return fmt.Sprintf("the MCP server answered HTTP %d", e.code)
}

// Connect opens a connection with a server that answers each request
// (streamable HTTP).
func Connect(ctx context.Context, r Remote) (*Client, error) {
	c := &Client{}
	c.conn = &httpConn{remote: r, http: r.client(), noted: c.noted}
	if err := c.start(ctx); err != nil {
		_ = c.Close()
		return nil, err
	}
	return c, nil
}

type httpConn struct {
	remote Remote
	http   *http.Client
	noted  func(string)

	mu      sync.Mutex
	next    int64
	session string
	version string
	// over is set once the server no longer knows the session.
	over bool
}

func (h *httpConn) speaks(version string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.version = version
}

func (h *httpConn) post(ctx context.Context, raw []byte) (*http.Response, error) {
	req, err := h.remote.request(ctx, http.MethodPost, h.remote.URL, raw)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json, text/event-stream")
	h.mu.Lock()
	session, over := h.session, h.over
	if h.version != "" {
		req.Header.Set("MCP-Protocol-Version", h.version)
	}
	h.mu.Unlock()
	if over {
		return nil, ErrClosed
	}
	if session != "" {
		req.Header.Set("Mcp-Session-Id", session)
	}
	resp, err := do(h.http, req)
	var status *statusError
	if errors.As(err, &status) && status.code == http.StatusNotFound && session != "" {
		h.mu.Lock()
		h.over = true
		h.mu.Unlock()
		return nil, ErrClosed
	}
	return resp, err
}

func (h *httpConn) notify(ctx context.Context, method string, params any) error {
	raw, err := request("", method, params)
	if err != nil {
		return err
	}
	resp, err := h.post(ctx, raw)
	if err != nil {
		return err
	}
	return resp.Body.Close()
}

func (h *httpConn) call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	h.mu.Lock()
	h.next++
	id := strconv.FormatInt(h.next, 10)
	h.mu.Unlock()
	raw, err := request(id, method, params)
	if err != nil {
		return nil, err
	}
	resp, err := h.post(ctx, raw)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if method == "initialize" {
		if s := resp.Header.Get("Mcp-Session-Id"); s != "" && len(s) <= 1024 {
			h.mu.Lock()
			h.session = s
			h.mu.Unlock()
		}
	}
	var answer *message
	take := func(raw []byte) bool {
		for _, m := range messages(raw) {
			switch {
			case m.Method != "" && m.hasID():
				if out, err := encode(answerServer(m)); err == nil {
					if resp, err := h.post(ctx, out); err == nil {
						_ = resp.Body.Close()
					}
				}
			case m.Method != "":
				h.noted(m.Method)
			case string(m.ID) == id:
				answer = &m
				return false
			}
		}
		return true
	}
	kind, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if kind == "text/event-stream" {
		err = events(resp.Body, func(_ string, data []byte) bool { return take(data) })
	} else {
		var body []byte
		if body, err = io.ReadAll(io.LimitReader(resp.Body, MaxMessage+1)); len(body) > MaxMessage {
			err = ErrTooLarge
		}
		if err == nil {
			take(body)
		}
	}
	switch {
	case answer != nil && answer.Error != nil:
		return nil, answer.Error
	case answer != nil:
		return answer.Result, nil
	case ctx.Err() != nil:
		return nil, ctx.Err()
	case err != nil && !errors.Is(err, io.EOF):
		return nil, err
	}
	return nil, errors.New("the MCP server gave no answer")
}

// close gives the session back to the server, as far as it listens.
func (h *httpConn) close() error {
	h.mu.Lock()
	session, over, version := h.session, h.over, h.version
	h.over = true
	h.mu.Unlock()
	if session == "" || over {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, err := h.remote.request(ctx, http.MethodDelete, h.remote.URL, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Mcp-Session-Id", session)
	req.Header.Set("MCP-Protocol-Version", version)
	if resp, err := do(h.http, req); err == nil {
		_ = resp.Body.Close()
	}
	return nil
}

// messages are the messages of one body: servers of an older version answer
// with a list.
func messages(raw []byte) []message {
	raw = bytes.TrimSpace(raw)
	if bytes.HasPrefix(raw, []byte("[")) {
		var many []message
		_ = json.Unmarshal(raw, &many)
		return many
	}
	var one message
	if json.Unmarshal(raw, &one) != nil {
		return nil
	}
	return []message{one}
}

// events reads server-sent events until take returns false or the stream ends.
func events(body io.Reader, take func(event string, data []byte) bool) error {
	r := bufio.NewReader(body)
	event, data := "", []byte(nil)
	for {
		line, err := readLine(r, MaxMessage)
		if err != nil {
			return err
		}
		line = bytes.TrimRight(line, "\r\n")
		if len(line) == 0 {
			if len(data) > 0 && !take(event, data) {
				return nil
			}
			event, data = "", nil
			continue
		}
		field, value, _ := strings.Cut(string(line), ":")
		value = strings.TrimPrefix(value, " ")
		switch field {
		case "event":
			event = value
		case "data":
			if len(data)+len(value) > MaxMessage {
				return ErrTooLarge
			}
			if data != nil {
				data = append(data, '\n')
			}
			data = append(data, value...)
		}
	}
}

// ConnectSSE opens a connection with a server of the older transport: it sends
// everything in one stream, and names the address that takes the requests.
func ConnectSSE(ctx context.Context, r Remote) (*Client, error) {
	c := &Client{}
	web := r.client()
	// The stream lives as long as the connection, not as long as this call.
	sctx, cancel := context.WithCancel(context.Background())
	stopWaiting := context.AfterFunc(ctx, cancel)
	req, err := r.request(sctx, http.MethodGet, r.URL, nil)
	if err != nil {
		cancel()
		return nil, err
	}
	req.Header.Set("Accept", "text/event-stream")
	resp, err := do(web, req)
	if err != nil {
		cancel()
		if ctx.Err() != nil {
			err = ctx.Err()
		}
		return nil, err
	}
	endpoint := make(chan string, 1)
	var target atomic.Value // string
	pr := newPeer(func(ctx context.Context, raw []byte) error {
		address, ok := target.Load().(string)
		if !ok {
			return ErrClosed // it has not said where to send to
		}
		req, err := r.request(ctx, http.MethodPost, address, raw)
		if err != nil {
			return err
		}
		resp, err := do(web, req)
		if err != nil {
			return err
		}
		return resp.Body.Close()
	}, func() error { cancel(); return nil }, c.noted)
	c.conn = pr
	go func() {
		defer resp.Body.Close()
		named := false
		pr.ended(events(resp.Body, func(event string, data []byte) bool {
			if event == "endpoint" {
				if !named {
					named = true
					endpoint <- string(data)
				}
				return true
			}
			pr.take(data)
			return true
		}))
	}()
	select {
	case named := <-endpoint:
		var address string
		if address, err = sameOrigin(r.URL, named); err == nil {
			target.Store(address)
		}
	case <-pr.done:
		err = pr.err
	case <-ctx.Done():
		err = ctx.Err()
	}
	if err == nil {
		err = c.start(ctx)
	}
	if err == nil && !stopWaiting() {
		err = ctx.Err()
	}
	if err != nil {
		_ = c.Close()
		return nil, err
	}
	return c, nil
}

// sameOrigin is the address that a server named, which must be its own: the
// requests carry the connection's token.
func sameOrigin(base, named string) (string, error) {
	b, err := url.Parse(base)
	if err != nil {
		return "", errors.New("the MCP server's address cannot be used")
	}
	u, err := b.Parse(strings.TrimSpace(named))
	if err != nil || u.Scheme != b.Scheme || !strings.EqualFold(u.Host, b.Host) || u.User != nil {
		return "", ErrRedirect
	}
	return u.String(), nil
}
