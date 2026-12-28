package agent

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/example/sgozdzicki-sgkomp/internal/ratelimit"
)

var nameRe = regexp.MustCompile(`^[a-z][a-z0-9_-]{1,30}$`)

var reservedNames = map[string]bool{
	"root": true, "podhost": true, "nobody": true, "daemon": true, "bin": true,
	"sys": true, "sync": true, "games": true, "man": true, "lp": true,
	"mail": true, "news": true, "uucp": true, "proxy": true, "www-data": true,
	"backup": true, "list": true, "irc": true, "sshd": true, "caddy": true,
	"admin": true, "postmaster": true, "systemd-network": true,
}

func validateName(name string) error {
	if !nameRe.MatchString(name) {
		return invalidf("nazwa konta %q: dozwolone [a-z][a-z0-9_-], 2-31 znaków", name)
	}
	if reservedNames[name] {
		return invalidf("nazwa konta %q jest zarezerwowana", name)
	}
	return nil
}

type CreateRequest struct {
	Name     string `json:"name"`
	Password string `json:"password,omitempty"` // opcjonalne; bez hasła konto jest zablokowane
	Limits   Limits `json:"limits"`
}

type AdoptRequest struct {
	Limits Limits `json:"limits"`
}

type passwdEntry struct {
	Name     string
	UID, GID int
	Home     string
}

// Manager wykonuje operacje na kontach. Wszystkie operacje modyfikujące są
// serializowane (mu), bo dotykają wspólnych plików (/etc/passwd, subuid...).
type Manager struct {
	cfg   Config
	run   Runner
	store store
	mu    sync.Mutex

	authLimit *ratelimit.Limiter // porażki logowania per nazwa użytkownika

	containers containerStore
	projects   projectStore
	cLocks     sync.Map // konto -> *sync.Mutex (operacje na kontenerach)
	shellMu    sync.Mutex
	shells     map[string]int // konto -> liczba otwartych terminali

	// podmieniane w testach
	spawn     func(c *Cred, argv, env []string, cols, rows uint16) (*ptySession, error)
	shellArgv func(container string) []string

	chown func(path string, uid, gid int) error // podmieniane w testach
	now   func() time.Time
}

func NewManager(cfg Config, r Runner) *Manager {
	return &Manager{
		cfg: cfg, run: r, store: store{dir: cfg.StateDir},
		authLimit:  ratelimit.New(5, 10*time.Minute),
		containers: containerStore{dir: cfg.StateDir}, projects: projectStore{dir: cfg.StateDir}, shells: map[string]int{},
		spawn: startPTY, shellArgv: podmanShellArgv,
		chown: os.Chown, now: time.Now,
	}
}

func (m *Manager) cmd(ctx context.Context, name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	return m.run.Run(ctx, name, args...)
}

func (m *Manager) cmdInput(ctx context.Context, stdin, name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	return m.run.RunInput(ctx, stdin, name, args...)
}

// lookup pyta NSS przez getent (obsługuje też sssd/LDAP). Nie używamy os/user,
// bo przy CGO_ENABLED=0 czyta on tylko /etc/passwd.
func (m *Manager) lookup(ctx context.Context, name string) (*passwdEntry, error) {
	out, err := m.cmd(ctx, "getent", "passwd", name)
	var ce *CmdError
	if errors.As(err, &ce) && ce.ExitCode == 2 {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return parsePasswd(out)
}

func parsePasswd(out string) (*passwdEntry, error) {
	line, _, _ := strings.Cut(strings.TrimSpace(out), "\n")
	f := strings.Split(line, ":")
	if len(f) != 7 {
		return nil, fmt.Errorf("nieoczekiwany format getent: %q", line)
	}
	uid, err1 := strconv.Atoi(f[2])
	gid, err2 := strconv.Atoi(f[3])
	if err1 != nil || err2 != nil {
		return nil, fmt.Errorf("nieprawidłowy uid/gid w: %q", line)
	}
	return &passwdEntry{Name: f[0], UID: uid, GID: gid, Home: f[5]}, nil
}

func (m *Manager) checkRange(uid int) error {
	if uid < 0 || uint32(uid) < m.cfg.UIDMin || uint32(uid) > m.cfg.UIDMax {
		return invalidf("uid %d poza zakresem zarządzanym przez agenta (%d-%d)", uid, m.cfg.UIDMin, m.cfg.UIDMax)
	}
	return nil
}

func (m *Manager) subIDStart(uid int) (uint64, error) {
	if err := m.checkRange(uid); err != nil {
		return 0, err
	}
	count := uint64(m.cfg.SubIDCount)
	start := uint64(m.cfg.SubIDBase) + uint64(uint32(uid)-m.cfg.UIDMin)*count
	if start+count > maxSubID {
		return 0, invalidf("zakres subid dla uid %d wychodzi poza 2^32", uid)
	}
	return start, nil
}

func (m *Manager) ensureHome(e *passwdEntry, harden bool) error {
	if !filepath.IsAbs(e.Home) || filepath.Clean(e.Home) != e.Home || e.Home == "/" {
		return invalidf("niebezpieczny katalog domowy %q", e.Home)
	}
	st, err := os.Stat(e.Home)
	switch {
	case errors.Is(err, os.ErrNotExist):
		if err := os.Mkdir(e.Home, 0o700); err != nil {
			return err
		}
		if err := m.chown(e.Home, e.UID, e.GID); err != nil {
			return err
		}
	case err != nil:
		return err
	case !st.IsDir():
		return invalidf("katalog domowy %q nie jest katalogiem", e.Home)
	}
	if harden {
		return os.Chmod(e.Home, 0o700)
	}
	return nil
}

// provision jest idempotentny: subid, linger i limity można nałożyć wielokrotnie.
func (m *Manager) provision(ctx context.Context, e *passwdEntry, source string, lim Limits, harden bool, created time.Time) (*Account, error) {
	start, err := m.subIDStart(e.UID)
	if err != nil {
		return nil, err
	}
	if err := m.ensureHome(e, harden); err != nil {
		return nil, err
	}
	count := uint64(m.cfg.SubIDCount)
	if err := ensureSubID(m.cfg.SubUIDFile, e.Name, start, count); err != nil {
		return nil, fmt.Errorf("subuid: %w", err)
	}
	if err := ensureSubID(m.cfg.SubGIDFile, e.Name, start, count); err != nil {
		return nil, fmt.Errorf("subgid: %w", err)
	}
	// Linger: user manager (i kontenery Quadlet) działa bez zalogowanego użytkownika.
	if _, err := m.cmd(ctx, "loginctl", "enable-linger", e.Name); err != nil {
		return nil, fmt.Errorf("enable-linger: %w", err)
	}
	if err := m.applyLimits(ctx, e.UID, lim); err != nil {
		return nil, err
	}
	acc := &Account{
		Name: e.Name, UID: e.UID, GID: e.GID, Source: source, Home: e.Home,
		SubIDStart: start, SubIDCount: count, Limits: lim, CreatedAt: created,
	}
	if err := m.store.save(acc); err != nil {
		return nil, err
	}
	return acc, nil
}

// applyLimits ustawia limity przez `systemctl set-property` (trwałe + natychmiast).
// Najpierw revert, więc PUT ma semantykę "zastąp całość".
func (m *Manager) applyLimits(ctx context.Context, uid int, lim Limits) error {
	unit := sliceUnit(uid)
	if _, err := m.cmd(ctx, "systemctl", "revert", unit); err != nil {
		log.Printf("ostrzeżenie: systemctl revert %s: %v", unit, err)
	}
	props := lim.properties()
	if len(props) == 0 {
		return nil
	}
	args := append([]string{"set-property", unit}, props...)
	if _, err := m.cmd(ctx, "systemctl", args...); err != nil {
		return fmt.Errorf("set-property: %w", err)
	}
	return nil
}

// Create tworzy lokalne konto systemowe i je konfiguruje. Przy błędzie wycofuje zmiany.
func (m *Manager) Create(ctx context.Context, req CreateRequest) (*Account, error) {
	if err := validateName(req.Name); err != nil {
		return nil, err
	}
	if err := req.Limits.Validate(); err != nil {
		return nil, err
	}
	if req.Password != "" {
		if err := validatePassword(req.Password); err != nil {
			return nil, err
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()

	if _, err := m.store.get(req.Name); err == nil {
		return nil, conflictf("konto %q jest już zarządzane", req.Name)
	} else if !errors.Is(err, ErrNotFound) {
		return nil, err
	}
	if _, err := m.lookup(ctx, req.Name); err == nil {
		return nil, conflictf("użytkownik %q już istnieje (dla kont z LDAP użyj adopt)", req.Name)
	} else if !errors.Is(err, ErrNotFound) {
		return nil, err
	}

	_, err := m.cmd(ctx, "useradd",
		"--create-home", "--home-dir", filepath.Join(m.cfg.HomeBase, req.Name),
		"--user-group", "--shell", m.cfg.DefaultShell,
		"--comment", "podhost account", "--no-log-init",
		"-K", "UID_MIN="+strconv.FormatUint(uint64(m.cfg.UIDMin), 10),
		"-K", "UID_MAX="+strconv.FormatUint(uint64(m.cfg.UIDMax), 10),
		req.Name)
	if err != nil {
		return nil, fmt.Errorf("useradd: %w", err)
	}

	acc, err := m.finishCreate(ctx, req)
	if err != nil {
		m.rollback(ctx, req.Name)
		return nil, err
	}
	return acc, nil
}

func (m *Manager) finishCreate(ctx context.Context, req CreateRequest) (*Account, error) {
	e, err := m.lookup(ctx, req.Name)
	if err != nil {
		return nil, err
	}
	if err := m.checkRange(e.UID); err != nil {
		return nil, err
	}
	if req.Password != "" {
		if err := m.chpasswd(ctx, req.Name, req.Password); err != nil {
			return nil, err
		}
	}
	return m.provision(ctx, e, SourceLocal, req.Limits, true, m.now().UTC())
}

// rollback sprząta po nieudanym Create. Nie zna UID-a z rekordu, więc ustala go z NSS.
func (m *Manager) rollback(ctx context.Context, name string) {
	ctx = context.WithoutCancel(ctx)
	uid := -1
	if e, err := m.lookup(ctx, name); err == nil && m.checkRange(e.UID) == nil {
		uid = e.UID
	}
	if err := m.teardown(ctx, name, uid, SourceLocal, true); err != nil {
		log.Printf("rollback konta %q nie w pełni udany: %v", name, err)
	}
}

// Adopt obejmuje zarządzaniem istniejące konto z NSS (LDAP/sssd lub lokalne).
// Idempotentne; ponowne wywołanie aktualizuje limity.
func (m *Manager) Adopt(ctx context.Context, name string, lim Limits) (*Account, error) {
	if err := validateName(name); err != nil {
		return nil, err
	}
	if err := lim.Validate(); err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()

	source, created := SourceExternal, m.now().UTC()
	if rec, err := m.store.get(name); err == nil {
		source, created = rec.Source, rec.CreatedAt
	} else if !errors.Is(err, ErrNotFound) {
		return nil, err
	}
	e, err := m.lookup(ctx, name)
	if errors.Is(err, ErrNotFound) {
		return nil, fmt.Errorf("%w: użytkownik %q nie istnieje w NSS", ErrNotFound, name)
	}
	if err != nil {
		return nil, err
	}
	if err := m.checkRange(e.UID); err != nil {
		return nil, err
	}
	return m.provision(ctx, e, source, lim, false, created)
}

func (m *Manager) SetLimits(ctx context.Context, name string, lim Limits) (*Account, error) {
	if err := validateName(name); err != nil {
		return nil, err
	}
	if err := lim.Validate(); err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	acc, err := m.store.get(name)
	if err != nil {
		return nil, err
	}
	if err := m.applyLimits(ctx, acc.UID, lim); err != nil {
		return nil, err
	}
	acc.Limits = lim
	if err := m.store.save(acc); err != nil {
		return nil, err
	}
	return acc, nil
}

func (m *Manager) Get(name string) (*Account, error) { return m.store.get(name) }

func (m *Manager) List() ([]*Account, error) { return m.store.list() }

// Delete wyłącza konto. Dla kont lokalnych usuwa użytkownika (z katalogiem
// domowym tylko przy purge=true); konta zewnętrzne są tylko "odpinane".
func (m *Manager) Delete(ctx context.Context, name string, purge bool) error {
	if err := validateName(name); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	acc, err := m.store.get(name)
	if err != nil {
		return err
	}
	if purge && acc.Source != SourceLocal {
		return invalidf("purge jest dozwolone tylko dla kont lokalnych utworzonych przez agenta")
	}
	if err := m.teardown(ctx, name, acc.UID, acc.Source, purge); err != nil {
		return err
	}
	// teardown zabił sesje użytkownika (a z nimi kontenery); rejestr przestaje mieć sens
	unlock := m.lockAccount(name)
	defer unlock()
	if err := m.containers.save(name, nil); err != nil {
		log.Printf("delete %s: usuwanie rejestru kontenerów: %v", name, err)
	}
	if err := m.projects.save(name, nil); err != nil {
		log.Printf("delete %s: usuwanie rejestru projektów: %v", name, err)
	}
	return nil
}

// teardown: najpierw rzeczy tolerowane (linger, sesje, limity), potem wymagane
// (subid, userdel, rekord). Błędy wymagane są zwracane, tolerowane tylko logowane.
func (m *Manager) teardown(ctx context.Context, name string, uid int, source string, purge bool) error {
	if _, err := m.cmd(ctx, "loginctl", "disable-linger", name); err != nil {
		log.Printf("teardown %s: disable-linger: %v", name, err)
	}
	if _, err := m.cmd(ctx, "loginctl", "terminate-user", name); err != nil {
		log.Printf("teardown %s: terminate-user: %v", name, err)
	}
	if uid >= 0 {
		if _, err := m.cmd(ctx, "systemctl", "revert", sliceUnit(uid)); err != nil {
			log.Printf("teardown %s: revert: %v", name, err)
		}
	}
	var errs []error
	errs = append(errs, removeSubID(m.cfg.SubUIDFile, name), removeSubID(m.cfg.SubGIDFile, name))
	if source == SourceLocal {
		args := []string{name}
		if purge {
			args = []string{"--remove", name}
		}
		if _, err := m.cmd(ctx, "userdel", args...); err != nil {
			var ce *CmdError
			// kod 6 = użytkownik nie istnieje (np. powtórzone sprzątanie)
			if !(errors.As(err, &ce) && ce.ExitCode == 6) {
				errs = append(errs, fmt.Errorf("userdel: %w", err))
			}
		}
	}
	if err := errors.Join(errs...); err != nil {
		return err
	}
	return m.store.delete(name)
}

// LookupUID zwraca UID użytkownika z NSS (do ustalenia, komu wolno łączyć się z agentem).
func LookupUID(ctx context.Context, r Runner, name string) (uint32, error) {
	out, err := r.Run(ctx, "getent", "passwd", name)
	if err != nil {
		return 0, err
	}
	e, err := parsePasswd(out)
	if err != nil {
		return 0, err
	}
	return uint32(e.UID), nil
}
