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
)

// Runner uruchamia zewnętrzne polecenia. Agent nigdy nie używa powłoki:
// argumenty są przekazywane bezpośrednio, a nazwy kont/limity przechodzą
// wcześniej ścisłą walidację.
type Runner interface {
	Run(ctx context.Context, name string, args ...string) (stdout string, err error)
	// RunInput przekazuje stdin (np. hasło). Sekrety NIGDY nie trafiają do argumentów polecenia.
	RunInput(ctx context.Context, stdin string, name string, args ...string) (stdout string, err error)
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

func (ExecRunner) RunInput(ctx context.Context, stdin string, name string, args ...string) (string, error) {
	path, err := lookupBinary(name)
	if err != nil {
		return "", err
	}
	cmd := exec.CommandContext(ctx, path, args...)
	cmd.Env = []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin", "LC_ALL=C"}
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
