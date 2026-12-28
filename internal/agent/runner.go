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

// Runner executes external commands. The agent never invokes a shell:
// arguments are passed directly, and account names and limits are validated first.
type Runner interface {
	Run(ctx context.Context, name string, args ...string) (stdout string, err error)
	// RunInput passes data through stdin (for example, a password). Secrets NEVER go in command arguments.
	RunInput(ctx context.Context, stdin string, name string, args ...string) (stdout string, err error)
	// RunAs runs a command with the user's permissions (setuid/setgid, without root groups)
	// and session environment (XDG_RUNTIME_DIR and the user D-Bus session).
	// This ensures the customer performs all operations on their files and containers.
	// Running as the customer ensures symlink attacks in the home directory cannot exceed their permissions.
	RunAs(ctx context.Context, c Cred, stdin string, name string, args ...string) (stdout string, err error)
}

// Cred identifies the user on whose behalf the agent runs commands.
type Cred struct {
	Name     string
	UID, GID uint32
	Home     string
}

// env returns the user's session environment; the systemd user manager must be running (linger).
func (c Cred) env() []string {
	rt := fmt.Sprintf("/run/user/%d", c.UID)
	return []string{
		"PATH=/usr/local/bin:/usr/bin:/bin",
		"HOME=" + c.Home, "USER=" + c.Name, "LOGNAME=" + c.Name,
		"XDG_RUNTIME_DIR=" + rt,
		"DBUS_SESSION_BUS_ADDRESS=unix:path=" + rt + "/bus",
	}
}

// sysProcAttr returns nil when the process already runs as that user (for example, in tests).
func (c Cred) sysProcAttr() *syscall.SysProcAttr {
	if uint32(os.Geteuid()) == c.UID && uint32(os.Getegid()) == c.GID {
		return nil
	}
	return &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: c.UID, Gid: c.GID, Groups: []uint32{}}}
}

// CmdError describes a failed command.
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
	return "", fmt.Errorf("command %q not found in %v", name, searchDirs)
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
