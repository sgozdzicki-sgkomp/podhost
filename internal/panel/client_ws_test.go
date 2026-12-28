package panel

import (
	"context"
	"errors"
	"net"
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// Client.DialShell przez PRAWDZIWE gniazdo unixowe (jak w produkcji): transport z DialContext
// over a Unix socket, perform a WebSocket handshake, and map agent HTTP errors to *APIError.
func TestClientDialShellOverUnixSocket(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "agent.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/accounts/alice/containers/web/shell", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("cols") != "101" || r.URL.Query().Get("rows") != "33" {
			http.Error(w, "invalid size", 400)
			return
		}
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer c.CloseNow()
		typ, data, err := c.Read(r.Context())
		if err == nil {
			c.Write(r.Context(), typ, append([]byte("echo:"), data...))
		}
		c.Close(websocket.StatusNormalClosure, "koniec")
	})
	mux.HandleFunc("GET /v1/accounts/alice/containers/stopped/shell", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(409)
		w.Write([]byte(`{"error":"conflict: container is not running (state: inactive)"}`))
	})
	srv := &http.Server{Handler: mux}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	c := NewClient(sock)
	conn, err := c.DialShell(ctx, "alice", "web", 101, 33)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.CloseNow()
	conn.Write(ctx, websocket.MessageBinary, []byte("hi"))
	_, data, err := conn.Read(ctx)
	if err != nil || string(data) != "echo:hi" {
		t.Fatalf("%q %v", data, err)
	}

	_, err = c.DialShell(ctx, "alice", "stopped", 80, 24)
	var ae *APIError
	if !errors.As(err, &ae) || ae.Status != 409 || ae.Message != "conflict: container is not running (state: inactive)" {
		t.Fatalf("expected APIError 409, got %v", err)
	}
	if _, err = c.DialShell(ctx, "alice", "nie-ma", 80, 24); !errors.As(err, &ae) || ae.Status != 404 {
		t.Fatalf("expected 404, got %v", err)
	}
}
