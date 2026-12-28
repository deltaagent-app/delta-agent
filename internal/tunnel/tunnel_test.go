package tunnel

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// pair starts a server whose connect endpoint accepts runners into peers,
// connects one runner serving runnerMux, and returns the server's peer.
func pair(t *testing.T, runnerMux http.Handler) (*Peer, context.CancelFunc) {
	t.Helper()
	peers := make(chan *Peer, 1)
	var gotHello Hello
	var mu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != ConnectPath || !Requested(r) {
			http.Error(w, "not here", http.StatusNotFound)
			return
		}
		if r.Header.Get("Authorization") != "Bearer good" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, `{"error":{"code":"unauthorized","message":"unknown runner token"}}`)
			return
		}
		mu.Lock()
		gotHello = RequestHello(r)
		mu.Unlock()
		conn, err := Accept(w, r)
		if err != nil {
			t.Errorf("accept: %v", err)
			return
		}
		peers <- NewPeer(conn)
	}))
	t.Cleanup(srv.Close)

	ctx, cancel := context.WithCancel(context.Background())
	conn, err := Dial(ctx, srv.URL, "good", Hello{Name: "box", Hostname: "box.local", Agents: []string{"claude"}})
	if err != nil {
		cancel()
		t.Fatalf("dial: %v", err)
	}
	served := make(chan error, 1)
	go func() { served <- Serve(ctx, conn, runnerMux) }()
	var p *Peer
	select {
	case p = <-peers:
	case <-time.After(5 * time.Second):
		cancel()
		t.Fatal("server never accepted the runner")
	}
	mu.Lock()
	if gotHello.Name != "box" || gotHello.Hostname != "box.local" || len(gotHello.Agents) != 1 {
		t.Errorf("hello = %+v", gotHello)
	}
	mu.Unlock()
	t.Cleanup(func() {
		cancel()
		_ = p.Close()
		select {
		case <-served:
		case <-time.After(5 * time.Second):
			t.Error("Serve did not return after the tunnel closed")
		}
	})
	return p, cancel
}

func TestRequestsReachTheRunner(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/info", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, "proto=%d", r.ProtoMajor)
	})
	p, _ := pair(t, mux)

	// Several concurrent requests share the one connection.
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			resp, err := p.Client().Get(BaseURL + "/v1/info")
			if err != nil {
				t.Errorf("get: %v", err)
				return
			}
			defer resp.Body.Close()
			body, _ := io.ReadAll(resp.Body)
			if string(body) != "proto=2" {
				t.Errorf("body = %q, want proto=2", body)
			}
		}()
	}
	wg.Wait()
}

func TestStreamIsFullDuplex(t *testing.T) {
	// The runner's end of the stream is a line echo, like a herdr socket
	// that answers each request line.
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/echo", func(w http.ResponseWriter, r *http.Request) {
		ServeStream(w, r, func(context.Context) (net.Conn, error) {
			a, b := net.Pipe()
			go func() {
				defer b.Close()
				sc := bufio.NewScanner(b)
				for sc.Scan() {
					if _, err := fmt.Fprintf(b, "echo %s\n", sc.Text()); err != nil {
						return
					}
				}
			}()
			return a, nil
		})
	})
	p, _ := pair(t, mux)

	conn, err := p.Stream(context.Background(), "/v1/echo")
	if err != nil {
		t.Fatalf("stream: %v", err)
	}
	defer conn.Close()
	br := bufio.NewReader(conn)
	for i := 0; i < 3; i++ {
		if _, err := fmt.Fprintf(conn, "line %d\n", i); err != nil {
			t.Fatalf("write: %v", err)
		}
		got, err := br.ReadString('\n')
		if err != nil {
			t.Fatalf("read: %v", err)
		}
		if want := fmt.Sprintf("echo line %d\n", i); got != want {
			t.Fatalf("got %q, want %q", got, want)
		}
	}
}

func TestStreamEndsWhenTheRunnerSideCloses(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/once", func(w http.ResponseWriter, r *http.Request) {
		ServeStream(w, r, func(context.Context) (net.Conn, error) {
			a, b := net.Pipe()
			go func() {
				sc := bufio.NewScanner(b)
				if sc.Scan() {
					fmt.Fprintf(b, "answer\n")
				}
				_ = b.Close()
			}()
			return a, nil
		})
	})
	p, _ := pair(t, mux)
	conn, err := p.Stream(context.Background(), "/v1/once")
	if err != nil {
		t.Fatalf("stream: %v", err)
	}
	defer conn.Close()
	fmt.Fprintf(conn, "question\n")
	data, err := io.ReadAll(conn)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if string(data) != "answer\n" {
		t.Fatalf("data = %q", data)
	}
}

func TestRefusedTokenIsReported(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, `{"error":{"code":"unauthorized","message":"unknown runner token"}}`)
	}))
	defer srv.Close()
	_, err := Dial(context.Background(), srv.URL, "bad", Hello{})
	var refused *RefusedError
	if !errors.As(err, &refused) {
		t.Fatalf("err = %v, want RefusedError", err)
	}
	if refused.Status != http.StatusUnauthorized || refused.Code != "unauthorized" || !strings.Contains(refused.Error(), "unknown runner token") {
		t.Fatalf("refused = %+v", refused)
	}
}

func TestPeerDoneWhenRunnerGoes(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/info", func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, "ok") })
	p, cancel := pair(t, mux)
	resp, err := p.Client().Get(BaseURL + "/v1/info")
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	resp.Body.Close()
	cancel() // the runner stops serving
	select {
	case <-p.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("peer not done after the runner left")
	}
	if _, err := p.Client().Get(BaseURL + "/v1/info"); err == nil {
		t.Fatal("request after the runner left succeeded")
	}
	if _, err := p.Stream(context.Background(), "/v1/echo"); !errors.Is(err, ErrClosed) {
		t.Fatalf("stream after close: %v", err)
	}
}

func TestServerAddressMustBeHTTP(t *testing.T) {
	for _, addr := range []string{"ftp://x", "localhost:8789", "http://"} {
		if _, err := Dial(context.Background(), addr, "t", Hello{}); err == nil {
			t.Errorf("Dial(%q) succeeded", addr)
		}
	}
}
