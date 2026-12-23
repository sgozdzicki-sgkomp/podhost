package panel

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sgozdzicki-sgkomp/podhost/internal/agent"
)

// sysRunner udaje polecenia systemowe potrzebne do logowania.
type sysRunner struct{}

func (s sysRunner) Run(ctx context.Context, name string, args ...string) (string, error) {
	return s.RunInput(ctx, "", name, args...)
}

func (sysRunner) RunAs(context.Context, agent.Cred, string, string, ...string) (string, error) {
	return "", &agent.CmdError{ExitCode: 1}
}

func (sysRunner) RunInput(_ context.Context, stdin, name string, args ...string) (string, error) {
	notFound := &agent.CmdError{Cmd: name, ExitCode: 2}
	switch {
	case name == "getent" && args[0] == "passwd" && args[1] == "moon":
		return "moon:x:1000:1000::/home/moon:/bin/bash\n", nil
	case name == "getent" && args[0] == "group":
		return "podhost-admin:x:990:moon\n", nil
	case name == "unix_chkpwd":
		if args[0] == "moon" && stdin == "Sekretne-Haslo-1\x00" {
			return "", nil
		}
		return "", &agent.CmdError{Cmd: name, ExitCode: 7}
	}
	return "", notFound
}

// Prawdziwy agent (SO_PEERCRED!) na prawdziwym gnieździe unixowym + prawdziwy Client panelu.
func TestClientAgainstRealAgentSocket(t *testing.T) {
	dir := t.TempDir()
	cfg := agent.DefaultConfig()
	cfg.StateDir = filepath.Join(dir, "state")
	cfg.SubUIDFile, cfg.SubGIDFile = filepath.Join(dir, "subuid"), filepath.Join(dir, "subgid")
	mgr := agent.NewManager(cfg, sysRunner{})

	serve := func(sock string, allowed uint32) {
		ln, err := net.Listen("unix", sock)
		if err != nil {
			t.Fatal(err)
		}
		srv := agent.NewServer(mgr, allowed).HTTPServer()
		go srv.Serve(ln)
		t.Cleanup(func() { srv.Close() })
	}
	okSock := filepath.Join(dir, "ok.sock")
	serve(okSock, uint32(os.Getuid()))
	deniedSock := filepath.Join(dir, "denied.sock")
	serve(deniedSock, uint32(os.Getuid())+4242) // nasz UID nie jest na liście

	ctx := context.Background()
	c := NewClient(okSock)
	if err := c.Healthy(ctx); err != nil {
		t.Fatal(err)
	}
	id, err := c.Authenticate(ctx, "moon", "Sekretne-Haslo-1")
	if err != nil || id.Role != agent.RoleAdmin || id.UID != 1000 {
		t.Fatalf("%+v %v", id, err)
	}
	var ae *APIError
	if _, err := c.Authenticate(ctx, "moon", "zle-haslo"); !errors.As(err, &ae) || ae.Status != 401 {
		t.Fatalf("oczekiwano 401, jest %v", err)
	}
	list, err := c.List(ctx)
	if err != nil || len(list) != 0 {
		t.Fatalf("%v %v", list, err)
	}
	if _, err := c.Get(ctx, "nikt1"); !errors.As(err, &ae) || ae.Status != 404 {
		t.Fatalf("%v", err)
	}

	// SO_PEERCRED: proces spoza listy dostaje 403 – także na /healthz i /v1/auth
	d := NewClient(deniedSock)
	if err := d.Healthy(ctx); !errors.As(err, &ae) || ae.Status != 403 {
		t.Fatalf("oczekiwano 403, jest %v", err)
	}
	if _, err := d.Authenticate(ctx, "moon", "Sekretne-Haslo-1"); !errors.As(err, &ae) || ae.Status != 403 {
		t.Fatalf("oczekiwano 403, jest %v", err)
	}
	// brak agenta = błąd połączenia, nie panika
	if err := NewClient(filepath.Join(dir, "nie-ma.sock")).Healthy(ctx); err == nil || strings.Contains(err.Error(), "agent: 4") {
		t.Fatalf("%v", err)
	}
}
