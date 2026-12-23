//go:build linux

package agent

import (
	"io"
	"os"
	"strings"
	"testing"
	"time"
)

var testEnv = []string{"PATH=/usr/bin:/bin", "TERM=xterm", "HOME=/"}

func readAll(t *testing.T, p *ptySession) string {
	t.Helper()
	out := make(chan string, 1)
	go func() {
		b, _ := io.ReadAll(p)
		out <- string(b)
	}()
	select {
	case s := <-out:
		return s
	case <-time.After(5 * time.Second):
		t.Fatal("timeout przy czytaniu z PTY")
		return ""
	}
}

func TestPTYBasic(t *testing.T) {
	p, err := startPTY(nil, []string{"/bin/sh", "-c", "echo hello; stty size; test -t 0 && echo TTY"}, testEnv, 100, 30)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	out := readAll(t, p)
	if !strings.Contains(out, "hello") || !strings.Contains(out, "30 100") || !strings.Contains(out, "TTY") {
		t.Fatalf("wyjście: %q", out)
	}
	select {
	case <-p.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("proces powinien się zakończyć")
	}
}

func TestPTYResize(t *testing.T) {
	p, err := startPTY(nil, []string{"/bin/sh", "-c", "read x; stty size"}, testEnv, 80, 24)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	if err := p.Resize(132, 43); err != nil {
		t.Fatal(err)
	}
	p.Write([]byte("\n"))
	if out := readAll(t, p); !strings.Contains(out, "43 132") {
		t.Fatalf("wyjście: %q", out)
	}
}

func TestPTYCloseGraceful(t *testing.T) {
	p, err := startPTY(nil, []string{"/bin/sh", "-c", "sleep 100"}, testEnv, 80, 24)
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	p.Close() // Ctrl-C zabija sleep
	if d := time.Since(start); d > 3*time.Second {
		t.Errorf("zamknięcie trwało %s", d)
	}
	if !p.exited() {
		t.Error("proces powinien być zakończony")
	}
}

func TestPTYCloseEscalatesToKill(t *testing.T) {
	if testing.Short() {
		t.Skip("trwa ok. 4 s")
	}
	// proces ignoruje INT i HUP: zostaje SIGKILL
	p, err := startPTY(nil, []string{"/bin/sh", "-c", `trap "" INT HUP; while :; do sleep 1; done`}, testEnv, 80, 24)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond)
	p.Close()
	if !p.exited() {
		t.Fatal("SIGKILL powinien zakończyć proces")
	}
}

func TestPTYDropsPrivileges(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("wymaga roota")
	}
	c := &Cred{Name: "nobody", UID: 65534, GID: 65534, Home: "/"}
	p, err := startPTY(c, []string{"/bin/sh", "-c", "id -u; id -g; id -G; tty >/dev/null && echo TTYOK; stat -c %u $(tty)"}, testEnv, 80, 24)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	out := strings.ReplaceAll(readAll(t, p), "\r", "")
	lines := strings.Fields(out)
	// uid, gid, grupy (tylko gid, bez grup roota), TTYOK, właściciel urządzenia
	if len(lines) < 5 || lines[0] != "65534" || lines[1] != "65534" || lines[2] != "65534" || lines[3] != "TTYOK" || lines[4] != "65534" {
		t.Fatalf("wyjście: %q", out)
	}
}
