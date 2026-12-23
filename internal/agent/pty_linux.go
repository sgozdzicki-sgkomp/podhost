//go:build linux

package agent

import (
	"errors"
	"io"
	"os"
	"os/exec"
	"strconv"
	"syscall"
	"time"
	"unsafe"
)

// ptySession to proces uruchomiony na pseudoterminalu (np. `podman exec -it`).
type ptySession struct {
	master *os.File
	cmd    *exec.Cmd
	done   chan struct{} // zamykany po zakończeniu procesu
}

type winsize struct{ Row, Col, X, Y uint16 }

// ioctl woła ioctl przez SyscallConn, żeby nie przełączać deskryptora w tryb blokujący
// (os.File.Fd() by to robiło i zepsuło odczyt z możliwością przerwania).
func ioctl(f *os.File, req uintptr, arg unsafe.Pointer) error {
	rc, err := f.SyscallConn()
	if err != nil {
		return err
	}
	var errno syscall.Errno
	if err := rc.Control(func(fd uintptr) {
		_, _, errno = syscall.Syscall(syscall.SYS_IOCTL, fd, req, uintptr(arg))
	}); err != nil {
		return err
	}
	if errno != 0 {
		return errno
	}
	return nil
}

// startPTY uruchamia argv na nowym PTY. Gdy c != nil, proces działa jako ten użytkownik
// (w jego katalogu domowym) i jest liderem własnej sesji z terminalem sterującym.
func startPTY(c *Cred, argv, env []string, cols, rows uint16) (*ptySession, error) {
	if len(argv) == 0 {
		return nil, errors.New("pusty argv")
	}
	master, err := os.OpenFile("/dev/ptmx", os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		return nil, err
	}
	fail := func(err error) (*ptySession, error) { master.Close(); return nil, err }

	var unlock int32
	if err := ioctl(master, syscall.TIOCSPTLCK, unsafe.Pointer(&unlock)); err != nil {
		return fail(err)
	}
	var n uint32
	if err := ioctl(master, syscall.TIOCGPTN, unsafe.Pointer(&n)); err != nil {
		return fail(err)
	}
	slaveName := "/dev/pts/" + strconv.FormatUint(uint64(n), 10)
	slave, err := os.OpenFile(slaveName, os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		return fail(err)
	}
	defer slave.Close()

	attr := &syscall.SysProcAttr{Setsid: true, Setctty: true, Ctty: 0}
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Env = env
	if c != nil {
		cmd.Dir = c.Home
		if a := c.sysProcAttr(); a != nil {
			attr.Credential = a.Credential
			// urządzenie slave ma należeć do użytkownika (jak po grantpt), inaczej np. `tty`/`stty` zawodzą
			_ = os.Chown(slaveName, int(c.UID), int(c.GID))
		}
	}
	cmd.SysProcAttr = attr
	cmd.Stdin, cmd.Stdout, cmd.Stderr = slave, slave, slave

	ws := winsize{Row: rows, Col: cols}
	if err := ioctl(master, syscall.TIOCSWINSZ, unsafe.Pointer(&ws)); err != nil {
		return fail(err)
	}
	if err := cmd.Start(); err != nil {
		return fail(err)
	}
	p := &ptySession{master: master, cmd: cmd, done: make(chan struct{})}
	go func() { _ = cmd.Wait(); close(p.done) }()
	return p, nil
}

// Read czyta wyjście procesu; po zamknięciu slave Linux zwraca EIO, co traktujemy jak EOF.
func (p *ptySession) Read(b []byte) (int, error) {
	n, err := p.master.Read(b)
	if errors.Is(err, syscall.EIO) {
		err = io.EOF
	}
	return n, err
}

func (p *ptySession) Write(b []byte) (int, error) { return p.master.Write(b) }

func (p *ptySession) Resize(cols, rows uint16) error {
	ws := winsize{Row: rows, Col: cols}
	return ioctl(p.master, syscall.TIOCSWINSZ, unsafe.Pointer(&ws))
}

func (p *ptySession) Done() <-chan struct{} { return p.done }

func (p *ptySession) exited() bool {
	select {
	case <-p.done:
		return true
	default:
		return false
	}
}

func (p *ptySession) signalGroup(sig syscall.Signal) {
	if p.cmd.Process != nil {
		_ = syscall.Kill(-p.cmd.Process.Pid, sig) // lider sesji: PGID == PID
	}
}

// Close kończy sesję łagodnie: Ctrl-C + Ctrl-D (powłoka wychodzi sama), potem SIGHUP,
// na końcu SIGKILL. Zamyka PTY. Proces `podman exec` może zostawić proces w kontenerze,
// jeśli ten ignoruje HUP – znika on najpóźniej po restarcie kontenera.
func (p *ptySession) Close() {
	if !p.exited() {
		_, _ = p.master.Write([]byte{3, 4})
		if !p.waitFor(2 * time.Second) {
			p.signalGroup(syscall.SIGHUP)
			if !p.waitFor(2 * time.Second) {
				p.signalGroup(syscall.SIGKILL)
				p.waitFor(2 * time.Second)
			}
		}
	}
	_ = p.master.Close()
}

func (p *ptySession) waitFor(d time.Duration) bool {
	select {
	case <-p.done:
		return true
	case <-time.After(d):
		return false
	}
}
