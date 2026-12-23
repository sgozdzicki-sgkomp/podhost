package agent

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
)

// Runner uruchamia zewnętrzne polecenia. Agent nigdy nie używa powłoki:
// argumenty są przekazywane bezpośrednio, a nazwy kont/limity przechodzą
// wcześniej ścisłą walidację.
type Runner interface {
	Run(ctx context.Context, name string, args ...string) (stdout string, err error)
	// RunInput przekazuje stdin (np. hasło). Sekrety NIGDY nie trafiają do argumentów polecenia.
	RunInput(ctx context.Context, stdin string, name string, args ...string) (stdout string, err error)
	// RunAs uruchamia polecenie z uprawnieniami użytkownika (setuid/setgid, bez grup roota)
	// i w środowisku jego sesji (XDG_RUNTIME_DIR, magistrala D-Bus użytkownika).
	// Dzięki temu wszystkie operacje na plikach i kontenerach klienta wykonuje on sam,
	// a nie root: atak przez symlinki w katalogu domowym nie daje niczego ponad jego uprawnienia.
	RunAs(ctx context.Context, c Cred, stdin string, name string, args ...string) (stdout string, err error)
}

// Cred identyfikuje użytkownika, w imieniu którego agent uruchamia polecenia.
type Cred struct {
	Name     string
	UID, GID uint32
	Home     string
}

// env zwraca środowisko sesji użytkownika; user manager systemd musi działać (linger).
func (c Cred) env() []string {
	rt := fmt.Sprintf("/run/user/%d", c.UID)
	return []string{
		"PATH=/usr/local/bin:/usr/bin:/bin",
		"HOME=" + c.Home, "USER=" + c.Name, "LOGNAME=" + c.Name,
		"XDG_RUNTIME_DIR=" + rt,
		"DBUS_SESSION_BUS_ADDRESS=unix:path=" + rt + "/bus",
	}
}

// sysProcAttr zwraca nil, gdy proces już działa jako ten użytkownik (np. w testach).
func (c Cred) sysProcAttr() *syscall.SysProcAttr {
	if uint32(os.Geteuid()) == c.UID && uint32(os.Getegid()) == c.GID {
		return nil
	}
	return &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: c.UID, Gid: c.GID, Groups: []uint32{}}}
}

// CmdError opisuje nieudane polecenie.
type CmdError struct {
	Cmd      string
	Args     []string
	ExitCode int
	Stderr   string
}

func (e *CmdError) Error() string {
	return fmt.Sprintf("%s %s: exit %d: %s", e.Cmd, strings.Join(e.Args, " "), e.ExitCode, e.Stderr)
}

var searchDirs = []string{"/usr/local/sbin", "/usr/local/bin", "/usr/sbin", "/usr/bin", "/sbin", "/bin"}

func lookupBinary(name string) (string, error) {
	if strings.ContainsRune(name, '/') {
		return name, nil
	}
	for _, d := range searchDirs {
		p := filepath.Join(d, name)
		if st, err := os.Stat(p); err == nil && !st.IsDir() && st.Mode()&0o111 != 0 {
			return p, nil
		}
	}
	return "", fmt.Errorf("polecenie %q nie znalezione w %v", name, searchDirs)
}

// ExecRunner to produkcyjna implementacja Runner.
type ExecRunner struct{}

func (r ExecRunner) Run(ctx context.Context, name string, args ...string) (string, error) {
	return r.RunInput(ctx, "", name, args...)
}

func (r ExecRunner) RunInput(ctx context.Context, stdin string, name string, args ...string) (string, error) {
	return r.exec(ctx, nil, stdin, name, args...)
}

func (r ExecRunner) RunAs(ctx context.Context, c Cred, stdin string, name string, args ...string) (string, error) {
	return r.exec(ctx, &c, stdin, name, args...)
}

func (ExecRunner) exec(ctx context.Context, as *Cred, stdin string, name string, args ...string) (string, error) {
	path, err := lookupBinary(name)
	if err != nil {
		return "", err
	}
	cmd := exec.CommandContext(ctx, path, args...)
	cmd.Env = []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin", "LC_ALL=C"}
	if as != nil {
		cmd.Env = append(as.env(), "LC_ALL=C")
		cmd.Dir = as.Home
		cmd.SysProcAttr = as.sysProcAttr()
	}
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		ce := &CmdError{Cmd: name, Args: args, ExitCode: -1, Stderr: strings.TrimSpace(stderr.String())}
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			ce.ExitCode = ee.ExitCode()
		} else if ce.Stderr == "" {
			ce.Stderr = err.Error()
		}
		return stdout.String(), ce
	}
	return stdout.String(), nil
}
