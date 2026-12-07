package app

import (
	"context"
	"net"
	"net/http"
	"sync"
	"testing"
	"time"

	"job-scraper/internal/config"
)

// connTracker counts the server connections that are not closed yet.
type connTracker struct {
	mu   sync.Mutex
	open map[net.Conn]http.ConnState
}

func (c *connTracker) hook(conn net.Conn, state http.ConnState) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if state == http.StateClosed || state == http.StateHijacked {
		delete(c.open, conn)
		return
	}
	c.open[conn] = state
}

func (c *connTracker) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.open)
}

func freePort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "localhost:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	if err := l.Close(); err != nil {
		t.Fatalf("close listener: %v", err)
	}
	return port
}

func healthHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/health", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	return mux
}

// The startup self-check must not leave a connection to the server open. A pooled
// connection of http.DefaultTransport, shared with every other client in the process, can
// stay open unused (http.StateNew) and makes http.Server.Shutdown wait past its timeout.
func TestStartAPIServerLeavesNoConnectionOpen(t *testing.T) {
	cfg := &config.Config{}
	cfg.API.Port = freePort(t)
	tracker := &connTracker{open: map[net.Conn]http.ConnState{}}
	srv := newAPIServer(cfg.API.Port, healthHandler())
	srv.ConnState = tracker.hook
	a := &App{cfg: cfg, server: srv}

	if err := a.startAPIServer(context.Background()); err != nil {
		t.Fatalf("startAPIServer: %v", err)
	}
	t.Cleanup(func() { _ = srv.Close() })

	deadline := time.Now().Add(2 * time.Second)
	for tracker.count() > 0 {
		if time.Now().After(deadline) {
			t.Fatalf("self-check left %d connection(s) open", tracker.count())
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// A client that connects but never sends a request (browser preconnect, a pooled but
// unused connection) must not make the graceful shutdown run into its timeout.
func TestServerShutdownWithUnusedConnection(t *testing.T) {
	port := freePort(t)
	srv := newAPIServer(port, healthHandler())
	l, err := net.Listen("tcp", srv.Addr)
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	go func() { _ = srv.Serve(l) }()

	conn, err := net.Dial("tcp", l.Addr().String())
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer func() { _ = conn.Close() }() // the server side may already have closed it
	time.Sleep(50 * time.Millisecond)   // let the server accept it

	ctx, cancel := context.WithTimeout(context.Background(), serverShutdownTimeout)
	defer cancel()
	start := time.Now()
	if err := shutdownServer(ctx, srv); err != nil {
		t.Fatalf("shutdown after %s: %v", time.Since(start).Round(time.Millisecond), err)
	}
}

// When handlers outlive the shutdown timeout, their connections are closed anyway, so
// storage is not closed under running requests.
func TestShutdownServerClosesConnectionsAfterTimeout(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	started := make(chan struct{})
	mux := http.NewServeMux()
	mux.HandleFunc("/slow", func(w http.ResponseWriter, r *http.Request) {
		close(started)
		<-release
	})
	srv := newAPIServer(freePort(t), mux)
	l, err := net.Listen("tcp", srv.Addr)
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	go func() { _ = srv.Serve(l) }()

	client := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{}}
	reqErr := make(chan error, 1)
	go func() {
		resp, err := client.Get("http://" + l.Addr().String() + "/slow")
		if err == nil {
			_ = resp.Body.Close() // only the request's outcome matters
		}
		reqErr <- err
	}()
	<-started

	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if err := shutdownServer(ctx, srv); err == nil {
		t.Fatal("shutdown: want timeout error while a handler is running")
	}
	select {
	case err := <-reqErr:
		if err == nil {
			t.Fatal("request succeeded, want connection closed by the server")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("connection still open after shutdown timeout")
	}
}

func TestExposedWithoutToken(t *testing.T) {
	for _, tc := range []struct {
		addr, token string
		want        bool
	}{
		{":8080", "", true},
		{"0.0.0.0:8080", "", true},
		{"[::]:8080", "", true},
		{"192.168.1.5:8080", "", true},
		{"example.test:8080", "", true},
		{"127.0.0.1:8080", "", false},
		{"[::1]:8080", "", false},
		{"localhost:8080", "", false},
		{":8080", "secret", false},
	} {
		if got := exposedWithoutToken(tc.addr, tc.token); got != tc.want {
			t.Errorf("exposedWithoutToken(%q, token set=%v) = %v, want %v", tc.addr, tc.token != "", got, tc.want)
		}
	}
}
