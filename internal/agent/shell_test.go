//go:build linux

package agent

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// shellEnv: agent z prawdziwym PTY; zamiast `podman exec` uruchamiamy lokalną powłokę.
func shellEnv(t *testing.T, argv ...string) (*Manager, *httptest.Server) {
	t.Helper()
	m, _ := setupContainers(t)
	ctx := context.Background()
	if _, err := m.CreateContainer(ctx, "alice", CreateContainerRequest{Name: "web", Image: "nginx", Start: true}); err != nil {
		t.Fatal(err)
	}
	m.spawn = func(_ *Cred, argv, env []string, cols, rows uint16) (*ptySession, error) {
		return startPTY(nil, argv, env, cols, rows) // bez zmiany użytkownika: test działa bez roota
	}
	m.shellArgv = func(string) []string { return append([]string(nil), argv...) }
	srv := httptest.NewServer(NewServer(m).routes())
	t.Cleanup(srv.Close)
	return m, srv
}

func wsURL(srv *httptest.Server, path string) string {
	return "ws" + strings.TrimPrefix(srv.URL, "http") + path
}

func readUntil(t *testing.T, ctx context.Context, c *websocket.Conn, want string) string {
	t.Helper()
	var got strings.Builder
	for !strings.Contains(got.String(), want) {
		_, data, err := c.Read(ctx)
		if err != nil {
			t.Fatalf("czekam na %q, mam %q: %v", want, got.String(), err)
		}
		got.Write(data)
	}
	return got.String()
}

func (m *Manager) shellCount(account string) int {
	m.shellMu.Lock()
	defer m.shellMu.Unlock()
	return m.shells[account]
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for i := 0; i < 100; i++ {
		if cond() {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("timeout: %s", what)
}

func TestShellWebSocketRoundTrip(t *testing.T) {
	m, srv := shellEnv(t, "/bin/sh", "-c", `echo READY; stty size; exec cat`)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	c, _, err := websocket.Dial(ctx, wsURL(srv, "/v1/accounts/alice/containers/web/shell?cols=100&rows=30"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer c.CloseNow()
	out := readUntil(t, ctx, c, "30 100") // rozmiar z parametrów URL
	if !strings.Contains(out, "READY") {
		t.Errorf("wyjście: %q", out)
	}
	if m.shellCount("alice") != 1 {
		t.Errorf("licznik terminali: %d", m.shellCount("alice"))
	}
	// wejście -> echo z `cat` (i z echa terminala)
	if err := c.Write(ctx, websocket.MessageBinary, []byte("ping-123\n")); err != nil {
		t.Fatal(err)
	}
	readUntil(t, ctx, c, "ping-123")
	// zmiana rozmiaru (ramka tekstowa), potem śmieci w ramce tekstowej są ignorowane
	c.Write(ctx, websocket.MessageText, []byte(`{"type":"resize","cols":90,"rows":20}`))
	c.Write(ctx, websocket.MessageText, []byte(`nie json`))

	c.Close(websocket.StatusNormalClosure, "")
	waitFor(t, "zwolnienie miejsca w limicie terminali", func() bool { return m.shellCount("alice") == 0 })
}

func TestShellEndsWhenProcessExits(t *testing.T) {
	m, srv := shellEnv(t, "/bin/sh", "-c", "echo bye")
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	c, _, err := websocket.Dial(ctx, wsURL(srv, "/v1/accounts/alice/containers/web/shell"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer c.CloseNow()
	readUntil(t, ctx, c, "bye")
	_, _, err = c.Read(ctx) // serwer zamyka połączenie po wyjściu powłoki
	ce := websocket.CloseError{}
	if err == nil || websocket.CloseStatus(err) != websocket.StatusNormalClosure {
		t.Fatalf("oczekiwano normalnego zamknięcia, jest %v %v", err, ce)
	}
	if !strings.Contains(err.Error(), "powłoka zakończona") {
		t.Errorf("powód zamknięcia: %v", err)
	}
	waitFor(t, "limit", func() bool { return m.shellCount("alice") == 0 })
}

func TestShellIdleTimeout(t *testing.T) {
	m, srv := shellEnv(t, "/bin/sh", "-c", "exec cat")
	m.cfg.ShellIdle = 400 * time.Millisecond
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	c, _, err := websocket.Dial(ctx, wsURL(srv, "/v1/accounts/alice/containers/web/shell"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer c.CloseNow()
	_, _, err = c.Read(ctx)
	if err == nil || !strings.Contains(err.Error(), "bezczynności") {
		t.Fatalf("oczekiwano zamknięcia z powodu bezczynności, jest %v", err)
	}
	waitFor(t, "limit", func() bool { return m.shellCount("alice") == 0 })
}

func TestShellMaxDuration(t *testing.T) {
	m, srv := shellEnv(t, "/bin/sh", "-c", "exec cat")
	m.cfg.ShellMax = 400 * time.Millisecond
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	c, _, err := websocket.Dial(ctx, wsURL(srv, "/v1/accounts/alice/containers/web/shell"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer c.CloseNow()
	_, _, err = c.Read(ctx)
	if err == nil || !strings.Contains(err.Error(), "limit czasu") {
		t.Fatalf("oczekiwano limitu czasu, jest %v", err)
	}
}

func TestShellLimitsAndErrors(t *testing.T) {
	m, srv := shellEnv(t, "/bin/sh", "-c", "exec cat")
	m.cfg.MaxShells = 1
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	base := "/v1/accounts/alice/containers/web/shell"

	c1, _, err := websocket.Dial(ctx, wsURL(srv, base), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer c1.CloseNow()
	waitFor(t, "pierwszy terminal", func() bool { return m.shellCount("alice") == 1 })

	status := func(path string) int {
		_, resp, err := websocket.Dial(ctx, wsURL(srv, path), nil)
		if err == nil {
			t.Fatalf("%s: oczekiwano błędu handshake", path)
		}
		if resp == nil {
			t.Fatalf("%s: brak odpowiedzi HTTP: %v", path, err)
		}
		return resp.StatusCode
	}
	if s := status(base); s != http.StatusConflict {
		t.Errorf("drugi terminal ponad limit: %d", s)
	}
	if s := status("/v1/accounts/alice/containers/nie-ma/shell"); s != http.StatusNotFound {
		t.Errorf("nieistniejący kontener: %d", s)
	}
	if s := status("/v1/accounts/bob/containers/web/shell"); s != http.StatusNotFound {
		t.Errorf("cudze konto: %d", s)
	}
	// kontener zatrzymany => 409
	c1.Close(websocket.StatusNormalClosure, "")
	waitFor(t, "zwolnienie", func() bool { return m.shellCount("alice") == 0 })
	if err := m.ContainerAction(ctx, "alice", "web", "stop"); err != nil {
		t.Fatal(err)
	}
	if s := status(base); s != http.StatusConflict {
		t.Errorf("zatrzymany kontener: %d", s)
	}
	// zwykłe żądanie HTTP (bez upgrade) do endpointu terminala nie otwiera sesji
	m.ContainerAction(ctx, "alice", "web", "start")
	resp, err := http.Get(srv.URL + base)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode < 400 {
		t.Errorf("GET bez upgrade: %d", resp.StatusCode)
	}
	waitFor(t, "brak wycieku limitu", func() bool { return m.shellCount("alice") == 0 })
}
